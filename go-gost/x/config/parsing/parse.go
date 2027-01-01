package parsing

const (
	MDKeyProxyProtocol = "proxyProtocol"
	MDKeyInterface     = "interface"
	MDKeySoMark        = "so_mark"
	MDKeyHash          = "hash"
	MDKeyPreUp         = "preUp"
	MDKeyPreDown       = "preDown"
	MDKeyPostUp        = "postUp"
	MDKeyPostDown      = "postDown"
	MDKeyIgnoreChain   = "ignoreChain"
	MDKeyEnableStats   = "enableStats"

	MDKeyRecorderDirection       = "direction"
	MDKeyRecorderTimestampFormat = "timeStampFormat"
	MDKeyRecorderHexdump         = "hexdump"
	MDKeyRecorderHTTPBody        = "http.body"
	MDKeyRecorderHTTPMaxBodySize = "http.maxBodySize"

	MDKeyLimiterRefreshInterval = "limiter.refreshInterval"
	MDKeyLimiterCleanupInterval = "limiter.cleanupInterval"
	MDKeyLimiterScope           = "limiter.scope"

	MDKeyObserverResetTraffic = "observer.resetTraffic"
	MDKeyObserverPeriod       = "observer.period"

	MDKeyNetns    = "netns"
	MDKeyNetnsOut = "netns.out"

	MDKeyDialTimeout = "dialTimeout"

	// 这个服务同时最多多少个连接，0 或没有表示不限。TCP 和 UDP 服务各算各的
	MDKeyConnLimit = "connLimit"
)
