"""端到端测试：断网的 docker 网络里起面板和节点，从空库开始跑，不碰任何现有环境。
用法：run.py <面板程序> <节点程序> [--live 目录] [--keep]
  --live  目录里放正在用的 flux.db 副本和 <节点id>.json（各节点的 /etc/gost/gost.json），只核对「对账」会不会对现状误判，不跑其他测试。升级前建议跑一次。
需要 docker、python3，以及 websockets、cryptography 两个包。约 6 分钟，全部通过返回 0。"""
import asyncio, base64, glob, hashlib, hmac, json, os, re, secrets, shutil, socket, sqlite3, subprocess, sys, tempfile, threading, time, urllib.error, urllib.request
import websockets

PANEL, GOST = os.path.abspath(sys.argv[1]), os.path.abspath(sys.argv[2])
LIVE = sys.argv[sys.argv.index("--live") + 1] if "--live" in sys.argv else None
HERE = os.path.dirname(os.path.abspath(__file__)); DATA = tempfile.mkdtemp(prefix="flux-e2e-")
NET, JWT, bad = "flux-e2e", secrets.token_hex(32), []
MIB = 1 << 20


def sh(cmd, inp=None, ok=True):
    r = subprocess.run(cmd, shell=True, input=inp, capture_output=True, text=True)
    if ok and r.returncode: raise SystemExit("命令失败 %s\n%s" % (cmd[:150], r.stderr[-800:]))
    return r.stdout.strip()

def check(name, ok, info=""):
    print(("  通过 " if ok else "  不符 ") + name, info, flush=True)
    if not ok: bad.append(name)

def until(f, seconds=20, every=0.5):
    end = time.time() + seconds
    while time.time() < end:
        if v := f(): return v
        time.sleep(every)
    return f()

def sql(q):
    db = sqlite3.connect(DATA + "/flux.db", timeout=20, isolation_level=None)
    try: return "\n".join("\t".join("NULL" if v is None else str(v) for v in r) for x in q.strip().strip(";").split(";") for r in db.execute(x))
    finally: db.close()
def hold_user_row(uid, seconds):
    """锁住这个用户，让面板收得到上报、也会入账，但回复慢于节点的 5 秒超时"""
    db = sqlite3.connect(DATA + "/flux.db", timeout=20, isolation_level=None); db.execute("begin immediate"); time.sleep(seconds); db.execute("commit"); db.close()
def num(q): return int(sql(q) or 0)
def ip(c): return sh("docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' " + c)
def logs(): return sh("docker logs e2e-backend 2>&1")
def clean(): sh("docker rm -f e2e-backend e2e-node e2e-node2; docker network rm " + NET, ok=False)

def b64(x): return base64.urlsafe_b64encode(x).rstrip(b"=").decode()
def sign(b): return hmac.new(JWT.encode(), b.encode(), hashlib.sha256)
def token(uid, role, name, pv=True):
    now = int(time.time()); c = dict(sub=str(uid), iat=now, exp=now + 3600, user=name, name=name, role_id=role)
    if pv: c["pv"] = sign("pv:%s:%s" % (uid, sql("select pwd from user where id=%d" % uid))).hexdigest()[:16]
    head = b64(b'{"alg":"HmacSHA256","typ":"JWT"}') + "." + b64(json.dumps(c).encode())
    return head + "." + b64(sign(head).digest())

def post(path, data, tok=None):
    h = {"Content-Type": "application/json"}
    if tok: h["Authorization"] = tok
    return json.load(urllib.request.urlopen(urllib.request.Request(BE + "/api/v1" + path, json.dumps(data).encode(), h), timeout=60))

def start_backend():
    global BE
    sh("docker run -d --init --name e2e-backend --user %d:%d --network %s --memory 256m -v %s:/data -v %s:/flux:ro -e FLUX_DB=/data/flux.db -e FLUX_NOTICE_FILE=/data/notice.json "
       "-e JWT_SECRET=%s -e TZ=Asia/Shanghai flux-e2e-node /flux" % (os.getuid(), os.getgid(), NET, DATA, PANEL, JWT))
    BE = "http://%s:6365" % ip("e2e-backend")
    def up():
        try: return urllib.request.urlopen(BE + "/flow/test", timeout=2).read() == b"test"
        except OSError: return False
    if not until(up, 90): raise SystemExit("后端没起来\n" + logs()[-3000:])

def commands(kind): return int(sh("docker exec e2e-node grep -c '\"type\":\"%s\"' /gost.log" % kind, ok=False) or 0)
def acts(log): return re.findall(r"对账：节点 1 (?!有|共)(.*)", log)
def reported(log): return "对账：节点 1 共" in log
def start_gost(): sh("docker exec -d e2e-node sh -c './gost >>/gost.log 2>&1'")
def stop_gost(): sh("docker exec e2e-node sh -c 'pkill -x gost; while pgrep -x gost >/dev/null; do sleep .1; done'")
def node_config(): return json.loads(sh("docker exec e2e-node cat gost.json"))
def write_config(c): sh("docker exec -i e2e-node sh -c 'cat > gost.json'", json.dumps(c))
def services(fid): return {s["name"].rsplit("_", 1)[1]: s for s in node_config().get("services") or [] if s["name"].startswith("%d_" % fid)}
def limiters(fid): return [s.get("limiter") for s in services(fid).values()]

def is_open(port):
    try: socket.create_connection((NODE, port), 2).close(); return True
    except OSError: return False
def connect(port): s = socket.create_connection((NODE, port), 5); s.settimeout(30); return s
def ask(s, what): s.sendall(what); return s.recv(64)
def ask_udp(s, port):
    for _ in range(5):
        s.sendto(b"x", (NODE, port))
        try: return s.recv(64)
        except socket.timeout: pass
def speed(port):
    s = connect(port); s.sendall(b"D"); n, t = 0, time.time()
    while n < 40 * MIB and (d := s.recv(MIB)): n += len(d)
    s.close(); return n / (time.time() - t) / 125000
def echo(s, n):
    """发 n 字节并收回来，返回双向总字节数"""
    def pump():
        for i in range(0, n, 65536): s.sendall(b"a" * min(65536, n - i))
    w = threading.Thread(target=pump); w.start(); left = n
    while left: left -= len(s.recv(min(left, MIB)))
    w.join(); return 2 * n
def cut_after(s, act):
    act(); t = time.time()
    while time.time() - t < 40:
        try:
            s.sendall(b"e" * 2000)
            if not s.recv(4096): return time.time() - t
        except OSError: return time.time() - t
        time.sleep(0.5)

async def _ws(q):
    try:
        async with websockets.connect("ws://%s/system-info?%s" % (BE[7:], q), proxy=None) as w: await asyncio.wait_for(w.recv(), 8); return True
    except Exception: return False
def ws(tok): return asyncio.run(_ws("type=0&secret=" + tok))


def seal(secret, text):
    """节点发给面板的加密格式"""
    from cryptography.hazmat.primitives.ciphers.aead import AESGCM
    n = secrets.token_bytes(12); return json.dumps(dict(encrypted=True, data=base64.b64encode(n + AESGCM(hashlib.sha256(secret.encode()).digest()).encrypt(n, text.encode(), None)).decode())).encode()


def check_live():
    """用真实数据核对：节点现状和数据库一致时，对账不应有任何动作。"""
    print("== 现状核对")
    shutil.copy(LIVE + "/flux.db", DATA + "/flux.db"); sql("update node set status=0, secret='live-'||id")
    start_backend()
    for f in sorted(glob.glob(LIVE + "/*.json")):
        nid = os.path.basename(f)[:-5]; c = json.load(open(f))
        for s in c.get("services") or []:   # 磁盘上的 gost.json 不带实时状态，按标记补上，和节点真正上报时一样
            s["status"] = {"state": "closed" if (s.get("metadata") or {}).get("paused") else "ready"}
        body = seal("live-" + nid, json.dumps(c))
        urllib.request.urlopen(urllib.request.Request(BE + "/flow/config?secret=live-" + nid, body, {"Content-Type": "application/json"})).read()
        until(lambda: re.search(r"对账：节点 %s (共|中断)" % nid, logs()), 25)
        log = logs(); found = re.findall(r"对账：节点 %s (?!共 0 处).*" % nid, log)
        if "对账：节点 %s 共" % nid not in log: found.append("没有执行对账")
        check("节点 %s：%d 个服务，没有误判" % (nid, len(c.get("services") or [])), not found, found[:6])


def flow(secret, item):
    """冒充节点上报一份流量，返回 HTTP 状态码"""
    try: return urllib.request.urlopen(urllib.request.Request(BE + "/flow/upload?secret=" + secret, seal(secret, json.dumps(item)))).status
    except urllib.error.HTTPError as e: return e.code

def more(uid, lid, exp, A, f1, f2, f3, create, speed_row):
    T = token(uid, 1, "tenant"); st = lambda i: sql("select status from forward where id=%d" % i); used = lambda: num("select in_flow+out_flow from user where id=%d" % uid)
    row = lambda i: next(f for f in post("/forward/list", {}, T)["data"] if f["id"] == i)
    edit = lambda i, **k: post("/forward/update", {**{x: row(i)[x] for x in ("id", "userId", "name", "tunnelId", "remoteAddr", "strategy", "inPort")}, **k}, T)
    print("== 归属检查")
    secret = sql("select secret from node where id=1"); gid = num("select id from user_tunnel where user_id=%d" % uid); n1 = "%d_%d_%d_tcp" % (f1, uid, gid)
    post("/node/create", dict(name="n2", ip="1.2.3.4", serverIp="1.2.3.4", portSta=18000, portEnd=18099), A); other = sql("select secret from node where id=2")
    time.sleep(12); b = used(); it = dict(n=n1, u=1000, d=500, i="forged", s=1)
    check("别的节点报的流量不入账", flow(other, it) == 200 and used() == b and "不归它管" in logs())
    sql("update node set alias_of=1 where id=2"); flow(other, it); check("换机并行期的旧机可以代报", used() - b == 1500); sql("update node set alias_of=0 where id=2")
    raw = urllib.request.Request(BE + "/flow/upload?secret=" + secret, json.dumps(dict(it, i="plain")).encode())
    try: code = urllib.request.urlopen(raw).status
    except urllib.error.HTTPError as e: code = e.code
    check("没加密的上报不收", code == 400 and used() - b == 1500, code)
    flow(secret, dict(it, i="x", s=2)); flow(secret, dict(it, i="x", s=1)); flow(secret, dict(it, i="x", s=2)); check("旧编号和重复编号不入账", used() - b == 3000)
    flow(secret, dict(it, i="neg", u=-5000)); flow(secret, dict(it, i="old", n="999_%d_%d_tcp" % (uid, gid))); check("负数不收，已删转发的剩余流量记给用户", used() - b == 4500, used() - b)

    print("== 连接数上限")
    g = dict(id=gid, flow=100, num=9, flowResetTime=1, expTime=exp, status=1, speedId=lid)
    r = post("/tunnel/user/update", dict(g, connLimit=3), A); time.sleep(1); cs = [connect(17340) for _ in range(3)]; ok = all(ask(c, b"W") for c in cs); c = connect(17340)
    try: c.sendall(b"W"); over = c.recv(9)
    except OSError: over = b""
    check("第 4 个连接被拒，前 3 个正常", r["code"] == 0 and ok and over == b"", (r["msg"], over)); [c.close() for c in cs]
    post("/tunnel/user/update", g, A); check("不带这个字段的更新（管理台）不会清掉它", speed_row() == "%d\t3" % lid, speed_row())
    post("/tunnel/user/update", dict(g, connLimit=0), A); time.sleep(1); cs = [connect(17340) for _ in range(6)]; check("取消后不限，仍限速", all(ask(c, b"W") for c in cs) and speed(17340) < 130); [c.close() for c in cs]

    print("== 暂停中编辑、批量操作")
    r = edit(f3, name="f3b", remoteAddr="8.8.4.5:9900"); check("暂停中的转发能编辑，仍是暂停", r["code"] == 0 and st(f3) == "0" and not is_open(17342) and services(f3)["tcp"]["forwarder"]["nodes"][0]["addr"] == "8.8.4.5:9900", r["msg"])
    r = post("/forward/batch", dict(action="resume", ids=[f1, f2, f3, 9999]), T); check("批量恢复，单条失败不影响其他", r["data"]["done"] == 3 and r["data"]["failed"] == [{"id": 9999, "msg": "转发不存在"}] and is_open(17341) and is_open(17342), r["data"])
    r = post("/forward/batch", dict(action="pause", ids=[f2, f3]), T); check("批量暂停", r["data"]["done"] == 2 and not is_open(17341) and not is_open(17342))
    own = num("select id from forward where user_id=1 order by id limit 1"); r = post("/forward/batch", dict(action="delete", ids=[own]), T); check("不能批量操作别人的", r["data"]["done"] == 0 and num("select count(*) from forward where id=%d" % own) == 1)
    old = connect(17340); ask(old, b"W"); r = post("/tunnel/create", dict(name="t2", inNodeId=1, type=1, flow=2, trafficRatio=1.5), A)
    r = post("/forward/batch", dict(action="move", ids=[f1], tunnelId=2), T); check("没有权限的隧道换不过去", r["data"]["failed"] and is_open(17340) and row(f1)["tunnelId"] == 1, r["data"])
    post("/tunnel/user/assign", dict(userId=uid, tunnelId=2, flow=100, num=9, expTime=exp, flowResetTime=1), A); r = post("/forward/batch", dict(action="move", ids=[f1], tunnelId=2), T)
    check("批量换隧道，端口不变", r["data"]["done"] == 1 and row(f1)["tunnelId"] == 2 and row(f1)["inPort"] == 17340 and ask(connect(17340), b"W") == b"A" and limiters(f1) == [None, None], r["data"])
    time.sleep(12); b = used(); s = connect(17340); echo(s, 1000000); s.close(); time.sleep(12); check("倍率 1.5、双向计费", used() - b == 6000000, used() - b)
    r = post("/forward/batch", dict(action="move", ids=[f1], tunnelId=1), T); check("换回来，限速也回来", r["data"]["done"] == 1 and limiters(f1) == [str(lid)] * 2, limiters(f1))

    print("== 节点离线时")
    stop_gost(); until(lambda: sql("select status from node where id=1") == "0"); r1 = post("/forward/pause", {"id": f1}, T); r2 = post("/forward/delete", {"id": f2}, T); r3 = edit(f3, remoteAddr="8.8.4.4:9900")
    check("暂停和删除先记下，编辑被拒且数据不变", r1["code"] == 0 and "上线后" in r1["data"] and r2["code"] == 0 and r3["code"] != 0 and row(f3)["remoteAddr"] == "8.8.4.5:9900", (r1, r3["msg"]))
    n = len(logs()); start_gost(); ok = until(lambda: acts(logs()[n:]) and reported(logs()[n:]), 30); check("上线后补上", ok and not is_open(17340) and not services(f2), acts(logs()[n:]))
    post("/forward/resume", {"id": f1}, T); check("恢复", is_open(17340))

    print("== 隧道转发（两台节点）")
    sh("docker run -d --init --name e2e-node2 --network %s --cap-add NET_ADMIN flux-e2e-node" % NET); N2 = ip("e2e-node2"); sh("docker exec e2e-node2 ip addr add 8.8.4.4/32 dev lo; docker exec e2e-node2 ip addr add 8.8.4.5/32 dev lo; docker exec -d e2e-node2 python3 /echo.py")
    sh("docker cp %s e2e-node2:/etc/gost/gost" % GOST); sh("docker exec -i e2e-node2 sh -c 'cat > config.json; echo 0011223344556688 > device.id; echo {} > gost.json'", json.dumps(dict(addr=BE[7:], secret=other)))
    post("/node/update", dict(id=2, name="n2", ip=N2, serverIp=N2, portSta=18000, portEnd=18099), A); sh("docker exec -d e2e-node2 sh -c './gost >>/gost.log 2>&1'"); until(lambda: sql("select status from node where id=2") == "1")
    r = post("/tunnel/create", dict(name="t3", inNodeId=1, outNodeId=2, type=2, protocol="tls", flow=1), A); x = post("/forward/create", dict(name="chain", tunnelId=3, remoteAddr="8.8.4.4:9900", inPort=17360), A); c = num("select id from forward where name='chain'")
    u = socket.socket(socket.AF_INET, socket.SOCK_DGRAM); u.settimeout(1); check("TCP、UDP 都通", r["code"] == 0 and x["code"] == 0 and ask(connect(17360), b"W") == b"A" and ask_udp(u, 17360) == b"A", (r["msg"], x["msg"]))
    p1 = post("/forward/pause", {"id": c}, A); shut = not is_open(17360); p2 = post("/forward/resume", {"id": c}, A); check("暂停、恢复", p1["code"] == p2["code"] == 0 and shut and ask(connect(17360), b"W") == b"A", (p1, p2))
    sh("docker exec e2e-node2 sh -c 'pkill -x gost; sleep 1; echo {} > gost.json'"); n = len(logs()); sh("docker exec -d e2e-node2 sh -c './gost >>/gost.log 2>&1'"); until(lambda: "节点 2 共" in logs()[n:], 30); check("出口节点配置丢了自动补", ask(connect(17360), b"W") == b"A")
    d = post("/forward/diagnose", {"forwardId": c}, A)["data"]["results"]; check("诊断", [x["success"] for x in d] == [True, True], d)
    r = post("/forward/delete", {"id": c}, A); check("删除后两边都干净", r["code"] == 0 and not is_open(17360) and not services(c) and not node_config().get("chains"))

    print("== 其他")
    json.dump(dict(pin=dict(title="P", text="常驻", rev=2), temps=[dict(id="a", title="T", text="x", start=1, end=0, rev=1), dict(id="b", title="未发布", text="x", start=int(time.time()) + 9999, end=0, rev=1), dict(id="c", title="过期", text="x", start=1, end=2, rev=1)]), open(DATA + "/notice.json", "w")); os.chmod(DATA + "/notice.json", 0o644)
    d = post("/notice", {}, T)["data"]; check("公告只给登录用户，没到时间的不给", post("/notice", {})["code"] == 401 and [t["title"] for t in d["temps"]] == ["T"] and d["pin"]["rev"] == 2)
    post("/config/update", dict(app_name="面板", ip="panel.example.com:6365"), A); check("面板地址不给租客和未登录的人看", post("/config/list", {}, T)["data"] == {"app_name": "面板"} and post("/config/get", dict(name="ip"))["code"] != 0 and post("/config/get", dict(name="app_name"))["data"]["value"] == "面板")
    r = post("/user/updatePassword", dict(newUsername="hacker", currentPassword="new-pw-1", newPassword="zzzzzz", confirmPassword="zzzzzz"), T); check("租客改不了用户名", r["code"] != 0 and sql("select user from user where id=%d" % uid) == "tenant", r["msg"])
    r = post("/user/delete", {"id": 1}, A); check("管理员账号删不掉", r["code"] != 0, r["msg"])


def main():
    global NODE
    login = lambda u, p: post("/user/login", dict(username=u, password=p))
    start_backend()
    first = re.search(r"管理员 admin，密码 (\w+)", logs()); check("第一次启动建好管理员", first and login("admin", first[1])["code"] == 0)
    sql("update user set pwd='%s'" % hashlib.md5(b"admin-pw").hexdigest()); admin = login("admin", "admin-pw")["data"]["token"]
    sh("docker run -d --init --name e2e-node --network %s --network-alias inner.example.com --cap-add NET_ADMIN flux-e2e-node" % NET); NODE = ip("e2e-node")
    sh("docker exec e2e-node ip addr add 8.8.4.4/32 dev lo; docker exec e2e-node ip addr add 8.8.4.5/32 dev lo; docker exec -d e2e-node python3 /echo.py")
    sh("docker cp %s e2e-node:/etc/gost/gost" % GOST)
    post("/node/create", dict(name="n1", ip=NODE, serverIp=NODE, portSta=17300, portEnd=17399), admin)
    sh("docker exec -i e2e-node sh -c 'cat > config.json; echo 0011223344556677 > device.id; echo {} > gost.json'",
       json.dumps(dict(addr=BE[7:], secret=sql("select secret from node where id=1"))))
    start_gost(); check("节点上线", until(lambda: sql("select status from node where id=1") == "1"), sql("select version from node where id=1"))
    post("/tunnel/create", dict(name="t1", inNodeId=1, type=1, flow=1, trafficRatio=1), admin)
    exp = int(time.time() * 1000) + 30 * 86400000
    post("/user/create", dict(user="tenant", pwd="tenant-pw", flow=100, num=9, flowResetTime=1, expTime=exp, status=1), admin); uid = num("select id from user where user='tenant'")
    post("/speed-limit/create", dict(name="lim", speed=80, tunnelId=1, tunnelName="t1", status=1), admin); lid = num("select id from speed_limit")
    r = post("/tunnel/user/assign", dict(userId=uid, tunnelId=1, flow=100, num=9, expTime=exp, flowResetTime=1, speedId=lid), admin); check("建号、限速、授权", r["code"] == 0, r["msg"])
    T = token(uid, 1, "tenant")
    def create(name, port, addr="8.8.4.4:9900", tok=None):
        r = post("/forward/create", dict(name=name, tunnelId=1, remoteAddr=addr, strategy="fifo", inPort=port), tok or T)
        return num("select id from forward where name='%s'" % name) if r["code"] == 0 else r
    f1 = create("f1", 17340); check("租客建转发", isinstance(f1, int), f1)
    edit = lambda tok=None, fid=None, **k: post("/forward/update", {**dict(id=fid or f1, userId=uid, name="f1", tunnelId=1, remoteAddr="8.8.4.4:9900", strategy="fifo", inPort=17340), **k}, tok or T)
    status = lambda fid: sql("select status from forward where id=%d" % fid)
    booked = lambda: num("select in_flow+out_flow from user where id=%d" % uid)
    limited = lambda v: v < 130 and all(limiters(f1))

    print("== 限速与归属")
    v = speed(17340); check("限速生效（规则 80 Mbps）", limited(v), "%.0f Mbps" % v)
    r = edit(name="f1-x"); v = speed(17340); check("租客编辑后仍限速", r["code"] == 0 and limited(v), "%.0f Mbps %s" % (v, r["msg"]))
    r = edit(admin); v = speed(17340); check("管理员编辑后仍限速", r["code"] == 0 and limited(v), "%.0f Mbps" % v)
    edit(userId=1); check("改不了归属", sql("select user_id from forward where id=%d" % f1) == str(uid))
    check("节点状态只给管理员", not ws(T) and ws(admin))

    print("== 流量计费")
    until(lambda: booked() > 0, 15); time.sleep(12); b0 = booked()
    s = connect(17340); lock = threading.Thread(target=hold_user_row, args=(uid, 8)); lock.start()
    sent = 0
    for _ in range(18): sent += echo(s, MIB); time.sleep(0.8)
    s.close(); lock.join(); time.sleep(25); b1 = booked()
    check("面板回复超时，流量不重不漏", b1 - b0 == sent, "实际 %.1f MiB，入账 %.1f MiB，重发被忽略 %d 次" % (sent / MIB, (b1 - b0) / MIB, logs().count("重发了已入账的流量")))
    s = connect(17340); echo(s, 300000); sh("docker pause e2e-backend"); echo(s, 200000)
    time.sleep(8); sh("docker unpause e2e-backend"); s.close(); time.sleep(20)
    check("面板短暂失联，流量不重不漏", booked() - b1 == 1000000, "差 %d 字节" % (booked() - b1 - 1000000))

    print("== 换目标")
    old = connect(17340); a = ask(old, b"W"); u = socket.socket(socket.AF_INET, socket.SOCK_DGRAM); u.settimeout(1); ua = ask_udp(u, 17340)
    r = edit(remoteAddr="8.8.4.5:9900"); new = connect(17340)
    check("新连接走新目标，老连接不断", r["code"] == 0 and a == b"A" and ask(new, b"W") == b"B" and ask(old, b"W") == b"A", r["msg"])
    check("UDP 立即走新目标", ua == b"A" and ask_udp(u, 17340) == b"B")
    old.close(); new.close(); v = speed(17340); check("换目标后仍限速", limited(v), "%.0f Mbps" % v); edit()

    print("== 到期与暂停")
    def expire(ms): sql("update user set exp_time=%d,status=1 where id=%d; update user_tunnel set exp_time=%d,status=1 where user_id=%d;" % (ms, uid, ms, uid))
    f2 = create("f2", 17341); check("第二条转发", is_open(17341), f2)
    t = cut_after(connect(17340), lambda: expire(int(time.time() * 1000) - 1000)); check("到期后老连接被切断", t is not None, "%.1f 秒" % (t or -1))
    check("没有流量的那条也一起关掉", until(lambda: not is_open(17341), 10) and not is_open(17340) and status(f1) == status(f2) == "0")
    n = commands("PauseService"); time.sleep(12); check("不重复下发暂停", commands("PauseService") == n)
    check("到期后编辑不能恢复", edit()["code"] != 0 and not is_open(17340))
    stop_gost(); start_gost(); until(lambda: sql("select status from node where id=1") == "1")
    seen = [is_open(17340) for _ in range(30) if not time.sleep(0.5)]; check("节点重启后已暂停的端口不会打开", not any(seen), "%d/30 次探测为开" % sum(seen))
    expire(exp); rs = [post("/forward/resume", {"id": i}, admin) for i in (f1, f2)]; v = speed(17340); check("续期后恢复，仍限速", all(r["code"] == 0 for r in rs) and is_open(17341) and limited(v), "%.0f Mbps" % v)
    sql("update user set in_flow=%d where id=%d" % (200 << 30, uid)); check("超额后编辑被拒", edit()["code"] != 0); sql("update user set in_flow=0 where id=%d" % uid)

    print("== 对账")
    f3 = create("f3", 17342); post("/forward/pause", {"id": f3}, T); sql("update forward set updated_time=0")
    good = node_config(); shape = lambda c: sorted((s["name"], s["addr"], s.get("limiter"), json.dumps(s["forwarder"]), bool((s.get("metadata") or {}).get("paused"))) for s in c["services"])
    def broken(name, change, dry=False):
        stop_gost(); c = json.loads(json.dumps(good)); change(c); write_config(c); n = len(logs()); start_gost()
        ok = until(lambda: "对账：" in logs()[n:] and shape(node_config()) == shape(good) and (node_config().get("limiters") or [{}])[0].get("limits") == good["limiters"][0]["limits"], 30)
        time.sleep(1)
        check(name, ok and is_open(17340) and is_open(17341) and not is_open(17342), acts(logs()[n:]))
    broken("配置全丢，自动补齐", lambda c: c.clear())
    broken("丢限速、限速值不对，自动更正", lambda c: ([s.pop("limiter", None) for s in c["services"]], c["limiters"][0].update(limits=["$ 1.0MB 1.0MB"])))
    broken("目标和端口不对，自动更正", lambda c: [s.update(addr=s["addr"].replace("17340", "17349")) or s["forwarder"]["nodes"][0].update(addr="8.8.4.5:9900") for s in c["services"] if s["name"].startswith("%d_" % f1)])
    broken("该停的在跑、该跑的停着，自动纠正", lambda c: [s.__setitem__("metadata", None if (s.get("metadata") or {}).get("paused") else {"paused": True}) for s in c["services"]])
    v = speed(17340); check("补齐后仍限速", limited(v), "%.0f Mbps" % v)
    n = len(logs()); stop_gost(); start_gost(); time.sleep(16); check("状态一致时没有动作", not acts(logs()[n:]) and reported(logs()[n:]), acts(logs()[n:]))
    n = len(logs()); sh("docker restart e2e-backend"); check("面板重启后节点会重连并上报", until(lambda: reported(logs()[n:]), 60))
    sql("update forward set status=0,updated_time=0 where id=%d" % f2); n = len(logs()); sh("docker restart e2e-backend"); check("断线期间改的状态，重连后补上", until(lambda: not is_open(17341), 60), acts(logs()[n:]))

    A2 = token(1, 0, "admin"); x = create("own", 17352, tok=A2); post("/tunnel/user/assign", dict(userId=1, tunnelId=1, flow=100, num=9, expTime=exp, flowResetTime=1, speedId=lid), A2)
    sql("update forward set updated_time=0"); n = len(logs()); stop_gost(); start_gost(); time.sleep(16)
    check("先建转发后给权限，不重复创建也不加限速", not acts(logs()[n:]) and list(services(x)) == ["tcp", "udp"] and limiters(x) == [None, None], acts(logs()[n:]))
    r = post("/forward/update", dict(id=x, userId=1, name="own2", tunnelId=1, remoteAddr="8.8.4.5:9900", strategy="fifo", inPort=17352), A2); check("这种转发可以编辑", r["code"] == 0 and ask(connect(17352), b"W") == b"B", r["msg"])

    print("== 转发目标")
    T = token(uid, 1, "tenant"); passed = []
    for a in ("127.0.0.1:28443", "127.1:22", "2130706433:22", "0.0.0.0:22", ":22", "localhost:22", "node:22", "a.localhost:22", "10.0.0.1:80", "172.16.5.5:80", "192.168.1.1:80", "100.64.1.1:80", "169.254.169.254:80",
              "[::1]:22", "[::ffff:127.0.0.1]:22", "[fd00::1]:80", "[fe80::1]:80", "::1:22", "inner.example.com:3306", "8.8.8.8:53,127.0.0.1:22", "8.8.8.8:0", "8.8.8.8:99999", "8.8.8.8", "x.0x7f:80"):
        if isinstance(x := create("t", 17350, a), int): passed.append(a); post("/forward/delete", {"id": x}, T)
    check("24 种本机、内网、变形写法全部拒绝", not passed, passed)
    for a in ("8.8.8.8:53", "[2001:4860:4860::8888]:443", "no-such-name.example.com:443", "1.1.1.1:80,8.8.8.8:80"):
        x = create("t", 17350, a); check("放行 " + a, isinstance(x, int), "" if isinstance(x, int) else x); isinstance(x, int) and post("/forward/delete", {"id": x}, T)
    x = create("adm", 17351, "127.0.0.1:28443", A2); check("管理员不受限", isinstance(x, int)); isinstance(x, int) and post("/forward/delete", {"id": x}, A2)
    check("编辑成内网被拒", edit(remoteAddr="127.0.0.1:22")["code"] != 0)

    print("== 登录与令牌")
    d = login("tenant", "tenant-pw"); tok = d["data"]["token"]; c = json.loads(base64.urlsafe_b64decode(tok.split(".")[1] + "==")); gone = lambda t: post("/user/package", {}, t)["code"] == 401
    check("令牌 7 天，旧 md5 登录后自动升级", c["exp"] - c["iat"] == 7 * 86400 and sql("select substr(pwd,1,3) from user where id=1") == "p2$")
    check("错误密码、缺 pv、冒充角色都无效", login("tenant", "x")["code"] != 0 and gone(token(uid, 1, "tenant", pv=False)) and gone(token(uid, 0, "tenant")) and not gone(tok))
    r = post("/user/updatePassword", dict(newUsername="tenant", currentPassword="tenant-pw", newPassword="new-pw-1", confirmPassword="new-pw-1"), tok)
    check("改密后旧令牌立即失效", r["code"] == 0 and gone(tok) and login("tenant", "new-pw-1")["code"] == 0, r["msg"])
    more(uid, lid, exp, A2, f1, f2, f3, create, speed_row=lambda: sql("select speed_id,conn_limit from user_tunnel where user_id=%d" % uid))

    T = token(uid, 1, "tenant"); r = post("/forward/delete", {"id": f1}, T); check("删除转发", r["code"] == 0 and not is_open(17340) and not services(f1), r["msg"])
    z = sh("docker exec e2e-node ps -eo stat= | grep -c ^Z", ok=False); check("节点上没有僵尸进程", z == "0", z)
    err = [l for l in logs().split("\n") if re.search(r"panic|DATA RACE|出错|失败", l)]; check("后端没有异常", not err, err[:3])
    p = sh("docker exec e2e-node grep -ciE 'panic|fatal error|DATA RACE' /gost.log", ok=False); check("节点没有崩溃", p == "0", p)


clean(); sh("docker build -q -t flux-e2e-node " + HERE); sh("docker network create --internal --subnet 172.31.250.0/24 " + NET)
try:
    check_live() if LIVE else main()
except Exception:
    print(sh("docker logs --tail 15 e2e-backend 2>&1; docker exec e2e-node tail -8 /gost.log", ok=False)[-3000:]); raise
finally:
    if "--keep" not in sys.argv: clean(); shutil.rmtree(DATA, ignore_errors=True)
print("结果：%d 项不符" % len(bad), bad); sys.exit(bool(bad))
