package main

import (
	"context"
	"log"
	"time"

	"github.com/jmoiron/sqlx"
)

// runJobs 每个整点记一次流量统计，每天零点后重置流量、停掉到期的。
func (s *Server) runJobs(ctx context.Context) {
	s.daily(time.Now()) // 零点时程序没开着的话，启动时补上
	for {
		t := time.Now()
		next := time.Date(t.Year(), t.Month(), t.Day(), t.Hour()+1, 0, 0, 0, t.Location())
		select {
		case <-time.After(time.Until(next)):
		case <-ctx.Done():
			return
		}
		if err := s.hourly(next); err != nil { // 先统计再重置，否则最后一小时的流量就丢了
			log.Printf("整点统计失败：%v", err)
		}
		s.daily(next)
	}
}

func (s *Server) hourly(t time.Time) error {
	return s.tx(func(tx *sqlx.Tx) error {
		if _, err := tx.Exec("DELETE FROM statistics_flow WHERE created_time<?", t.Add(-48*time.Hour).UnixMilli()); err != nil {
			return err
		}
		// 本小时流量 = 累计 - 上次的累计；比上次还小说明中间重置过，就取累计
		_, err := tx.Exec(`INSERT INTO statistics_flow(user_id,flow,total_flow,time,created_time)
			SELECT id, CASE WHEN last IS NULL OR cur<last THEN cur ELSE cur-last END, cur, ?, ? FROM (
				SELECT u.id id, u.in_flow+u.out_flow cur, (SELECT total_flow FROM statistics_flow s WHERE s.user_id=u.id ORDER BY s.id DESC LIMIT 1) last FROM user u)`,
			t.Format("15:04"), t.UnixMilli())
		return err
	})
}

func (s *Server) daily(t time.Time) {
	const day = "2006-01-02"
	var last string
	s.db.Get(&last, "SELECT v FROM kv WHERE k='daily'")
	if last == t.Format(day) {
		return
	}
	d, err := time.ParseInLocation(day, last, t.Location())
	if err != nil { // 第一次启动，今天的已经由原来的面板做过了，或者根本没有数据
		d = t.AddDate(0, 0, -1)
	} else {
		for d = d.AddDate(0, 0, 1); d.Format(day) <= t.Format(day); d = d.AddDate(0, 0, 1) {
			if err := s.resetFlow(d); err != nil {
				log.Printf("%s 的流量重置失败，下次再试：%v", d.Format(day), err)
				return
			}
		}
	}
	s.expire()
	s.db.Exec("DELETE FROM flow_report WHERE updated_time<?", t.Add(-7*24*time.Hour).UnixMilli())
	if _, err := s.db.Exec("INSERT INTO kv(k,v) VALUES('daily',?) ON CONFLICT(k) DO UPDATE SET v=excluded.v", t.Format(day)); err != nil {
		log.Printf("记录每日任务失败：%v", err)
	}
}

// resetFlow 重置日等于这一天的清零；月末那天，重置日比这个月天数还大的也一起清。
func (s *Server) resetFlow(d time.Time) error {
	end := d.AddDate(0, 0, 1).Month() != d.Month()
	return s.tx(func(tx *sqlx.Tx) error {
		for _, table := range []string{"user", "user_tunnel"} {
			r, err := tx.Exec("UPDATE "+table+" SET in_flow=0,out_flow=0 WHERE flow_reset_time=?1 OR ?2 AND flow_reset_time>?1", d.Day(), end)
			if err != nil {
				return err
			}
			if n, _ := r.RowsAffected(); n > 0 {
				log.Printf("%s 重置了 %s 表 %d 行的流量", d.Format("2006-01-02"), table, n)
			}
		}
		return nil
	})
}

func (s *Server) expire() {
	us, _ := list[User](s.db, "SELECT * FROM user WHERE role_id<>0 AND status=1 AND exp_time<?", now())
	for _, u := range us {
		s.db.Exec("UPDATE user SET status=0 WHERE id=?", u.ID)
		s.pauseAll("user_id=?", u.ID)
		log.Printf("用户 %d 到期，已停用", u.ID)
	}
	gs, _ := list[Grant](s.db, "SELECT * FROM user_tunnel WHERE status=1 AND exp_time<? AND user_id IN (SELECT id FROM user WHERE role_id<>0)", now())
	for _, g := range gs {
		s.db.Exec("UPDATE user_tunnel SET status=0 WHERE id=?", g.ID)
		s.pauseAll("user_id=? AND tunnel_id=?", g.UserID, g.TunnelID)
	}
}
