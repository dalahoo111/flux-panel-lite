# 测试用的落地：8.8.4.4 报 A，8.8.4.5 报 B。TCP 收到 D 回 40 MiB，收到 W 报名字，其余原样回显；UDP 一律报名字
import socketserver, threading
def tcp(name):
    class H(socketserver.BaseRequestHandler):
        def handle(s):
            while d := s.request.recv(65536):
                s.request.sendall(b"z" * (40 << 20) if d[:1] == b"D" else name if d[:1] == b"W" else d)
    return H
def udp(name):
    class H(socketserver.BaseRequestHandler):
        def handle(s): s.request[1].sendto(name, s.client_address)
    return H
socketserver.ThreadingTCPServer.allow_reuse_address = True
for ip, name in (("8.8.4.4", b"A"), ("8.8.4.5", b"B")):
    for srv in (socketserver.ThreadingTCPServer((ip, 9900), tcp(name)), socketserver.ThreadingUDPServer((ip, 9900), udp(name))):
        srv.daemon_threads = True; threading.Thread(target=srv.serve_forever).start()
