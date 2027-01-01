package main

import (
	"context"
	"net"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// 不是公网地址但 netip 没有现成判断的网段
var nonPublic = func() (out []netip.Prefix) {
	for _, s := range strings.Fields("0.0.0.0/8 100.64.0.0/10 192.0.0.0/24 192.0.2.0/24 198.18.0.0/15 198.51.100.0/24 203.0.113.0/24 240.0.0.0/4 ::/80 64:ff9b::/16 2002::/16 fc00::/7") {
		out = append(out, netip.MustParsePrefix(s))
	}
	return
}()

func isPublic(a netip.Addr) bool {
	a = a.Unmap()
	if !a.IsGlobalUnicast() || a.IsPrivate() {
		return false
	}
	for _, p := range nonPublic {
		if p.Contains(a) {
			return false
		}
	}
	return true
}

// 没有点的是节点自己的主机名或 localhost；最后一段是数字的是 127.1、0x7f.1 这类变形 IP。
var localName = regexp.MustCompile(`(?i)^[^.]*$|\.(\d+|0x[0-9a-f]*|localhost|local|internal)$`)

// checkTarget：租客的转发目标只能是公网地址。域名只在保存时解析一次，解析不出来放行（动态域名很常见），
// 所以挡不住事后把域名改指到内网。
func checkTarget(remote string) error {
	for _, raw := range strings.Split(remote, ",") {
		a := strings.TrimSpace(raw)
		denied := fail("目标地址不能是本机或内网地址：%s", a)
		host, port, err := net.SplitHostPort(a)
		if err != nil {
			return fail("目标地址格式不正确，应为 地址:端口，IPv6 写成 [地址]:端口：%s", a)
		}
		if p, err := strconv.Atoi(port); err != nil || p < 1 || p > 65535 {
			return fail("目标端口不正确：%s", a)
		}
		if ip, err := netip.ParseAddr(host); err == nil {
			if !isPublic(ip.WithZone("")) {
				return denied
			}
			continue
		}
		if strings.ContainsAny(host, ": \t/@") || localName.MatchString(strings.TrimSuffix(host, ".")) {
			return denied
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		ips, _ := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		cancel()
		for _, ip := range ips {
			if !isPublic(ip) {
				return denied
			}
		}
	}
	return nil
}
