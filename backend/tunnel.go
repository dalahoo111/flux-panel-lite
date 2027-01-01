package main

import (
	"errors"

	"github.com/jmoiron/sqlx"
)

type tunnelIn struct {
	ID, InNodeID, OutNodeID, Type, Flow          Int
	TrafficRatio                                 *float64
	Name, Protocol, TCPListenAddr, UDPListenAddr string
	InterfaceName                                *string
}

func (in *tunnelIn) check() error {
	r := in.TrafficRatio
	return need(text(in.Name), "隧道名称不能为空", in.Flow.Set, "流量计算类型不能为空", in.Flow.V == 1 || in.Flow.V == 2, "流量计算类型不正确",
		r == nil || *r > 0, "流量倍率必须大于0.0", r == nil || *r <= 100, "流量倍率不能大于100.0")
}

func orStr(v, def string) string {
	if text(v) {
		return v
	}
	return def
}

func (c *Ctx) tunnelCreate() (any, error) {
	var in tunnelIn
	if err := c.bind(&in); err != nil {
		return nil, err
	}
	if err := errors.Join(in.check(), need(in.InNodeID.Set, "入口节点不能为空", in.Type.V == 1 || in.Type.V == 2, "隧道类型不能为空")); err != nil {
		return nil, err
	}
	nodeOn := func(id int64, which string) (*Node, error) {
		n, err := byID[Node](c.db, "node", id)
		switch {
		case err != nil:
			return nil, err
		case n == nil:
			return nil, fail("%s节点不存在", which)
		case n.Status != 1:
			return nil, fail("%s节点当前离线，请确保节点正常运行", which)
		}
		return n, nil
	}
	n, err := nodeOn(in.InNodeID.V, "入口")
	if err != nil {
		return nil, err
	}
	t := Tunnel{Name: in.Name, TrafficRatio: 1, InNodeID: n.ID, InIP: n.IP, OutNodeID: n.ID, OutIP: n.ServerIP, Type: in.Type.V, Protocol: "tls", Flow: in.Flow.V,
		TCPListenAddr: orStr(in.TCPListenAddr, "0.0.0.0"), UDPListenAddr: orStr(in.UDPListenAddr, "0.0.0.0"), InterfaceName: in.InterfaceName, CreatedTime: now(), UpdatedTime: now(), Status: 1}
	if in.TrafficRatio != nil {
		t.TrafficRatio = *in.TrafficRatio
	}
	if t.Type == 2 {
		if !in.OutNodeID.Set {
			return nil, fail("出口节点不能为空")
		}
		if in.OutNodeID.V == n.ID {
			return nil, fail("隧道转发模式下，入口和出口不能是同一个节点")
		}
		if !text(in.Protocol) {
			return nil, fail("协议类型必选")
		}
		out, err := nodeOn(in.OutNodeID.V, "出口")
		if err != nil {
			return nil, err
		}
		t.OutNodeID, t.OutIP, t.Protocol = out.ID, out.ServerIP, in.Protocol
	}
	return "隧道创建成功", c.tx(func(tx *sqlx.Tx) error {
		if x, err := find[Tunnel](tx, "SELECT * FROM tunnel WHERE name=?", t.Name); x != nil || err != nil {
			return orFail(err, "隧道名称已存在")
		}
		_, err := insert(tx, "tunnel", "name traffic_ratio in_node_id in_ip out_node_id out_ip type protocol flow tcp_listen_addr udp_listen_addr interface_name created_time updated_time status", t)
		return err
	})
}

func (c *Ctx) tunnelList() (any, error) { return list[Tunnel](c.db, "SELECT * FROM tunnel") }

func (c *Ctx) tunnelByID(id int64) (*Tunnel, error) {
	t, err := byID[Tunnel](c.db, "tunnel", id)
	if err == nil && t == nil {
		err = fail("隧道不存在")
	}
	return t, err
}

func (c *Ctx) tunnelUpdate() (any, error) {
	var in tunnelIn
	if err := c.bind(&in); err != nil {
		return nil, err
	}
	if err := errors.Join(need(in.ID.Set, "隧道ID不能为空"), in.check()); err != nil {
		return nil, err
	}
	t, err := c.tunnelByID(in.ID.V)
	if err != nil {
		return nil, err
	}
	old := *t
	t.Name, t.Flow = in.Name, in.Flow.V
	t.Protocol, t.TCPListenAddr, t.UDPListenAddr = orStr(in.Protocol, t.Protocol), orStr(in.TCPListenAddr, t.TCPListenAddr), orStr(in.UDPListenAddr, t.UDPListenAddr)
	if in.TrafficRatio != nil {
		t.TrafficRatio = *in.TrafficRatio
	}
	if in.InterfaceName != nil {
		t.InterfaceName = in.InterfaceName
	}
	if err := c.tx(func(tx *sqlx.Tx) error {
		if x, err := find[Tunnel](tx, "SELECT * FROM tunnel WHERE name=? AND id<>?", t.Name, t.ID); x != nil || err != nil {
			return orFail(err, "隧道名称已存在")
		}
		t.UpdatedTime = now()
		_, err1 := tx.NamedExec("UPDATE tunnel SET name=:name,flow=:flow,traffic_ratio=:traffic_ratio,protocol=:protocol,tcp_listen_addr=:tcp_listen_addr,udp_listen_addr=:udp_listen_addr,interface_name=:interface_name,updated_time=:updated_time WHERE id=:id", t)
		_, err2 := tx.Exec("UPDATE speed_limit SET tunnel_name=? WHERE tunnel_id=?", t.Name, t.ID)
		return errors.Join(err1, err2)
	}); err != nil {
		return nil, err
	}
	ifce := func(p *string) string {
		if p == nil {
			return ""
		}
		return *p
	}
	if old.Protocol != t.Protocol || old.TCPListenAddr != t.TCPListenAddr || old.UDPListenAddr != t.UDPListenAddr || ifce(old.InterfaceName) != ifce(t.InterfaceName) {
		if c.redeploy("tunnel_id=?", t.ID) > 0 {
			return nil, fail("隧道信息更新成功，但部分转发同步更新失败")
		}
	}
	return "隧道更新成功", nil
}

func (c *Ctx) tunnelDelete() (any, error) {
	id, err := c.id("id")
	if err != nil {
		return nil, err
	}
	if _, err := c.tunnelByID(id); err != nil {
		return nil, err
	}
	return "隧道删除成功", c.tx(func(tx *sqlx.Tx) error {
		for _, x := range [][2]string{{"forward", "该隧道还有 %d 个转发在使用，请先删除相关转发"}, {"user_tunnel", "该隧道还有 %d 个用户权限关联，请先取消用户权限分配"}} {
			var cnt int
			if err := tx.Get(&cnt, "SELECT count(*) FROM "+x[0]+" WHERE tunnel_id=?", id); err != nil {
				return err
			}
			if cnt > 0 {
				return fail(x[1], cnt)
			}
		}
		_, err := tx.Exec("DELETE FROM tunnel WHERE id=?", id)
		return err
	})
}

func (c *Ctx) myTunnels() (any, error) {
	type row struct {
		ID       int64   `db:"id" json:"id"`
		Name     string  `db:"name" json:"name"`
		IP       string  `db:"ip" json:"ip"`
		PortSta  *int64  `db:"port_sta" json:"inNodePortSta"`
		PortEnd  *int64  `db:"port_end" json:"inNodePortEnd"`
		Type     int64   `db:"type" json:"type"`
		Protocol *string `db:"protocol" json:"protocol"`
	}
	q := "SELECT t.id,t.name,t.in_ip ip,n.port_sta,n.port_end,t.type,t.protocol FROM tunnel t LEFT JOIN node n ON n.id=t.in_node_id WHERE t.status=1"
	if c.user.admin() {
		return list[row](c.db, q)
	}
	return list[row](c.db, q+" AND t.id IN (SELECT tunnel_id FROM user_tunnel WHERE user_id=?)", c.user.ID)
}

func (c *Ctx) tunnelDiagnose() (any, error) {
	id, err := c.id("tunnelId")
	if err != nil {
		return nil, err
	}
	t, err := c.tunnelByID(id)
	if err != nil {
		return nil, err
	}
	in, err := c.nodeByID(t.InNodeID)
	if err != nil {
		return nil, err
	}
	var out []diagnosis
	kind := "端口转发"
	if t.Type == 1 {
		out = append(out, c.ping(in, "www.google.com", 443, "入口->外网", 4, 5000))
	} else {
		kind = "隧道转发"
		exit, err := c.nodeByID(t.OutNodeID)
		if err != nil {
			return nil, err
		}
		port := int64(22)
		if f, _ := find[Forward](c.db, "SELECT * FROM forward WHERE tunnel_id=? AND status=1 AND out_port IS NOT NULL", t.ID); f != nil {
			port = *f.OutPort
		}
		out = append(out, c.ping(in, exit.ServerIP, port, "入口->出口", 4, 5000), c.ping(exit, "www.google.com", 443, "出口->外网", 4, 5000))
	}
	return m{"tunnelId": t.ID, "tunnelName": t.Name, "tunnelType": kind, "results": out, "timestamp": now()}, nil
}

// —— 限速规则 ——

type limitIn struct {
	ID, Speed, TunnelID Int
	Name                string
}

func (c *Ctx) limitTarget(in *limitIn) (*Tunnel, error) {
	if err := need(text(in.Name), "限速规则名称不能为空", in.Speed.Set, "速度限制不能为空", in.Speed.V >= 1, "速度限制必须大于0", in.TunnelID.Set, "隧道ID不能为空"); err != nil {
		return nil, err
	}
	t, err := byID[Tunnel](c.db, "tunnel", in.TunnelID.V)
	if err == nil && t == nil {
		err = fail("指定的隧道不存在")
	}
	return t, err
}

func (c *Ctx) limitCreate() (any, error) {
	var in limitIn
	if err := c.bind(&in); err != nil {
		return nil, err
	}
	t, err := c.limitTarget(&in)
	if err != nil {
		return nil, err
	}
	ts := now()
	l := SpeedLimit{Name: in.Name, Speed: in.Speed.V, TunnelID: t.ID, TunnelName: t.Name, CreatedTime: ts, UpdatedTime: &ts, Status: 1}
	if l.ID, err = insert(c.db, "speed_limit", "name speed tunnel_id tunnel_name created_time updated_time status", l); err != nil {
		return nil, err
	}
	defer c.lockNodes(t.InNodeID)()
	if err := c.cmd(t.InNodeID, "AddLimiters", limiterConf(&l)); err != nil {
		c.db.Exec("DELETE FROM speed_limit WHERE id=?", l.ID)
		return nil, fail("%v", err)
	}
	return nil, nil
}

func (c *Ctx) limitList() (any, error) { return list[SpeedLimit](c.db, "SELECT * FROM speed_limit") }

func (c *Ctx) limitUpdate() (any, error) {
	var in limitIn
	if err := c.bind(&in); err != nil {
		return nil, err
	}
	l, err := byID[SpeedLimit](c.db, "speed_limit", in.ID.V)
	if err != nil {
		return nil, err
	}
	if l == nil {
		return nil, fail("限速规则不存在")
	}
	t, err := c.limitTarget(&in)
	if err != nil {
		return nil, err
	}
	l.Name, l.Speed, l.TunnelID, l.TunnelName = in.Name, in.Speed.V, t.ID, t.Name
	defer c.lockNodes(t.InNodeID)()
	if err := c.upsertLimiter(t.InNodeID, l); err != nil {
		return nil, fail("%v", err)
	}
	_, err = c.db.Exec("UPDATE speed_limit SET name=?,speed=?,tunnel_id=?,tunnel_name=?,updated_time=? WHERE id=?", l.Name, l.Speed, l.TunnelID, l.TunnelName, now(), l.ID)
	return "限速规则更新成功", err
}

func (c *Ctx) limitDelete() (any, error) {
	id, err := c.id("id")
	if err != nil {
		return nil, err
	}
	l, err := byID[SpeedLimit](c.db, "speed_limit", id)
	if err != nil {
		return nil, err
	}
	if l == nil {
		return nil, fail("限速规则不存在")
	}
	if err := c.tx(func(tx *sqlx.Tx) error {
		if g, err := find[Grant](tx, "SELECT * FROM user_tunnel WHERE speed_id=?", id); g != nil || err != nil {
			return orFail(err, "该限速规则还有用户在使用 请先取消分配")
		}
		_, err := tx.Exec("DELETE FROM speed_limit WHERE id=?", id)
		return err
	}); err != nil {
		return nil, err
	}
	if t, _ := byID[Tunnel](c.db, "tunnel", l.TunnelID); t != nil {
		c.cmd(t.InNodeID, "DeleteLimiters", m{"limiter": limiterConf(l)["name"]}) // 没删掉也不要紧，对账会清
	}
	return "限速规则删除成功", nil
}
