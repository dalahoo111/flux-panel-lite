package main

import (
	"errors"
	"log"
	"net"
	"strconv"
	"strings"

	"github.com/jmoiron/sqlx"
)

const gib = 1 << 30

type forwardIn struct {
	ID, UserID, TunnelID, InPort Int
	Name, RemoteAddr, Strategy   string
	InterfaceName                *string
}

func (in *forwardIn) check() error {
	in.RemoteAddr = strings.TrimSpace(in.RemoteAddr)
	return need(text(in.Name), "转发名称不能为空", in.TunnelID.Set, "隧道ID不能为空", text(in.RemoteAddr), "远程地址不能为空",
		!in.InPort.Set || in.InPort.V >= 1, "端口号不能小于1", in.InPort.V <= 65535, "端口号不能大于65535")
}

// permit 检查 owner 能不能在这条隧道上跑转发，返回他的权限记录。管理员自己的转发不需要权限，返回 nil。
func permit(q sqlx.Queryer, owner *User, tunnel int64) (*Grant, error) {
	if owner.admin() {
		return nil, nil
	}
	g, err := grantOf(q, owner.ID, tunnel)
	if err != nil {
		return nil, err
	}
	switch {
	case owner.Status == 0:
		return nil, fail("用户已到期或被禁用")
	case owner.ExpTime <= now():
		return nil, fail("当前账号已到期")
	case g == nil:
		return nil, fail("你没有该隧道权限")
	case g.Status != 1:
		return nil, fail("隧道被禁用")
	case g.ExpTime <= now():
		return nil, fail("该隧道权限已到期")
	case owner.Flow*gib <= owner.InFlow+owner.OutFlow:
		return nil, fail("用户总流量已用完")
	case g.Flow*gib <= g.InFlow+g.OutFlow:
		return nil, fail("该隧道流量已用完")
	}
	return g, nil
}

// quota 检查转发条数，except 是正在修改的那条，不算在内。
func quota(q sqlx.Queryer, owner *User, g *Grant, except int64) error {
	if g == nil {
		return nil
	}
	var total, here int64
	if err := errors.Join(sqlx.Get(q, &total, "SELECT count(*) FROM forward WHERE user_id=? AND id<>?", owner.ID, except),
		sqlx.Get(q, &here, "SELECT count(*) FROM forward WHERE user_id=? AND tunnel_id=? AND id<>?", owner.ID, g.TunnelID, except)); err != nil {
		return err
	}
	if total >= owner.Num {
		return fail("用户总转发数量已达上限，当前限制：%d个", owner.Num)
	}
	if here >= g.Num {
		return fail("该隧道转发数量已达上限，当前限制：%d个", g.Num)
	}
	return nil
}

// pickPort 在节点的端口段里定一个没人用的端口。want 为 0 时自动挑最小的。
func pickPort(q sqlx.Queryer, node, want, except int64) (int64, error) {
	n, err := byID[Node](q, "node", node)
	if err != nil || n == nil {
		return 0, orFail(err, "节点不存在")
	}
	var ports []int64
	if err := sqlx.Select(q, &ports, `SELECT f.in_port FROM forward f JOIN tunnel t ON t.id=f.tunnel_id WHERE t.in_node_id=?1 AND f.id<>?2
		UNION SELECT f.out_port FROM forward f JOIN tunnel t ON t.id=f.tunnel_id WHERE t.out_node_id=?1 AND f.id<>?2 AND f.out_port IS NOT NULL`, node, except); err != nil {
		return 0, err
	}
	used := map[int64]bool{}
	for _, p := range ports {
		used[p] = true
	}
	if want != 0 {
		if want < n.PortSta || want > n.PortEnd || used[want] {
			return 0, fail("指定的入口端口 %d 已被占用或不在允许范围内", want)
		}
		return want, nil
	}
	for p := n.PortSta; p <= n.PortEnd; p++ {
		if !used[p] {
			return p, nil
		}
	}
	return 0, fail("端口已满，无法分配新端口")
}

func (c *Ctx) activeTunnel(id int64) (*Tunnel, error) {
	t, err := c.tunnelByID(id)
	if err == nil && t.Status != 1 {
		err = fail("隧道已禁用")
	}
	return t, err
}

func (c *Ctx) forwardCreate() (any, error) {
	var in forwardIn
	if err := c.bind(&in); err != nil {
		return nil, err
	}
	if err := in.check(); err != nil {
		return nil, err
	}
	owner := c.user
	if c.user.admin() && in.UserID.Set && in.UserID.V != c.user.ID { // 管理员替租客建
		u, err := byID[User](c.db, "user", in.UserID.V)
		if err != nil || u == nil {
			return nil, orFail(err, "用户不存在")
		}
		owner = u
	}
	if !owner.admin() {
		if err := checkTarget(in.RemoteAddr); err != nil {
			return nil, err
		}
	}
	t, err := c.activeTunnel(in.TunnelID.V)
	if err != nil {
		return nil, err
	}
	defer c.lockNodes(t.InNodeID, t.OutNodeID)()
	f := &Forward{UserID: owner.ID, UserName: owner.User, Name: in.Name, TunnelID: t.ID, RemoteAddr: in.RemoteAddr, Strategy: orStr(in.Strategy, "fifo"),
		InterfaceName: in.InterfaceName, CreatedTime: now(), UpdatedTime: now(), Status: 1}
	var g *Grant
	if err := c.tx(func(tx *sqlx.Tx) error {
		if g, err = permit(tx, owner, t.ID); err != nil {
			return err
		}
		if err := quota(tx, owner, g, 0); err != nil {
			return err
		}
		if g != nil {
			f.GrantID = g.ID
		}
		if f.InPort, err = pickPort(tx, t.InNodeID, in.InPort.or(0), 0); err != nil {
			return err
		}
		if t.Type == 2 {
			p, err := pickPort(tx, t.OutNodeID, 0, 0)
			if err != nil {
				return err
			}
			f.OutPort = &p
		}
		f.ID, err = insert(tx, "forward", "user_id user_name name tunnel_id in_port out_port remote_addr strategy interface_name created_time updated_time status grant_id", f)
		return err
	}); err != nil {
		return nil, err
	}
	if err := c.deploy(f, t, g); err != nil {
		c.undeploy(f, t)
		c.db.Exec("DELETE FROM forward WHERE id=?", f.ID)
		return nil, fail("%v", err)
	}
	return nil, nil
}

func (c *Ctx) forwardList() (any, error) {
	if c.user.admin() {
		return list[forwardDetail](c.db, forwardDetailSQL+" ORDER BY f.created_time DESC")
	}
	return list[forwardDetail](c.db, forwardDetailSQL+" WHERE f.user_id=? ORDER BY f.created_time DESC", c.user.ID)
}

// mine 取一条自己有权操作的转发，别人的当作不存在。
func (c *Ctx) mine(id int64) (*Forward, error) {
	f, err := byID[Forward](c.db, "forward", id)
	if err != nil || f == nil || !c.user.admin() && f.UserID != c.user.ID {
		return nil, orFail(err, "转发不存在")
	}
	return f, nil
}

// grantFor 取下发时要用的权限记录（限速、连接数上限）。建的时候没有权限记录的（管理员自己的）一直不限。
func grantFor(q sqlx.Queryer, f *Forward) (*Grant, error) {
	if f.GrantID == 0 {
		return nil, nil
	}
	return byID[Grant](q, "user_tunnel", f.GrantID)
}

// deployCurrent 按数据库现在的内容重新下发。调用前要锁住节点。
func (s *Server) deployCurrent(id int64) error {
	f, err := byID[Forward](s.db, "forward", id)
	if err != nil || f == nil {
		return err
	}
	t, err := byID[Tunnel](s.db, "tunnel", f.TunnelID)
	if err != nil || t == nil {
		return err
	}
	g, err := grantFor(s.db, f)
	if err != nil {
		return err
	}
	return s.deploy(f, t, g)
}

func (c *Ctx) forwardUpdate() (any, error) {
	var in forwardIn
	if err := c.bind(&in); err != nil {
		return nil, err
	}
	if err := errors.Join(need(in.ID.Set, "ID不能为空"), in.check()); err != nil {
		return nil, err
	}
	if _, err := c.mine(in.ID.V); err != nil {
		return nil, err
	}
	return c.editForward(in.ID.V, func(f *Forward) error {
		if !c.user.admin() && f.RemoteAddr != in.RemoteAddr {
			if err := checkTarget(in.RemoteAddr); err != nil {
				return err
			}
		}
		f.Name, f.RemoteAddr, f.TunnelID, f.Strategy = in.Name, in.RemoteAddr, in.TunnelID.V, orStr(in.Strategy, f.Strategy)
		if in.InterfaceName != nil {
			f.InterfaceName = in.InterfaceName
		}
		if in.InPort.Set {
			f.InPort = in.InPort.V
		}
		return nil
	})
}

// editForward 改一条转发：先改数据库，再下发；节点没接受就把数据库改回去、把原样重新下发。
// 归属以数据库为准，不采用请求里的 userId。暂停中的转发改完仍是暂停。
func (c *Ctx) editForward(id int64, change func(*Forward) error) (any, error) {
	old, err := byID[Forward](c.db, "forward", id)
	if err != nil || old == nil {
		return nil, orFail(err, "转发不存在")
	}
	f := *old
	if err := change(&f); err != nil {
		return nil, err
	}
	from, err := byID[Tunnel](c.db, "tunnel", old.TunnelID)
	if err != nil {
		return nil, err
	}
	to, err := c.activeTunnel(f.TunnelID)
	if err != nil {
		return nil, err
	}
	moved := f.TunnelID != old.TunnelID
	nodes := []int64{to.InNodeID, to.OutNodeID}
	if from != nil {
		nodes = append(nodes, from.InNodeID, from.OutNodeID)
	}
	defer c.lockNodes(nodes...)()
	owner, err := byID[User](c.db, "user", f.UserID)
	if err != nil || owner == nil {
		return nil, orFail(err, "用户不存在")
	}
	const save = `UPDATE forward SET name=:name,tunnel_id=:tunnel_id,in_port=:in_port,out_port=:out_port,remote_addr=:remote_addr,strategy=:strategy,
		interface_name=:interface_name,grant_id=:grant_id,updated_time=:updated_time,status=:status WHERE id=:id`
	var g *Grant
	if err := c.tx(func(tx *sqlx.Tx) error {
		if !c.user.admin() || moved {
			p, err := permit(tx, owner, to.ID)
			if err != nil {
				return err
			}
			if moved {
				if err := quota(tx, owner, p, f.ID); err != nil {
					return err
				}
				if f.GrantID = 0; p != nil {
					f.GrantID = p.ID
				}
			}
		}
		var err error
		if g, err = grantFor(tx, &f); err != nil {
			return err
		}
		if moved || f.InPort != old.InPort {
			want := f.InPort
			if moved && want == old.InPort { // 换隧道又没指定端口：原端口能用就用，不能用再自动分配
				if _, err := pickPort(tx, to.InNodeID, want, f.ID); err != nil {
					want = 0
				}
			}
			if f.InPort, err = pickPort(tx, to.InNodeID, want, f.ID); err != nil {
				return err
			}
		}
		if moved {
			if f.OutPort = nil; to.Type == 2 {
				p, err := pickPort(tx, to.OutNodeID, 0, f.ID)
				if err != nil {
					return err
				}
				f.OutPort = &p
			}
		}
		if f.Status != 0 {
			f.Status = 1
		}
		f.UpdatedTime = now()
		_, err = tx.NamedExec(save, &f)
		return err
	}); err != nil {
		return nil, err
	}
	// 换到同一台节点的另一条隧道时服务名会变、端口可能不变，要先删旧的才能建新的；换到别的节点就先建后删，中间不断
	sameNode := moved && from != nil && from.InNodeID == to.InNodeID
	if sameNode {
		err = c.undeploy(old, from)
	}
	if err == nil {
		err = c.deploy(&f, to, g)
	}
	if err != nil {
		if _, e := c.db.NamedExec(save, old); e != nil {
			log.Printf("转发 %d 改回原样失败：%v", f.ID, e)
		}
		if moved {
			c.undeploy(&f, to)
		}
		if (!moved || sameNode) && !errors.Is(err, errOffline) {
			if e := c.deployCurrent(old.ID); e != nil {
				log.Printf("转发 %d 恢复原样失败，等对账处理：%v", f.ID, e)
			}
		}
		return nil, fail("%v", err)
	}
	if moved && from != nil && !sameNode {
		if err := c.undeploy(old, from); err != nil {
			log.Printf("转发 %d 换隧道后，旧节点上没删掉，等对账处理：%v", f.ID, err)
		}
	}
	return "端口转发更新成功", nil
}

// removeForward 从节点和数据库删除一条转发。节点不在线也照删，等它回来由对账清理。
func (s *Server) removeForward(f *Forward) error {
	t, err := byID[Tunnel](s.db, "tunnel", f.TunnelID)
	if err != nil {
		return err
	}
	if t != nil {
		defer s.lockNodes(t.InNodeID, t.OutNodeID)()
		if err := s.undeploy(f, t); err != nil && !errors.Is(err, errOffline) {
			return fail("%v", err)
		}
	}
	_, err = s.db.Exec("DELETE FROM forward WHERE id=?", f.ID)
	return err
}

func (c *Ctx) forwardDelete() (any, error) {
	id, err := c.id("id")
	if err != nil {
		return nil, err
	}
	f, err := c.mine(id)
	if err != nil {
		return nil, err
	}
	return "端口转发删除成功", c.removeForward(f)
}

// forwardForceDelete 不管节点怎么回，都从数据库删掉。
func (c *Ctx) forwardForceDelete() (any, error) {
	id, err := c.id("id")
	if err != nil {
		return nil, err
	}
	f, err := c.mine(id)
	if err != nil {
		return nil, err
	}
	if c.removeForward(f) != nil {
		_, err = c.db.Exec("DELETE FROM forward WHERE id=?", id)
	}
	return "端口转发强制删除成功", err
}

func (c *Ctx) forwardPause() (any, error)  { return c.toggle(0) }
func (c *Ctx) forwardResume() (any, error) { return c.toggle(1) }

func (c *Ctx) toggle(status int64) (any, error) {
	id, err := c.id("id")
	if err != nil {
		return nil, err
	}
	return c.setStatus(id, status)
}

// setStatus 暂停或恢复一条转发。节点不在线时先记下来，等它回来由对账执行。
func (c *Ctx) setStatus(id, status int64) (any, error) {
	f, err := c.mine(id)
	if err != nil {
		return nil, err
	}
	t, err := c.tunnelByID(f.TunnelID)
	if err != nil {
		return nil, err
	}
	if !c.user.admin() {
		if _, err := permit(c.db, c.user, t.ID); err != nil {
			return nil, err
		}
	}
	defer c.lockNodes(t.InNodeID, t.OutNodeID)()
	word := "暂停"
	if f.Status = status; status == 1 {
		word = "恢复"
		if t.Status != 1 {
			return nil, fail("隧道已禁用，无法恢复服务")
		}
		if err = c.switchForward(f, t, "ResumeService"); notFound(err) { // 节点上没有就重新下发
			g, e := grantFor(c.db, f)
			if e != nil {
				return nil, e
			}
			err = c.deploy(f, t, g)
		}
	} else if err = c.switchForward(f, t, "PauseService"); notFound(err) {
		err = nil
	}
	if err != nil && !errors.Is(err, errOffline) {
		return nil, fail("%s服务失败：%v", word, err)
	}
	if status == 1 {
		c.lastPause.Delete(f.ID)
	}
	if _, e := c.db.Exec("UPDATE forward SET status=?,updated_time=? WHERE id=?", status, now(), f.ID); e != nil {
		return nil, e
	}
	if err != nil {
		return "节点不在线，已记下，上线后自动" + word, nil
	}
	return "服务已" + word, nil
}

func (c *Ctx) forwardOrder() (any, error) {
	var in struct{ Forwards []struct{ ID, Inx Int } }
	if err := c.bind(&in); err != nil {
		return nil, err
	}
	if len(in.Forwards) == 0 {
		return nil, fail("forwards参数不能为空")
	}
	return "排序更新成功", c.tx(func(tx *sqlx.Tx) error {
		for _, x := range in.Forwards {
			r, err := tx.Exec("UPDATE forward SET inx=? WHERE id=? AND (user_id=? OR ?=0)", x.Inx.V, x.ID.V, c.user.ID, c.user.RoleID)
			if err != nil {
				return err
			}
			if n, _ := r.RowsAffected(); n == 0 && !c.user.admin() {
				return fail("只能更新自己的转发排序")
			}
		}
		return nil
	})
}

// forwardBatch 批量暂停、恢复、删除、换隧道。逐条执行，返回哪些没成功和原因。
func (c *Ctx) forwardBatch() (any, error) {
	var in struct {
		Action   string
		IDs      []Int
		TunnelID Int
	}
	if err := c.bind(&in); err != nil {
		return nil, err
	}
	var run func(id int64) error
	switch in.Action {
	case "pause", "resume":
		run = func(id int64) error {
			_, err := c.setStatus(id, map[string]int64{"resume": 1}[in.Action])
			return err
		}
	case "delete":
		run = func(id int64) error {
			f, err := c.mine(id)
			if err != nil {
				return err
			}
			return c.removeForward(f)
		}
	case "move":
		if !in.TunnelID.Set {
			return nil, fail("请选择要换到的隧道")
		}
		run = func(id int64) error {
			if _, err := c.mine(id); err != nil {
				return err
			}
			_, err := c.editForward(id, func(f *Forward) error { f.TunnelID = in.TunnelID.V; return nil })
			return err
		}
	default:
		return nil, fail("不支持的批量操作")
	}
	if len(in.IDs) == 0 || len(in.IDs) > 500 {
		return nil, fail("请选择 1 到 500 条转发")
	}
	done, failed := 0, []m{}
	for _, id := range in.IDs {
		err := run(id.V)
		var f failure
		if err == nil {
			done++
		} else if errors.As(err, &f) {
			failed = append(failed, m{"id": id.V, "msg": f.msg})
		} else {
			log.Printf("批量%s转发 %d：%v", in.Action, id.V, err)
			failed = append(failed, m{"id": id.V, "msg": "服务器内部错误"})
		}
	}
	return m{"done": done, "failed": failed}, nil
}

func (c *Ctx) forwardDiagnose() (any, error) {
	id, err := c.id("forwardId")
	if err != nil {
		return nil, err
	}
	f, err := c.mine(id)
	if err != nil {
		return nil, err
	}
	t, err := c.tunnelByID(f.TunnelID)
	if err != nil {
		return nil, err
	}
	from, err := c.nodeByID(t.InNodeID)
	if err != nil {
		return nil, err
	}
	kind, desc, out := "端口转发", "转发->目标", []diagnosis{}
	if t.Type == 2 {
		exit, err := c.nodeByID(t.OutNodeID)
		if err != nil {
			return nil, err
		}
		out = append(out, c.ping(from, exit.ServerIP, *f.OutPort, "入口->出口", 2, 3000))
		kind, desc, from = "隧道转发", "出口->目标", exit
	}
	for _, a := range strings.Split(f.RemoteAddr, ",") {
		host, port, err := net.SplitHostPort(strings.TrimSpace(a))
		p, err2 := strconv.ParseInt(port, 10, 64)
		if err != nil || err2 != nil {
			return nil, fail("无法解析目标地址: %s", a)
		}
		out = append(out, c.ping(from, host, p, desc, 2, 3000))
	}
	return m{"forwardId": f.ID, "forwardName": f.Name, "tunnelType": kind, "results": out, "timestamp": now()}, nil
}

func orFail(err error, msg string) error {
	if err != nil {
		return err
	}
	return fail("%s", msg)
}
