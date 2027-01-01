package main

import (
	"errors"
	"log"
	"reflect"
	"sort"
	"strconv"
	"time"
)

// nodeConfig 是节点上报的完整配置里对账要用的部分。
type nodeConfig struct {
	Limiters []struct {
		Name   string   `json:"name"`
		Limits []string `json:"limits"`
	} `json:"limiters"`
	Chains []struct {
		Name string `json:"name"`
	} `json:"chains"`
	Services []nodeService `json:"services"`
}

type nodeService struct {
	Name      string         `json:"name"`
	Addr      string         `json:"addr"`
	Limiter   string         `json:"limiter"`
	Metadata  map[string]any `json:"metadata"`
	Forwarder *struct {
		Selector struct {
			Strategy string `json:"strategy"`
		} `json:"selector"`
		Nodes []struct {
			Addr string `json:"addr"`
		} `json:"nodes"`
	} `json:"forwarder"`
	Status *struct { // 没有状态 = 配置在，但没跑起来
		State string `json:"state"`
	} `json:"status"`
}

// 旧版节点重启后会把已暂停的端口重新打开、标记却还在，所以要连状态一起看。
func (n *nodeService) paused() bool {
	return n.Metadata["paused"] == true && n.Status.State == "closed"
}

func shape(addr, limiter string, md map[string]any, strategy string, targets []string) []string {
	str := func(k string) string { v, _ := md[k].(string); return v }
	return append([]string{addr, limiter, str("interface"), str("connLimit"), strategy}, targets...)
}

func (n *nodeService) shape() []string {
	var targets []string
	strategy := ""
	if n.Forwarder != nil {
		strategy = n.Forwarder.Selector.Strategy
		for _, x := range n.Forwarder.Nodes {
			targets = append(targets, x.Addr)
		}
	}
	return shape(n.Addr, n.Limiter, n.Metadata, strategy, targets)
}

func wantShape(s m) []string {
	var targets []string
	strategy := ""
	if fw, ok := s["forwarder"].(m); ok {
		strategy = fw["selector"].(m)["strategy"].(string)
		for _, x := range fw["nodes"].([]m) {
			targets = append(targets, x["addr"].(string))
		}
	}
	limiter, _ := s["limiter"].(string)
	md, _ := s["metadata"].(m)
	return shape(s["addr"].(string), limiter, md, strategy, targets)
}

// reconcileNode 对账：以数据库为准，把节点上的转发和限速补齐、改对、该停的停、多余的删。
// 节点每次上报配置时执行：启动后约 10 秒、每次重连后、之后每 10 分钟。所有动作重复做也没有副作用。
func (s *Server) reconcileNode(id int64, c *nodeConfig) {
	if s.reconcile == "off" {
		return
	}
	// 重连后配置和长连接的第一条消息几乎同时到，先等它上线，否则命令发不出去
	for i := 0; i < 30 && s.reconcile == "on" && !s.hub.online(id); i++ {
		time.Sleep(500 * time.Millisecond)
	}
	defer s.lockNodes(id)()
	n := 0
	do := func(what, typ string, data any) error { // 返回错误表示节点断了，剩下的等下一轮
		if n++; s.reconcile != "on" {
			log.Printf("对账：节点 %d %s：未执行", id, what)
			return nil
		}
		err := s.cmd(id, typ, data)
		log.Printf("对账：节点 %d %s：%s", id, what, okOr(err))
		if errors.Is(err, errOffline) {
			return err
		}
		return nil
	}
	if err := s.reconcileWith(id, c, do); err != nil {
		log.Printf("对账：节点 %d 中断：%v", id, err)
	} else {
		log.Printf("对账：节点 %d 共 %d 处不一致", id, n)
	}
}

func okOr(err error) string {
	if err != nil {
		return err.Error()
	}
	return "OK"
}

func (s *Server) reconcileWith(id int64, c *nodeConfig, do func(what, typ string, data any) error) error {
	node, err := byID[Node](s.db, "node", id)
	if err != nil || node == nil || node.AliasOf != 0 { // 换机并行期的旧机，保持原样
		return err
	}
	tunnels, err1 := list[Tunnel](s.db, "SELECT * FROM tunnel WHERE in_node_id=?1 OR out_node_id=?1", id)
	fs, err2 := list[Forward](s.db, "SELECT f.* FROM forward f JOIN tunnel t ON t.id=f.tunnel_id WHERE t.in_node_id=?1 OR t.out_node_id=?1", id)
	limits, err3 := list[SpeedLimit](s.db, "SELECT l.* FROM speed_limit l JOIN tunnel t ON t.id=l.tunnel_id WHERE t.in_node_id=?", id)
	if err := errors.Join(err1, err2, err3); err != nil {
		return err
	}
	byTunnel := map[int64]*Tunnel{}
	for i := range tunnels {
		byTunnel[tunnels[i].ID] = &tunnels[i]
	}
	have := map[string]*nodeService{}
	names := map[int64]map[string]bool{} // 转发 id -> 节点上现有的服务名（不带协议）
	for i := range c.Services {
		x := &c.Services[i]
		have[x.Name] = x
		if p := serviceName.FindStringSubmatch(x.Name); p != nil {
			fid, _ := strconv.ParseInt(p[1], 10, 64)
			if names[fid] == nil {
				names[fid] = map[string]bool{}
			}
			names[fid][p[1]+"_"+p[2]+"_"+p[3]] = true
		}
	}
	keep, chains := map[string]bool{}, map[string]bool{}
	for i := range fs {
		f := &fs[i]
		if err := s.adoptName(f, names[f.ID]); err != nil {
			return err
		}
		if t := byTunnel[f.TunnelID]; t.InNodeID == id {
			keep[f.service()+"_tcp"], keep[f.service()+"_udp"] = true, true
			chains[f.service()+"_chains"] = t.Type == 2
		} else {
			keep[f.service()+"_tls"] = true
		}
	}

	// 多余的先删，把端口让出来
	var extra []string
	for name := range have {
		if serviceName.MatchString(name) && !keep[name] {
			extra = append(extra, name)
		}
	}
	sort.Strings(extra)
	for _, name := range extra {
		if err := do("删除多余的服务 "+name, "DeleteService", m{"services": []string{name}}); err != nil {
			return err
		}
	}
	haveChain := map[string]bool{}
	for _, x := range c.Chains {
		haveChain[x.Name] = true
		if len(x.Name) > 7 && serviceName.MatchString(x.Name[:len(x.Name)-7]+"_tcp") && !chains[x.Name] {
			if err := do("删除多余的链 "+x.Name, "DeleteChains", m{"chain": x.Name}); err != nil {
				return err
			}
		}
	}

	haveLimit := map[string][]string{}
	for _, l := range c.Limiters {
		haveLimit[l.Name] = l.Limits
	}
	for i := range limits {
		conf := limiterConf(&limits[i])
		name := conf["name"].(string)
		old, ok := haveLimit[name]
		delete(haveLimit, name)
		if !ok {
			err = do("补限速规则 "+name, "AddLimiters", conf)
		} else if !reflect.DeepEqual(old, conf["limits"]) {
			err = do("更正限速规则 "+name, "UpdateLimiters", m{"limiter": name, "data": conf})
		}
		if err != nil {
			return err
		}
	}
	for name := range haveLimit {
		if _, err := strconv.Atoi(name); err == nil {
			if err := do("删除多余的限速规则 "+name, "DeleteLimiters", m{"limiter": name}); err != nil {
				return err
			}
		}
	}

	for i := range fs {
		f := &fs[i]
		t := byTunnel[f.TunnelID]
		g, err := grantFor(s.db, f)
		if err != nil {
			return err
		}
		var want []m
		if t.InNodeID == id {
			want = mainServices(f, t, g)
			if name := f.service() + "_chains"; t.Type == 2 && !haveChain[name] {
				if err := do("补建链 "+name, "AddChains", chainConf(f, t)); err != nil {
					return err
				}
			}
		} else {
			want = []m{relayService(f, t)}
		}
		var add, fix []m
		var all []string
		open, paused := false, false
		for _, x := range want {
			name := x["name"].(string)
			all = append(all, name)
			switch old := have[name]; {
			case old == nil || old.Status == nil:
				add = append(add, x)
			case !reflect.DeepEqual(wantShape(x), old.shape()):
				fix = append(fix, x)
			case old.paused():
				paused = true
			default:
				open = true
			}
		}
		if len(add) > 0 {
			err = do("补建转发 "+f.service(), "AddService", add)
		}
		if err == nil && len(fix) > 0 {
			err = do("更正转发 "+f.service(), "UpdateService", fix)
		}
		// 补建和更正都会让端口打开，已暂停的要再关上
		if err == nil && f.Status != 1 && (open || len(add)+len(fix) > 0) {
			err = do("暂停转发 "+f.service(), "PauseService", m{"services": all})
		}
		if err == nil && f.Status == 1 && paused {
			err = do("恢复转发 "+f.service(), "ResumeService", m{"services": all})
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// adoptName 处理从老库迁过来的转发：老库没有记录建转发时用的权限 id，只能推算，
// 推错的（先建转发、后给自己加权限的管理员）以节点上现有的名字为准，免得重复创建。
func (s *Server) adoptName(f *Forward, onNode map[string]bool) error {
	if len(onNode) == 0 || onNode[f.service()] {
		return nil
	}
	u, err := byID[User](s.db, "user", f.UserID)
	if err != nil || u == nil || !u.admin() {
		return err
	}
	guess := *f
	guess.GrantID = 0
	if !onNode[guess.service()] {
		return nil
	}
	f.GrantID = 0
	_, err = s.db.Exec("UPDATE forward SET grant_id=0 WHERE id=?", f.ID)
	log.Printf("对账：转发 %d 沿用节点上的名字 %s", f.ID, f.service())
	return err
}
