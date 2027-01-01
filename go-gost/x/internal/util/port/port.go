package port

import (
	"fmt"
	"net"
	"os/exec"
)

// ForceClosePortConnections 断开本机某个端口上已建立的 TCP 连接，暂停转发时用。失败只记日志。
// 用 ss -K 让内核直接断开。原来用的 tcpkill 靠抓包，空闲连接断不掉，进程也没人回收，会越积越多。
func ForceClosePortConnections(addr string) error {
	_, port, err := net.SplitHostPort(addr)
	if err != nil || port == "" || port == "0" {
		return nil
	}
	if out, err := exec.Command("ss", "-K", "state", "established", "sport = :"+port).CombinedOutput(); err != nil {
		fmt.Printf("⚠️ 断开端口 %s 的连接失败: %v %s\n", port, err, out)
	}
	return nil
}
