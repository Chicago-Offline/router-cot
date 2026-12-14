#!/bin/sh
# SPDX-License-Identifier: MIT
# Cross-build and install on a systemd Linux host over SSH. Does not start it.
# Usage: sh scripts/install-linux.sh -H user@host
set -eu

HOST=
while getopts "H:h" opt; do
	case "$opt" in
	H) HOST=$OPTARG ;;
	h) sed -n '2,4p' "$0"; exit 0 ;;
	*) exit 2 ;;
	esac
done
[ -n "$HOST" ] || { echo "error: specify -H user@host" >&2; exit 2; }

REPO="$(unset CDPATH; cd -- "$(dirname -- "$0")/.." && pwd)"
SSH_OPTS="${SSH_OPTS:-}"
# shellcheck disable=SC2086
rsh() { ssh $SSH_OPTS -o BatchMode=yes -o ConnectTimeout=10 "$HOST" "$@"; }
command -v go >/dev/null 2>&1 || { echo "error: go is not installed" >&2; exit 1; }

ARCH="$(rsh 'test -d /run/systemd/system && uname -m')" || {
	echo "error: cannot reach a running systemd host at $HOST" >&2; exit 1;
}
case "$ARCH" in
	aarch64) GOARCH=arm64; GOARM= ;;
	armv7l|armv7) GOARCH=arm; GOARM=7 ;;
	armv6l) GOARCH=arm; GOARM=6 ;;
	x86_64) GOARCH=amd64; GOARM= ;;
	*) echo "error: unsupported architecture: $ARCH" >&2; exit 1 ;;
esac
rsh 'sudo -n true' || { echo "error: passwordless sudo is required" >&2; exit 1; }
if rsh 'systemctl is-active --quiet router-cot.service'; then
	echo "error: stop router-cot before upgrading it" >&2
	exit 1
fi

OUT="$(mktemp "${TMPDIR:-/tmp}/router-cot.XXXXXXXX")"
trap 'rm -f "$OUT"' EXIT HUP INT TERM
VER="$(git -C "$REPO" describe --tags --always --dirty 2>/dev/null || echo 0.1.0-dev)"
echo "Building $VER for linux/$GOARCH on $HOST" >&2
(
	cd "$REPO"
	CGO_ENABLED=0 GOOS=linux GOARCH="$GOARCH" GOARM="$GOARM" \
		go build -trimpath -ldflags "-s -w -X main.version=$VER" \
		-o "$OUT" ./cmd/router-cot
)

# Write the binary to a unique file alongside the destination, then rename it.
# shellcheck disable=SC2016
rsh 'sudo -n sh -c '"'"'
	set -eu
	tmp=$(mktemp /usr/local/bin/.router-cot.XXXXXXXX)
	trap '"'"'"'"'"'"'"'"'rm -f "$tmp"'"'"'"'"'"'"'"'"' EXIT HUP INT TERM
	cat > "$tmp"
	chmod 0755 "$tmp"
	mv -f "$tmp" /usr/local/bin/router-cot
'"'" < "$OUT"
rsh 'sudo -n install -m 0644 /dev/stdin /etc/systemd/system/router-cot.service' \
	< "$REPO/packaging/systemd/router-cot.service"
rsh 'sudo -n sh -c '"'"'
	set -eu
	install -d -m 0755 /etc/router-cot
	if [ -e /etc/router-cot/router-cot.env ]; then
		echo "Kept existing /etc/router-cot/router-cot.env" >&2
	else
		umask 077
		cat > /etc/router-cot/router-cot.env
		echo "Created /etc/router-cot/router-cot.env" >&2
	fi
'"'" < "$REPO/packaging/systemd/router-cot.env"
rsh 'sudo -n systemctl daemon-reload && /usr/local/bin/router-cot version'
echo "Installed but not started. Configure /etc/router-cot/router-cot.env before enabling the service." >&2
