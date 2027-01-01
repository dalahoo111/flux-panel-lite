package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

// nodeErr 是节点回的错误；errOffline 表示命令没有送到或没等到回应。
type nodeErr string

func (e nodeErr) Error() string { return string(e) }

var errOffline = errors.New("节点不在线")

type nodeConn struct {
	id     int64
	secret string
	ws     *websocket.Conn
	mu     sync.Mutex // 一个连接同一时间只能有一个人写
}

func (c *nodeConn) send(plain []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ws.SetWriteDeadline(time.Now().Add(10 * time.Second))
	return c.ws.WriteMessage(websocket.TextMessage, seal(c.secret, plain))
}

type reply struct {
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

// Hub 管着所有长连接：节点（收发命令）和打开了节点页的管理员（只看实时状态）。
type Hub struct {
	mu      sync.Mutex
	nodes   map[int64]*nodeConn
	pending map[string]chan reply
	admins  map[chan []byte]struct{}
	seq     int64
}

func newHub() *Hub {
	return &Hub{nodes: map[int64]*nodeConn{}, pending: map[string]chan reply{}, admins: map[chan []byte]struct{}{}}
}

// call 给节点发命令并等结果，最多 10 秒。
func (h *Hub) call(node int64, typ string, data any) (json.RawMessage, error) {
	h.mu.Lock()
	c := h.nodes[node]
	h.seq++
	id := strconv.FormatInt(time.Now().UnixNano(), 36) + "-" + strconv.FormatInt(h.seq, 36)
	ch := make(chan reply, 1)
	h.pending[id] = ch
	h.mu.Unlock()
	defer func() { h.mu.Lock(); delete(h.pending, id); h.mu.Unlock() }()
	if c == nil {
		return nil, errOffline
	}
	msg, err := json.Marshal(map[string]any{"type": typ, "data": data, "requestId": id})
	if err != nil {
		return nil, err
	}
	if err := c.send(msg); err != nil {
		return nil, fmt.Errorf("%w：%v", errOffline, err)
	}
	select {
	case r := <-ch:
		if r.Message != "OK" {
			return r.Data, nodeErr(r.Message)
		}
		return r.Data, nil
	case <-time.After(10 * time.Second):
		return nil, fmt.Errorf("%w：等待响应超时", errOffline)
	}
}

func (h *Hub) online(node int64) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.nodes[node] != nil
}

func (h *Hub) broadcast(v any) {
	b, _ := json.Marshal(v)
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.admins {
		select {
		case ch <- b:
		default: // 这个浏览器收得太慢，丢掉这一条，不能拖住节点
		}
	}
}

var upgrader = websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }} // 靠令牌认人，不靠 Cookie，不怕跨站

// GET /system-info?type=1&secret=节点密钥 或 ?type=0&secret=管理员令牌
func (s *Server) handleWS(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if q.Get("type") != "1" {
		u, _ := s.authenticate(q.Get("secret"))
		if u == nil || !u.admin() {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if ws, err := upgrader.Upgrade(w, r, nil); err == nil {
			s.hub.serveAdmin(ws)
		}
		return
	}
	n, err := find[Node](s.db, "SELECT * FROM node WHERE secret=?", q.Get("secret"))
	if err != nil || n == nil {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	ws, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	atoi := func(k string) int { v, _ := strconv.Atoi(q.Get(k)); return v }
	s.serveNode(&nodeConn{id: n.ID, secret: *n.Secret, ws: ws}, q.Get("version"), atoi("http"), atoi("tls"), atoi("socks"))
}

func (h *Hub) serveAdmin(ws *websocket.Conn) {
	ch := make(chan []byte, 64)
	h.mu.Lock()
	h.admins[ch] = struct{}{}
	h.mu.Unlock()
	gone := make(chan struct{})
	go func() { // 不收管理员发来的内容，读只是为了知道对方断开
		defer close(gone)
		for {
			if _, _, err := ws.ReadMessage(); err != nil {
				return
			}
		}
	}()
	defer func() { h.mu.Lock(); delete(h.admins, ch); h.mu.Unlock(); ws.Close() }()
	for {
		select {
		case b := <-ch:
			ws.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if ws.WriteMessage(websocket.TextMessage, b) != nil {
				return
			}
		case <-gone:
			return
		}
	}
}

func (s *Server) serveNode(c *nodeConn, version string, httpOn, tlsOn, socksOn int) {
	h, id := s.hub, strconv.FormatInt(c.id, 10)
	defer c.ws.Close()
	online := false
	defer func() {
		h.mu.Lock()
		current := h.nodes[c.id] == c
		if current {
			delete(h.nodes, c.id)
		}
		h.mu.Unlock()
		if online && current { // 被新连接顶替的不算离线
			s.db.Exec("UPDATE node SET status=0 WHERE id=?", c.id)
			h.broadcast(map[string]any{"id": id, "type": "status", "data": 0})
			log.Printf("节点 %d 离线", c.id)
		}
	}()
	c.ws.SetReadLimit(16 << 20)
	for {
		c.ws.SetReadDeadline(time.Now().Add(30 * time.Second)) // 节点每 2 秒报一次状态，30 秒没动静就是断了
		_, raw, err := c.ws.ReadMessage()
		if err != nil {
			return
		}
		b, err := unseal(c.secret, raw)
		if err != nil {
			log.Printf("节点 %d 的消息解不开：%v", c.id, err)
			return
		}
		if !online { // 第一条消息能解开才算数，再顶替旧连接
			h.mu.Lock()
			old := h.nodes[c.id]
			h.nodes[c.id] = c
			h.mu.Unlock()
			if old != nil {
				old.ws.Close()
			}
			online = true
			s.db.Exec("UPDATE node SET status=1,version=?,http=?,tls=?,socks=? WHERE id=?", version, httpOn, tlsOn, socksOn, c.id)
			h.broadcast(map[string]any{"id": id, "type": "status", "data": 1})
			log.Printf("节点 %d 上线，版本 %s", c.id, version)
		}
		if bytes.Contains(b, []byte(`"memory_usage"`)) {
			if c.send([]byte(`{"type":"call"}`)) != nil { // 节点 30 秒收不到东西会自己重连
				return
			}
			h.broadcast(map[string]any{"id": id, "type": "info", "data": string(b)})
			continue
		}
		var m struct {
			RequestID string `json:"requestId"`
			reply
		}
		if json.Unmarshal(b, &m) == nil && m.RequestID != "" {
			h.mu.Lock()
			ch := h.pending[m.RequestID]
			h.mu.Unlock()
			if ch != nil {
				select {
				case ch <- m.reply:
				default:
				}
			}
		}
	}
}
