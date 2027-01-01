package service

import (
	"bytes"
	"math/rand"
	"testing"
)

func cat(b ...[]byte) []byte { return bytes.Join(b, nil) }

func TestDetectSOCKS(t *testing.T) {
	login := cat([]byte{1, 4}, []byte("user"), []byte{4}, []byte("pass"))
	req := cat([]byte{5, 1, 0, 3, 11}, []byte("example.com"), []byte{1, 187})
	for _, c := range []struct {
		name string
		in   []byte
		want bool
	}{
		{"noauth", []byte{5, 1, 0}, true},
		{"auth", []byte{5, 1, 2}, true},
		{"curl", []byte{5, 2, 0, 2}, true},
		{"curl gssapi", []byte{5, 3, 0, 1, 2}, true},
		{"pipelined login", cat([]byte{5, 1, 2}, login), true},
		{"pipelined login+request", cat([]byte{5, 1, 2}, login, req), true},
		{"pipelined request", cat([]byte{5, 1, 0}, req), true},
		{"socks4", []byte{4, 1, 1, 187, 1, 2, 3, 4, 0}, true},
		{"socks4 user", cat([]byte{4, 1, 1, 187, 1, 2, 3, 4}, []byte("bob"), []byte{0}), true},
		{"socks4a", cat([]byte{4, 1, 1, 187, 0, 0, 0, 1, 0}, []byte("example.com"), []byte{0}), true},
		{"empty", nil, false},
		{"one byte", []byte{5}, false},
		{"zero methods", []byte{5, 0, 0}, false},
		{"truncated", []byte{5, 3, 0}, false},
		{"unknown method", []byte{5, 1, 9}, false},
		{"trailing junk", []byte{5, 1, 0, 0x77, 0x88}, false},
		{"truncated login", []byte{5, 1, 2, 1, 200, 1}, false},
		{"vless", cat([]byte{0}, make([]byte, 40)), false},
	} {
		if got := detectSOCKS(c.in); got != c.want {
			t.Errorf("%s: got %v want %v", c.name, got, c.want)
		}
	}
}

// Every packet starts with 0x04 or 0x05, so this stands for 128x as many random connections.
func TestDetectSOCKSCiphertext(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	buf := make([]byte, 1500)
	n, hit := 20000000, 0
	for i := 0; i < n; i++ {
		p := buf[:[]int{16, 32, 50, 59, 100, 200, 257, 300, 600, 1400}[i%10]]
		r.Read(p[:min(len(p), 320)])
		p[0] = 4 + byte(i/10&1)
		if detectSOCKS(p) {
			hit++
			t.Logf("hit len=%d % x", len(p), p[:min(len(p), 24)])
		}
	}
	t.Logf("%d hits, equals %d random connections", hit, n*128)
	if hit > 5 {
		t.Fatalf("too many false positives: %d", hit)
	}
}
