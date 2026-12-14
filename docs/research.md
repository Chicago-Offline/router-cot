# Research notes — router-cot

Working log of upstream findings, license checks, and design decisions.
Spec requires recording findings here before writing code (SPEC §2).

## Local runtime status file (2026-12-14)

- Implement SPEC §12 with a JSON snapshot at
  `/var/run/router-cot/status.json`, alongside the existing private GPS control
  socket. The file is local-only; do not add a network listener.
- Use only the Go standard library for JSON encoding and atomic file
  replacement. No upstream implementation is needed or copied, and no
  dependency or license changes are introduced.
- Restrict the runtime directory and status file to the service owner. Status
  includes the router's last reported coordinates, so it must not be made
  world-readable by default.
- Include build/identity/provider, process uptime, GNSS freshness and
  fix-quality fields (omitting unknown values), destination descriptions,
  successful transmission time, packet/event counters, lifecycle state, and
  the latest error. Do not synthesize missing coordinates or satellite counts.
- Keep the file fresh periodically even when no fix arrives; atomic rename
  prevents readers from observing partial JSON. A `status` CLI command reads
  the local file and reports unavailable/malformed status as an error.
- This is an implementation decision for local observability, not physical
  acceptance evidence. Verify service behavior in tests; validate file access
  and UI integration on the GL-MT3000 separately.

## Shared GPSD source (2026-12-12)

- OpenWrt packages' [GPSD Makefile](https://github.com/openwrt/packages/blob/master/utils/gpsd/Makefile)
  identifies GPSD 3.26.1 as BSD-3-Clause and provides `gpsd`, `gpsd-utils`
  and `gpsd-clients`. Its [UCI defaults](https://github.com/openwrt/packages/blob/master/utils/gpsd/files/gpsd.config)
  disable the service and name `/dev/ttyUSB0`; the [procd script](https://github.com/openwrt/packages/blob/master/utils/gpsd/files/gpsd.init)
  runs it with `-n`, listens locally by default and supports a device list.
  Feed versions and actual installed configuration may differ.
- The sibling openmanet-wifi meta-package depends on `gpsd`; its pinned
  OpenMANET daemon connects to localhost:2947. That daemon is GPL-3.0; no
  OpenMANET code is reused. Router-cot's client is independently implemented
  with the Go standard library using the published GPSD protocol.
- [GPSD JSON protocol](https://gpsd.gitlab.io/gpsd/gpsd_json.html):
  WATCH enables streaming; TPV fields other than class and mode are optional,
  reports can be split per epoch, and SKY has satellite counts and DOP.
  `altHAE` and `altMSL` are distinct; deprecated `alt` is undefined. Error
  estimates have uncertain confidence and may be GPSD-computed. GPSD advises
  verifying three consecutive 3D fixes before trusting UTC, and even then
  leap seconds may be uncertain.
- SKY's `nSat`/`uSat` are optional; its `satellites` array carries PRN and
  `used` flags and may contain more than one signal per satellite. Count
  distinct reported PRNs when explicit counts are absent, and leave counts
  unknown if the array lacks the information required. GPSD's sky view can
  itself be incomplete, so these are counts of its reported view, not a
  guarantee that all constellations were included.
- Preserve direct NMEA as the existing default. GPSD is opt-in; it owns the
  receiver, and shared GPSD mode cannot power-cycle the USB controller.
  GPSD is external, not installed or configured by router-cot. Physical
  coexistence with OpenMANET and receiver/restart behavior remain unverified.
- Integration test on the development machine: OpenWrt 25.12.6 container,
  OpenWrt GPSD 3.26.1, synthetic NMEA TCP input, and two concurrent GPSD
  clients. The independent client received TPV and SKY and router-cot
  produced CoT in dry-run mode. This is not a physical router, receiver, or
  OpenMANET coexistence test. Mock-server tests cover GPSD reconnect and
  clearing the fix. macOS GPSD 3.28 failed to serve reports in this
  environment after shared-memory errors, so it was not used as validation.
### Physical GPSD validation (2026-12-12)

- Physical GL-MT3000 `CHIOFF-RTR-01`, OpenWrt 25.12.6:
  deployed router-cot `b9eb1ca`, enabled GPSD on localhost with the u-blox 7
  at `/dev/ttyACM0`, and changed router-cot to GPSD. The UID file was
  unchanged. Router-cot showed a publishable 3D fix and logged a successful
  CoT send on the configured mesh interface. A second GPSD client
  concurrently received TPV reports. ATAK display, reboot and USB
  unplug/replug were not tested.
- OpenMANET 1.4.0 remained running after a daemon restart but did not connect
  to GPSD. The pinned upstream
  [GNSS initialization](https://github.com/OpenMANET/openmanetd/blob/5ea9af067da2f95bc59ffa2aa4661845375f6a15/internal/openmanet/openmanet.go)
  is gated by board support, and its
  [supported-board list](https://github.com/OpenMANET/openmanetd/blob/5ea9af067da2f95bc59ffa2aa4661845375f6a15/internal/util/board/supported_features.go)
  does not include GL-MT3000. Shutdown of the old daemon logged a nil GPS
  service panic; the replacement process started. Fixing OpenMANET's board
  support requires a separate change to openmanet-wifi.

## GL-MT3000 USB GPS power test (2026-12-12)

- On the physical `CHIOFF-RTR-01`, OpenWrt 25.12.6, the u-blox 7
  (`1546:01a7`) was the only attached USB device. SSH reached the router via
  Ethernet. The `xhci-mtk` driver owned the `usb_vbus` regulator, which was
  enabled with one user; GPIO 12 was claimed by the regulator.
- A guarded test unbound platform device `11200000.usb` from `xhci-mtk` for
  approximately 15 seconds, then rebound it. While unbound, the regulator
  reported `disabled`, its user count was zero, GPIO 12 read low, and
  `/dev/ttyACM0` disappeared. After rebind, the regulator reported `enabled`,
  the GPS re-enumerated, and router-cot reopened it. A publishable locked fix
  was observed at the 25-second poll after rebind; the previous poll at
  20 seconds was no-fix. The service remained running. This was one test,
  not a fix-time guarantee, and VBUS voltage and current were not measured.
- A second guarded cycle held the controller off for 60 seconds. Eric
  observed the GPS LED turn off. After rebind, the regulator was enabled
  and a publishable locked fix was observed at the 15-second poll; the
  10-second poll was no-fix. The service remained running.
- Unbinding affects the entire USB controller and all its devices, not just
  the GPS. The regulator attributes are read-only; do not fight the kernel
  for its GPIO. Any automated design needs reliable restoration after
  failures, hardware checks, bounded acquisition, and an explicit policy for
  stale positions; no persistent configuration was changed in this test.
- The [u-blox 7 receiver protocol specification](https://content.u-blox.com/sites/default/files/products/documents/u-blox7-V14_ReceiverDescriptionProtocolSpec_%28GPS.G7-SW-12001%29_Public.pdf)
  section 11 describes cyclic tracking for 1-10 second updates and ON/OFF
  operation for longer periods, configured with UBX-CFG-RXM and UBX-CFG-PM2.
  It says power-save mode cannot be selected when GLONASS processing is
  configured. Actual receiver firmware, configuration, USB behavior and
  current savings remain unverified. No receiver settings were changed.
- Reporting strategy decisions (Eric, 2026-12-12): support the GL-MT3000
  only, wait the configured interval after an acquisition attempt finishes,
  and turn off and retry after a configurable acquisition timeout. Preserve
  fix validity and stale semantics and restore USB on service shutdown.
- The new strategy's simulated acquisition, timeout, retry, extra-device and
  guard-failure tests passed both on the development Mac and as a Linux
  ARM64 test binary on `CHIOFF-RTR-01`. These tests use mock power controls;
  they did not deploy or exercise the new strategy's power switching or crash
  recovery on physical hardware. A separate opt-in hardware test verified
  regulator discovery, lock acquisition and guard startup/shutdown with USB
  already on; it did not switch power or test crash recovery. The existing
  router service stayed running.

## Raspberry Pi OS / systemd (2026-12-09)

- `meshpi.local` is a physical aarch64 Raspberry Pi running Debian 13
  (trixie), systemd 257. SSH and passwordless sudo are available. Its
  interfaces include an uplink and container bridges; automatic multicast
  selection can expose a position beyond the intended LAN.
- A u-blox 7 receiver appeared as `/dev/ttyACM0`, with a stable
  `/dev/serial/by-id/` symlink. Neither gpsd service nor socket was active,
  and no process was observed using the device. Direct NMEA must remain the
  only reader.
- Unlike OpenWrt, Raspberry Pi OS has no UCI/procd or LuCI integration.
  systemd's `EnvironmentFile=` and `ExecStart=` support passing the existing
  daemon flags without a shell; `StateDirectory=` provides persistent state.
  See https://www.freedesktop.org/software/systemd/man/latest/systemd.service.html
  and https://www.freedesktop.org/software/systemd/man/latest/systemd.exec.html.
- Use the existing MIT-licensed daemon and Go standard library, not upstream
  GPL code. The optional TLS dependency's BSD-3-Clause license was verified
  in D11. No new dependency or network configuration is needed.
- Ship stopped, with no destination selected. Automatic interface selection
  is explicitly opt-in and may include the WAN and container networks.
  No GPS position or accuracy is fabricated if the receiver has no fix.

### Physical Pi verification

Installed on `meshpi.local`, enabled with Eric's requested `MESHPI-RTR`
callsign, USB ID `1546:01a7`, TTL 1 and explicit automatic interface
selection. The receiver opened and a valid fix produced an event. Automatic
selection included `eth0`, `wlan0`, `wlan1`, Docker bridges and `docker0`;
this deliberately includes the uplink, as requested. A raw packet capture on
`eth0` decoded the multicast XML and checked the callsign, persistent UID,
GPS provenance and nonzero position; coordinates were not logged here.

The empty configuration refused to transmit. A fixed-position dry run
produced a human-entered CoT event without network transmission. Installing
over an active service was refused; a stopped-service reinstall preserved the
configuration and UID byte-for-byte, and the restarted service resumed
publishing. The unit passed `systemd-analyze verify`. ATAK display, a Pi
reboot, and receiver unplug/replug were not tested.

Retested 2026-12-14 at `7d42198` (after the GPSD provider landed). The
installer again refused an active service; the stopped-service upgrade
preserved the configuration and UID byte-for-byte; the unit passed
`systemd-analyze verify`; and the service restarted. The u-blox receiver had
been unplugged since 2026-12-13 21:12, so no GNSS fix or multicast packet was
re-verified. The service retried resolution every 2 s and did not transmit a
fabricated position. A fixed-position dry run produced `how=h-e` with unknown
accuracy.

On 2026-12-14 the receiver was reattached and the service opened it as
`/dev/ttyACM0` (`1546:01a7`) without a restart. No successful publication or
outbound GPS CoT packet was observed during the initial follow-up. The NMEA
reader emits completed epochs (including no-fix epochs with satellite counts),
but the service lacked a dedicated no-fix status. The new diagnostics log
when the source starts waiting for a fix and report no-fix status with
available satellite counts. They do not change publication behavior.

The diagnostics change was then installed on meshpi. The systemd unit passed
`systemd-analyze verify`, the existing configuration and UID were preserved,
and the service returned to active. Logs showed the receiver opening with
"waiting for first GNSS fix", followed by a successful first event publication.
The physical no-fix/satellite-count message was not exercised because a
publishable fix arrived promptly; its rate limiting and satellite-count
format are covered by unit tests.

A later capture on `eth0` verified a fresh GPS-derived CoT event for
`MESHPI-RTR` sent to `239.2.3.1:6969` with TTL 1. Eric confirmed that the
marker appeared in ATAK. Coordinates were not recorded in these notes.

## GPS status and manual clock setting (2026-12-09)

- The existing NMEA reader owns the receiver; a LuCI status view must consume
  its fixes rather than open the serial device a second time. Fixes are
  emitted when the next epoch begins, so using the emission time as the GPS
  timestamp would set the clock about an epoch late.
- OpenWrt's rpcd executable-plugin interface calls programs in
  `/usr/libexec/rpcd` with `list` or `call METHOD` and exchanges JSON.
  Source: https://openwrt.org/docs/techref/rpcd (search excerpt; direct page
  was blocked by the site's anti-bot protection). OpenWrt rpcd's upstream
  `main.c` confirms reload re-execs rpcd and rediscovers plugins; LuCI's
  `luci.mk` reloads rpcd after package installation. Use a narrowly scoped
  read/status and write/set-time ACL, not unrestricted executable access.
- The requested clock action is manual, not a time discipline service. It
  changes the system clock for every service, can conflict with sysntpd, and
  is only an approximate serial-NMEA timestamp, not PPS-grade time. Require
  a recent valid RMC position and dated UTC, do not depend on the possibly
  wrong wall clock for freshness, and report errors rather than claiming
  success. An active NTP service may later change the clock.
- Display no coordinates or lock from an expired fix, and distinguish unknown
  satellite counts from a reported zero. Static-position mode does not read
  GPS.

### Hardware verification (2026-12-09)

Deployed the development build on the GL-MT3000, OpenWrt 25.12.6, with the
u-blox 7 on `/dev/ttyACM0`. The existing configuration and UID file were
unchanged by SHA-256, and the service resumed publishing after restart.
The installed rpcd plugin registered both methods. In authenticated LuCI the
panel displayed a 3D lock, 9 used / 13 visible satellites, position, and
receiver UTC; coordinates are deliberately not recorded here.

The UI confirmation and manual clock button returned success; the daemon
logged the clock change. A subsequent read showed system UTC one second
ahead of the last completed GPS epoch, consistent with epoch buffering.
sysntpd remained running. This verifies the live path, not precision timing
or behavior when NTP subsequently adjusts time. Disconnect/reconnect, no-fix,
stale status, static mode and read-only LuCI access were not exercised on
hardware; no-fix/stale/static paths have unit tests.

## Prior art we already own (start here, don't rediscover)

### Chicago-Offline/dmr-cot (local: `~/src/dmr-cot`, Python)
CoT over DMR packet data. Directly reusable *knowledge* (not code — it's Python):

- **Working CoT codec**: XML generation + TAK Protocol v1 protobuf
  (`dmr_cot/codec.py`, built against `takproto`'s `parse_proto` → `TakMessage`),
  including the `xmlDetail` passthrough for detail fields protobuf doesn't model.
- **Multicast on 239.2.3.1:6969 verified against real ATAK.**
- 🔴 **Multicast loopback trap**: IP multicast loopback is ON by default. A
  process that both sends to and listens on 239.2.3.1:6969 hears its own frames.
  dmr-cot hit a full echo/re-encode loop and fixed it with a 30 s digest window
  (loopback left on so co-hosted consumers still work). router-cot is
  send-only in MVP, so simply don't join/listen — but document this for anyone
  adding an RX path later.
- Port 6969 carries non-CoT traffic in the wild; receivers must tolerate
  undecodable frames.

### OpenMANET (local clones)
- `~/src/openmanet-openmanetd` — the Go daemon. Inspect for GNSS/GPSD, CoT
  construction, serialization, multicast transport, OpenWrt packaging (SPEC §2).
- `~/src/openmanet-docs`, `~/src/openmanet-protobufs`.
- 🔴 **License verified 2026-12-08: openmanetd is GPL-3.0**, with per-file
  copyright headers ("Copyright © 2026 OpenMANET"). See D4.

### Target USB GNSS for the Beryl (ordered, not yet in hand)
Amazon listing specifies a **u-blox UBX-G7020KT** (u-blox 7 generation;
GPS + GLONASS + QZSS + SBAS). The GNSS *chip* is identified; the **USB
attachment is still unknown and is what decides the kmod**:

- If it's a VK-172/VK-162-class dongle with u-blox's own USB interface →
  enumerates as `1546:01a7`, `/dev/ttyACM0`, **cdc-acm** → `kmod-usb-acm`.
  This matches the known-good bench unit below, so it's the likely case.
- If the module is a bare UART G7020 behind a bridge IC → `/dev/ttyUSB0` and
  one of `kmod-usb-serial-cp210x` (`10c4:ea60`), `-ch341` (`1a86:7523`),
  `-pl2303` (`067b:2303`), `-ftdi` (`0403:6001`).

Preflight must report the real VID:PID and recommend from that, never from the
marketing copy. Do not preinstall all four kmods.

### GPSD bench experience (Eric's hardware)
- Known-good USB GNSS already on the bench: **u-blox 7, USB ID `1546:01a7`**,
  enumerates as `/dev/ttyACM0` → **cdc-acm** (`kmod-usb-acm`), *not* a
  usb-serial chip. Same chip generation as the ordered unit; good fallback and
  good development reference.
- `/dev/ttyACM*` numbering floats across replug — configure gpsd with the
  `/dev/serial/by-id/...` path.
- Run gpsd with `-n` (`GPSD_OPTIONS="-n"`) so it polls without waiting for a
  client.
- gpsd multiplexes clients; being a gpsd client (not a tty owner) is how we
  satisfy SPEC §6 "avoid competing serial readers."

## ATAK interop notes (to verify per SPEC §8)
- 239.2.3.1:6969 is ATAK's default SA multicast group — confirmed in prior work.
- Modern ATAK sends TAK proto v1 "mesh" protobuf datagrams by default but still
  accepts plain CoT XML on the SA group. Default format decision needs a real
  ATAK capture test (SPEC §8) — record the ATAK version tested.

## Upstream inspection checklist (SPEC §2)
- [x] OpenMANET/openmanetd — GNSS + CoT path, license (2026-12-08, see below)
- [ ] OpenMANET/firmware — packaging patterns
- [ ] openNDS/mesh11sd — out of MVP scope, note interfaces only
- [ ] openwrt/packages — gpsd/ugps packaging, procd conventions
- [ ] openwrt ugps — viability as provider vs gpsd
- [ ] snstac/TAKProto — wire format reference (Python; reference only)
- [ ] ATAK-CIV source — SA multicast ingest behavior
- [ ] GL-MT3000 ToH + GL.iNet openwrt24 — stock vs upstream package arch

## Hardware preflight — GL-MT3000, run 2026-12-08 (REAL HARDWARE)

`scripts/preflight.sh` executed on the device. Resolves most SPEC "outstanding
unknowns". Raw dumps are deliberately NOT committed (router config contains the
upstream Wi-Fi PSK).

### Firmware — NOT stock GL.iNet
| fact | value |
|---|---|
| release | **OpenWrt 25.12.6**, r33311-981c978eff |
| kernel | 6.12.112 |
| target / profile | `mediatek/filogic` · `glinet_gl-mt3000` |
| package arch | `aarch64` (cortex-a53) |
| built | 2026-10-17 |
| RAM / overlay free | 496 MB / ~196 MB |

🔴 **Package manager is `apk`, not `opkg`.** OpenWrt 25.x switched. SPEC §11/§14
assume opkg/IPK — packaging must target **APK** for this unit. There is no
`/etc/opkg/distfeeds.conf`.

Kernel-module feed path (vermagic-pinned):
```
https://downloads.openwrt.org/releases/25.12.6/targets/mediatek/filogic/kmods/6.12.112-1-f0a7348f9cb959e1bf4d0447669b031e/
```

### GNSS — unknown RESOLVED ✅
USB `1-1` enumerates as **`1546:01a7` u-blox AG — u-blox 7 GPS/GNSS Receiver**,
exactly the bench unit's ID. So the UBX-G7020KT dongle uses u-blox's native USB
interface → **cdc-acm**, not a serial bridge.

🔴 Driver is **absent**: no `cdc-acm` anywhere under `/lib/modules` (only
`usbcore`), and no `/dev/ttyACM*`. Needs `kmod-usb-acm`. Neither `gpsd` nor
`ugps` is installed.

### Clock — directly relevant to SPEC §6
System time was stuck at the **firmware build date (2026-10-17)**, ~7 weeks
behind, because the router has no RTC and NTP never reached a server. This is
the concrete justification for "withhold publication until trustworthy UTC is
available" — and an argument for letting GNSS discipline the clock.

### Networking as found
- `br-lan` = `192.168.1.1/24`, bridge port `eth1` only; `wan`=`eth0` NO-CARRIER.
- `wwan` = `phy1-sta0`, DHCP `192.168.1.23/24` from the upstream AP.
- Firewall zones are correct out of the box: `lan` ACCEPT; `wan` zone contains
  `wan wan6 wwan` with `masq='1'`; forwarding `lan → wan`.
- Radios: `radio0` 2.4 GHz **AP**; `radio1` 5 GHz **STA** to upstream (plus a
  disabled 5 GHz AP). AP+STA split across two radios — the correct arrangement,
  since one radio can only hold one channel.
- ✅ `br-lan` carries the MULTICAST flag and IGMP v3 is active — no blocker for
  `239.2.3.1:6969`.

🔴 **Fatal misconfiguration found: LAN and upstream share `192.168.1.0/24`, and
both gateways are `192.168.1.1`.** The default route pointed at the router's own
`br-lan` address:
```
default via 192.168.1.1 dev phy1-sta0  src 192.168.1.23
192.168.1.0/24 dev br-lan    scope link  src 192.168.1.1
192.168.1.0/24 dev phy1-sta0 scope link  src 192.168.1.23
```
Consequences: no internet, DNS `REFUSED` (resolver pointed at itself), no NTP
(hence the stale clock), and `apk` could not reach the repos. Fix is to move the
LAN off `192.168.1.0/24`.

## OpenMANET conventions (SPEC §2 — researched 2026-12-08)
From the local `openmanet-docs` clone (`docs/networking.md`, `docs/hardware/*`):

| item | OpenMANET value |
|---|---|
| node 2.4 GHz AP SSID | `openmanet` |
| mesh addressing | `10.41.0.0/16` |
| mesh gateway | commonly `10.41.1.1` |
| fresh-flash address | `10.41.254.1` |
| safe manual static ranges | `10.41.253.0/24`, `10.41.254.0/24` |

That SSID is their **AP**; `10.41/16` is their **802.11s mesh** space. router-cot
MVP runs on an ordinary Wi-Fi LAN with no mesh routing (SPEC §1), so we adopt
neither — naming ours `openmanet` or squatting in `10.41/16` would imply
interop that does not exist yet. Revisit when SPEC §16 mesh integration starts.


## Hardware bring-up — COMPLETE (2026-12-08 21:05 CST)

The router is now on the network, time-synced, and **streaming real NMEA**.
Everything below was observed on the physical GL-MT3000, not emulated.

### What was applied
| change | value | why |
|---|---|---|
| `network.lan.ipaddr` | `10.73.0.1/24` | D2 — breaks the `192.168.1.0/24` collision |
| `wireless.default_radio0.ssid` | `chioff-mesh` | D1 |
| `dhcp.lan.leasetime` | `10m` | short lease so future subnet changes re-DHCP fast |

Applied through `scripts/applyd1d2.sh` run from cron, with
`scripts/netrestore.sh` armed as a dead-man (see below).

### Results
- **Routing fixed.** The `192.168.1.0/24 dev br-lan` shadow route is gone;
  `default via 192.168.1.1 dev phy1-sta0` now actually works.
  `ping 1.1.1.1` 0% loss, DNS resolves.
- **Clock fixed.** `sysntpd` restart took the router from the stuck firmware
  build date (Oct 17) to correct UTC within ~12 s. Confirms SPEC §6: this
  device has no RTC and is badly wrong until NTP lands — but once routing is
  sane, NTP is fast.
- **`apk update`** reaches all feeds: 11148 distinct packages.
- **`apk add kmod-usb-acm`** → `kmod-usb-acm (6.12.112-r1)`, 167 packages /
  18.7 MiB installed. `cdc_acm 1-1:1.0: ttyACM0: USB ACM device`.
- **`/dev/ttyACM0` exists**, `crw-rw---- root:dialout 166,0`.

### First fix — real GNSS data
A 3000-byte raw capture produced valid, moving-quality sentences:

```
$GPGGA,030205.00,<lat>,N,<lon>,W,1,05,4.43,209.0,M,-33.8,M,,*64
$GPRMC,030205.00,A,<lat>,N,<lon>,W,1.329,,091226,,,A*67
```

(Coordinates redacted — this is a residence and the repo is public.)

| field | observed |
|---|---|
| fix quality (GGA) | `1` — GPS fix |
| status (RMC) | `A` — valid |
| satellites used | 5 (12 in view per GSV) |
| HDOP | 4.43 — mediocre, receiver is indoors |
| MSL altitude | 209.0 m |
| geoid separation | −33.8 m → **HAE = 175.2 m** |
| date/time | `091226` / `0302 UTC` — agrees with NTP |

Sentence mix in 3000 bytes: GSV 15, TXT 8, VTG 6, RMC 6, GGA 6, GSA 5, GLL 5.
**All sentences use the `$GP` talker** — no `$GN`/`$GL`. This unit is
GPS/QZSS/SBAS only, so a parser that keys on `$GN` will see nothing here.
GGA arrives at ~1 Hz.

### 🔴 Corrections to earlier assumptions
1. **`/dev/serial/by-id/` does not exist on OpenWrt.** There is no udev —
   procd hotplug does not create the `by-id` tree. The "always use a by-id
   path" habit from desktop Linux **does not transfer**. router-cot must
   resolve its device another way: either a configured `/dev/ttyACM*` plus a
   VID:PID confirmation walk under `/sys/bus/usb/devices/`, or a hotplug.d
   rule that creates a stable symlink itself. Needs a decision before §5.
2. **This busybox build has no `timeout` and no `stty`.** An earlier
   `timeout 20 cat /dev/ttyACM0` silently produced 0 bytes and looked like
   "no data from the receiver" — it was just a missing applet. Use
   `head -c N /dev/ttyACM0` for bounded reads. Any shell helper we ship must
   not assume either applet. (Also: cdc-acm ignores baud, so no `stty` is
   needed to read this receiver.)
3. The ACM device node was readable with **no termios setup at all** — plain
   `head -c` works.

### Safe remote reconfiguration pattern
Changing the LAN subnet over the only link that reaches the device is a
self-severing operation. The pattern that worked, now in `scripts/`:

- `arm.sh [seconds]` — back up `network`/`wireless`/`dhcp` to `/root/netbak`,
  write a deadline, install a 1-minute cron entry.
- `netrestore.sh` — cron-driven dead-man. Restores the backup once the
  deadline passes, removes its own cron entry, restarts the network, then
  **bounces `eth1`** so the attached host re-runs DHCP instead of sitting on a
  stale lease from the other subnet.
- `disarm.sh` — keep the new config.
- The change itself also runs **from cron**, not from the SSH session, so it
  survives losing the link mid-apply.

Deadlines use `/proc/uptime`, never the wall clock — this router's clock is
untrustworthy by default, which is the whole reason SPEC §6 exists.

This was not theoretical: the first attempt's deadline expired while the
verification command was still running, the dead-man fired, and the router and
Mac both came back on the old subnet cleanly. **The safety net earned its
keep — keep using it.**

🔴 Note for the next operator: the `eth1` bounce removes the need for the
manual "Renew DHCP Lease" step the old HANDOFF described.

## OpenMANET openmanetd — code inspection (SPEC §2, 2026-12-08)

Read-only inspection of the local `~/src/openmanet-openmanetd` clone. **No code
was copied.** These are design facts, not source.

### 🔴 License — blocking constraint
`openmanetd` is **GPL-3.0**, and individual source files carry their own
copyright headers. router-cot is MIT (SPEC §14). **Copying, vendoring, or
adapting their Go source into this repo is not permitted** — it would force
router-cot to GPL-3.0. Reading it to learn protocol/behaviour facts, and then
writing our own implementation, is fine and is what we are doing. See D4.

### CoT event types they actually use
| purpose | type | source |
|---|---|---|
| GPS-derived position event | **`a-f-G-E-S`** | `internal/gpsd/cot.go` |
| radio unit (Gnd/RADIO UNIT) | `a-f-G-U-U-S-R` | `internal/gpsd/constants.go` |
| self marker (defined, commented out) | `a-f-G-U-C` | `internal/gpsd/constants.go` |

SPEC §7 proposes `a-f-G-E` but flags it as unvalidated. A shipping
implementation uses `a-f-G-E-S`. Treat `a-f-G-E-S` as the default candidate
and confirm the rendered symbol against real ATAK before locking it in.

### 🔴 Multicast egress must be interface-pinned
Their `sendCoTMulticast` carries an explicit comment explaining why an
unpinned `net.Dial("udp", "239.2.3.1:6969")` is wrong — it resolves through the
**unicast** routing table, so:

- a node with **no uplink / no default route** fails outright with
  "network is unreachable"; and
- a node **with** a WAN uplink happily sends the marker **out the WAN**
  instead of the local/mesh bridge, where no ATAK client will ever see it.

Their strategy: prefer the explicitly configured bridge interface; otherwise
fan out across every interface that is up, multicast-capable and non-loopback,
and treat the send as successful if at least one accepts it.

This independently validates SPEC §8's "explicitly bind multicast to the
intended interface" — and for us it is not optional. Our target router is a
travel router whose uplink comes and goes by design, which is exactly the
failure mode described. **router-cot must bind multicast egress to a configured
interface, with the all-interfaces fan-out as an explicit opt-in fallback.**

### Other constants worth matching
| constant | value |
|---|---|
| ATAK SA multicast | `239.2.3.1`, port `6969` |
| multicast TTL | `64` |
| CoT stale window | `5 * time.Minute` |
| TAK GPS (unicast) port | `4349` |
| gpsd address | `localhost:2947` |

### Layout notes (reference only)
`internal/gpsd/` is ~5.4 kLOC: `connection.go`, `constants.go`, `cot.go`,
`cot_listener.go`, `gpsd.go`, `nmea.go`, `position.go`, plus substantial
tests including `cot_multicast_test.go`. There is also `internal/camera/cot.go`.
Useful detail: **HAE is computed as MSL altitude + geoid separation**; CoT
`le` maps to EPV and `ce` maps to EPH.

## Go core — internal/gnss + internal/gnss/nmea (2026-12-08)

First code. Builds static for `linux/arm64` (1.8 MB, CGO off), `go vet` clean,
tests pass, and both subcommands were run **on the real GL-MT3000** against the
live u-blox.

```
./rc devices
/dev/ttyACM0  1546:01a7  u-blox AG - www.u-blox.com  u-blox 7 - GPS/GNSS Receiver  usb=1-1 serial=""

./rc probe -usb-id 1546:01a7
time=2026-12-09T03:12:14Z valid=true mode=3d quality=1 sats=8/11
  alt      msl=193.00m geoid=-33.80m hae=159.20m
  dop      pdop=2.54 hdop=1.22 vdop=2.22
  motion   speed=0.29m/s course=unknown
  accuracy eph=unknown epv=unknown
  publishable=true (host clock skew 1s)
```

### Device identification — the `by-id` replacement
`nmea.ListSerialDevices` walks `/sys/class/tty/tty{ACM,USB}*/device`, resolves
the symlink to the USB *interface*, climbs to the parent USB *device*, and
reads `idVendor`/`idProduct`/`manufacturer`/`product`/`serial`. No udev, no
extra packages. `Selector` then picks by explicit path, USB id, or iSerial.
With several unknown serial devices and no selector it **refuses to guess**,
because opening the wrong port fights whatever else owns it (SPEC §6).

### 🔴 Hardware caught a bug the fixtures hid
The parser first emitted a fix as soon as an epoch had both GGA and RMC. Tests
passed. On the router, `mode` and PDOP/VDOP came back `unknown` every epoch.

Cause: **the u-blox emits RMC, VTG, GGA, GSA, GSV, GLL** — GGA+RMC are both in
hand *before* GSA arrives, so the eager emit fired early and threw GSA away.
The fixtures had been written GGA-first, so they never reproduced it.

Fixed by emitting only on epoch change (or `Flush`), costing 1 s of latency,
and the fixtures are now ordered exactly as the receiver emits. A regression
test, `TestParserCapturesGSAInReceiverOrder`, pins it.

**Lesson worth keeping: fixture order is part of the fixture.** Synthesising
NMEA in "logical" order tests a receiver that does not exist. SPEC §15's
insistence on physical testing earned its place within an hour of first code.

### Decisions
- **D5 (2026-12-08) — never synthesise EPH/EPV from DOP.** CoT wants `ce`/`le`
  in metres; raw NMEA gives only unitless DOP. Converting needs an assumed
  UERE, which is an invented number dressed as an accuracy figure, and SPEC §6
  forbids fabricating accuracy. So `Fix.EPH`/`EPV` stay invalid for the NMEA
  provider and we will emit the CoT unknown sentinel `9999999.0` rather than a
  flattering guess. gpsd *does* report `eph`/`epv`; if we add that provider the
  values become real and the fields populate honestly. DOP is carried
  separately so operators can still judge geometry.
- **D6 (2026-12-08) — receiver time is authoritative, not host time.**
  `Fix.Time` comes from RMC date + time-of-day. GGA alone cannot produce a UTC
  instant because it has no date, which is the other reason epochs are paired.
  `Fix.Publishable` requires `TimeValid` and rejects fixes skewed in *either*
  direction, since a pre-NTP router clock is wrong by weeks.

## Decisions
- **D1 (2026-12-08) — AP SSID `chioff-mesh`, open for now.** Not `openmanet`;
  see above. Open network is a deliberate temporary bench choice, NOT a shipping
  default. Must be closed before any field use.
- **D2 (2026-12-08) — LAN subnet `10.73.0.1/24`.** Chosen to avoid collision
  with common home/upstream ranges (`192.168.0/1/8.x`, `10.0.0.x`) and with
  OpenMANET's `10.41.0.0/16`. A travel router must not reuse a popular subnet.
- **D3 (2026-12-08) — packaging targets APK first** for this unit (OpenWrt
  25.12.6). IPK support per SPEC §14 remains "where practical", not primary.
- **D4 (2026-12-08) — clean-room only with respect to openmanetd.** It is
  GPL-3.0; router-cot is MIT. We may read it for protocol and behavioural
  facts and cite findings here, but no OpenMANET source may be copied,
  vendored, translated or line-by-line adapted into this repo. Same rule
  applies to any other GPL upstream we inspect. Anything reused verbatim must
  be MIT/BSD/Apache-2.0 and attributed.
- **D7 (2026-12-08) — our own dmr-cot is GPL-3.0-or-later too, so clean-room
  applies there as well.** `~/src/dmr-cot` carries `Copyright (C) 2026 Chicago
  Offline` under GPL-3.0-or-later (13 commits: Eric 8, Relay 5). Eric holds the
  copyright and *could* relicense it, but I did not assume that on his behalf,
  so `internal/cot` was written clean-room from the public CoT 2.0 schema. The
  knowledge recorded above from dmr-cot — the multicast group, the loopback
  echo trap, port 6969 carrying non-CoT traffic — is fact, not expression, and
  stays usable. If Eric wants direct reuse of the dmr-cot codec (notably the
  TAK protobuf path, which we will need for SPEC §8), the clean move is an
  explicit MIT relicense or dual-license of that file, not a quiet copy.
- **D8 (2026-12-08) — CoT numeric attributes must be plain decimal.**
  `encoding/xml` formats `float64` with `%g`, so the unknown-accuracy sentinel
  `9999999.0` went on the wire as `ce="9.999999e+06"`. CoT consumers expect a
  decimal literal and a client that fails to parse the attribute may drop the
  whole event. `cot.Num` marshals via `strconv.FormatFloat(v, 'f', -1, 64)` and
  unmarshals either form. Every numeric CoT attribute uses it.

## Go core — internal/cot (2026-12-08)

`FromFix` refuses rather than guesses, which is the whole design. An invalid,
undated or stale fix returns `ErrNotPublishable`; there is no code path that
produces an event at 0,0.

| situation | what goes on the wire |
|---|---|
| no EPH/EPV from the provider (always, for NMEA — D5) | `ce`/`le` = `9999999.0` |
| no usable altitude | `hae` = `9999999.0`, never `0` |
| stationary (speed valid, course absent) | no `<track>` element at all |
| moving | `<track speed course>` |

Defaults: type `a-f-G-E-S` (from openmanetd's GPS position event — still
unvalidated against real ATAK, SPEC §8), how `m-g`, stale 1 minute. `takv`
reports `router-cot` honestly rather than impersonating an ATAK EUD.

### 🔴 Tests caught a wire-format bug that reading the code did not
See D8. The struct looked right, `go vet` was clean, and the value was
correct — `9999999` — but its *rendering* was wrong. A unit test that asserted
on the marshalled bytes, rather than on the struct fields, is the only thing
that would have found it short of a live ATAK test.

**Lesson: assert on the serialized output, not just the object graph.** Same
family of mistake as the fixture-ordering bug above: both passed every test
that only examined the layer the code was written at.

## Open items
- [x] Apply D1/D2, restore routing, confirm NTP sync.
- [x] `apk add kmod-usb-acm` → `/dev/ttyACM0` confirmed. 🔴 `/dev/serial/by-id/`
      **does not exist on OpenWrt** (no udev); `internal/gnss/nmea` resolves the
      device through sysfs instead.
- [ ] Decide gpsd vs direct NMEA read vs ugps on this image. Direct NMEA is
      working; gpsd remains attractive for honest `eph`/`epv` (D5).
- [ ] Confirm the u-blox 7 actually achieves a fix indoors at Jess's; may need
      the antenna near a window.
- [ ] Validate `a-f-G-E-S` and the XML-vs-protobuf default against real ATAK
      (SPEC §8). Record the ATAK version tested.

## Hardware validation — first end-to-end CoT (2026-12-08)

GL-MT3000, OpenWrt 25.12.6, u-blox 7 on `/dev/ttyACM0`, live sky:

```
router-cot serve -usb-id 1546:01a7 -interface br-lan -loopback -interval 2s -stale 30s
  dest 239.2.3.1:6969 via interfaces br-lan
  first event published: router-cot-d21a662a-... (534 bytes, sent=[br-lan])
  published=6 withheld=0 failed=0

router-cot listen -interface br-lan
  03:31:22  10.73.0.1:42488  534B  uid=router-cot-d21a662a-... type=a-f-G-E-S
            callsign=CHIOFF-RTR pos=41.922804,-87.682878 hae=142.2m ce=unknown
```

`takv` reports `device="GL.iNet GL-MT3000" os="OpenWrt 25.12.6"` from
`/tmp/sysinfo/model` and `/etc/openwrt_release`.

`router-cot interfaces` on this box returns `br-lan` and `phy1-sta0` — the
second is the 5 GHz station carrying the uplink. That is the concrete reason
`-auto-interfaces` is not the default: on this exact router it would publish
the operator's position out of the WAN.

### 🔴 Two bugs the hardware found that the unit suite did not

1. **EADDRINUSE in the pinned dial.** `dialPinned` reserved a source address
   with `ListenUDP`, set `IP_MULTICAST_IF` on it, then called `DialUDP` with
   the same local address while the first socket was still open. Linux
   refuses; darwin allows it. Every send failed on the router with a green
   test suite behind it. Now one socket, options applied from
   `net.Dialer.Control`, which runs after socket creation and *before* bind
   and connect — the ordering matters because `connect()` does the route lookup.
2. **`TestMulticastRoundTrip` skipped instead of failing.** It logged send
   errors and moved on, so bug 1 was invisible. A dial failure is our bug, not
   an absent host feature, and now fails.

Third, smaller: `serve` deduplicated repeated log lines on message text, and
socket errors embed the ephemeral source port, so thirteen copies of one
failure got through in fourteen seconds. Dedup is keyed on a category now.
**Text that varies per occurrence is the text you most want collapsed.**

### Open: the attached Mac does not receive on its USB-ethernet leg

`br-lan` has `multicast_snooping=0`, so the bridge floods, and members are
`eth1` + `phy0-ap0`. The router hears its own datagrams on `br-lan`, but a
listener on the Mac's `en6` (same L2) received zero. Suspect the macOS
application firewall silently dropping inbound UDP to an unsigned binary
launched over SSH, not the router. **Unverified** — do not record this as a
router-cot defect until an ATAK handset on `chioff-mesh` has been tried.

## 🎯 ATAK validation on hardware (2026-12-08, Samsung Galaxy Tab Active3)

Tablet associated to `chioff-mesh` at -52 dBm, DHCP `10.73.0.228`. ATAK running.
**The marker appeared.** Eric's first attempt showed nothing only because the
marker display was switched off on his end, not because of the wire format.

### SPEC §8 resolved: XML is accepted, protobuf is not required to transmit

ATAK rendered our plain CoT 2.0 XML from `239.2.3.1:6969` with no plugin, no
TAK server and no protocol negotiation. The XML default stands.

### ATAK transmits TAK Protocol v1 protobuf, not XML

Measured, not assumed — 21 datagrams in 45 s from `10.73.0.228` to the same group:

```
03:38:30  10.73.0.228:43279  348B  non-XML (first bytes bf01bf0a0012d402)
```

The `bf 01 bf` prefix is the TAK Protocol v1 mesh header (magic, version,
magic) followed by a protobuf `TakMessage`. So the group carries **both**
encodings simultaneously and each side reads what it understands.

This only matters if router-cot ever grows a receive path. It also justifies
`listen` reporting non-XML payloads honestly instead of guessing: a tool that
assumed XML would have reported the group as silent while 21 datagrams a
minute went past.

### 🔴 Float noise on the wire, caught by reading our own capture

The same capture showed what we were actually sending:

```
lat="41.922776166666665"  hae="158.60000000000002"
```

Artefacts of the NMEA minutes-to-degrees division, carried all the way out by
`strconv.FormatFloat(v, 'f', -1, 64)` doing exactly what it was asked. Seventeen
significant figures on a receiver good to a few metres is not precision, it is
noise, and it costs bytes on a link where datagrams are already 534 B.

Now rounded at construction: lat/lon to 7 places (~11 mm), metres to 2,
course to 1. All far below what the hardware resolves, so nothing real is
lost. Pinned by `TestNumericAttributesAreTrimmed`.

**Lesson: read your own traffic.** Both unit tests and the end-to-end test
passed while this was going out. Nothing asserted on the *shape* of a number,
only on its value, and the hexdump is where it became obvious.

## 📦 Packaging on hardware (2026-12-09)

Installed via `scripts/install.sh` onto the live GL-MT3000 and started through the
procd init script. Service reached `running`, published within 2 s of opening the
receiver, UID persisted to `/etc/router-cot/uid`.

### 🔴 Everything was logged at error severity

First packaged run:

```
daemon.err router-cot[8046]: first event published: ... sent=[br-lan]
```

procd maps a service's **stdout to `daemon.info` and stderr to `daemon.err`**. Go's
default `log` package writes to stderr, so every routine heartbeat landed at error
severity. `logread -p err` -- the first filter anyone reaches for when something
is broken -- returned nothing but healthy output.

Split into two loggers: `logger` (stdout, routine) and `errLog` (stderr, faults).
`note()` now takes the stream as an argument, because the distinction is
per-call-site rather than per-category: a *withheld* fix is normal while the
receiver searches for satellites, a *send* failure is not.

Verified on the router after redeploy: startup lines `daemon.info`, no `daemon.err`.

### ⚠️ ProxyJump authenticates from the local machine

`ssh -J m2uehlair root@10.73.0.1` failed where the nested
`ssh m2uehlair "ssh root@10.73.0.1"` had been working all session. ProxyJump
forwards the TCP connection but performs authentication **from the originating
host**, and the router's key was on the jump host, not on the Mac. The symptom
reads as the router rejecting you. Resolved by appending the Mac's public key to
the router's `/etc/dropbear/authorized_keys` (append-only; no other config touched).
Documented in `packaging/openwrt/README.md`.

### Two preservation mechanisms, not one

The UID file needs both, because they fire on different events:

- `conffiles` in the Makefile -> survives a **package upgrade**.
- `/lib/upgrade/keep.d/router-cot` -> survives a **sysupgrade**, which rebuilds the
  rootfs. Sysupgrade keeps `/etc/config/*` automatically but knows nothing about
  `/etc/router-cot/uid`.

Getting this wrong is not cosmetic: a new UID makes every ATAK client draw a
second marker and hold the orphan until it goes stale.

### Observed: UID changed when the uid-file path changed

The bench runs used `-uid-file /tmp/router-cot-uid`; the service uses
`/etc/router-cot/uid`. Identity moved from `d21a662a` to `ebb77e1c` as designed,
but it is a reminder that the UID is a property of the *file path*, and that
the `/tmp` default would have minted a new identity on every reboot.

### Service ships disabled

`option enabled '0'` plus a postinst notice. Installing a package should not
start broadcasting the operator's position; that is a deliberate act. The init
script also refuses to start with no `interface` and no `auto_interfaces`, logging
the reason, mirroring the daemon's own refusal.

## D10 — Fixed coordinates are an assertion, not a fabrication (2026-12-09)

Eric asked for a configuration UI including fixed coordinates. That brushes
against D5 (never synthesize a quantity), so the line is worth stating:

- **Forbidden:** the *software* inventing a value it was not given. Deriving
  EPH from DOP, defaulting a missing position to 0,0, guessing an altitude.
- **Allowed:** an installer asserting a position the software then reports
  *as an assertion*. Most routers never move and a mast-mounted node's
  position is known to whoever mounted it.

CoT already has the vocabulary for this, so the distinction is machine
readable rather than a comment in our source:

| | GNSS | Fixed |
|---|---|---|
| `how` | `m-g` (machine, GPS) | `h-e` (human entered) |
| `precisionlocation/@geopointsrc` | `GPS` | `USER` |
| `ce` / `le` | from the receiver when known | always the unknown sentinel |

Accuracy is never asserted in static mode. Typing a coordinate is not
measuring its error.

### 🔴 precisionlocation was lying in both modes

Adding static mode exposed an existing bug: `geopointsrc` was hardcoded to
`GPS`. Every event claimed a GPS origin, and ATAK shows this in the marker
detail, so it is a visible claim rather than inert metadata. Now derived from
`how`. `altsrc` also became `omitempty`: altitude has its own provenance, and
an empty altsrc="" is a claim about nothing.

### Host clock is the weak point of static mode

A GNSS fix carries receiver time, which D6 made the authority precisely
because the router clock cannot be trusted. A static position has no such
anchor and must use host time. `static.Source` therefore refuses to run when
the clock is before 2020.

🔴 That catches an *unset* clock, not a *wrong* one. OpenWrt seeds the clock
from the firmware build date, which looks plausible and is undetectable from
here. Static mode needs working NTP; the guard only turns the worst case into
a clear log line instead of an invisible permanently-stale marker.

### Null Island is refused

0,0 is rejected by both the daemon and the LuCI form. It is a real coordinate
in the Gulf of Guinea and essentially never the one you meant; it is the
signature of an unset field. Same instinct as refusing a synthesized position.

## 🖥️ LuCI app (2026-12-09)

`packaging/luci-app-router-cot`, client-side JS view (LuCI 2), which is what
OpenWrt 21.02+ ships. No Lua CBI.

Installed and verified on the GL-MT3000: view served `HTTP 200` from
`/luci-static/resources/view/router-cot/settings.js`, menu and ACL JSON parse
with `jsonfilter`, rpcd picked up the ACL.

**The validators are the reason this file exists.** Two of the three ways to
misconfigure this daemon produce a service that starts cleanly and then
misbehaves only where you cannot see it:

- `stale <= interval` -> the marker expires between updates and blinks on
  and off in ATAK. The form now cross-checks the two fields, parsing Go
  duration syntax so it agrees with `time.ParseDuration` rather than
  inventing its own grammar.
- no interface -> an unpinned send leaves by the WAN uplink. The form
  requires one unless automatic selection is on, and labels automatic
  selection with what it actually does.

⚠️ Anything added to this form needs a matching line in `router-cot.init` or it
silently does nothing: the daemon has no UCI parser (D9), so the init script
is the only reader of `/etc/config/router-cot`.

### Incidentally confirmed

`published=111 withheld=40 failed=0` over the previous service run. The
earlier 25 s `listen` that showed only tablet traffic was explained by
`loopback '0'` — a sender cannot see its own multicast — not by a fault.

## D11 — Upstream TAK server is an explicit, bounded, second destination (2026-12-09)

Eric asked for reporting to a WAN TAK server (official TAK Server,
`takserver.steintak.com`), with memory in mind. The design, and why:

- **Opt-in only.** Nothing changes unless `tak_server` is set. The startup log
  names the destination and says it is routed via the WAN. SPEC §15 "no WAN
  location transmission by default" holds.
- **Latest event only, never a queue.** `takserver.Client.Offer` replaces the
  pending event; a down link costs one event's worth of memory however long
  it lasts. A position is worthless once a newer one exists, and a backlog
  replayed on reconnect would arrive stale. An event that passes its own CoT
  stale time while waiting is dropped, not sent — the timestamps would still
  be true, but a server receiving it would only push a dead marker.
- **Never blocks the local publisher.** The server link runs on its own
  goroutine behind a write deadline; `onFix` hands it bytes and moves on.
  Local multicast still decides whether a fix "published"; the server only
  counts on its own in server-only mode (no `interface`, which is now
  permitted when `tak_server` is set — a fixed site with no local ATAK users).
- **Inbound is drained and discarded.** A TAK server streams every other
  client's CoT down the connection, starting with a `t-x-takp-v` protocol
  negotiation we never answer, so the stream stays XML. Not reading would
  fill the server's send buffer until it dropped us. 2 KiB buffer, nothing kept.
- **XML, newline-framed.** Same bytes as the multicast datagram plus `\n`.
  TAK Server's streaming input parses concatenated documents.

### One dependency, chosen deliberately

`software.sslmate.com/src/go-pkcs12` **v0.7.4**, BSD-3-Clause, MIT-compatible.
TAK servers hand out `.p12` bundles and the Go standard library cannot read
them; making every operator run `openssl pkcs12` first is a worse trade than
one small audited dep. v0.8.0 requires Go 1.26, which an OpenWrt buildroot
will not have for a while, so it is pinned to the last Go 1.19-floor release.
Both decode the modern PBES2/AES bundles OpenSSL 3 writes and the legacy
RC2/3DES ones older TAK tooling produced.

`DecodeTrustStore` only accepts Java-style trust stores (cert bags tagged with
the Oracle trust OID). TAK Server's `truststore-root.p12` is one. A cert-only
`.p12` from plain `openssl pkcs12 -export -nokeys` is not, and the error now
says to export it as PEM and use `tak_ca` instead.

### Cost, measured

Stripped `linux/arm64` binary: **3.0 MB → 5.2 MB** (+2.2 MB for `crypto/tls`,
`crypto/x509` and the PKCS#12 decoder). Not measured yet on the router:
resident memory with a live TLS session. Expect low single-digit MB over the
current baseline; verify with `grep VmRSS /proc/$(pidof router-cot)/status`
before and after enabling `tak_server`. 512 MB RAM / 256 MB NAND is not
tight, but the number should be in this file, not assumed.

### Verification modes, and why "chain" exists

`tak_verify`:

| mode | checks | when |
|---|---|---|
| `full` (default) | CA chain + hostname | server cert names what you dial |
| `chain` | CA chain, hostname ignored | the TAK norm: cert CN is an internal name or IP |
| `none` | nothing | bench only; warns on every start |

`chain` is spelled in Go as `InsecureSkipVerify` + our own `VerifyConnection`,
because Go's verifier couples chain and hostname. The line that matters there
is `KeyUsages: serverAuth`: every enrolled ATAK user holds a certificate from
the *same* CA, and without the key-usage check any of them could stand up a
convincing fake server. `TestTLSChainRejectsClientCertPosingAsServer` pins it.

Trust source precedence: `tak_ca` (PEM) → `tak_truststore` → CA chain embedded
in the client `.p12` → system roots. Enrolment bundles usually embed the chain,
so the common case needs only the one file and its password.

### 🔴 TLS 1.3 reports a rejected client certificate *after* a successful write

Found by the test suite, not by reading the code. Under TLS 1.3 the client's
handshake completes before the server has judged the client certificate. A
bad or missing certificate therefore arrives as a **read** error
(`remote error: tls: certificate required`) moments after a `Write` that
returned success. The first version counted that event as sent; the server
never parsed it.

Now any write on a connection that dies inside `shortLived` (10 s) is treated
as unconfirmed and re-queued (unless something newer has arrived), so it is
retried on the next connection rather than lost. The cost is an occasional
duplicate when a healthy server happens to close early; a duplicate CoT event
with the same UID and timestamps is idempotent, a lost one is a gap. The log
line also carries a plain-language hint for the rejection, because
`certificate required` at 3 a.m. does not say "wrong .p12".

**Lesson: a successful `Write` on a TLS connection proves the bytes left,
not that the peer accepted the session.**

### Secrets handling

The `.p12` password sits in `/etc/config/router-cot` like every other LuCI
managed credential (PPPoE, Wi-Fi PSK). The init script passes it to the
daemon via `procd ... env ROUTER_COT_TAK_P12_PASSWORD`, not on the command
line, so `ps` does not show it. The LuCI field is a password input.

### Hardware run (2026-12-09, GL-MT3000, build 0b1f8c2)

TLS sink standing in for a TAK server (Go, requires a client cert, echoes
a `t-x-takp-v` negotiation event like TAK Server does), **run on the router
itself** — see the firewall note below for why. Identity was an OpenSSL 3
`.p12` (key + cert + CA, PBES2/AES), password `atakatak`, trust a PEM CA,
`verify=full` against an IP SAN.

```
tak       tls://10.73.0.1:8089 (routed, normally via the WAN uplink)
          identity /etc/router-cot/user.p12 (CN=chioff-rtr-test, expires 2027-01-08)
          trust    ca /etc/router-cot/ca.pem, verify=full
tak server 10.73.0.1:8089: connected (tls TLS 1.3, server cert takserver.internal)
first event published: router-cot-ebb77e1c-... (524 bytes, sent=[br-lan])
sink: RX 525B: <event version="2.0" uid="router-cot-ebb77e1c-..." how="m-g" ...
```

- The OpenSSL cert-only "truststore" was refused with the PEM-export hint,
  as designed; the PEM CA path and the full-verify path both worked.
- Password reached the daemon via `environ` (1 hit) and not `ps` (0 hits).
- Outage behaviour: 10 failed attempts produced 2 log lines (attempt 1 and
  10), backoff reached 2 m, nothing queued.
- Multicast to `br-lan` and the TLS stream carried identical bytes plus `\n`.

**Memory, measured:** `VmRSS` 3,980 kB before (build fda3f3b, no TLS) →
6,156 kB at start with the TLS client → 6,800 kB `VmHWM` after a few
minutes connected. **About +2.8 MB resident for the TLS path**, on a box
with ~390 MB free. Binary +2.2 MB on a 195 MB-free overlay. Not a constraint.

### 🔴 The shipped config overrode D10

Reading the sink's capture: a *fixed* position went out as `how="m-g"`. The
shipped `router-cot.config` had `option how 'm-g'` as a literal default, and
the init script passes any set value, which beats the daemon's static-mode
`h-e`. Every fixed-position node configured from the shipped file has been
claiming a GPS origin. Now `option how ''` with a comment; the LuCI field
already said "leave empty". Fixed on the bench router too.

**Lesson, again: read your own traffic.** The code was right, the tests
were right, the default *configuration file* was the bug.

### ⚠️ macOS application firewall eats inbound to unsigned binaries

First attempt ran the TLS sink on the Mac (`openssl s_server` from
Homebrew). The router showed the TCP session `ESTABLISHED`; the server never
saw a connection; the client timed out in the handshake. The kernel
completes the handshake, the app firewall drops the payload. This is the
mechanism behind the earlier "Mac does not receive on its USB-ethernet leg"
open item — not a router-cot or bridge fault. Either allow the binary in
System Settings → Firewall, or run the peer on the router.

### 🎯 Live against the real TAK Server (2026-12-09 00:25 CST)

Eric produced a quick-connect link (`tak://com.atakmap.app/enroll?host=
takserver.steintak.com&username=…&token=…`, 15-minute token). `router-cot
enroll` was written against the documented flow and run **on the router**:

```
enroll: server takserver.steintak.com verified (sha256 AE:A0:3E:20:…:8C)
enroll: generating RSA-2048 key
enroll: issued CN=chioff-mesh-01muehl, expires 2028-12-06, 2 CA certs
```

then, with the printed `uci set` lines applied:

```
tak server takserver.steintak.com:8089: connected (tls TLS 1.3, server cert takserver)
first event published: router-cot-ebb77e1c-… (531 bytes, sent=[br-lan])
```

`ESTABLISHED 192.168.1.23 → 52.14.226.150:8089` over the 5 GHz STA uplink,
still up after the heartbeat, no disconnects. `verify=full` passed, so the
server certificate does name the host despite CN=`takserver`. RSS 8.5 MB.

Enrollment protocol as implemented and accepted by the official server:
`GET /Marti/api/tls/config` (Basic auth username:token, XML `nameEntries`
giving O/OU), CSR with CN=username, `POST /Marti/api/tls/signClient/v2?
clientUid=<our UID>&version=…` with body = base64 DER CSR, content type
`application/pkcs10`; JSON reply `signedCert`, `ca0`, `ca1`. RSA-2048 because
the official server has historically only signed RSA and ATAK uses it.
Trust for port 8446 is the operator's call — `-ca`, `-fingerprint`, or
trust-on-first-use with the fingerprint printed — because the CA is the
thing enrollment is fetching. Credentials go only on a verified connection;
redirects are refused.

**Confirmed end to end (00:33 CST):** CHIOFF-RTR appeared on Eric's ATAK
emulator, which is connected to the server and receives no UDP multicast.
The only path to that screen is TAK Server parsing our XML on the 8089 TLS
input and relaying it. SPEC §8's "TCP/TLS server connectivity is outside
MVP" is now done beyond the MVP, and the on-server marker is the same UID as
the mesh one, so a client seeing both draws one marker.

### Still not done

- LuCI `FileUpload` into `/etc/router-cot` (ACL added: `cgi-io upload`,
  `file write /etc/router-cot/*`) is written to the documented pattern but
  has not been clicked on the router.

## D12 — Router telemetry rides in the position event, opt-in per field (2026-12-09)

Eric asked how router info (stats, IPs) could go into our CoT and how ATAK
would show it. SPEC §16 lists telemetry as future work; node-level telemetry
was pulled forward (SPEC amended), mesh telemetry was not.

**Decision.** `-telemetry field,field,…` (UCI `list telemetry`) adds two
things to every event, and nothing unless fields are named:

1. a short summary appended to `<remarks>`, after the operator's own text;
2. a `<__routercot v="1">` detail element carrying the same readings as
   attributes, for a plugin or dashboard to parse.

Fields: `uptime`, `load`, `memory`, `temperature`, `clients`, `uplink`,
`traffic`, `lan_ip`, `wan_ip`. There is no `all`: the set includes addresses,
and a shorthand would let a later release widen what an existing config
discloses.

### What ATAK does with detail elements (source read, not device-tested)

Read from the ATAK-CIV source at the pin in the macTAK checkout (`9f6893d`),
`com/atakmap/android/cot/detail/*` and `cotdetails/CoTInfoView.java`. Our
marker has no `__group`, so it is not a TAK contact and opens the ordinary
marker details pane (`CoTInfoBroadcastReceiver` → `CoTInfoView`).

| carrier | ATAK behaviour |
|---|---|
| `<remarks>` | shown in the details pane; `MapItem.setRemarks` also extracts `#hashtags` |
| `<status battery>` | shown as `NN%` in the details pane for 0–100. Unused: the Beryl has no battery |
| `<takv>` | stored (`takv_device`, `takv_os`…), displayed only by `ContactProfileView`, i.e. for TAK contacts — invisible on our marker |
| `<link relation="r-u" url>` | stored as an associated URL; where it surfaces was not traced |
| unknown element | `CotDetailManager` hands it to `OpaqueHandler`, which keeps it on the item and re-emits it. Not displayed |

So remarks is the only stock-visible carrier, and a custom element survives
without being shown. That is why both are sent.

### No sensor history or graphing in ATAK core

Checked because it would have changed the design. `<sensor>` is a camera
field-of-view cone (azimuth, fov, range) with a video-URL pane, for type
`b-m-p-s-p-loc`. Track history stores position, altitude, speed, bearing and
ce/le per crumb and nothing else. The only chart in the app is the route
elevation profile, and `app/build.gradle` pulls in no charting library.
`GetCotHistoryRequest` fetches a UID's past events from a TAK server but does
not plot them. Our `a-f-G-E-S` type selects a symbol and unlocks no sensor UI.

A plugin could draw graphs through `ExtendedInfoView`, the hook for adding a
view to the marker details pane; it would read `<__routercot>`. **Decided
2026-12-09: graphs happen outside ATAK, and the FOV cone is not used.** Do not
smuggle a metric into `hae` or `track` to reach the elevation chart; that is
the fabrication the GNSS rules forbid.

### OpenMANET precedent: the data, yes; in CoT, no

Read from GitHub (`OpenMANET/openmanetd`, `OpenMANET/protobufs`, both GPL-3.0;
facts only, D4). The local clones named in AGENTS.md are not on m2uehlair.

- **Its CoT carries no telemetry.** The node marker (`a-f-G-U-U-S-R`, TAK
  protobuf) has contact, `__group`, `takv` (device = hostname, platform =
  board model), track and `precisionlocation`. No remarks, no custom detail.
  The camera event adds `<sensor>` and `__video`.
- **It does collect the same things, for its own web UI.** The
  `openmanet.dashboard.v1` API reports uptime, CPU load percent, memory
  total/used (total − available), overlay storage, CPU temperature and
  per-interface rx/tx byte counters; `openmanet.service.v1` has per-station
  signal, bitrate and byte counts.
- **It gossips node facts mesh-wide over alfred**, not CoT: hostname, IP,
  position, and each node's batman-adv neighbours with TQ/throughput every
  15 s, treated as stale after three intervals.
- **Its sourcing matches ours**, arrived at independently: `/proc/uptime`,
  `/proc/meminfo` MemTotal/MemAvailable, `thermal_zone0/temp`, and
  `ubus call iwinfo …` through an injectable executor. It differs in
  reporting zero or a negative sentinel for a missing value; we omit.

There is therefore no CoT convention to align with. If SPEC §16 OpenMANET
integration happens, its alfred `MeshNeighbors` record is the thing to read
for link telemetry.

### Sources and the honesty rule

Same rule as GNSS: a value that cannot be read is absent, never zero.
Attributes in `<__routercot>` are strings for that reason — several have a
legitimate zero (`load15="0.00"`, `wifi_clients="0"`), so an omitted
attribute has to mean exactly "not reported".

| field | source | notes |
|---|---|---|
| `uptime` | `/proc/uptime` | whole seconds |
| `load` | `/proc/loadavg` | 1/5/15 in the element, 1-minute in remarks |
| `memory` | `/proc/meminfo` | `(MemTotal − MemAvailable) / MemTotal`. Not MemFree, which ignores reclaimable cache |
| `temperature` | `/sys/class/thermal/thermal_zone*/temp` | hottest zone; readings outside −50…150 °C discarded |
| `lan_ip` | kernel, per `-interface` | the egress list *is* the LAN list. None in server-only mode |
| `uplink` | `/proc/net/route` + iwinfo | interface of the lowest-metric IPv4 default route |
| `wan_ip` | kernel, uplink interface | the address upstream assigned. **Not a public address behind NAT**; we do not query an outside service |
| `traffic` | `/sys/class/net/<if>/statistics/{rx,tx}_bytes` | LAN interfaces and uplink; counters since interface creation |
| `clients` | `ubus call iwinfo devices/info/assoclist` | stations on `Master`-mode interfaces only; wired clients are not counted |

### 🔴 An AP interface also reports a "signal"

Sampling the bench router before writing the parser: `iwinfo info` on
`phy0-ap0` (mode `Master`) returned `"signal": -36`, an average over its
clients. Taking `signal` from whatever interface holds the default route
would have published that as an uplink RSSI on any router whose uplink
bridges through an AP-mode device. RSSI is read only when the interface is
in `Client` mode and the value is negative (iwinfo reports 0 with no
station). Pinned by `TestUplinkRSSIOnlyFromAClientInterface`.

Likewise the STA interface has a one-entry assoclist (its own AP), so a
client count over every wireless device would have been one too high.

### Design constraints

- **Never delays a position.** A background collector samples every 30 s;
  the publisher takes the latest sample. `ubus` calls have a 3 s timeout, a
  whole sample 10 s. The one synchronous sample is at startup, so the first
  event already carries telemetry; a hung `ubus` there costs at most 10 s once.
- **Never triggers a position.** The reporting gate sees fixes only.
- **Never presents an old sample as current.** A sample older than 90 s is
  not attached.
- **Never fragments.** `maxEventBytes = 1400`: if the event with telemetry
  is larger it is sent without, with one log line. Fragmented multicast is
  lost whole if any piece is, and the position matters more.
- **Fails closed per field.** A client count with one radio unreadable is
  withheld, not undercounted.
- **Logs transitions, not repeats**, keyed on the field rather than the
  message text (the `publisher.note` lesson).
- **Warns when addresses will leave the local network**: `lan_ip`/`wan_ip`
  with `-tak-server` or `-auto-interfaces`.
- No new dependency. `ubus` is exec'd; without it (non-OpenWrt) the Wi-Fi
  fields are simply absent. Stripped `linux/arm64` binary 7.08 → 7.21 MB.

### Hardware dry run (2026-12-09, GL-MT3000)

A test build run from `/tmp` with `-dry-run`, a fixed coordinate and a
throwaway UID file, so it neither transmitted nor competed with the running
service for the receiver. All nine fields enabled:

```
up 1h1m | load 0.00 | mem 24% | 59C | wifi clients 1
lan br-lan 10.73.0.1 rx 155M tx 220M
uplink phy1-sta0 -61dBm 192.168.1.23 rx 221M tx 141M
```

Values agree with direct reads taken minutes earlier (`cpu-thermal` 59032,
one station on `phy0-ap0`, STA signal −59). **Event size 1032 bytes** with a
13-character remark, against 534 without telemetry.

### Deployed and captured on the wire (2026-12-09 00:52 CST, GL-MT3000)

Installed with `scripts/install.sh` (build `2c142f8-dirty`), then
`uci add_list router-cot.main.telemetry=…` for all nine fields and a start.
The init script passed nine `-telemetry` flags (checked in
`ubus call service list`), the daemon logged the field list and the
addresses-leave-the-network warning, and no field was reported unavailable.

```
first event published: router-cot-ebb77e1c-… (1029 bytes, sent=[br-lan])
```

531 bytes before telemetry. A heartbeat datagram captured from the Mac on
`en6` (Python listener joined to `239.2.3.1:6969`) was 1027 bytes and carried
both the remarks summary and `<__routercot>` with a live GNSS fix:

```
up 1h8m | load 0.01 | mem 24% | 58C | wifi clients 1
lan br-lan 10.73.0.1 rx 176M tx 229M
uplink phy1-sta0 -59dBm 192.168.1.23 rx 229M tx 159M
```

RSS 10.9 MB with the TLS session up (8.5 MB before). The same events go to
`takserver.steintak.com`; that path was not inspected from the server side.

Incidentally: the receiver had lost its fix 25 minutes earlier (PDOP 19, 5
satellites) and the old build had been withholding the whole time. The fix
returned 72 s after the restart. Nothing to do with telemetry, but it is why
the marker was not updating beforehand.

Also incidental: the Mac *can* receive the group on its USB-ethernet leg
with the system `python3`, which fits the firewall explanation above (signed
binary), and gives a no-install way to read our own traffic.

### 🔴 The LuCI page could not save anything

Found while testing the new tab. With `br-lan` configured and nothing
edited, **Save** failed:

```
Option "Egress interface" contains an invalid input value.
Pick at least one interface, or enable automatic selection.
```

LuCI validates a `DynamicList` one entry at a time, and that includes the
empty "add another" box. The `interface` validator judged emptiness from the
`value` it was handed, so the empty add-box read as an empty list and the
whole form was refused. It now asks the widget for the list
(`this.formvalue(section_id)`).

Verified in the browser on the router after pushing the fixed file: the
form saves with `br-lan` present, and removing `br-lan` and saving is still
refused with the same message. **Lesson, the same one again: the form had
been looked at, not saved.**

### LuCI "Router info" tab, checked on the router

The tab renders, and the `MultiValue` shows the nine fields read back from
the UCI list. Deselecting `wan_ip` and pressing **Save** (staged, not
applied) produced this delta under `/var/run/rpcd/uci-*/router-cot`:

```
-router-cot.main.telemetry
|router-cot.main.telemetry='uptime'
…seven more…
|router-cot.main.telemetry='lan_ip'
```

A proper list, which `_multi` turns into flags. The staged changes were
reverted from the UI; the committed config and the running service were not
touched. The same Save also staged LuCI's own normalisations (dropping
`auto_interfaces '0'` and `loopback '0'`, writing `min_sats`/`require_3d`
defaults). Harmless, but expect them in the first real Save & Apply.

### Not done

- **Not yet confirmed in ATAK.** The bytes are on the wire; how the remarks
  render in the marker details pane, and whether the element survives a TAK
  server relay, are still from reading ATAK source.
- **Save & Apply** from the Router info tab was not pressed (it restarts the
  service); only Save and the staged delta were checked.
- Not exercised: wired uplink, multiple egress interfaces, a router with no
  default route, a non-OpenWrt host, the 1400-byte fallback on hardware.
