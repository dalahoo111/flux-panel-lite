package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
	_ "time/tzdata"
)

const usage = `用法：
  flux                         启动面板
  flux init                    只建空数据库，给 tools/migrate.py 导入数据用
  flux reset-password <用户名>  把密码重置成随机的并打印出来（面板开着也能用）

环境变量：
  FLUX_ADDR         监听地址，默认 :6365
  FLUX_DB           数据库文件，默认 data/flux.db
  JWT_SECRET        登录令牌的签名密钥，不填就自动生成并存进数据库
  FLUX_RECONCILE    on 自动对账（默认），dry 只写日志，off 关闭
  FLUX_NOTICE_FILE  公告文件，不填就没有公告
  TZ                时区，流量重置和到期都按它算`

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func randomHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func main() {
	log.SetFlags(log.LstdFlags)
	syscall.Umask(0o077) // 数据库里有节点密钥，只给自己读
	initOnly := len(os.Args) == 2 && os.Args[1] == "init"
	reset := len(os.Args) == 3 && os.Args[1] == "reset-password"
	if len(os.Args) > 1 && !initOnly && !reset {
		fmt.Println(usage)
		os.Exit(2)
	}
	db, err := openDB(env("FLUX_DB", "data/flux.db"))
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()
	s := &Server{db: db, hub: newHub(), jwtSecret: os.Getenv("JWT_SECRET"), noticeFile: os.Getenv("FLUX_NOTICE_FILE"), reconcile: env("FLUX_RECONCILE", "on")}

	if initOnly {
		return // openDB 已经建好了表
	}
	if reset {
		pwd := randomHex(8)
		r, err := db.Exec("UPDATE user SET pwd=? WHERE user=?", hashPwd(pwd), os.Args[2])
		if err != nil {
			log.Fatal(err)
		}
		if n, _ := r.RowsAffected(); n == 0 {
			log.Fatal("没有这个用户")
		}
		fmt.Println("新密码：", pwd)
		return
	}

	if s.jwtSecret == "" {
		if _, err := db.Exec("INSERT OR IGNORE INTO kv(k,v) VALUES('jwt',?)", randomHex(32)); err != nil {
			log.Fatal(err)
		}
		if err := db.Get(&s.jwtSecret, "SELECT v FROM kv WHERE k='jwt'"); err != nil {
			log.Fatal(err)
		}
	}
	if u, err := find[User](db, "SELECT * FROM user WHERE role_id=0"); err != nil {
		log.Fatal(err)
	} else if u == nil {
		pwd, t := randomHex(8), now()
		if _, err := insert(db, "user", "user pwd role_id exp_time flow flow_reset_time num created_time status",
			User{User: "admin", Pwd: hashPwd(pwd), ExpTime: 4102415999000, Flow: 99999, Num: 99999, CreatedTime: t, Status: 1}); err != nil {
			log.Fatal(err)
		}
		log.Printf("第一次启动，已创建管理员 admin，密码 %s（只显示这一次）", pwd)
	}
	db.Exec("UPDATE node SET status=0") // 节点会自己重连

	mux := http.NewServeMux()
	mux.Handle("/api/v1/", s.api())
	mux.HandleFunc("/flow/", s.handleFlow)
	mux.HandleFunc("/system-info", s.handleWS)
	mux.Handle("/", static())
	srv := &http.Server{Addr: env("FLUX_ADDR", ":6365"), Handler: mux, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	go s.runJobs(ctx)
	go func() {
		<-ctx.Done()
		end, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		srv.Shutdown(end) // 等手头的请求做完，正在入账的流量不会断在半路
	}()
	log.Printf("面板已启动，监听 %s，时区 %s，对账 %s", srv.Addr, time.Local, s.reconcile)
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}
