#!/bin/sh
# netrestore.sh - armed dead-man restore for OpenWrt network/wireless/dhcp config.
#
# Install to /root/netrestore.sh on the router, backups in /root/netbak/,
# cron line "* * * * * /root/netrestore.sh".
#   Arm:    echo $(( $(cut -d. -f1 /proc/uptime) + 600 )) > /root/netbak/deadline
#   Disarm: touch /root/netbak/DISARM
# Uses /proc/uptime, not wall clock: this router has no RTC and its clock is
# frequently stuck at the firmware build date.
B=/root/netbak
[ -f "$B/DISARM" ] && exit 0
[ -f "$B/deadline" ] || exit 0
now=$(cut -d. -f1 /proc/uptime)
dl=$(cat "$B/deadline")
[ "$now" -lt "$dl" ] && exit 0
logger -t netrestore "deadline passed, restoring config"
for f in network wireless dhcp; do
	[ -f "$B/$f" ] && cp "$B/$f" /etc/config/$f
done
rm -f "$B/deadline"
sed -i '/netrestore/d' /etc/crontabs/root 2>/dev/null
/etc/init.d/cron restart
/etc/init.d/network restart
sleep 10
# Bounce the LAN PHY so the attached host re-runs DHCP immediately instead of
# sitting on a stale lease from the old subnet.
ip link set eth1 down
sleep 3
ip link set eth1 up
logger -t netrestore "restore complete"
