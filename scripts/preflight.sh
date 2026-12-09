#!/bin/sh
# router-cot preflight — READ ONLY hardware/firmware survey (SPEC §4).
#
# Changes nothing. Installs nothing. Touches no network config.
# Run on the target router:
#   scp scripts/preflight.sh root@192.168.8.1:/tmp/ && ssh root@192.168.8.1 sh /tmp/preflight.sh

say() { printf '\n== %s ==\n' "$1"; }
have() { command -v "$1" >/dev/null 2>&1; }
show() { if [ -r "$1" ]; then cat "$1"; else echo "(absent: $1)"; fi; }

echo "router-cot preflight  $(date -u '+%Y-%m-%dT%H:%M:%SZ' 2>/dev/null || echo '[no clock]')"

say "MODEL / FIRMWARE"
show /tmp/sysinfo/model
show /etc/openwrt_release
[ -r /etc/glversion ] && echo "glversion: $(cat /etc/glversion)"
show /etc/os-release

say "KERNEL / ARCH"
uname -a
echo "--- package architecture ---"
if have opkg; then
  echo "pkg manager: opkg"; opkg print-architecture 2>/dev/null
elif have apk; then
  echo "pkg manager: apk"; apk --print-arch 2>/dev/null || echo "(apk arch unavailable)"
else
  echo "!! neither opkg nor apk found"
fi
echo "--- configured feeds ---"
show /etc/opkg/distfeeds.conf
cat /etc/apk/repositories 2>/dev/null

say "CPU / MEMORY / STORAGE"
grep -E 'model name|Hardware|processor|BogoMIPS' /proc/cpuinfo 2>/dev/null | head -12
head -4 /proc/meminfo 2>/dev/null
df -h 2>/dev/null

say "USB BUS  (identifies the GNSS dongle)"
if have lsusb; then lsusb; else echo "(lsusb absent -- read sysfs below)"; fi
echo "--- sysfs USB devices (VID:PID) ---"
found_usb=0
for d in /sys/bus/usb/devices/*; do
  [ -r "$d/idVendor" ] || continue
  found_usb=1
  printf '%s: %s:%s  %s %s\n' "$(basename "$d")" \
    "$(cat "$d/idVendor" 2>/dev/null)" "$(cat "$d/idProduct" 2>/dev/null)" \
    "$(cat "$d/manufacturer" 2>/dev/null)" "$(cat "$d/product" 2>/dev/null)"
done
[ "$found_usb" = 0 ] && echo "(no USB devices enumerated -- is the dongle seated?)"

say "SERIAL / TTY DEVICES"
ls -l /dev/ttyUSB* /dev/ttyACM* 2>/dev/null || echo "(none -- driver missing or no device)"
echo "--- stable by-id paths (USE THESE, not ttyACM0) ---"
ls -l /dev/serial/by-id/ 2>/dev/null || echo "(no /dev/serial/by-id)"

say "LOADED USB/SERIAL MODULES"
lsmod 2>/dev/null | grep -Ei 'usb|serial|acm|cdc|cp210|ch34|pl2303|ftdi' || echo "(none matching)"

say "DRIVER RECOMMENDATION"
rec=""
for d in /sys/bus/usb/devices/*; do
  [ -r "$d/idVendor" ] || continue
  vid=$(cat "$d/idVendor" 2>/dev/null); pid=$(cat "$d/idProduct" 2>/dev/null)
  case "$vid:$pid" in
    1546:*) rec="$rec kmod-usb-acm" ;;
    10c4:ea60) rec="$rec kmod-usb-serial-cp210x" ;;
    1a86:7523|1a86:5523|1a86:55d4) rec="$rec kmod-usb-serial-ch341" ;;
    067b:2303|067b:23a3) rec="$rec kmod-usb-serial-pl2303" ;;
    0403:6001|0403:6015) rec="$rec kmod-usb-serial-ftdi" ;;
  esac
done
if [ -n "$rec" ]; then
  echo "Matched known GNSS/serial IDs. Suggested package(s):"
  for r in $rec; do echo "  $r"; done
else
  echo "No known GNSS/serial VID:PID matched."
  echo "Do NOT shotgun-install every kmod. Plug the dongle in, re-run,"
  echo "and match the real VID:PID above against the OpenWrt kmod list."
fi

say "GPS SERVICES ALREADY PRESENT"
for s in gpsd ugps; do
  if have $s; then echo "$s: present ($(command -v $s))"; else echo "$s: absent"; fi
done
have gpspipe && echo "gpspipe: present"
ps 2>/dev/null | grep -E '[g]psd|[u]gps' || echo "(no gpsd/ugps process running)"

say "NETWORK INTERFACES (read-only)"
ip -o addr show 2>/dev/null || ifconfig 2>/dev/null
echo "--- UCI logical -> device mapping (do NOT hardcode br-lan) ---"
if have ubus; then
  ubus call network.interface dump 2>/dev/null | grep -E '"interface"|"l3_device"|"up"' | head -40
else
  echo "(ubus absent)"
fi

say "MULTICAST READINESS (SPEC 8 -> 239.2.3.1:6969)"
ip route show table all 2>/dev/null | grep -E '224\.|239\.|multicast' || echo "(no explicit multicast routes -- normal)"
ip link show 2>/dev/null | grep -E '^[0-9]+:' || echo "(ip link unavailable)"
show /proc/net/igmp

say "CLOCK  (SPEC 6: never publish without trustworthy UTC)"
date -u 2>/dev/null
have uci && uci get system.ntp.server 2>/dev/null
ps 2>/dev/null | grep -E '[n]tpd|[c]hrony' || echo "(no ntp daemon seen)"
echo "NOTE: offline router + no RTC = time untrustworthy until GNSS supplies it."

say "SUMMARY"
echo "Record this output in docs/research.md. Open questions to close:"
echo "  1. Stock GL.iNet firmware or upstream OpenWrt?"
echo "  2. opkg or apk, and does feed arch match aarch64_cortex-a53?"
echo "  3. GNSS dongle VID:PID -> which single kmod?"
echo "  4. Which logical net name carries the LAN, and its real device?"
echo "preflight complete -- nothing was modified."
