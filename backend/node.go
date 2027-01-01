package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"

	"github.com/jmoiron/sqlx"
)

type nodeIn struct {
	ID, PortSta, PortEnd, HTTP, TLS, Socks, AliasOf Int
	Name, IP, ServerIP                              string
}

func (in *nodeIn) check() error {
	port := func(i Int) bool { return i.V >= 1 && i.V <= 65535 }
	return need(text(in.Name), "节点名称不能为空", text(in.IP), "入口IP不能为空", text(in.ServerIP), "服务器ip不能为空", in.PortSta.Set, "起始端口不能为空",
		in.PortEnd.Set, "结束端口不能为空", port(in.PortSta) && port(in.PortEnd), "端口必须在1-65535范围内", in.PortEnd.V >= in.PortSta.V, "结束端口不能小于起始端口")
}

func (c *Ctx) nodeCreate() (any, error) {
	var in nodeIn
	if err := c.bind(&in); err != nil {
		return nil, err
	}
	if err := in.check(); err != nil {
		return nil, err
	}
	b := make([]byte, 16)
	rand.Read(b)
	secret, t := hex.EncodeToString(b), now()
	_, err := insert(c.db, "node", "name secret ip server_ip port_sta port_end created_time updated_time status", Node{Name: in.Name, Secret: &secret, IP: in.IP,
		ServerIP: in.ServerIP, PortSta: in.PortSta.V, PortEnd: in.PortEnd.V, CreatedTime: t, UpdatedTime: &t})
	return "节点创建成功", err
}

func (c *Ctx) nodeList() (any, error) {
	ns, err := list[Node](c.db, "SELECT * FROM node")
	for i := range ns {
		ns[i].Secret = nil
	}
	return ns, err
}

func (c *Ctx) nodeByID(id int64) (*Node, error) {
	n, err := byID[Node](c.db, "node", id)
	if err == nil && n == nil {
		err = fail("节点不存在")
	}
	return n, err
}

func (c *Ctx) nodeUpdate() (any, error) {
	var in nodeIn
	if err := c.bind(&in); err != nil {
		return nil, err
	}
	if err := errors.Join(need(in.ID.Set, "节点ID不能为空"), in.check()); err != nil {
		return nil, err
	}
	n, err := c.nodeByID(in.ID.V)
	if err != nil {
		return nil, err
	}
	h, tl, so := in.HTTP.or(n.HTTP), in.TLS.or(n.TLS), in.Socks.or(n.Socks)
	if n.Status == 1 && (h != n.HTTP || tl != n.TLS || so != n.Socks) {
		if err := c.cmd(n.ID, "SetProtocol", m{"http": h, "tls": tl, "socks": so}); err != nil {
			return nil, fail("%v", err)
		}
	}
	return "节点更新成功", c.tx(func(tx *sqlx.Tx) error {
		_, err1 := tx.Exec("UPDATE node SET name=?,ip=?,server_ip=?,port_sta=?,port_end=?,http=?,tls=?,socks=?,alias_of=?,updated_time=? WHERE id=?",
			in.Name, in.IP, in.ServerIP, in.PortSta.V, in.PortEnd.V, h, tl, so, in.AliasOf.or(n.AliasOf), now(), n.ID)
		_, err2 := tx.Exec("UPDATE tunnel SET in_ip=? WHERE in_node_id=?", in.IP, n.ID)
		_, err3 := tx.Exec("UPDATE tunnel SET out_ip=? WHERE out_node_id=?", in.ServerIP, n.ID)
		return errors.Join(err1, err2, err3)
	})
}

func (c *Ctx) nodeDelete() (any, error) {
	id, err := c.id("id")
	if err != nil {
		return nil, err
	}
	n, err := c.nodeByID(id)
	if err != nil {
		return nil, err
	}
	err = c.tx(func(tx *sqlx.Tx) error {
		for _, x := range [][2]string{{"in_node_id", "入口"}, {"out_node_id", "出口"}} {
			var cnt int
			if err := tx.Get(&cnt, "SELECT count(*) FROM tunnel WHERE "+x[0]+"=?", id); err != nil {
				return err
			}
			if cnt > 0 {
				return fail("该节点还有 %d 个隧道作为%s节点在使用，请先删除相关隧道", cnt, x[1])
			}
		}
		_, err := tx.Exec("DELETE FROM node WHERE id=?", id)
		return err
	})
	if err == nil {
		c.hub.kick(n.ID)
	}
	return "节点删除成功", err
}

// kick 断开一台节点。它的密钥已经作废，不会再连上来。
func (h *Hub) kick(id int64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if c := h.nodes[id]; c != nil {
		c.ws.Close()
	}
}

func (c *Ctx) nodeInstall() (any, error) {
	id, err := c.id("id")
	if err != nil {
		return nil, err
	}
	n, err := c.nodeByID(id)
	if err != nil {
		return nil, err
	}
	addr, err := c.config("ip")
	if err != nil {
		return nil, err
	}
	if !text(addr) {
		return nil, fail("请先前往网站配置中设置ip")
	}
	if i := strings.LastIndexByte(addr, ':'); !strings.HasPrefix(addr, "[") && strings.Count(addr, ":") > 1 {
		if strings.Count(addr[:i], ":") >= 2 { // IPv6 带端口
			addr = "[" + addr[:i] + "]" + addr[i:]
		} else {
			addr = "[" + addr + "]"
		}
	}
	return "curl -fsSL https://github.com/dalahoo111/flux-panel-lite/releases/latest/download/install.sh -o install.sh && bash install.sh -a " + addr + " -s " + *n.Secret, nil
}

// —— 诊断 ——

type diagnosis struct {
	NodeID      int64   `json:"nodeId"`
	NodeName    string  `json:"nodeName"`
	TargetIP    string  `json:"targetIp"`
	TargetPort  int64   `json:"targetPort"`
	Description string  `json:"description"`
	Success     bool    `json:"success"`
	Message     string  `json:"message"`
	AverageTime float64 `json:"averageTime"`
	PacketLoss  float64 `json:"packetLoss"`
	Timestamp   int64   `json:"timestamp"`
}

func (s *Server) ping(n *Node, ip string, port int64, desc string, count, timeout int) diagnosis {
	d := diagnosis{NodeID: n.ID, NodeName: n.Name, TargetIP: ip, TargetPort: port, Description: desc, AverageTime: -1, PacketLoss: 100, Timestamp: now()}
	b, err := s.hub.call(n.ID, "TcpPing", m{"ip": ip, "port": port, "count": count, "timeout": timeout})
	if err != nil {
		d.Message = err.Error()
		return d
	}
	var r struct {
		Success                 bool
		AverageTime, PacketLoss float64
		ErrorMessage            string
	}
	if err := json.Unmarshal(b, &r); err != nil {
		d.Message = "看不懂节点的回复"
		return d
	}
	if d.Success = r.Success; r.Success {
		d.Message, d.AverageTime, d.PacketLoss = "TCP连接成功", r.AverageTime, r.PacketLoss
	} else {
		d.Message = r.ErrorMessage
	}
	return d
}
