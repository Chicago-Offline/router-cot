#!/bin/sh
# disarm.sh - cancel the netrestore.sh dead-man and keep the running config
mkdir -p /root/netbak
touch /root/netbak/DISARM
rm -f /root/netbak/deadline
sed -i '/netrestore/d;/applyd1d2/d' /etc/crontabs/root 2>/dev/null
/etc/init.d/cron restart >/dev/null 2>&1
echo DISARMED
