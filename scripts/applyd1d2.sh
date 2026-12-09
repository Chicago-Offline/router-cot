#!/bin/sh
# applyd1d2.sh - worked example: apply a self-severing network change from cron.
#
# Run via a "* * * * * /root/applyd1d2.sh" entry, NOT from the SSH session, so
# the change survives losing your own link. Arm scripts/netrestore.sh first.
exec >> /root/apply.log 2>&1
echo "=== apply start uptime=$(cut -d. -f1 /proc/uptime) ==="
sed -i '/applyd1d2/d' /etc/crontabs/root
/etc/init.d/cron restart
uci set network.lan.ipaddr='10.73.0.1/24'   # D2
uci set wireless.default_radio0.ssid='chioff-mesh'  # D1
uci set dhcp.lan.leasetime='10m'
uci commit network; uci commit wireless; uci commit dhcp
echo "committed:"; uci get network.lan.ipaddr; uci get wireless.default_radio0.ssid
/etc/init.d/network restart
sleep 12
wifi reload
sleep 5
# Bounce the LAN PHY so the attached host re-DHCPs onto the new subnet
# instead of sitting on a stale lease from the old one.
ip link set eth1 down; sleep 4; ip link set eth1 up
sleep 6
echo "--- addr ---"; ip -4 addr show br-lan; ip route
echo "=== apply done uptime=$(cut -d. -f1 /proc/uptime) ==="
