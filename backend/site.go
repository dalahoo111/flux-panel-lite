package main

import (
	"encoding/json"
	"os"
	"sort"

	"github.com/jmoiron/sqlx"
)

type siteConfig struct {
	ID    int64  `db:"id" json:"id"`
	Name  string `db:"name" json:"name"`
	Value string `db:"value" json:"value"`
	Time  int64  `db:"time" json:"time"`
}

// 登录前和租客只能看到这些，其他（比如面板地址）只给管理员
var publicConfig = map[string]bool{"app_name": true}

func (s *Server) config(name string) (string, error) {
	c, err := find[siteConfig](s.db, "SELECT * FROM vite_config WHERE name=?", name)
	if err != nil || c == nil {
		return "", err
	}
	return c.Value, nil
}

func (c *Ctx) configGet() (any, error) {
	var in struct{ Name string }
	if err := c.bind(&in); err != nil {
		return nil, err
	}
	if !text(in.Name) {
		return nil, fail("配置名称不能为空")
	}
	v, err := find[siteConfig](c.db, "SELECT * FROM vite_config WHERE name=?", in.Name)
	if err != nil {
		return nil, err
	}
	if v == nil || !publicConfig[in.Name] && (c.user == nil || !c.user.admin()) {
		return nil, fail("配置不存在")
	}
	return v, nil
}

func (c *Ctx) configList() (any, error) {
	all, err := list[siteConfig](c.db, "SELECT * FROM vite_config")
	out := map[string]string{}
	for _, v := range all {
		if publicConfig[v.Name] || c.user.admin() {
			out[v.Name] = v.Value
		}
	}
	return out, err
}

func (c *Ctx) saveConfig(kv map[string]string) (any, error) {
	return "配置更新成功", c.tx(func(tx *sqlx.Tx) error {
		for k, v := range kv {
			if !text(k) {
				continue
			}
			if _, err := tx.Exec("INSERT INTO vite_config(name,value,time) VALUES(?,?,?) ON CONFLICT(name) DO UPDATE SET value=excluded.value,time=excluded.time", k, v, now()); err != nil {
				return err
			}
		}
		return nil
	})
}

func (c *Ctx) configUpdate() (any, error) {
	in := map[string]string{}
	if err := c.bind(&in); err != nil {
		return nil, err
	}
	if len(in) == 0 {
		return nil, fail("配置数据不能为空")
	}
	return c.saveConfig(in)
}

func (c *Ctx) configUpdateOne() (any, error) {
	var in struct{ Name, Value string }
	if err := c.bind(&in); err != nil {
		return nil, err
	}
	if !text(in.Name) {
		return nil, fail("配置名称不能为空")
	}
	if !text(in.Value) {
		return nil, fail("配置值不能为空")
	}
	return c.saveConfig(map[string]string{in.Name: in.Value})
}

// notice 给登录后的页面顶部公告条用。内容来自 FLUX_NOTICE_FILE：
// {"pin":{"title","text","rev"},"temps":[{"id","title","text","start","end","rev"}]}，时间是秒，end 为 0 表示手动下线。
// 只下发已到发布时间的，定时公告不能提前泄露。
func (c *Ctx) notice() (any, error) {
	type item struct {
		ID    string `json:"id,omitempty"`
		Title string `json:"title"`
		Text  string `json:"text"`
		Start int64  `json:"start"`
		End   int64  `json:"end"`
		Rev   int64  `json:"rev"`
	}
	var d struct {
		Pin   item
		Temps []item
	}
	b, err := os.ReadFile(c.noticeFile)
	if c.noticeFile == "" || os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &d); err != nil {
		return nil, err
	}
	t := now() / 1000
	live := []item{}
	for _, x := range d.Temps {
		if x.Start <= t && (x.End == 0 || t < x.End) {
			live = append(live, x)
		}
	}
	sort.SliceStable(live, func(i, j int) bool { return live[i].Start > live[j].Start })
	if len(live) > 3 {
		live = live[:3]
	}
	out := m{"now": t, "temps": live, "pin": nil}
	if text(d.Pin.Text) {
		out["pin"] = d.Pin
	}
	return out, nil
}
