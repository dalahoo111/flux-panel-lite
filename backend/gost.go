package main

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
)

type m = map[string]any

func blank(s *string) bool { return s == nil || strings.TrimSpace(*s) == "" }

// speedRule 把 Mbps 换算成 gost 的限速写法，单位 MB/s，一位小数。
func speedRule(mbps int64) string {
	v := strconv.FormatFloat(math.Floor(float64(mbps)/8*10+0.5)/10, 'f', 1, 64)
	return fmt.Sprintf("$ %sMB %sMB", v, v)
}

func limiterConf(l *SpeedLimit) m {
	return m{"name": strconv.FormatInt(l.ID, 10), "limits": []string{speedRule(l.Speed)}}
}

func forwarder(remote, strategy string) m {
	var nodes []m
	for i, a := range strings.Split(remote, ",") {
		nodes = append(nodes, m{"name": fmt.Sprintf("node_%d", i+1), "addr": strings.TrimSpace(a)})
	}
	if strategy == "" {
		strategy = "fifo"
	}
	return m{"nodes": nodes, "selector": m{"strategy": strategy, "maxFails": 1, "failTimeout": "600s"}}
}

// mainServices 是一条转发在入口节点上的 TCP、UDP 两个服务。
func mainServices(f *Forward, t *Tunnel, g *Grant) []m {
	var out []m
	for _, p := range []string{"tcp", "udp"} {
		addr := t.TCPListenAddr
		if p == "udp" {
			addr = t.UDPListenAddr
		}
		s := m{"name": f.service() + "_" + p, "addr": fmt.Sprintf("%s:%d", addr, f.InPort)}
		md, handler, listener := m{}, m{"type": p}, m{"type": p}
		if p == "udp" {
			listener["metadata"] = m{"keepAlive": true}
		}
		if t.Type == 2 {
			handler["chain"] = f.service() + "_chains"
		} else {
			s["forwarder"] = forwarder(f.RemoteAddr, f.Strategy)
			if !blank(f.InterfaceName) {
				md["interface"] = *f.InterfaceName
			}
		}
		if g != nil {
			if g.SpeedID != nil {
				s["limiter"] = strconv.FormatInt(*g.SpeedID, 10)
			}
			if g.ConnLimit > 0 {
				md["connLimit"] = strconv.FormatInt(g.ConnLimit, 10)
			}
		}
		if len(md) > 0 {
			s["metadata"] = md
		}
		s["handler"], s["listener"] = handler, listener
		out = append(out, s)
	}
	return out
}

// 隧道转发多出来的两样：入口节点上的链，出口节点上的中继服务。
func chainConf(f *Forward, t *Tunnel) m {
	host := t.OutIP
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	dialer := m{"type": t.Protocol}
	if t.Protocol == "quic" {
		dialer["metadata"] = m{"keepAlive": true, "ttl": "10s"}
	}
	node := m{"name": "node-" + f.service(), "addr": fmt.Sprintf("%s:%d", host, *f.OutPort), "connector": m{"type": "relay"}, "dialer": dialer}
	if !blank(t.InterfaceName) {
		node["interface"] = *t.InterfaceName
	}
	return m{"name": f.service() + "_chains", "hops": []m{{"name": "hop-" + f.service(), "nodes": []m{node}}}}
}

func relayService(f *Forward, t *Tunnel) m {
	s := m{"name": f.service() + "_tls", "addr": fmt.Sprintf(":%d", *f.OutPort), "handler": m{"type": "relay"},
		"listener": m{"type": t.Protocol}, "forwarder": forwarder(f.RemoteAddr, f.Strategy)}
	if !blank(f.InterfaceName) {
		s["metadata"] = m{"interface": *f.InterfaceName}
	}
	return s
}

func notFound(err error) bool {
	var e nodeErr
	return errors.As(err, &e) && strings.Contains(string(e), "not found")
}

func (s *Server) cmd(node int64, typ string, data any) error {
	_, err := s.hub.call(node, typ, data)
	return err
}

// upsert 先更新，节点上没有就新建。
func (s *Server) upsertServices(node int64, conf []m) error {
	err := s.cmd(node, "UpdateService", conf)
	if notFound(err) {
		err = s.cmd(node, "AddService", conf)
	}
	return err
}

func (s *Server) upsertLimiter(node int64, l *SpeedLimit) error {
	err := s.cmd(node, "UpdateLimiters", m{"limiter": strconv.FormatInt(l.ID, 10), "data": limiterConf(l)})
	if notFound(err) {
		err = s.cmd(node, "AddLimiters", limiterConf(l))
	}
	return err
}

// deploy 把一条转发按数据库里的样子下发到节点。下发会让端口打开，所以已暂停的要再关上。
func (s *Server) deploy(f *Forward, t *Tunnel, g *Grant) error {
	if t.Type == 2 {
		name := f.service() + "_chains"
		err := s.cmd(t.InNodeID, "UpdateChains", m{"chain": name, "data": chainConf(f, t)})
		if notFound(err) {
			err = s.cmd(t.InNodeID, "AddChains", chainConf(f, t))
		}
		if err != nil {
			return err
		}
		if err := s.upsertServices(t.OutNodeID, []m{relayService(f, t)}); err != nil {
			return err
		}
	}
	if err := s.upsertServices(t.InNodeID, mainServices(f, t, g)); err != nil {
		return err
	}
	if f.Status != 1 {
		return s.switchForward(f, t, "PauseService")
	}
	return nil
}

func (s *Server) switchForward(f *Forward, t *Tunnel, typ string) error {
	if t.Type == 2 {
		if err := s.cmd(t.OutNodeID, typ, m{"services": []string{f.service() + "_tls"}}); err != nil {
			return err
		}
	}
	return s.cmd(t.InNodeID, typ, m{"services": []string{f.service() + "_tcp", f.service() + "_udp"}})
}

// undeploy 从节点上删掉。节点上本来就没有不算错；节点不在线时返回 errOffline，等它回来由对账清理。
func (s *Server) undeploy(f *Forward, t *Tunnel) error {
	err := s.cmd(t.InNodeID, "DeleteService", m{"services": []string{f.service() + "_tcp", f.service() + "_udp"}})
	if t.Type == 2 {
		if e := s.cmd(t.InNodeID, "DeleteChains", m{"chain": f.service() + "_chains"}); err == nil || notFound(err) {
			err = e
		}
		if e := s.cmd(t.OutNodeID, "DeleteService", m{"services": []string{f.service() + "_tls"}}); err == nil || notFound(err) {
			err = e
		}
	}
	if notFound(err) {
		return nil
	}
	return err
}
