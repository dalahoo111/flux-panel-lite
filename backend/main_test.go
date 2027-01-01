package main

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testServer(t *testing.T) *Server {
	db, err := openDB(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return &Server{db: db, hub: newHub(), jwtSecret: "k", reconcile: "on"}
}

func (s *Server) must(t *testing.T, q string, a ...any) {
	t.Helper()
	if _, err := s.db.Exec(q, a...); err != nil {
		t.Fatal(err)
	}
}

func (s *Server) num(t *testing.T, q string, a ...any) (n int64) {
	t.Helper()
	if err := s.db.Get(&n, q, a...); err != nil {
		t.Fatal(err)
	}
	return n
}

func day(s string) time.Time {
	d, err := time.ParseInLocation("2006-01-02 15:04", s, time.Local)
	if err != nil {
		panic(err)
	}
	return d
}

func addUser(t *testing.T, s *Server, id, reset int64) {
	s.must(t, "INSERT INTO user(id,user,pwd,role_id,exp_time,flow,in_flow,out_flow,flow_reset_time,num,created_time,status) VALUES(?,'u'||?,'x',1,?,500,70,30,?,1,1,1)",
		id, id, now()+1e9, reset)
}

// 重置日当天清零；月末那天，30、31 号的也一起清；0 表示不重置；同一天只做一次；停机错过的会补上。
func TestDailyReset(t *testing.T) {
	s := testServer(t)
	for id, reset := range map[int64]int64{1: 28, 2: 30, 3: 31, 4: 0, 5: 27, 6: 1} {
		addUser(t, s, id, reset)
	}
	left := func(id int64) int64 { return s.num(t, "SELECT in_flow+out_flow FROM user WHERE id=?", id) }
	s.daily(day("2027-02-27 10:00")) // 第一次启动：当天的原面板已经做过，不能再清一次
	if left(5) != 100 {
		t.Fatal("第一次启动不应重置")
	}
	s.daily(day("2027-02-28 00:00"))
	for id, want := range map[int64]int64{1: 0, 2: 0, 3: 0, 4: 100, 5: 100, 6: 100} {
		if left(id) != want {
			t.Fatalf("2 月 28 日：用户 %d 剩 %d，应为 %d", id, left(id), want)
		}
	}
	s.must(t, "UPDATE user SET in_flow=7,out_flow=0")
	s.daily(day("2027-02-28 13:00"))
	if left(1) != 7 {
		t.Fatal("同一天重置了两次")
	}
	s.daily(day("2027-03-02 09:00")) // 1 号停机，2 号启动要补上
	if left(6) != 0 || left(1) != 7 {
		t.Fatal("停机错过的重置没有补上，或多清了别人", left(6), left(1))
	}
}

func TestHourly(t *testing.T) {
	s := testServer(t)
	addUser(t, s, 1, 0)
	last := func() (f, total int64) {
		return s.num(t, "SELECT flow FROM statistics_flow ORDER BY id DESC LIMIT 1"), s.num(t, "SELECT total_flow FROM statistics_flow ORDER BY id DESC LIMIT 1")
	}
	for i, x := range []struct{ now, flow int64 }{{100, 100}, {150, 50}, {150, 0}, {20, 20}} { // 最后一次是中间重置过
		s.must(t, "UPDATE user SET in_flow=?,out_flow=0", x.now)
		if err := s.hourly(day("2027-01-05 08:00").Add(time.Duration(i) * time.Hour)); err != nil {
			t.Fatal(err)
		}
		if f, total := last(); f != x.flow || total != x.now {
			t.Fatalf("第 %d 次：%d/%d，应为 %d/%d", i, f, total, x.flow, x.now)
		}
	}
	st, err := s.last24(1)
	if err != nil || len(st) != 24 || st[0].Time != "11:00" || st[3].Time != "08:00" || st[4].Time != "07:00" || st[12].Time != "23:00" {
		t.Fatal(err, st)
	}
	s.hourly(day("2027-01-09 08:00"))
	if n := s.num(t, "SELECT count(*) FROM statistics_flow"); n != 1 {
		t.Fatal("48 小时前的没有清掉", n)
	}
}

func TestPassword(t *testing.T) {
	h := hashPwd("中文 pw")
	if !checkPwd("中文 pw", h) || checkPwd("x", h) || checkPwd("", h) || h == hashPwd("中文 pw") {
		t.Fatal("新格式不对")
	}
	if !checkPwd("abc", md5hex("abc")) || checkPwd("", md5hex("")) || checkPwd("abc", "p2$0$$") || checkPwd("abc", "p2$1$AAAA$") {
		t.Fatal("旧格式或坏数据处理不对")
	}
}

func TestToken(t *testing.T) {
	s := testServer(t)
	addUser(t, s, 5, 0)
	u, _ := byID[User](s.db, "user", 5)
	tok := s.newToken(u)
	if got, name := s.authenticate(tok); got == nil || got.ID != 5 || name != "u5" {
		t.Fatal("刚发的令牌不能用")
	}
	for _, bad := range []string{"", "..", "a.b.c", tok + "x", tok[:len(tok)-2], strings.Replace(tok, ".", "..", 1)} {
		if got, _ := s.authenticate(bad); got != nil {
			t.Fatal("坏令牌通过了：", bad)
		}
	}
	for _, q := range []string{"UPDATE user SET pwd='y'", "UPDATE user SET pwd='x',role_id=0", "DELETE FROM user"} {
		s.must(t, q)
		if got, _ := s.authenticate(tok); got != nil {
			t.Fatal("还能用：", q)
		}
	}
}

func TestTarget(t *testing.T) {
	for _, a := range strings.Fields("127.0.0.1:1 127.1:1 2130706433:1 0x7f.1:1 0.0.0.0:1 :1 localhost:1 a.localhost.:1 node:1 10.0.0.1:1 172.31.0.1:1 192.168.1.1:1 100.64.0.1:1 " +
		"169.254.169.254:1 224.0.0.1:1 255.255.255.255:1 [::]:1 [::1]:1 [::ffff:10.0.0.1]:1 [::7f00:1]:1 [fd00::1]:1 [fe80::1%eth0]:1 [64:ff9b::7f00:1]:1 [2002:7f00:1::]:1 ::1:1 8.8.8.8 8.8.8.8:0 8.8.8.8:65536 8.8.8.8:x 8.8.8.8:1,10.0.0.1:1 a@8.8.8.8:1") {
		if checkTarget(a) == nil {
			t.Error("放行了", a)
		}
	}
	for _, a := range []string{"8.8.8.8:53", "[2001:4860:4860::8888]:443", "1.1.1.1:80, 8.8.8.8:80", "x.invalid:443"} {
		if err := checkTarget(a); err != nil {
			t.Error("误拒", a, err)
		}
	}
}

func TestSpeedRule(t *testing.T) { // 和上游的算法一致，否则从上游迁过来时，对账会把节点上的规则都改一遍
	for mbps, want := range map[int64]string{200: "$ 25.0MB 25.0MB", 1: "$ 0.1MB 0.1MB", 10: "$ 1.3MB 1.3MB", 2: "$ 0.3MB 0.3MB", 100: "$ 12.5MB 12.5MB"} {
		if got := speedRule(mbps); got != want {
			t.Error(mbps, got, want)
		}
	}
}
