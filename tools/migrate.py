"""上游 flux-panel 1.4.3（MySQL）和本项目（SQLite）之间搬数据，两个方向都行，搬完逐行核对。
  migrate.py to-sqlite <MySQL 容器名> <flux.db>   先用 `FLUX_DB=<flux.db> flux init` 建好空库；库里原有的数据会被换掉
  migrate.py to-mysql  <flux.db> <MySQL 容器名>   退回上游时用，会换掉 MySQL 里的数据，先停两边的面板并备份
密码、节点密钥、已用流量、自增编号都原样保留。本项目才有的字段（连接数上限、换机标记）倒回 MySQL 时会丢；登录过的账号密码已换成新格式，上游不认，退回后要重置密码。"""
import json, sqlite3, subprocess, sys

TABLES = ["user", "node", "tunnel", "user_tunnel", "forward", "speed_limit", "statistics_flow", "vite_config", "flow_report"]
GO_ONLY = {"node": {"alias_of"}, "user_tunnel": {"conn_limit"}, "forward": {"grant_id"}}


def mysql(container, sql):
    r = subprocess.run(["docker", "exec", "-i", container, "sh", "-c", 'mysql --default-character-set=utf8mb4 -uroot -p"$MYSQL_ROOT_PASSWORD" -N -B --raw "${MYSQL_DATABASE:-gost}"'],
                       input=sql, capture_output=True, text=True)
    if r.returncode: raise SystemExit("MySQL 出错：" + "\n".join(l for l in r.stderr.splitlines() if "Using a password" not in l))
    return r.stdout.splitlines()


def columns(db):
    """两边共有的列"""
    return {t: [r[1] for r in db.execute("PRAGMA table_info(%s)" % t) if r[1] not in GO_ONLY.get(t, ())] for t in TABLES}


def read_mysql(container, cols):
    """在同一个快照里读出所有表：({表: {主键: 行}}, {表: 下一个自增编号})"""
    have = set(mysql(container, "show tables"))
    q = ["set session information_schema_stats_expiry=0;", "start transaction with consistent snapshot;"]
    for t in TABLES:
        if t in have: q.append("select json_array('%s',%s) from `%s`;" % (t, ",".join("`%s`" % c for c in cols[t]), t))
    q.append("select json_array('', table_name, auto_increment) from information_schema.tables where table_schema=database() and auto_increment is not null;")
    data, nxt = {t: {} for t in TABLES}, {}
    for line in mysql(container, "\n".join(q)):
        t, *row = json.loads(line)
        if t: data[t][row[0]] = tuple(row)
        else: nxt[row[0]] = row[1]
    return data, nxt


def read_sqlite(db, cols): return {t: {r[0]: r for r in db.execute("SELECT %s FROM %s" % (",".join(cols[t]), t))} for t in TABLES}


def diff(a, b, cols):
    return ["%s %s：%s" % (t, k, "只有一边有" if k not in a[t] or k not in b[t] else [(c, x, y) for c, x, y in zip(cols[t], a[t][k], b[t][k]) if x != y])
            for t in TABLES for k in sorted(set(a[t]) | set(b[t]), key=str) if a[t].get(k) != b[t].get(k)]


def fill_sqlite(db, cols, data, nxt):
    """在已经开始的事务里换掉全部数据"""
    kept = {t: {r[0]: r[1] for r in db.execute("SELECT id,%s FROM %s" % (c, t))} for t, c in (("node", "alias_of"), ("user_tunnel", "conn_limit"))}
    for t in TABLES:
        db.execute("DELETE FROM " + t)
        db.executemany("INSERT INTO %s(%s) VALUES(%s)" % (t, ",".join(cols[t]), ",".join("?" * len(cols[t]))), data[t].values())
        if t in nxt:
            db.execute("DELETE FROM sqlite_sequence WHERE name=?", (t,)); db.execute("INSERT INTO sqlite_sequence(name,seq) VALUES(?,?)", (t, nxt[t] - 1))
    for (t, old), c in zip(kept.items(), ("alias_of", "conn_limit")): db.executemany("UPDATE %s SET %s=? WHERE id=?" % (t, c), [(v, i) for i, v in old.items() if v])
    # 上游没记转发是凭哪条权限建的，按用户和隧道推算；极少数推错的（管理员先建转发、后给自己加权限）对账时会按节点上的名字改过来
    db.execute("UPDATE forward SET grant_id=COALESCE((SELECT id FROM user_tunnel g WHERE g.user_id=forward.user_id AND g.tunnel_id=forward.tunnel_id),0)")


def to_sqlite(container, path):
    db = sqlite3.connect(path, timeout=30, isolation_level=None); cols = columns(db)
    if not cols["user"]: raise SystemExit("先用 flux init 建库")
    data, nxt = read_mysql(container, cols)
    if not data["user"]: raise SystemExit("MySQL 里没有用户，停")
    db.execute("BEGIN IMMEDIATE"); fill_sqlite(db, cols, data, nxt); bad = diff(data, read_sqlite(db, cols), cols)
    if bad: db.execute("ROLLBACK"); raise SystemExit("核对不一致，没有写入：" + "；".join(bad[:5]))
    db.execute("COMMIT"); return {t: len(v) for t, v in data.items()}


def lit(v):
    if v is None: return "NULL"
    if isinstance(v, str): return "convert(0x%s using utf8mb4)" % v.encode().hex() if v else "''"
    return repr(v)


def to_mysql(path, container):
    db = sqlite3.connect(path, timeout=30, isolation_level=None); cols = columns(db); data = read_sqlite(db, cols)
    if not data["user"]: raise SystemExit("SQLite 里没有用户，停")
    have = set(mysql(container, "show tables")); tables = [t for t in TABLES if t in have]; q = ["set autocommit=0;"]
    for t in tables:
        q.append("delete from `%s`;" % t); rows = list(data[t].values())
        for i in range(0, len(rows), 200): q.append("insert into `%s`(%s) values %s;" % (t, ",".join("`%s`" % c for c in cols[t]), ",".join("(%s)" % ",".join(map(lit, r)) for r in rows[i:i + 200])))
    q.append("commit;")
    q += ["alter table `%s` auto_increment=%d;" % (t, n + 1) for t, n in db.execute("SELECT name,seq FROM sqlite_sequence") if t in tables]
    mysql(container, "\n".join(q)); back, _ = read_mysql(container, cols); bad = diff({t: data[t] if t in have else {} for t in TABLES}, back, cols)
    if bad: raise SystemExit("核对不一致：" + "；".join(bad[:5]))
    return {t: len(data[t]) for t in tables}


if __name__ == "__main__":
    f = {"to-sqlite": to_sqlite, "to-mysql": to_mysql}.get(sys.argv[1]) if len(sys.argv) == 4 else None
    if not f: raise SystemExit(__doc__)
    print("已搬完并核对一致：", f(*sys.argv[2:]))
