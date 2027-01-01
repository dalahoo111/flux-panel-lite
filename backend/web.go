package main

import (
	"bytes"
	"compress/gzip"
	"embed"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strings"
)

//go:embed all:web
var webFiles embed.FS

type page struct {
	raw, gz []byte
	ctype   string
}

// static 提供打包在程序里的前端。启动时把文本类文件压好，之后直接从内存发。
func static() http.Handler {
	pages := map[string]page{}
	fs.WalkDir(webFiles, "web", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := webFiles.ReadFile(p)
		if err != nil {
			return err
		}
		pg := page{raw: b, ctype: mime.TypeByExtension(path.Ext(p))}
		if strings.HasPrefix(pg.ctype, "text/") || strings.Contains(pg.ctype, "javascript") || strings.Contains(pg.ctype, "svg") {
			var z bytes.Buffer
			w, _ := gzip.NewWriterLevel(&z, gzip.BestCompression)
			w.Write(b)
			w.Close()
			pg.gz = z.Bytes()
		}
		pages[strings.TrimPrefix(p, "web")] = pg
		return nil
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		p := path.Clean(r.URL.Path)
		pg, ok := pages[p]
		if !ok && path.Ext(p) != "" {
			http.NotFound(w, r)
			return
		}
		h := w.Header()
		if strings.HasPrefix(p, "/assets/") { // 文件名带内容哈希，可以一直缓存
			h.Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			h.Set("Cache-Control", "no-cache")
		}
		if !ok { // 前端自己的路由，都返回首页
			pg = pages["/index.html"]
		}
		h.Set("Content-Type", pg.ctype)
		h.Set("Vary", "Accept-Encoding")
		b := pg.raw
		if pg.gz != nil && strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			h.Set("Content-Encoding", "gzip")
			b = pg.gz
		}
		w.Write(b)
	})
}
