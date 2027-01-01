package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/jmoiron/sqlx"
)

type Server struct {
	db         *sqlx.DB
	hub        *Hub
	jwtSecret  string
	noticeFile string
	reconcile  string // on 执行，dry 只写日志，off 关闭
	nodeLocks  sync.Map
	lastPause  sync.Map // 转发 id -> 上次下发暂停的时间
	warned     sync.Map
}

// lockNodes 让对同一台节点的改动一个一个来：接口、超额暂停和对账不会互相踩。返回解锁函数。
func (s *Server) lockNodes(ids ...int64) func() {
	slices.Sort(ids) // 固定顺序，避免互相等
	var held []*sync.Mutex
	for _, id := range slices.Compact(ids) {
		v, _ := s.nodeLocks.LoadOrStore(id, &sync.Mutex{})
		mu := v.(*sync.Mutex)
		mu.Lock()
		held = append(held, mu)
	}
	return func() {
		for _, mu := range held {
			mu.Unlock()
		}
	}
}

// 接口统一返回 HTTP 200，成败看 code：0 成功，401 没登录，403 没权限，其他是失败。
type result struct {
	Code int    `json:"code"`
	Msg  string `json:"msg"`
	Ts   int64  `json:"ts"`
	Data any    `json:"data"`
}

// failure 是可以直接给用户看的失败原因。其他 error 只写日志，对外说「服务器内部错误」。
type failure struct {
	code int
	msg  string
}

func (f failure) Error() string { return f.msg }

func fail(format string, a ...any) error { return failure{-1, fmt.Sprintf(format, a...)} }

// Int 收数字或写成字符串的数字，分得清「没传」和「传了 0」。
type Int struct {
	V   int64
	Set bool
}

func (i *Int) UnmarshalJSON(b []byte) error {
	t := strings.TrimSpace(strings.Trim(string(b), `"`))
	if t == "" || t == "null" {
		return nil
	}
	v, err := strconv.ParseInt(t, 10, 64)
	if err != nil {
		f, e := strconv.ParseFloat(t, 64)
		if e != nil || f != math.Trunc(f) || math.Abs(f) > 1<<53 {
			return failure{500, "数字格式不正确：" + t}
		}
		v = int64(f)
	}
	i.V, i.Set = v, true
	return nil
}

func (i Int) or(def int64) int64 {
	if i.Set {
		return i.V
	}
	return def
}

type Ctx struct {
	*Server
	user      *User
	tokenName string // 登录那一刻的用户名
	body      []byte
}

func (c *Ctx) bind(v any) error {
	if len(c.body) == 0 {
		return nil
	}
	err := json.Unmarshal(c.body, v)
	var f failure
	if err == nil || errors.As(err, &f) {
		return err
	}
	return failure{500, "请求格式不正确"}
}

// need 依次检查，返回第一个不满足的：need(条件, 提示, 条件, 提示, …)
func need(pairs ...any) error {
	for i := 0; i < len(pairs); i += 2 {
		if !pairs[i].(bool) {
			return failure{500, pairs[i+1].(string)}
		}
	}
	return nil
}

func text(s string) bool { return strings.TrimSpace(s) != "" }

func (c *Ctx) id(field string) (int64, error) {
	var in map[string]json.RawMessage
	if err := c.bind(&in); err != nil {
		return 0, err
	}
	var v Int
	if err := v.UnmarshalJSON(in[field]); err != nil || !v.Set {
		return 0, failure{500, "缺少 " + field}
	}
	return v.V, nil
}

const (
	public = iota
	tenant
	admin
)

type route struct {
	level int
	run   func(*Ctx) (any, error)
}

func (s *Server) api() http.Handler {
	routes := map[string]route{
		"user/login": {public, (*Ctx).login}, "user/create": {admin, (*Ctx).userCreate}, "user/list": {admin, (*Ctx).userList},
		"user/update": {admin, (*Ctx).userUpdate}, "user/delete": {admin, (*Ctx).userDelete}, "user/reset": {admin, (*Ctx).userReset},
		"user/package": {tenant, (*Ctx).userPackage}, "user/updatePassword": {tenant, (*Ctx).changePassword},

		"node/create": {admin, (*Ctx).nodeCreate}, "node/list": {admin, (*Ctx).nodeList}, "node/update": {admin, (*Ctx).nodeUpdate},
		"node/delete": {admin, (*Ctx).nodeDelete}, "node/install": {admin, (*Ctx).nodeInstall},

		"tunnel/create": {admin, (*Ctx).tunnelCreate}, "tunnel/list": {admin, (*Ctx).tunnelList}, "tunnel/update": {admin, (*Ctx).tunnelUpdate},
		"tunnel/delete": {admin, (*Ctx).tunnelDelete}, "tunnel/diagnose": {admin, (*Ctx).tunnelDiagnose},
		"tunnel/user/assign": {admin, (*Ctx).grantCreate}, "tunnel/user/list": {admin, (*Ctx).grantList},
		"tunnel/user/remove": {admin, (*Ctx).grantDelete}, "tunnel/user/update": {admin, (*Ctx).grantUpdate},
		"tunnel/user/tunnel": {tenant, (*Ctx).myTunnels},

		"forward/create": {tenant, (*Ctx).forwardCreate}, "forward/list": {tenant, (*Ctx).forwardList}, "forward/update": {tenant, (*Ctx).forwardUpdate},
		"forward/delete": {tenant, (*Ctx).forwardDelete}, "forward/force-delete": {tenant, (*Ctx).forwardForceDelete},
		"forward/pause": {tenant, (*Ctx).forwardPause}, "forward/resume": {tenant, (*Ctx).forwardResume},
		"forward/diagnose": {tenant, (*Ctx).forwardDiagnose}, "forward/update-order": {tenant, (*Ctx).forwardOrder},
		"forward/batch": {tenant, (*Ctx).forwardBatch},

		"speed-limit/create": {admin, (*Ctx).limitCreate}, "speed-limit/list": {admin, (*Ctx).limitList}, "speed-limit/update": {admin, (*Ctx).limitUpdate},
		"speed-limit/delete": {admin, (*Ctx).limitDelete}, "speed-limit/tunnels": {admin, (*Ctx).tunnelList},

		"config/get": {public, (*Ctx).configGet}, "config/list": {tenant, (*Ctx).configList}, "config/update": {admin, (*Ctx).configUpdate},
		"config/update-single": {admin, (*Ctx).configUpdateOne}, "notice": {tenant, (*Ctx).notice},
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rt, ok := routes[strings.TrimPrefix(r.URL.Path, "/api/v1/")]
		if !ok {
			writeJSON(w, http.StatusNotFound, result{404, "接口不存在", now(), nil})
			return
		}
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, result{405, "只支持 POST", now(), nil})
			return
		}
		data, err := s.serve(rt, w, r)
		out := result{0, "操作成功", now(), data}
		if err != nil {
			var f failure
			if !errors.As(err, &f) {
				log.Printf("%s 出错：%v", r.URL.Path, err)
				f = failure{-2, "服务器内部错误"}
			}
			out = result{f.code, f.msg, now(), nil}
		}
		writeJSON(w, http.StatusOK, out)
	})
}

func (s *Server) serve(rt route, w http.ResponseWriter, r *http.Request) (data any, err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("panic: %v\n%s", p, debug.Stack())
		}
	}()
	c := &Ctx{Server: s}
	if token := r.Header.Get("Authorization"); token != "" {
		c.user, c.tokenName = s.authenticate(token)
		if c.user == nil && rt.level > public {
			return nil, failure{401, "无效的token或token已过期"}
		}
	}
	if rt.level > public && c.user == nil {
		return nil, failure{401, "未登录或token已过期"}
	}
	if rt.level == admin && !c.user.admin() {
		return nil, failure{403, "权限不足，仅管理员可操作"}
	}
	if c.body, err = io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20)); err != nil {
		return nil, failure{500, "请求太大"}
	}
	return rt.run(c)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}
