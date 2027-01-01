package service

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-gost/core/observer/stats"
	"github.com/go-gost/x/internal/util/crypto"
	xstats "github.com/go-gost/x/observer/stats"
)

// 面板入了账但回复失败：重发的必须是编号和数字都相同的同一份，期间的新流量另算一份。
func TestReportRetryIsIdentical(t *testing.T) {
	const secret = "0123456789abcdef"
	aes, err := crypto.NewAESCrypto(secret)
	if err != nil {
		t.Fatal(err)
	}
	var got []TrafficReportItem
	fail := 2
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var m struct{ Data string }
		json.Unmarshal(b, &m)
		if _, err := base64.StdEncoding.DecodeString(m.Data); err != nil {
			t.Error(err)
		}
		plain, err := aes.Decrypt(m.Data)
		if err != nil {
			t.Error(err)
		}
		var it TrafficReportItem
		json.Unmarshal(plain, &it)
		got = append(got, it)
		if fail > 0 {
			fail--
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		io.WriteString(w, "ok")
	}))
	defer srv.Close()
	SetHTTPReportURL(strings.TrimPrefix(srv.URL, "http://"), secret)

	st := xstats.NewStats(true).(*xstats.Stats)
	r := trafficReporter{name: "1_2_3_tcp", id: "abc"}
	ctx := context.Background()
	if !r.step(ctx, st) || len(got) != 0 {
		t.Fatal("没有流量时不应上报")
	}
	st.Add(stats.KindInputBytes, 10)
	st.Add(stats.KindOutputBytes, 100)
	r.step(ctx, st) // 失败
	st.Add(stats.KindOutputBytes, 7)
	r.step(ctx, st) // 失败
	r.step(ctx, st) // 成功
	r.step(ctx, st) // 新的一份
	first := TrafficReportItem{N: "1_2_3_tcp", U: 100, D: 10, I: "abc", S: 1}
	want := []TrafficReportItem{first, first, first, {N: "1_2_3_tcp", U: 7, D: 0, I: "abc", S: 2}}
	if len(got) != len(want) {
		t.Fatalf("got %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("#%d got %+v want %+v", i, got[i], want[i])
		}
	}
	if !r.step(ctx, st) {
		t.Fatal("应已报完")
	}
}
