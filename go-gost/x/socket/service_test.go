package socket

import (
	"crypto/tls"
	"io"
	"net"
	"testing"
	"time"

	"github.com/go-gost/core/logger"
	"github.com/go-gost/x/config"
	"github.com/go-gost/x/config/parsing"
	_ "github.com/go-gost/x/connector/http"
	_ "github.com/go-gost/x/dialer/tcp"
	_ "github.com/go-gost/x/handler/forward/local"
	_ "github.com/go-gost/x/listener/tcp"
	_ "github.com/go-gost/x/listener/udp"
	xlogger "github.com/go-gost/x/logger"
	"github.com/go-gost/x/registry"
)

func init() {
	logger.SetDefault(xlogger.Nop())
	parsing.SetDefaultTLSConfig(&tls.Config{})
}

// 一个连上就报名字、之后原样回显的目标
func target(t *testing.T, name string) string {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { c.Write([]byte(name)); io.Copy(c, c) }()
		}
	}()
	return ln.Addr().String()
}

func freePort(t *testing.T) string {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().String()
}

func svc(name, addr, proto, to string) config.ServiceConfig {
	return config.ServiceConfig{Name: name, Addr: addr,
		Handler: &config.HandlerConfig{Type: proto}, Listener: &config.ListenerConfig{Type: proto},
		Forwarder: &config.ForwarderConfig{Nodes: []*config.ForwardNodeConfig{{Name: "node_1", Addr: to}}}}
}

func dial(t *testing.T, addr string) (net.Conn, string) {
	c, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c, read(t, c, 1)
}

func read(t *testing.T, c net.Conn, n int) string {
	c.SetDeadline(time.Now().Add(3 * time.Second))
	b := make([]byte, n)
	if _, err := io.ReadFull(c, b); err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestSwapTargetKeepsConnections(t *testing.T) {
	config.Set(&config.Config{})
	a, b, addr := target(t, "A"), target(t, "B"), freePort(t)
	if err := createServices(createServicesRequest{Data: []config.ServiceConfig{svc("1_2_3_tcp", addr, "tcp", a)}}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	inst := registry.ServiceRegistry().Get("1_2_3_tcp")
	old, who := dial(t, addr)
	if who != "A" {
		t.Fatal(who)
	}
	update := func(c config.ServiceConfig) {
		t.Helper()
		if err := updateServices(updateServicesRequest{Data: []config.ServiceConfig{c}}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(100 * time.Millisecond)
	}

	update(svc("1_2_3_tcp", addr, "tcp", b))
	if registry.ServiceRegistry().Get("1_2_3_tcp") != inst {
		t.Fatal("只改目标不应重建服务")
	}
	if got := config.Global().Services[0].Forwarder.Nodes[0].Addr; got != b {
		t.Fatal("配置没有更新：", got)
	}
	old.Write([]byte("still here"))
	if got := read(t, old, 10); got != "still here" {
		t.Fatal(got)
	}
	if _, who := dial(t, addr); who != "B" {
		t.Fatal("新连接应走新目标，实际", who)
	}

	limited := svc("1_2_3_tcp", addr, "tcp", b)
	limited.Limiter = "7"
	update(limited)
	if registry.ServiceRegistry().Get("1_2_3_tcp") == inst {
		t.Fatal("改限速必须重建")
	}

	if err := pauseServices(pauseServicesRequest{Services: []string{"1_2_3_tcp"}}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	update(limited)
	if _, who := dial(t, addr); who != "B" {
		t.Fatal("暂停后的更新应重新打开端口")
	}
}

// UDP 端口被占时，同一批里已经打开的 TCP 端口必须还回去；之后重试要能成功，且配置里不留重名。
func TestCreateFailureReleasesPorts(t *testing.T) {
	config.Set(&config.Config{})
	addr, to := freePort(t), target(t, "A")
	busy, err := net.ListenPacket("udp", addr)
	if err != nil {
		t.Fatal(err)
	}
	req := createServicesRequest{Data: []config.ServiceConfig{svc("4_2_3_tcp", addr, "tcp", to), svc("4_2_3_udp", addr, "udp", to)}}
	if createServices(req) == nil {
		t.Fatal("应当失败")
	}
	busy.Close()
	stale := svc("4_2_3_tcp", addr, "tcp", to)
	config.Set(&config.Config{Services: []*config.ServiceConfig{&stale}})
	if err := createServices(req); err != nil {
		t.Fatal("端口没有释放：", err)
	}
	if n := len(config.Global().Services); n != 2 {
		t.Fatal("配置里有重名服务：", n)
	}
}

// 总数限制：到上限后新连接立刻被关、不去连目标；断开一个才能再进一个；反复关闭不会让上限变松。
func TestConnLimit(t *testing.T) {
	config.Set(&config.Config{})
	hits := make(chan struct{}, 100)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		var conns []net.Conn // 要留着引用，否则 Go 回收内存时会把连接关掉，名额就空出来了
		defer func() {
			for _, c := range conns {
				c.Close()
			}
		}()
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			conns = append(conns, c)
			hits <- struct{}{}
			c.Write([]byte("A"))
		}
	}()
	addr := freePort(t)
	c := svc("5_2_3_tcp", addr, "tcp", ln.Addr().String())
	c.Metadata = map[string]any{"connLimit": 2.0} // JSON 解出来就是 float64
	if err := createServices(createServicesRequest{Data: []config.ServiceConfig{c}}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	refused := func() bool {
		c, err := net.DialTimeout("tcp", addr, 2*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		c.SetDeadline(time.Now().Add(2 * time.Second))
		_, err = c.Read(make([]byte, 1))
		return err != nil
	}
	for round := 0; round < 5; round++ {
		a, _ := dial(t, addr)
		b, _ := dial(t, addr)
		n := len(hits)
		for i := 0; i < 5; i++ {
			if !refused() {
				t.Fatal("超限的连接没有被拒绝，第", round, "轮")
			}
		}
		if len(hits) != n {
			t.Fatal("超限的连接还是去连了目标")
		}
		a.Close()
		b.Close()
		time.Sleep(200 * time.Millisecond)
	}
}
