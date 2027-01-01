package main

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"time"

	"github.com/jmoiron/sqlx"
)

// 节点上的服务名：转发id_用户id_权限id_协议。tcp、udp 在入口节点，tls 是隧道转发在出口节点上的中继。
var serviceName = regexp.MustCompile(`^(\d+)_(\d+)_(\d+)_(tcp|udp|tls)$`)

type flowItem struct {
	N string `json:"n"`
	U int64  `json:"u"`
	D int64  `json:"d"`
	I string `json:"i"` // 上报者编号，每个服务实例一个；1.3.0 之前的节点没有
	S int64  `json:"s"` // 该实例的第几份
}

// /flow/upload 流量，/flow/config 节点的完整配置（用来对账），/flow/test 健康检查
func (s *Server) handleFlow(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/flow/test" {
		io.WriteString(w, "test")
		return
	}
	node, err := find[Node](s.db, "SELECT * FROM node WHERE secret=?", r.URL.Query().Get("secret"))
	if err != nil {
		http.Error(w, "error", http.StatusInternalServerError)
		return
	}
	if node == nil { // 已经删掉的节点，回 ok 让它别再重发
		io.WriteString(w, "ok")
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16<<20))
	if err == nil {
		raw, err = unseal(*node.Secret, raw)
	}
	if err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	switch r.URL.Path {
	case "/flow/upload":
		var it flowItem
		if json.Unmarshal(raw, &it) == nil {
			err = s.book(node, &it)
		}
	case "/flow/config":
		var c nodeConfig
		if err := json.Unmarshal(raw, &c); err != nil {
			log.Printf("节点 %d 上报的配置看不懂：%v", node.ID, err)
		} else {
			go s.reconcileNode(node.ID, &c)
		}
	default:
		http.NotFound(w, r)
		return
	}
	if err != nil { // 节点收不到 ok，会原样重发这一份
		log.Printf("节点 %d 的流量入账失败：%v", node.ID, err)
		http.Error(w, "error", http.StatusInternalServerError)
		return
	}
	io.WriteString(w, "ok")
}

// firstTime 登记一份上报，返回 false 表示已经入过账。每个来源只记最后一份的编号，和入账在同一个事务里。
func firstTime(tx *sqlx.Tx, source string, seq int64) (bool, error) {
	r, err := tx.Exec(`INSERT INTO flow_report(source,seq,updated_time) VALUES(?,?,?)
		ON CONFLICT(source) DO UPDATE SET seq=excluded.seq,updated_time=excluded.updated_time WHERE excluded.seq>seq`, source, seq, now())
	if err != nil {
		return false, err
	}
	n, err := r.RowsAffected()
	return n > 0, err
}

// owns：节点只能替自己名下的转发报流量，否则一台节点被入侵就能改别的节点上租客的用量。
// 换机并行期，旧机的 alias_of 填新机的 id，可以替它报。
func (n *Node) owns(t *Tunnel) bool {
	return t.InNodeID == n.ID || n.AliasOf != 0 && t.InNodeID == n.AliasOf
}

func (s *Server) book(node *Node, it *flowItem) error {
	p := serviceName.FindStringSubmatch(it.N)
	if p == nil || p[4] == "tls" || it.U < 0 || it.D < 0 || it.U > 1<<50 || it.D > 1<<50 {
		return nil
	}
	fid, _ := strconv.ParseInt(p[1], 10, 64)
	uid, _ := strconv.ParseInt(p[2], 10, 64)
	gid, _ := strconv.ParseInt(p[3], 10, 64)
	booked := false
	err := s.tx(func(tx *sqlx.Tx) error {
		f, err := byID[Forward](tx, "forward", fid)
		if err != nil {
			return err
		}
		var tunnel int64
		if f != nil && f.UserID == uid && f.GrantID == gid {
			tunnel = f.TunnelID
		} else { // 转发已经删掉或换了隧道，这是老连接剩下的流量，按权限记录记给用户
			f = nil
			g, err := byID[Grant](tx, "user_tunnel", gid)
			if err != nil || g == nil || g.UserID != uid {
				return err
			}
			tunnel = g.TunnelID
		}
		t, err := byID[Tunnel](tx, "tunnel", tunnel)
		if err != nil || t == nil {
			return err
		}
		if !node.owns(t) {
			if _, seen := s.warned.LoadOrStore([2]int64{node.ID, fid}, true); !seen {
				log.Printf("节点 %d 上报了不归它管的转发 %s，没有入账", node.ID, it.N)
			}
			return nil
		}
		if it.I != "" {
			if ok, err := firstTime(tx, strconv.FormatInt(node.ID, 10)+":"+it.I, it.S); err != nil || !ok {
				if err == nil {
					log.Printf("节点 %d 重发了已入账的流量 %s #%d，忽略", node.ID, it.N, it.S)
				}
				return err
			}
		}
		bill := func(n int64) int64 { return n * int64(math.Round(t.TrafficRatio*10)) / 10 * t.Flow }
		in, out := bill(it.D), bill(it.U)
		add := func(table string, id int64) error {
			_, err := tx.Exec("UPDATE "+table+" SET in_flow=in_flow+?,out_flow=out_flow+? WHERE id=?", in, out, id)
			return err
		}
		booked = true
		err = errors.Join(add("user", uid), add("user_tunnel", gid))
		if f != nil {
			err = errors.Join(err, add("forward", fid))
		}
		return err
	})
	if err == nil && booked {
		s.enforce(uid, gid)
	}
	return err
}

// enforce 检查一个用户有没有超额、到期或被停用，有就暂停：账号的问题停他所有转发，某条隧道权限的问题只停那条隧道上的。
func (s *Server) enforce(uid, gid int64) {
	u, err := byID[User](s.db, "user", uid)
	if err != nil || u == nil || u.admin() {
		return
	}
	if u.Status != 1 || u.ExpTime <= now() || u.Flow*gib < u.InFlow+u.OutFlow {
		s.pauseAll("user_id=?", uid)
		return
	}
	g, err := byID[Grant](s.db, "user_tunnel", gid)
	if err != nil || g == nil {
		return
	}
	if g.Status != 1 || g.ExpTime <= now() || g.Flow*gib <= g.InFlow+g.OutFlow {
		s.pauseAll("user_id=? AND tunnel_id=?", uid, g.TunnelID)
	}
}

const pauseRepeat = 30 * time.Minute

// pauseAll 先把状态都改成暂停，再在后台逐条通知节点。节点已经停了的 30 分钟内不重复通知。
func (s *Server) pauseAll(where string, args ...any) {
	fs, err := list[Forward](s.db, "SELECT * FROM forward WHERE "+where, args...)
	if err != nil {
		log.Printf("暂停转发：%v", err)
		return
	}
	var todo []Forward
	for _, f := range fs {
		if f.Status != 0 {
			s.lastPause.Delete(f.ID)
			if _, err := s.db.Exec("UPDATE forward SET status=0 WHERE id=?", f.ID); err != nil {
				log.Printf("暂停转发 %d：%v", f.ID, err)
				continue
			}
		}
		if at, ok := s.lastPause.Load(f.ID); ok && time.Since(at.(time.Time)) < pauseRepeat {
			continue
		}
		s.lastPause.Store(f.ID, time.Now()) // 先占住，免得下一份上报又起一遍
		todo = append(todo, f)
	}
	if len(todo) > 0 {
		go func() {
			for _, f := range todo {
				s.pauseOne(f.ID)
			}
		}()
	}
}

func (s *Server) pauseOne(id int64) {
	f, err := byID[Forward](s.db, "forward", id)
	if err != nil || f == nil {
		return
	}
	t, err := byID[Tunnel](s.db, "tunnel", f.TunnelID)
	if err != nil || t == nil {
		return
	}
	defer s.lockNodes(t.InNodeID, t.OutNodeID)()
	if f, err = byID[Forward](s.db, "forward", id); err != nil || f == nil || f.Status != 0 { // 等锁的时候可能已经续费恢复了
		return
	}
	err = s.switchForward(f, t, "PauseService")
	log.Printf("到期或超额，暂停转发 %s：%v", f.service(), err)
	if err != nil && !notFound(err) {
		s.lastPause.Delete(id) // 没送到，下次上报再试
	}
}
