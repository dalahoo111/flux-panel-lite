package main

import (
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/jmoiron/sqlx"
)

func (c *Ctx) login() (any, error) {
	var in struct{ Username, Password string }
	if err := c.bind(&in); err != nil {
		return nil, err
	}
	if err := need(text(in.Username), "用户名不能为空", text(in.Password), "密码不能为空"); err != nil {
		return nil, err
	}
	u, err := find[User](c.db, "SELECT * FROM user WHERE user=?", in.Username)
	if err != nil {
		return nil, err
	}
	stored := dummyPwd
	if u != nil {
		stored = u.Pwd
	}
	if !checkPwd(in.Password, stored) || u == nil {
		return nil, fail("账号或密码错误")
	}
	if legacyPwd.MatchString(u.Pwd) {
		u.Pwd = hashPwd(in.Password)
		if _, err := c.db.Exec("UPDATE user SET pwd=? WHERE id=?", u.Pwd, u.ID); err != nil {
			return nil, err
		}
	}
	if u.Status == 0 {
		return nil, fail("账户停用")
	}
	return m{"token": c.newToken(u), "name": u.User, "role_id": u.RoleID,
		"requirePasswordChange": in.Username == "admin_user" || in.Password == "admin_user"}, nil
}

type userIn struct {
	ID, Flow, Num, ExpTime, FlowResetTime, Status Int
	User, Pwd                                     string
}

func (in *userIn) check() error {
	return need(text(in.User), "用户名不能为空", in.Flow.Set, "流量不能为空", in.Flow.V >= 0, "流量不能小于0", in.Num.Set, "转发数量不能为空",
		in.Num.V >= 0, "转发数量不能小于0", in.ExpTime.Set, "过期时间不能为空", in.FlowResetTime.Set, "流量重置时间不能为空")
}

func nameTaken(q sqlx.Queryer, name string, except int64) (bool, error) {
	u, err := find[User](q, "SELECT * FROM user WHERE user=? AND id<>?", name, except)
	return u != nil, err
}

func (c *Ctx) userCreate() (any, error) {
	var in userIn
	if err := c.bind(&in); err != nil {
		return nil, err
	}
	if err := in.check(); err != nil {
		return nil, err
	}
	if !text(in.Pwd) {
		return nil, failure{500, "密码不能为空"}
	}
	t := now()
	u := User{User: in.User, Pwd: hashPwd(in.Pwd), RoleID: 1, ExpTime: in.ExpTime.V, Flow: in.Flow.V, FlowResetTime: in.FlowResetTime.V,
		Num: in.Num.V, CreatedTime: t, UpdatedTime: &t, Status: in.Status.or(1)}
	return "用户创建成功", c.tx(func(tx *sqlx.Tx) error {
		if taken, err := nameTaken(tx, in.User, 0); taken || err != nil {
			return orFail(err, "用户名已存在")
		}
		_, err := insert(tx, "user", "user pwd role_id exp_time flow flow_reset_time num created_time updated_time status", u)
		return err
	})
}

func (c *Ctx) userList() (any, error) {
	return list[User](c.db, "SELECT * FROM user WHERE role_id<>0")
}

// tenantByID 取一个普通用户，管理员账号不能从这里改。
func (c *Ctx) tenantByID(id int64, adminMsg string) (*User, error) {
	u, err := byID[User](c.db, "user", id)
	if err != nil {
		return nil, err
	}
	if u == nil {
		return nil, fail("用户不存在")
	}
	if u.admin() {
		return nil, fail("%s", adminMsg)
	}
	return u, nil
}

func (c *Ctx) userUpdate() (any, error) {
	var in userIn
	if err := c.bind(&in); err != nil {
		return nil, err
	}
	if err := errors.Join(need(in.ID.Set, "用户ID不能为空"), in.check()); err != nil {
		return nil, err
	}
	u, err := c.tenantByID(in.ID.V, "不能修改管理员用户信息")
	if err != nil {
		return nil, err
	}
	pwd := u.Pwd
	if text(in.Pwd) {
		pwd = hashPwd(in.Pwd)
	}
	return "用户更新成功", c.tx(func(tx *sqlx.Tx) error {
		if taken, err := nameTaken(tx, in.User, u.ID); taken || err != nil {
			return orFail(err, "用户名已被其他用户使用")
		}
		// 不写流量：管理员打开页面到保存之间，已用流量一直在涨
		_, err := tx.Exec("UPDATE user SET user=?,pwd=?,flow=?,num=?,exp_time=?,flow_reset_time=?,status=?,updated_time=? WHERE id=?",
			in.User, pwd, in.Flow.V, in.Num.V, in.ExpTime.V, in.FlowResetTime.V, in.Status.or(u.Status), now(), u.ID)
		return err
	})
}

func (c *Ctx) userDelete() (any, error) {
	id, err := c.id("id")
	if err != nil {
		return nil, err
	}
	u, err := c.tenantByID(id, "不能删除管理员用户")
	if err != nil {
		return nil, err
	}
	fs, err := list[Forward](c.db, "SELECT * FROM forward WHERE user_id=?", id)
	if err != nil {
		return nil, err
	}
	for _, f := range fs {
		if err := c.removeForward(&f); err != nil {
			return nil, err
		}
	}
	return "用户及关联数据删除成功", c.tx(func(tx *sqlx.Tx) error {
		for _, q := range []string{"DELETE FROM forward WHERE user_id=?", "DELETE FROM user_tunnel WHERE user_id=?", "DELETE FROM statistics_flow WHERE user_id=?", "DELETE FROM user WHERE id=?"} {
			if _, err := tx.Exec(q, u.ID); err != nil {
				return err
			}
		}
		return nil
	})
}

func (c *Ctx) userReset() (any, error) {
	var in struct{ ID, Type Int }
	if err := c.bind(&in); err != nil {
		return nil, err
	}
	if err := need(in.ID.Set, "重置账号id不能为空", in.Type.Set, "重置类型不能为空"); err != nil {
		return nil, err
	}
	table, missing := "user", "用户不存在"
	if in.Type.V != 1 {
		table, missing = "user_tunnel", "隧道不存在"
	}
	r, err := c.db.Exec("UPDATE "+table+" SET in_flow=0,out_flow=0 WHERE id=?", in.ID.V)
	if err != nil {
		return nil, err
	}
	if n, _ := r.RowsAffected(); n == 0 {
		return nil, fail("%s", missing)
	}
	return nil, nil
}

func (c *Ctx) changePassword() (any, error) {
	var in struct{ NewUsername, CurrentPassword, NewPassword, ConfirmPassword string }
	if err := c.bind(&in); err != nil {
		return nil, err
	}
	if err := need(text(in.NewUsername), "新用户名不能为空", text(in.CurrentPassword), "当前密码不能为空",
		text(in.NewPassword), "新密码不能为空", text(in.ConfirmPassword), "确认密码不能为空"); err != nil {
		return nil, err
	}
	name := strings.TrimSpace(in.NewUsername)
	if !c.user.admin() {
		// 令牌里的名字是登录那一刻的，管理员改过名时页面还会带着旧名字，不算改名
		if name != c.user.User && name != c.tokenName {
			return nil, fail("用户名不能自行修改，请填现在的用户名，只改密码")
		}
		name = c.user.User
	}
	if in.NewPassword != in.ConfirmPassword {
		return nil, fail("新密码和确认密码不匹配")
	}
	if !checkPwd(in.CurrentPassword, c.user.Pwd) {
		return nil, fail("当前密码错误")
	}
	hash := hashPwd(in.NewPassword)
	return "账号密码修改成功", c.tx(func(tx *sqlx.Tx) error {
		if taken, err := nameTaken(tx, name, c.user.ID); taken || err != nil {
			return orFail(err, "用户名已被其他用户使用")
		}
		_, err := tx.Exec("UPDATE user SET user=?,pwd=?,updated_time=? WHERE id=?", name, hash, now(), c.user.ID)
		return err
	})
}

type grantDetail struct {
	Grant
	TunnelName     *string `db:"tunnel_name" json:"tunnelName"`
	TunnelFlow     *int64  `db:"tunnel_flow" json:"tunnelFlow"`
	SpeedLimitName *string `db:"speed_limit_name" json:"speedLimitName"`
	Speed          *int64  `db:"speed" json:"speed"`
}

const grantDetailSQL = `SELECT ut.*, t.name tunnel_name, t.flow tunnel_flow, sl.name speed_limit_name, sl.speed speed FROM user_tunnel ut
	LEFT JOIN tunnel t ON t.id=ut.tunnel_id LEFT JOIN speed_limit sl ON sl.id=ut.speed_id WHERE ut.user_id=? ORDER BY ut.id`

type forwardDetail struct {
	Forward
	TunnelName *string `db:"tunnel_name" json:"tunnelName"`
	InIP       *string `db:"in_ip" json:"inIp"`
}

const forwardDetailSQL = `SELECT f.*, t.name tunnel_name, t.in_ip in_ip FROM forward f LEFT JOIN tunnel t ON t.id=f.tunnel_id`

func (c *Ctx) userPackage() (any, error) {
	u := c.user
	grants, err1 := list[grantDetail](c.db, grantDetailSQL, u.ID)
	fs, err2 := list[forwardDetail](c.db, forwardDetailSQL+" WHERE f.user_id=? ORDER BY f.created_time DESC", u.ID)
	stats, err3 := c.last24(u.ID)
	if err := errors.Join(err1, err2, err3); err != nil {
		return nil, err
	}
	return m{"userInfo": m{"id": u.ID, "name": nil, "user": u.User, "status": u.Status, "flow": u.Flow, "inFlow": u.InFlow, "outFlow": u.OutFlow, "num": u.Num,
		"expTime": u.ExpTime, "flowResetTime": u.FlowResetTime, "createdTime": u.CreatedTime, "updatedTime": u.UpdatedTime},
		"tunnelPermissions": grants, "forwards": fs, "statisticsFlows": stats}, nil
}

// last24 取最近 24 个整点的流量，不够的往前补 0，前端图表要固定 24 个点。
func (s *Server) last24(uid int64) ([]Statistic, error) {
	st, err := list[Statistic](s.db, "SELECT * FROM statistics_flow WHERE user_id=? ORDER BY id DESC LIMIT 24", uid)
	if err != nil {
		return nil, err
	}
	h := time.Now().Hour()
	if n := len(st); n > 0 {
		fmt.Sscanf(st[n-1].Time, "%d:", &h)
		h--
	}
	for ; len(st) < 24; h-- {
		h = (h + 24) % 24
		st = append(st, Statistic{UserID: uid, Time: fmt.Sprintf("%02d:00", h)})
	}
	return st, nil
}

// —— 隧道权限 ——

type grantIn struct {
	ID, UserID, TunnelID, Flow, Num, FlowResetTime, ExpTime, Status, SpeedID, ConnLimit Int
}

func (in *grantIn) check() error {
	return need(in.Flow.Set, "流量限制不能为空", in.Flow.V >= 0, "流量限制不能小于0", in.Num.Set, "转发数量不能为空", in.Num.V >= 0, "转发数量不能小于0",
		in.FlowResetTime.Set, "流量重置时间不能为空", in.ExpTime.Set, "到期时间不能为空", in.ConnLimit.V >= 0, "连接数上限不能小于0")
}

func (in *grantIn) speed() *int64 {
	if !in.SpeedID.Set || in.SpeedID.V == 0 {
		return nil
	}
	return &in.SpeedID.V
}

func grantOf(q sqlx.Queryer, user, tunnel int64) (*Grant, error) {
	return find[Grant](q, "SELECT * FROM user_tunnel WHERE user_id=? AND tunnel_id=?", user, tunnel)
}

func (c *Ctx) grantCreate() (any, error) {
	var in grantIn
	if err := c.bind(&in); err != nil {
		return nil, err
	}
	if err := errors.Join(need(in.UserID.Set, "用户ID不能为空", in.TunnelID.Set, "隧道ID不能为空"), in.check()); err != nil {
		return nil, err
	}
	return "用户隧道权限分配成功", c.tx(func(tx *sqlx.Tx) error {
		if g, err := grantOf(tx, in.UserID.V, in.TunnelID.V); g != nil || err != nil {
			return orFail(err, "该用户已拥有此隧道权限")
		}
		u, err1 := byID[User](tx, "user", in.UserID.V)
		t, err2 := byID[Tunnel](tx, "tunnel", in.TunnelID.V)
		if err := errors.Join(err1, err2); err != nil {
			return err
		}
		if u == nil || t == nil {
			return fail("用户或隧道不存在")
		}
		_, err := insert(tx, "user_tunnel", "user_id tunnel_id speed_id num flow flow_reset_time exp_time status conn_limit", Grant{UserID: u.ID, TunnelID: t.ID,
			SpeedID: in.speed(), Num: in.Num.V, Flow: in.Flow.V, FlowResetTime: in.FlowResetTime.V, ExpTime: in.ExpTime.V, Status: 1, ConnLimit: in.ConnLimit.V})
		return err
	})
}

func (c *Ctx) grantList() (any, error) {
	id, err := c.id("userId")
	if err != nil {
		return nil, err
	}
	return list[grantDetail](c.db, grantDetailSQL, id)
}

func (c *Ctx) grantDelete() (any, error) {
	id, err := c.id("id")
	if err != nil {
		return nil, err
	}
	g, err := byID[Grant](c.db, "user_tunnel", id)
	if err != nil {
		return nil, err
	}
	if g == nil {
		return nil, fail("未找到对应的用户隧道权限记录")
	}
	fs, err := list[Forward](c.db, "SELECT * FROM forward WHERE user_id=? AND tunnel_id=?", g.UserID, g.TunnelID)
	if err != nil {
		return nil, err
	}
	for _, f := range fs {
		if err := c.removeForward(&f); err != nil {
			return nil, err
		}
	}
	_, err = c.db.Exec("DELETE FROM user_tunnel WHERE id=?", id)
	return "用户隧道权限删除成功", err
}

func (c *Ctx) grantUpdate() (any, error) {
	var in grantIn
	if err := c.bind(&in); err != nil {
		return nil, err
	}
	if err := errors.Join(need(in.ID.Set, "用户隧道权限ID不能为空", in.Status.Set, "状态必选"), in.check()); err != nil {
		return nil, err
	}
	g, err := byID[Grant](c.db, "user_tunnel", in.ID.V)
	if err != nil {
		return nil, err
	}
	if g == nil {
		return nil, fail("用户隧道权限不存在")
	}
	speed, limit := in.speed(), in.ConnLimit.or(g.ConnLimit) // 没传连接数上限就保持原样
	changed := limit != g.ConnLimit || (speed == nil) != (g.SpeedID == nil) || speed != nil && *speed != *g.SpeedID
	if _, err := c.db.Exec("UPDATE user_tunnel SET flow=?,num=?,flow_reset_time=?,exp_time=?,status=?,speed_id=?,conn_limit=? WHERE id=?",
		in.Flow.V, in.Num.V, in.FlowResetTime.V, in.ExpTime.V, in.Status.V, speed, limit, g.ID); err != nil {
		return nil, err
	}
	if changed {
		c.redeploy("user_id=? AND tunnel_id=?", g.UserID, g.TunnelID)
	}
	return "用户隧道权限更新成功", nil
}

// redeploy 把一批转发重新下发。数据库已经是对的，个别没成功的由对账补上，所以只记日志。
func (s *Server) redeploy(where string, args ...any) (failed int) {
	fs, err := list[Forward](s.db, "SELECT * FROM forward WHERE "+where, args...)
	if err != nil {
		log.Printf("重新下发：%v", err)
		return 1
	}
	for _, f := range fs {
		t, err := byID[Tunnel](s.db, "tunnel", f.TunnelID)
		if err != nil || t == nil {
			continue
		}
		unlock := s.lockNodes(t.InNodeID, t.OutNodeID)
		err = s.deployCurrent(f.ID)
		unlock()
		if err != nil {
			failed++
			log.Printf("重新下发转发 %d 失败：%v", f.ID, err)
		}
	}
	return failed
}
