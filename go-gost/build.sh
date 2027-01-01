#!/bin/sh
# 编译节点程序到 仓库/bin/gost-linux-amd64（静态链接，不依赖系统库）。在 golang:1.23.4 里跑，用法同 test.sh
cd "$(dirname "$0")" && mkdir -p ../bin
CGO_ENABLED=0 GOOS=linux GOARCH="${GOARCH:-amd64}" exec go build -buildvcs=false -trimpath -ldflags '-s -w' -o "../bin/gost-linux-${GOARCH:-amd64}" .
