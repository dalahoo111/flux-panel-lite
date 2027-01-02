#!/bin/bash
# flux-panel-lite 节点程序。需要 root、systemd、curl。
#   安装：bash install.sh -a <面板地址:端口> -s <节点密钥>     面板「节点 → 安装」里有现成的命令
#   升级：bash install.sh                                    保留配置和转发，新程序起不来会自动换回；上游 flux-panel 的节点也可以这样换过来
#   卸载：bash install.sh --uninstall
# 环境变量：VERSION=v2.0.2 装指定版本；GH_PROXY=https://代理/ 下载 GitHub 慢时加在网址前面
set -euo pipefail
REPO=https://github.com/dalahoo111/flux-panel-lite
DIR=/etc/gost; UNIT=/etc/systemd/system/gost.service
die() { echo "❌ $*" >&2; exit 1; }

[ "$(id -u)" = 0 ] || die "需要 root"
command -v systemctl >/dev/null || die "只支持 systemd"

if [ "${1:-}" = --uninstall ]; then
  read -rp "删除节点程序和它的全部转发配置？(y/N) " a; [ "$a" = y ] || exit 0
  systemctl disable --now gost 2>/dev/null || true; rm -rf "$DIR" "$UNIT"; systemctl daemon-reload; echo "✅ 已卸载"; exit 0
fi

ADDR=; SECRET=
while getopts a:s: o; do case $o in a) ADDR=$OPTARG;; s) SECRET=$OPTARG;; *) exit 2;; esac; done
if [ -n "$ADDR$SECRET" ]; then
  [[ $ADDR =~ ^[][A-Za-z0-9.:_-]+$ && $SECRET =~ ^[A-Za-z0-9_-]+$ ]] || die "-a 或 -s 缺失或格式不对"
else
  [ -s $DIR/config.json ] || die "还没装过。安装要带 -a 和 -s，命令见面板「节点 → 安装」"
fi
case $(uname -m) in x86_64) A=amd64;; aarch64) A=arm64;; *) die "没有 $(uname -m) 的程序，请自行编译 go-gost/";; esac
command -v ss >/dev/null || echo "⚠️ 没有 ss 命令：到期的连接断不掉。请装 iproute2（Alpine 是 iproute2-ss）"

if [ -n "${VERSION:-}" ]; then BASE=$REPO/releases/download/$VERSION; else BASE=$REPO/releases/latest/download; fi
BASE=${BASE_URL:-${GH_PROXY:-}$BASE}
T=$(mktemp -d); trap 'rm -rf "$T"' EXIT
echo "下载 $BASE/gost-linux-$A"
curl -fL --retry 3 --connect-timeout 15 -o "$T/gost-linux-$A" "$BASE/gost-linux-$A"
curl -fsSL --retry 3 --connect-timeout 15 -o "$T/SHA256SUMS" "$BASE/SHA256SUMS"
(cd "$T" && grep " gost-linux-$A\$" SHA256SUMS | sha256sum -c --quiet -) || die "校验不通过，没有改动"

mkdir -p $DIR; chmod 700 $DIR; umask 077
[ -s $DIR/gost.json ] || echo '{}' > $DIR/gost.json
[ -z "$ADDR" ] || printf '{"addr": "%s", "secret": "%s"}\n' "$ADDR" "$SECRET" > $DIR/config.json
[ -e $UNIT ] || { umask 022; cat > $UNIT <<'EOF'
[Unit]
Description=flux-panel node
After=network-online.target
Wants=network-online.target

[Service]
WorkingDirectory=/etc/gost
ExecStart=/etc/gost/gost
Restart=on-failure
RestartSec=3
LimitNOFILE=1048576

[Install]
WantedBy=multi-user.target
EOF
}
[ ! -e $DIR/gost ] || cp -p $DIR/gost $DIR/gost.old
install -m 755 "$T/gost-linux-$A" $DIR/gost.new; mv -f $DIR/gost.new $DIR/gost
systemctl daemon-reload; systemctl enable -q gost; systemctl restart gost; sleep 3
if ! systemctl is-active -q gost; then
  journalctl -u gost -n 15 --no-pager || true
  [ -e $DIR/gost.old ] || die "没有启动起来，原因见上面的日志"
  mv -f $DIR/gost.old $DIR/gost; systemctl restart gost; die "新程序没有启动起来，已换回旧的"
fi
rm -f $DIR/gost.old
echo "✅ 节点程序已在运行，面板的节点页应显示在线。日志：journalctl -u gost -f"
