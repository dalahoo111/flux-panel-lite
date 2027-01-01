package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/jmoiron/sqlx"
	_ "modernc.org/sqlite"
)

// 表名和列名沿用原来的 MySQL，方便两边互相导入导出。时间都是毫秒时间戳，流量配额单位是 GiB，已用流量单位是字节。
const schema = `
CREATE TABLE IF NOT EXISTS user (
	id INTEGER PRIMARY KEY AUTOINCREMENT, user TEXT NOT NULL UNIQUE, pwd TEXT NOT NULL, role_id INTEGER NOT NULL,
	exp_time INTEGER NOT NULL, flow INTEGER NOT NULL, in_flow INTEGER NOT NULL DEFAULT 0, out_flow INTEGER NOT NULL DEFAULT 0,
	flow_reset_time INTEGER NOT NULL, num INTEGER NOT NULL, created_time INTEGER NOT NULL, updated_time INTEGER, status INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS node (
	id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL, secret TEXT NOT NULL UNIQUE, ip TEXT, server_ip TEXT NOT NULL,
	port_sta INTEGER NOT NULL, port_end INTEGER NOT NULL, version TEXT, http INTEGER NOT NULL DEFAULT 0, tls INTEGER NOT NULL DEFAULT 0,
	socks INTEGER NOT NULL DEFAULT 0, created_time INTEGER NOT NULL, updated_time INTEGER, status INTEGER NOT NULL,
	alias_of INTEGER NOT NULL DEFAULT 0); -- 换机并行期：旧机填新机的 id，表示它可以替新机上报
CREATE TABLE IF NOT EXISTS tunnel (
	id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL, traffic_ratio REAL NOT NULL DEFAULT 1, in_node_id INTEGER NOT NULL,
	in_ip TEXT NOT NULL, out_node_id INTEGER NOT NULL, out_ip TEXT NOT NULL, type INTEGER NOT NULL, protocol TEXT NOT NULL DEFAULT 'tls',
	flow INTEGER NOT NULL, tcp_listen_addr TEXT NOT NULL DEFAULT '[::]', udp_listen_addr TEXT NOT NULL DEFAULT '[::]', interface_name TEXT,
	created_time INTEGER NOT NULL, updated_time INTEGER NOT NULL, status INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS user_tunnel (
	id INTEGER PRIMARY KEY AUTOINCREMENT, user_id INTEGER NOT NULL, tunnel_id INTEGER NOT NULL, speed_id INTEGER, num INTEGER NOT NULL,
	flow INTEGER NOT NULL, in_flow INTEGER NOT NULL DEFAULT 0, out_flow INTEGER NOT NULL DEFAULT 0, flow_reset_time INTEGER NOT NULL,
	exp_time INTEGER NOT NULL, status INTEGER NOT NULL,
	conn_limit INTEGER NOT NULL DEFAULT 0, -- 每条转发同时最多多少个连接，0 不限
	UNIQUE(user_id, tunnel_id));
CREATE TABLE IF NOT EXISTS forward (
	id INTEGER PRIMARY KEY AUTOINCREMENT, user_id INTEGER NOT NULL, user_name TEXT NOT NULL, name TEXT NOT NULL, tunnel_id INTEGER NOT NULL,
	in_port INTEGER NOT NULL, out_port INTEGER, remote_addr TEXT NOT NULL, strategy TEXT NOT NULL DEFAULT 'fifo', interface_name TEXT,
	in_flow INTEGER NOT NULL DEFAULT 0, out_flow INTEGER NOT NULL DEFAULT 0, created_time INTEGER NOT NULL, updated_time INTEGER NOT NULL,
	status INTEGER NOT NULL, inx INTEGER NOT NULL DEFAULT 0,
	grant_id INTEGER NOT NULL DEFAULT 0); -- 节点上服务名的第三段，建转发时定下，之后不变
CREATE INDEX IF NOT EXISTS forward_user ON forward(user_id);
CREATE INDEX IF NOT EXISTS forward_tunnel ON forward(tunnel_id);
CREATE TABLE IF NOT EXISTS speed_limit (
	id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL, speed INTEGER NOT NULL, tunnel_id INTEGER NOT NULL, tunnel_name TEXT NOT NULL,
	created_time INTEGER NOT NULL, updated_time INTEGER, status INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS statistics_flow (
	id INTEGER PRIMARY KEY AUTOINCREMENT, user_id INTEGER NOT NULL, flow INTEGER NOT NULL, total_flow INTEGER NOT NULL, time TEXT NOT NULL,
	created_time INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS statistics_user ON statistics_flow(user_id, id);
CREATE TABLE IF NOT EXISTS vite_config (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL UNIQUE, value TEXT NOT NULL, time INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS flow_report (source TEXT PRIMARY KEY, seq INTEGER NOT NULL, updated_time INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS kv (k TEXT PRIMARY KEY, v TEXT NOT NULL); -- 程序自己用的状态，不对外
`

type User struct {
	ID            int64  `db:"id" json:"id"`
	User          string `db:"user" json:"user"`
	Pwd           string `db:"pwd" json:"pwd"`
	RoleID        int64  `db:"role_id" json:"roleId"`
	ExpTime       int64  `db:"exp_time" json:"expTime"`
	Flow          int64  `db:"flow" json:"flow"`
	InFlow        int64  `db:"in_flow" json:"inFlow"`
	OutFlow       int64  `db:"out_flow" json:"outFlow"`
	FlowResetTime int64  `db:"flow_reset_time" json:"flowResetTime"`
	Num           int64  `db:"num" json:"num"`
	CreatedTime   int64  `db:"created_time" json:"createdTime"`
	UpdatedTime   *int64 `db:"updated_time" json:"updatedTime"`
	Status        int64  `db:"status" json:"status"`
}

func (u *User) admin() bool { return u.RoleID == 0 }

type Node struct {
	ID          int64   `db:"id" json:"id"`
	Name        string  `db:"name" json:"name"`
	Secret      *string `db:"secret" json:"secret"`
	IP          string  `db:"ip" json:"ip"`
	ServerIP    string  `db:"server_ip" json:"serverIp"`
	PortSta     int64   `db:"port_sta" json:"portSta"`
	PortEnd     int64   `db:"port_end" json:"portEnd"`
	Version     *string `db:"version" json:"version"`
	HTTP        int64   `db:"http" json:"http"`
	TLS         int64   `db:"tls" json:"tls"`
	Socks       int64   `db:"socks" json:"socks"`
	CreatedTime int64   `db:"created_time" json:"createdTime"`
	UpdatedTime *int64  `db:"updated_time" json:"updatedTime"`
	Status      int64   `db:"status" json:"status"`
	AliasOf     int64   `db:"alias_of" json:"aliasOf"`
}

type Tunnel struct {
	ID            int64   `db:"id" json:"id"`
	Name          string  `db:"name" json:"name"`
	TrafficRatio  float64 `db:"traffic_ratio" json:"trafficRatio"`
	InNodeID      int64   `db:"in_node_id" json:"inNodeId"`
	InIP          string  `db:"in_ip" json:"inIp"`
	OutNodeID     int64   `db:"out_node_id" json:"outNodeId"`
	OutIP         string  `db:"out_ip" json:"outIp"`
	Type          int64   `db:"type" json:"type"` // 1 端口转发，2 隧道转发
	Protocol      string  `db:"protocol" json:"protocol"`
	Flow          int64   `db:"flow" json:"flow"` // 计费倍数：1 单向，2 双向
	TCPListenAddr string  `db:"tcp_listen_addr" json:"tcpListenAddr"`
	UDPListenAddr string  `db:"udp_listen_addr" json:"udpListenAddr"`
	InterfaceName *string `db:"interface_name" json:"interfaceName"`
	CreatedTime   int64   `db:"created_time" json:"createdTime"`
	UpdatedTime   int64   `db:"updated_time" json:"updatedTime"`
	Status        int64   `db:"status" json:"status"`
}

// Grant 是某个用户在某条隧道上的权限和配额。
type Grant struct {
	ID            int64  `db:"id" json:"id"`
	UserID        int64  `db:"user_id" json:"userId"`
	TunnelID      int64  `db:"tunnel_id" json:"tunnelId"`
	SpeedID       *int64 `db:"speed_id" json:"speedId"`
	Num           int64  `db:"num" json:"num"`
	Flow          int64  `db:"flow" json:"flow"`
	InFlow        int64  `db:"in_flow" json:"inFlow"`
	OutFlow       int64  `db:"out_flow" json:"outFlow"`
	FlowResetTime int64  `db:"flow_reset_time" json:"flowResetTime"`
	ExpTime       int64  `db:"exp_time" json:"expTime"`
	Status        int64  `db:"status" json:"status"`
	ConnLimit     int64  `db:"conn_limit" json:"connLimit"`
}

type Forward struct {
	ID            int64   `db:"id" json:"id"`
	UserID        int64   `db:"user_id" json:"userId"`
	UserName      string  `db:"user_name" json:"userName"`
	Name          string  `db:"name" json:"name"`
	TunnelID      int64   `db:"tunnel_id" json:"tunnelId"`
	InPort        int64   `db:"in_port" json:"inPort"`
	OutPort       *int64  `db:"out_port" json:"outPort"`
	RemoteAddr    string  `db:"remote_addr" json:"remoteAddr"`
	Strategy      string  `db:"strategy" json:"strategy"`
	InterfaceName *string `db:"interface_name" json:"interfaceName"`
	InFlow        int64   `db:"in_flow" json:"inFlow"`
	OutFlow       int64   `db:"out_flow" json:"outFlow"`
	CreatedTime   int64   `db:"created_time" json:"createdTime"`
	UpdatedTime   int64   `db:"updated_time" json:"updatedTime"`
	Status        int64   `db:"status" json:"status"` // 1 运行，0 暂停
	Inx           int64   `db:"inx" json:"inx"`
	GrantID       int64   `db:"grant_id" json:"-"`
}

func (f *Forward) service() string { return fmt.Sprintf("%d_%d_%d", f.ID, f.UserID, f.GrantID) }

type SpeedLimit struct {
	ID          int64  `db:"id" json:"id"`
	Name        string `db:"name" json:"name"`
	Speed       int64  `db:"speed" json:"speed"` // Mbps
	TunnelID    int64  `db:"tunnel_id" json:"tunnelId"`
	TunnelName  string `db:"tunnel_name" json:"tunnelName"`
	CreatedTime int64  `db:"created_time" json:"createdTime"`
	UpdatedTime *int64 `db:"updated_time" json:"updatedTime"`
	Status      int64  `db:"status" json:"status"`
}

type Statistic struct {
	ID          *int64 `db:"id" json:"id"`
	UserID      int64  `db:"user_id" json:"userId"`
	Flow        int64  `db:"flow" json:"flow"`
	TotalFlow   int64  `db:"total_flow" json:"totalFlow"`
	Time        string `db:"time" json:"time"`
	CreatedTime *int64 `db:"created_time" json:"createdTime"`
}

// 只用一个连接：SQLite 本来就只能一个一个写，这样不会有「数据库被锁」，事务里读到的也一定是最新值。
// 代价是事务没结束时不能再用 db，否则会自己等自己。
func openDB(path string) (*sqlx.DB, error) {
	db, err := sqlx.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=busy_timeout(10000)&_txlock=immediate")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		return nil, fmt.Errorf("建表失败: %w", err)
	}
	return db, nil
}

// find 查一行，查不到返回 nil。
func find[T any](q sqlx.Queryer, sql string, args ...any) (*T, error) {
	var v []T
	if err := sqlx.Select(q, &v, sql+" LIMIT 1", args...); err != nil || len(v) == 0 {
		return nil, err
	}
	return &v[0], nil
}

func list[T any](q sqlx.Queryer, sql string, args ...any) ([]T, error) {
	v := []T{}
	return v, sqlx.Select(q, &v, sql, args...)
}

func byID[T any](q sqlx.Queryer, table string, id int64) (*T, error) {
	return find[T](q, "SELECT * FROM "+table+" WHERE id=?", id)
}

// insert 按字段名插入一行并返回新 id。cols 用空格分开。
func insert(q sqlx.Ext, table, cols string, row any) (int64, error) {
	c := strings.Fields(cols)
	r, err := sqlx.NamedExec(q, "INSERT INTO "+table+"("+strings.Join(c, ",")+") VALUES(:"+strings.Join(c, ",:")+")", row)
	if err != nil {
		return 0, err
	}
	return r.LastInsertId()
}

func (s *Server) tx(f func(tx *sqlx.Tx) error) error {
	tx, err := s.db.Beginx()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := f(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func now() int64 { return time.Now().UnixMilli() }
