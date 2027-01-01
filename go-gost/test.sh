#!/bin/sh
# 节点端测试。x/service 一加载就读当前目录的 config.json，读不到直接退出，所以测试程序要放到有假配置的临时目录里跑。
# 用法：./test.sh        （需要 Go 1.23 和 gcc；或 docker run -v 仓库:/src -w /src/go-gost golang:1.23.4 ./test.sh）
if [ "$1" = --exec ]; then
  shift; d=$(mktemp -d); echo '{"addr":"127.0.0.1:1","secret":"test"}' > "$d/config.json"
  cd "$d" && exec "$@"
fi
cd "$(dirname "$0")" && exec go test -race -count=1 -exec "$PWD/test.sh --exec" github.com/go-gost/x/service github.com/go-gost/x/socket
