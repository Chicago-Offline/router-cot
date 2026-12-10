#!/bin/sh
# SPDX-License-Identifier: MIT
#
# Install router-cot on an OpenWrt router over ssh, without a buildroot.
#
# Cross-compiles the binary on this machine and pushes the same files the
# OpenWrt package would install. Use this for bench work; use
# packaging/openwrt/Makefile for anything that ships.
#
# Usage:
#   scripts/install.sh [-H host] [-s] [-n]
#
#   -H host   ssh destination, default root@192.168.8.1
#   -s        start the service after installing (implies enabling it)
#   -n        dry run: print what would happen, change nothing
#
#   SSH_OPTS  extra ssh/scp options, e.g. SSH_OPTS="-J jumphost"
#
# Never overwrites an existing /etc/config/router-cot, and never touches
# firewall, wireless, dhcp or mesh configuration.

set -eu

HOST="root@192.168.8.1"
START=0
DRY=0

while getopts "H:snh" opt; do
	case "$opt" in
	H) HOST="$OPTARG" ;;
	s) START=1 ;;
	n) DRY=1 ;;
	h) sed -n "2,24p" "$0"; exit 0 ;;
	*) echo "try -h" >&2; exit 2 ;;
	esac
done

SSH_OPTS="${SSH_OPTS:-}"
REPO="$(unset CDPATH; cd -- "$(dirname -- "$0")/.." && pwd)"

say() { printf "%s\n" "$*" >&2; }
die() { printf "error: %s\n" "$*" >&2; exit 1; }

# shellcheck disable=SC2086
rsh() { ssh $SSH_OPTS -o BatchMode=yes -o ConnectTimeout=10 "$HOST" "$@"; }

command -v go >/dev/null 2>&1 || die "go is not installed"

say "==> probing $HOST"
ARCH="$(rsh "uname -m" 2>/dev/null)" || die "cannot ssh to $HOST"
REL="$(rsh ". /etc/openwrt_release 2>/dev/null && echo \"\$DISTRIB_RELEASE\"" 2>/dev/null || true)"
[ -n "$REL" ] || die "$HOST does not look like OpenWrt (no /etc/openwrt_release)"
say "    OpenWrt $REL on $ARCH"

# Map uname -m to a Go target. Softfloat on mips because OpenWrt mips
# targets have no FPU and a hardfloat binary dies on the first float.
GOARM=""
GOMIPS=""
case "$ARCH" in
aarch64)        GOARCH=arm64 ;;
armv7l|armv7)   GOARCH=arm; GOARM=7 ;;
armv6l)         GOARCH=arm; GOARM=6 ;;
x86_64)         GOARCH=amd64 ;;
i386|i686)      GOARCH=386 ;;
mips)           GOARCH=mips; GOMIPS=softfloat ;;
mipsel)         GOARCH=mipsle; GOMIPS=softfloat ;;
*)              die "unsupported architecture: $ARCH" ;;
esac

VER="$(git -C "$REPO" describe --tags --always --dirty 2>/dev/null || echo 0.1.0-dev)"
OUT="$(mktemp -d)"
trap 'rm -rf "$OUT"' EXIT

say "==> building router-cot $VER for linux/$GOARCH"
if [ "$DRY" = 1 ]; then
	say "    [dry run] would build and install to $HOST"
	exit 0
fi

(
	cd "$REPO"
	CGO_ENABLED=0 GOOS=linux GOARCH="$GOARCH" GOARM="$GOARM" GOMIPS="$GOMIPS" \
		go build -trimpath -ldflags "-s -w -X main.version=$VER" \
		-o "$OUT/router-cot" ./cmd/router-cot
)

# Routers are short on space and scp is slow over wifi; gzip the binary and
# unpack it on the far side.
gzip -9 -c "$OUT/router-cot" > "$OUT/router-cot.gz"
say "    $(wc -c < "$OUT/router-cot.gz" | tr -d " ") bytes compressed"

say "==> stopping any running service"
rsh "[ -x /etc/init.d/router-cot ] && /etc/init.d/router-cot stop 2>/dev/null; exit 0"

say "==> installing"
# Binary first, then the init script, then the config. Config last and only
# if absent: an operator who already tuned it must not lose it to an upgrade.
rsh "cat > /tmp/router-cot.gz" < "$OUT/router-cot.gz"
rsh "gunzip -f /tmp/router-cot.gz && mv /tmp/router-cot /usr/bin/router-cot && chmod 0755 /usr/bin/router-cot"

rsh "cat > /etc/init.d/router-cot && chmod 0755 /etc/init.d/router-cot" \
	< "$REPO/packaging/openwrt/files/router-cot.init"

rsh "mkdir -p /lib/upgrade/keep.d && cat > /lib/upgrade/keep.d/router-cot" \
	< "$REPO/packaging/openwrt/files/router-cot.keep"

rsh "mkdir -p /etc/router-cot"

if rsh "[ -f /etc/config/router-cot ]"; then
	say "    kept existing /etc/config/router-cot"
else
	rsh "cat > /etc/config/router-cot" < "$REPO/packaging/openwrt/files/router-cot.config"
	say "    wrote /etc/config/router-cot (service is disabled by default)"
fi

# LuCI app, only where LuCI exists. Installing the view on a router without
# LuCI would be harmless but misleading.
LUCI="$REPO/packaging/luci-app-router-cot"
if rsh "[ -d /www/luci-static/resources/view ]"; then
	say "==> installing LuCI app"
	rsh "mkdir -p /www/luci-static/resources/view/router-cot /usr/share/luci/menu.d /usr/share/rpcd/acl.d /usr/libexec/rpcd"
	rsh "cat > /www/luci-static/resources/view/router-cot/settings.js" \
		< "$LUCI/htdocs/luci-static/resources/view/router-cot/settings.js"
	rsh "cat > /usr/share/luci/menu.d/luci-app-router-cot.json" \
		< "$LUCI/root/usr/share/luci/menu.d/luci-app-router-cot.json"
	rsh "cat > /usr/share/rpcd/acl.d/luci-app-router-cot.json" \
		< "$LUCI/root/usr/share/rpcd/acl.d/luci-app-router-cot.json"
	rsh "cat > /usr/libexec/rpcd/router-cot-gps && chmod 0755 /usr/libexec/rpcd/router-cot-gps" \
		< "$LUCI/root/usr/libexec/rpcd/router-cot-gps"
	# LuCI caches the menu and rpcd caches the ACLs; neither notices a new
	# file on its own.
	rsh "rm -f /tmp/luci-indexcache* /tmp/luci-modulecache/* 2>/dev/null; /etc/init.d/rpcd reload >/dev/null 2>&1; exit 0"
	say "    Services -> Router CoT"
else
	say "    no LuCI on target, skipped the web UI"
fi

say "==> installed $(rsh "/usr/bin/router-cot version" 2>/dev/null || echo "?")"

if [ "$START" = 1 ]; then
	say "==> enabling and starting"
	rsh "uci -q set router-cot.main.enabled=1 && uci commit router-cot"
	rsh "/etc/init.d/router-cot enable && /etc/init.d/router-cot restart"
	sleep 3
	rsh "logread -e router-cot | tail -15" || true
else
	cat >&2 <<EOF

Not started. The service publishes this router's physical position, so that
is a deliberate step:

  ssh $HOST
  vi /etc/config/router-cot        # set enabled 1, check the interface
  /etc/init.d/router-cot enable
  /etc/init.d/router-cot start
  logread -f -e router-cot

Or re-run this script with -s.
EOF
fi
