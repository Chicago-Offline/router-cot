#!/bin/sh
# arm.sh [seconds] - back up net config and arm netrestore.sh dead-man (default 1800s)
S=${1:-1800}
mkdir -p /root/netbak
rm -f /root/netbak/DISARM
for f in network wireless dhcp; do cp /etc/config/$f /root/netbak/$f; done
expr $(cut -d. -f1 /proc/uptime) + $S > /root/netbak/deadline
sed -i '/netrestore/d' /etc/crontabs/root
echo '* * * * * /root/netrestore.sh' >> /etc/crontabs/root
/etc/init.d/cron enable >/dev/null 2>&1
/etc/init.d/cron restart >/dev/null 2>&1
echo "ARMED deadline=$(cat /root/netbak/deadline) now=$(cut -d. -f1 /proc/uptime)"
