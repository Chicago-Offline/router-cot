#!/bin/sh
# SPDX-License-Identifier: MIT
#
# Remove router-cot from an OpenWrt router.
#
# Usage:
#   scripts/uninstall.sh [-H host] [-p]
#
#   -H host   ssh destination, default root@192.168.8.1
#   -p        purge: also delete /etc/config/router-cot and the UID file
#
#   SSH_OPTS  extra ssh options, e.g. SSH_OPTS="-J jumphost"
#
# Without -p the config and the node identity are kept, so reinstalling
# brings the same marker back rather than a new one.

set -eu

HOST="root@192.168.8.1"
PURGE=0

while getopts "H:ph" opt; do
	case "$opt" in
	H) HOST="$OPTARG" ;;
	p) PURGE=1 ;;
	h) sed -n "2,18p" "$0"; exit 0 ;;
	*) echo "try -h" >&2; exit 2 ;;
	esac
done

SSH_OPTS="${SSH_OPTS:-}"
say() { printf "%s\n" "$*" >&2; }

# shellcheck disable=SC2086
rsh() { ssh $SSH_OPTS -o BatchMode=yes -o ConnectTimeout=10 "$HOST" "$@"; }

say "==> stopping and disabling on $HOST"
rsh "[ -x /etc/init.d/router-cot ] && { /etc/init.d/router-cot stop; /etc/init.d/router-cot disable; }; exit 0"

say "==> removing files"
rsh "rm -f /usr/bin/router-cot /etc/init.d/router-cot /lib/upgrade/keep.d/router-cot"
rsh "rm -f /www/luci-static/resources/view/router-cot/settings.js /usr/share/luci/menu.d/luci-app-router-cot.json /usr/share/rpcd/acl.d/luci-app-router-cot.json /usr/libexec/rpcd/router-cot-gps"
rsh "if [ -x /etc/init.d/rpcd ]; then /etc/init.d/rpcd reload; fi"

if [ "$PURGE" = 1 ]; then
	say "==> purging config and node identity"
	rsh "rm -rf /etc/config/router-cot /etc/router-cot"
	say "    the next install will mint a new UID and appear as a new marker"
else
	say "    kept /etc/config/router-cot and /etc/router-cot/uid (use -p to purge)"
fi

say "==> done. No network, firewall or wireless configuration was touched."
