package wrapper

import (
	"net"

	limiter "github.com/go-gost/core/limiter/conn"
)

type listener struct {
	net.Listener
	limiter limiter.ConnLimiter
}

func WrapListener(limiter limiter.ConnLimiter, ln net.Listener) net.Listener {
	if limiter == nil {
		return ln
	}

	return &listener{
		limiter:  limiter,
		Listener: ln,
	}
}

func (ln *listener) Accept() (net.Conn, error) {
	for {
		c, err := ln.Listener.Accept()
		if err != nil {
			return nil, err
		}

		host, _, _ := net.SplitHostPort(c.RemoteAddr().String())
		lim := ln.limiter.Limiter(host)
		if lim == nil {
			return c, nil
		}
		if lim.Allow(1) {
			return WrapConn(lim, c), nil
		}
		// 超限的直接关掉、等下一个。交给上层的话，它还会替这个已关闭的连接去连一次目标
		c.Close()
	}
}
