# router-cot

Standalone OpenWrt or systemd Linux service: a USB GNSS receiver (or a typed-in fixed coordinate)
becomes a Cursor-on-Target position, published to ATAK over serverless UDP
multicast.

**No internet. No TAK server. No ATAK plugin.** Plain CoT 2.0 XML on the ATAK
mesh SA group is enough — validated on hardware against ATAK-CIV on a Samsung
Galaxy Tab Active3. Optionally, the same events can *also* be streamed to an
upstream TAK server over TLS; that is the one destination designed to leave
the local network, and it is off unless you turn it on.

**Hardware target:** GL.iNet GL-MT3000 "Beryl AX" (`mediatek/filogic`, profile
`glinet_gl-mt3000`, `aarch64_cortex-a53`), OpenWrt 25.12. A systemd installation
is also available for Raspberry Pi OS and other compatible Linux systems.

- Full specification and design decisions: [`docs/SPEC.md`](docs/SPEC.md)
- Prior-art and protocol research: [`docs/research.md`](docs/research.md)
- Contributor / agent guidance: [`AGENTS.md`](AGENTS.md)
- Resuming in-flight work: [`HANDOFF.md`](HANDOFF.md)

## Status

Working and deployed. The service runs under procd, publishes on a fixed or
adaptive schedule, and has a LuCI configuration page. Open items are tracked in
[`HANDOFF.md`](HANDOFF.md) — notably unicast delivery has not been exercised on hardware. The TAK server
path, including certificate enrolment, is verified against a real TAK Server.

## How it works

```
 USB GNSS (NMEA)  ─┐
 GPSD client      ─┼─→  gnss.Fix  ─→  CoT 2.0 XML  ──┬─→  UDP 239.2.3.1:6969 (TTL 1)  ─→  ATAK
 fixed lat/lon    ─┘                                 └─→  TLS/TCP stream  ─→  TAK server (optional, WAN)
```

One CoT `<event>` per interval carrying the router's position, a persistent UID,
a callsign and a `<detail>` block. ATAK draws it as a marker and expires it
after the `stale` time.

The daemon has **no UCI parser**. `/etc/init.d/router-cot` reads
`/etc/config/router-cot` and translates it into command-line flags. A new UCI
option without a matching line in the init script does nothing.

## Install

### From this repo, over ssh (bench work)

Cross-compiles on your machine and pushes the same files the package would
install. No buildroot needed.

```sh
scripts/install.sh -H root@192.168.8.1        # install, leave stopped
scripts/install.sh -H root@192.168.8.1 -s     # install, enable and start
scripts/install.sh -H root@192.168.8.1 -n     # dry run
SSH_OPTS="-J jumphost" scripts/install.sh -H root@10.73.0.1
```

It probes the router's `uname -m`, maps it to a `GOARCH` (including
`GOMIPS=softfloat` for mips), installs the LuCI app if LuCI is present, and
**never overwrites an existing `/etc/config/router-cot`**. Remove it with
`scripts/uninstall.sh -H <host>` (add `-p` to purge config and UID).

### As an OpenWrt package

See [`packaging/openwrt/README.md`](packaging/openwrt/README.md). The Makefile
is format-agnostic — ipk on 24.10, apk on 25.12.

### Raspberry Pi OS / systemd Linux

From a machine with Go and SSH access, cross-build and install on the Pi:

```sh
sh scripts/install-linux.sh -H pi@meshpi.local
```

The target needs systemd, GNU `install`, and passwordless `sudo` for the SSH
user. Supported architectures are arm64, armv7, armv6 and amd64. The installer
does not start or enable the service, preserves an existing configuration and
UID, and refuses to replace a running service. Stop the service before an
upgrade. It does not configure networking or install GNSS drivers.

Edit `/etc/router-cot/router-cot.env` on the Pi. The file is installed
root-readable only; keep it private if it contains TAK passwords. Supply
daemon flags in `ROUTER_COT_ARGS`:

```sh
# Direct USB NMEA, on a specifically chosen LAN interface:
ROUTER_COT_ARGS="-interface wlan1 -ttl 1 -callsign MESHPI-RTR -usb-id 1546:01a7"

# Alternatively, a fixed position, using YOUR actual coordinates:
# ROUTER_COT_ARGS="-interface wlan1 -ttl 1 -lat LATITUDE -lon LONGITUDE"
```

Choose the interface for your own LAN; `wlan1` is only an example. For a
specific receiver use `-device /dev/serial/by-id/...` or its USB ID; inspect
with `router-cot devices`. Do not run gpsd or another reader against the same
serial port in direct NMEA mode. For a shared receiver use
`-gnss-provider gpsd` instead; see the GPSD section below. A missing or
invalid fix does not produce a position.
`-auto-interfaces` is an explicit alternative that sends on **all eligible
interfaces, including WAN and container interfaces**. `-ttl 1` limits multicast
to one hop, not to a particular network.

Arguments are parsed by systemd, not a shell: quote a value containing spaces
with single quotes inside the outer double quotes. The daemon's `serve -h`
lists all flags. Put TAK passwords in `ROUTER_COT_TAK_P12_PASSWORD` and
`ROUTER_COT_TAK_TRUSTSTORE_PASSWORD` environment entries in the same file,
not in command-line flags. Linux Wi-Fi client and signal telemetry requires
OpenWrt's `ubus`/`iwinfo` and is unavailable without them.

After configuration, deliberately enable and start it:

```sh
sudo systemctl enable --now router-cot
sudo systemctl status router-cot
sudo journalctl -u router-cot -f
```

Restart with `sudo systemctl restart router-cot` after edits. The UID persists
at `/var/lib/router-cot/uid`; retain that file to keep the same ATAK marker.
To remove the installation, stop and disable the service, remove
`/etc/systemd/system/router-cot.service` and `/usr/local/bin/router-cot`,
then run `sudo systemctl daemon-reload`. Configuration and UID are left in
place unless you explicitly remove them. LuCI and its GPS status/clock panel
are OpenWrt-only; no web UI is installed on the Pi.

## Configure

The following UCI and LuCI configuration applies to OpenWrt.

Web UI: **LuCI → Services → Router CoT** (tabs: General, Position, Reporting,
Network, Router info, TAK server, Identity).

The GPS status panel shows lock, satellites used/in view, position and GPS
UTC while the service is running in GNSS mode. Unknown counts are shown as
unknown; stale fixes are not displayed as current. Fixed-position mode does
not open the receiver. The panel is local to authenticated LuCI users and
does not add GPS information to CoT messages.

Or edit `/etc/config/router-cot` and `/etc/init.d/router-cot restart`. The
shipped file is annotated; the essentials:

```
config router-cot 'main'
	option enabled '0'              # safety interlock — ships off
	list   interface 'br-lan'       # REQUIRED, no default
	option position_source 'gnss'   # or 'gpsd' or 'static'
	option callsign ''              # defaults to hostname
	option group '239.2.3.1'
	option port '6969'
	option ttl '1'
	option strategy 'interval'      # or 'adaptive' or 'power-cycle'
	option interval '5s'
	option stale '5m'               # MUST exceed the worst-case report gap
	option max_age '1m'
	option type 'a-f-G-E-S'
	option how 'm-g'
```

### Sharing a receiver through GPSD

Select **GPSD (shared receiver)** under LuCI → Position, or set
`option position_source 'gpsd'` in `/etc/config/router-cot`. The daemon
connects to `127.0.0.1:2947` by default; `option gpsd_address` changes the
TCP `host:port` and `option gpsd_device` optionally selects a GPSD device
path. GPSD's TCP stream is not encrypted or authenticated, so use the local
default or a trusted network. For systemd or standalone use, the equivalent is
`-gnss-provider gpsd` with optional `-gpsd-address` and `-gpsd-device`.
Without a device selection, the first device reported is used until GPSD
reconnects; explicitly select one when multiple receivers are present.

Install, configure and start GPSD separately using the packages and service
configuration for your OpenWrt release. OpenWrt's current package ships
disabled with `/dev/ttyUSB0` as its example device; configure the actual
receiver (for example `/dev/ttyACM0`) and check its configuration before
starting it. OpenWrt may not provide `/dev/serial/by-id/`. Keep GPSD local
unless remote access is explicitly needed. The openmanet-wifi meta-package
already depends on GPSD and openmanetd connects to it. Do not run direct
NMEA readers against the same serial port. `router-cot probe` is a direct
reader too; use a GPSD client such as `gpspipe` for shared diagnostics.

GPSD mode reconnects after a server restart, withholds invalid or expired
fixes, and requires three distinct consecutive 3D fixes before trusting
receiver UTC. GPSD warns that leap seconds can still be wrong. GPSD reports
without a device identifier or without time and both coordinates in the same
TPV are not used; altitude and accuracy are included only when reported.
GPSD accuracy estimates may be calculated by GPSD and their confidence
level is not guaranteed. Satellite counts describe GPSD's reported sky
view, which can be incomplete. The `power-cycle` strategy is prohibited with
GPSD because shutting off the receiver would interrupt every client.
OpenMANET and router-cot can both emit position messages; review their
output settings if duplicate markers are undesirable. On the GL-MT3000,
router-cot and a second GPSD client were tested on hardware; the current
openmanet-wifi build does not enable OpenMANET GNSS on this board.

Two things the service refuses to do:

- **Start without an egress interface.** An unpinned multicast send leaves by
  the default route, which on a travel router is the WAN uplink — the
  operator's position would go upstream instead of to the local mesh. There is
  deliberately no default and no auto-selection. `option auto_interfaces '1'`
  exists, fans out over everything including the WAN, and is labelled as such.
- **Start with `stale` ≤ the worst-case gap between reports.** The marker
  would expire between updates and blink in and out on every client. That gap
  is `interval` in interval mode, `max_interval` in adaptive mode, and
  `interval + acquire_timeout` in power-cycle mode — checking
  the floor instead would wave through a config that reports every 5 s while
  moving, goes quiet for ten minutes when parked, and expires from every client
  in between.

The package also ships disabled. Installing it does not begin broadcasting your
physical position.

### Upstream TAK server

Set `tak_server` and the same events are also streamed to a TAK server. This is
the **one destination designed to leave the local network** — the connection
is routed like any outbound TCP session, which on a travel router means the
WAN uplink — so it is off unless configured, and the startup log says so.

```
	option tak_server 'takserver.example.com:8089'
	option tak_protocol 'tls'                        # or 'tcp' (plaintext, 8087-style)
	option tak_p12 '/etc/router-cot/user.p12'        # what the server issued you
	option tak_p12_password 'atakatak'
	#option tak_truststore '/etc/router-cot/truststore-root.p12'
	option tak_verify 'full'                         # full | chain | none
```

Or, in LuCI, upload the `.p12` on the **TAK server** tab; it lands in
`/etc/router-cot/`, which survives sysupgrade.

#### Getting the `.p12`: enrol from a `tak://` link

TAK Server's "quick connect" QR code is a `tak://com.atakmap.app/enroll?host=…&username=…&token=…`
link with a short-lived token. `router-cot enroll` does what ATAK does with
it — fetches the subject template, generates an RSA-2048 key that never
leaves the router, has the server sign a CSR on port 8446 — and writes
`/etc/router-cot/<username>.p12` plus `ca.pem`:

```sh
router-cot enroll -url 'tak://com.atakmap.app/enroll?host=tak.example.com&username=node-01&token=…' \
    -trust-on-first-use
```

It prints the `uci set` lines to finish the job. You must say how to trust
the enrolment server (`-ca`, `-fingerprint sha256`, or `-trust-on-first-use`,
which prints the fingerprint it accepted); credentials are only sent after
that check passes and redirects are never followed. The token can also come
from `ROUTER_COT_ENROLL_TOKEN` to keep it out of shell history.

What it does, and does not, do:

- **Holds one event.** While the link is down the newest position replaces the
  previous one; nothing is queued, nothing is replayed stale on reconnect, and
  a week-long outage costs one event's worth of memory. An event that passes
  its own `stale` time while waiting is dropped rather than sent.
- **Never stalls local publishing.** The server link is its own goroutine with
  a write deadline. Local multicast still decides whether a fix counts as
  published; a dead WAN cannot make a healthy mesh look failed.
- **Reconnects forever** with backoff (2 s → 2 min), and reads and discards
  whatever the server streams back — a TAK server sends every other client's
  traffic down the pipe, and not reading it would eventually get you dropped.
- **Server-only mode:** with `tak_server` set, `interface` may be left empty
  for a fixed site with no local ATAK users.

Identity is the `.p12` the server issued (or a PEM cert + key). Trust for the
server certificate is, in order: `tak_ca` (PEM) → `tak_truststore`
(the server's `truststore-root.p12`) → the CA chain embedded in your `.p12`
(enrolment bundles usually carry it) → system roots, which a private TAK CA is
not in. `tak_verify 'chain'` checks the CA but not the hostname, which is the
usual fix for a TAK server whose certificate names something other than what
you dial; it still rejects anything the CA did not issue *as a server
certificate*. `none` is for the bench and warns on every start.

The `.p12` password is stored in `/etc/config/router-cot` like any other
LuCI-managed credential and reaches the daemon through its environment, not
its command line.

### Reporting strategy

`option strategy 'interval'` (default) transmits on a timer whether or not
anything changed. Predictable and dumb: a router bolted to a mast sends an
identical packet forever, and a router in a vehicle sends one whether it
travelled two metres or two hundred.

`option strategy 'power-cycle'` is an opt-in **GL-MT3000/Linux-only** mode
for a directly attached USB GPS. It powers on the USB host, waits up to
`acquire_timeout` (default `2m`) for a valid fix that can be published, then
turns off the host for `interval` before trying again. A timeout also turns it
off and retries after the interval. For example:

```
option strategy 'power-cycle'
option interval '5m'
option acquire_timeout '2m'
option stale '30m'
```

The entire USB controller is switched, not just the GPS. The service refuses
to switch off when it detects another USB device or a hub, but do not attach
USB storage, a modem, or anything else while the strategy is running. It
restores the controller on shutdown; a separate recovery process also attempts
restoration if the daemon crashes. If recovery fails, the error is logged and
the controller may need manual rebind or a reboot. Abrupt termination of both
processes cannot be recovered by the watchdog. No battery savings have been
measured.
`-dry-run` cannot be combined with this strategy because it operates physical
hardware.

The daemon requires `stale` to exceed `interval + acquire_timeout`. Repeated
failed acquisitions or delivery failures can still leave the marker stale;
it never republishes an expired fix to keep a marker alive. Actual reports
can be farther apart than `interval`, since acquisition takes time. GPS
status and clock setting are unavailable when the receiver is off.

`option strategy 'adaptive'` transmits on *change*:

| trigger | option | default |
|---|---|---|
| travelled far enough since the last **transmitted** position | `move_threshold` (m) | 25 |
| course changed sharply, while actually moving | `turn_threshold` (deg) | 45 |
| nothing changed, but the marker must not go stale | `max_interval` | 1m |
| floor on the transmit rate, in every mode | `interval` | 5s |
| ground speed below which course is treated as noise | `min_speed` (m/s) | 1.0 |
| satellites below which movement is not believed | `min_sats` | 5 |
| ignore movement from a 2D solution | `require_3d` | 1 |

#### Why the movement triggers are gated on fix quality

Measured 2026-12-09, GL-MT3000 with a u-blox 7 indoors, **bolted to a shelf**:

```
mode=3d quality=1 sats=4/13  hdop=5.26  speed=2.57m/s course=71.44deg
mode=2d quality=1 sats=3/13  hdop=4.84  speed=2.34m/s course=unknown
mode=2d quality=1 sats=3/13  hdop=4.84  speed=2.25m/s course=unknown
```

The receiver reported 2.1–2.6 m/s of ground speed on a stationary router and
hopped 30 m in five seconds when the constellation changed under it. Ten of ten
adaptive reports in that run claimed `moved`. **`min_speed` does not save you**
— phantom speed sails past any sane floor, and the one sample that carried a
course would have fired the turn trigger on noise.

So `min_sats` and `require_3d` gate the *triggers*: a weak solution's movement
is not believed. They never gate publication — a marginal fix is still a
position you asked to transmit, and withholding it would leave a stale marker
on somebody's screen. It goes out on the heartbeat instead. Set `min_sats 0`
and `require_3d 0` to turn the check off.

Both values come straight from the receiver. Nothing is derived from DOP (D5):
HDOP is geometry, not metres.

#### Other things worth knowing before tuning

- A `move_threshold` under about **10 m** is inside the scatter of a consumer
  receiver standing still. Not enforced — an RTK receiver has every right to a
  2 m threshold — but be deliberate.
- Distance is measured from the last position that **actually reached the
  wire**, not the last one produced. A fix withheld for clock skew, or one
  whose send failed, does not move the reference — otherwise a send outage
  quietly relocates the goalposts and the trigger can never fire.
- A reference position that was itself an untrusted hop disqualifies the
  distance trigger until the heartbeat transmits a believable one. Otherwise
  the next good fix looks like a 50 m move.
- The shutdown summary counts what fired, so you can tell a tuning problem from
  a reception problem:
  `published=11 withheld=27 failed=0 [first=1 moved=10 untrusted=203]`.
  A high `untrusted` next to a low `published` means the antenna, not the
  thresholds, is the limiting factor.

With a fixed position nothing ever moves, so adaptive reduces to a heartbeat
every `max_interval`. That is usually what you want for a fixed site.

Nothing here invents a value; it only gates events the position source already
produced.

### Fixed position

Set `position_source 'static'` and supply `lat`/`lon` (and optionally `hae`).
A typed coordinate is a *human assertion*, not a measurement, so it is reported
as one: `how=h-e`, `precisionlocation/@geopointsrc="USER"`, and `ce`/`le` are
always the CoT unknown sentinel `9999999`. Accuracy is never asserted in static
mode, and altitude is omitted entirely rather than guessed.

GNSS fixes get `how=m-g` and `geopointsrc="GPS"`, with `ce`/`le` filled in only
when the provider reports them. Router-cot does not synthesize EPH/EPV from
DOP; GPSD may calculate its own estimates.

### Router telemetry

Optionally, each event can carry router stats. Off unless you list fields;
there is deliberately no "all".

```
	list telemetry 'uptime'        # time since boot
	list telemetry 'load'          # 1/5/15-minute load average
	list telemetry 'memory'        # used %, from MemTotal - MemAvailable
	list telemetry 'temperature'   # hottest thermal zone, °C
	list telemetry 'clients'       # Wi-Fi stations on this router's APs
	list telemetry 'uplink'        # default-route interface, and RSSI if it is a Wi-Fi client
	list telemetry 'traffic'       # rx/tx byte counters, egress interfaces and uplink
	list telemetry 'lan_ip'        # IPv4 of each egress interface
	list telemetry 'wan_ip'        # IPv4 of the uplink interface
```

They are sent twice in the same event:

- as text appended to `<remarks>`, after your own remarks. This is what a
  stock TAK client shows when you open the marker:

  ```
  up 1h1m | load 0.00 | mem 24% | 59C | wifi clients 1
  lan br-lan 10.73.0.1 rx 155M tx 220M
  uplink phy1-sta0 -61dBm 192.168.1.23 rx 221M tx 141M
  ```

- as a `<__routercot>` detail element for machines. ATAK does not display it,
  but keeps and forwards it, as does a TAK server:

  ```xml
  <__routercot v="1" uptime_s="3705" load1="0.00" load5="0.00" load15="0.00"
               mem_used_pct="24.3" temp_c="59.0" wifi_clients="1">
    <lan dev="br-lan" ip="10.73.0.1" rx_bytes="162867461" tx_bytes="231177125"/>
    <uplink dev="phy1-sta0" ip="192.168.1.23" rssi_dbm="-61" rx_bytes="231427860" tx_bytes="148011375"/>
  </__routercot>
  ```

Things to know before enabling it:

- **Everyone who receives the event receives the stats** — every client on the
  multicast group, and the TAK server if `tak_server` is set. `lan_ip` and
  `wan_ip` describe your network, not just the node; the daemon warns at start
  when they are enabled alongside a TAK server.
- **`wan_ip` is not your public address.** It is the address on the uplink
  interface, which behind NAT is a private one. The daemon does not ask an
  outside service what its public address is.
- **A value that cannot be read is absent, never zero.** No thermal zone, no
  AP-mode interface, no default route: the field is left out and one log line
  says why. `clients` counts Wi-Fi stations only, and is withheld entirely if
  any radio cannot be read.
- **Stats never trigger a report.** They are sampled every 30 s and ride on the
  next position event, so in adaptive mode a parked router refreshes them at
  the heartbeat.
- **Position wins over telemetry.** If an event with telemetry would exceed
  1400 bytes (long remarks, many interfaces) it is sent without, rather than
  fragmented. All nine fields on the GL-MT3000 come to about 1 kB.
- Wi-Fi fields need `ubus` and `rpcd-mod-iwinfo`, which any router with LuCI
  has. There is no history and no graphing in ATAK; graph elsewhere.

## CLI

```
router-cot serve        publish CoT on a timer (the service entry point)
router-cot devices      list candidate USB serial / NMEA receivers
router-cot probe        read N fixes from a receiver and print them
router-cot listen       join the group and dump what is on it
router-cot enroll       obtain a TAK server client certificate from a tak:// link
router-cot status       print the local runtime status JSON
router-cot interfaces   list multicast-capable interfaces
router-cot uid          show or reset the persistent CoT UID
router-cot version      build info
```

Each takes `-h`. The ones used most on a bench:

```sh
router-cot devices
router-cot probe -usb-id 1546:01a7 -count 5
router-cot serve -interface br-lan -dry-run        # print XML, transmit nothing
router-cot listen -interface br-lan -timeout 30s
router-cot serve -interface br-lan -tak-server takserver.example.com:8089 \
    -tak-p12 /etc/router-cot/user.p12 -tak-p12-password atakatak
```

`serve -dry-run` is the fastest way to see exactly what would go on the wire.
Note that a sender cannot see its own multicast unless `-loopback` is set, so an
empty `listen` on the same host is not a fault.

## Identity

The CoT UID lives in `/etc/router-cot/uid`, is minted once, and is listed in
`/lib/upgrade/keep.d/router-cot` so it survives sysupgrade. Changing it makes
every client draw a new marker and keep the old one until it goes stale.

## Logging

procd maps stdout to `daemon.info` and stderr to `daemon.err`. Routine events
(startup, first publish, a withheld fix recovering) go to stdout; only genuine
faults go to stderr.

The packaged OpenWrt and systemd services write a private, local-only JSON
snapshot to `/var/run/router-cot/status.json`, refreshed once per second.
Read it with `router-cot status` (or `router-cot status -file PATH`); the file
is mode `0600` because it may contain the router's last reported coordinates.
Manual `serve` runs can enable it with `-status-file PATH`; it is disabled by
default to preserve unprivileged runs. The snapshot includes build and
identity, provider/fix freshness, known satellite counts, destinations,
transmission counters, and the latest error. Missing GNSS values are omitted
rather than replaced with zero. No network status endpoint is opened. For
NMEA/GPSD, `gps_connected` means a receiver report arrived within the last
five seconds; `position` is the latest valid fix and can remain visible with
`fix_publishable: false` after it becomes stale.

```sh
logread -e router-cot                      # everything
logread -e router-cot | grep daemon.err    # only things that are actually wrong
```

⚠️ Filter on the `daemon.err` text, **not** `logread -p err`. On OpenWrt 25.12
`logread -p` does not filter — `-p emerg`, `-p err` and `-p debug` all returned
the identical 1240 lines on the test unit. A quiet `logread -p err` proves
nothing.

## Time

An OpenWrt router with no RTC boots in 1970, and a position stamped 1970
arrives permanently stale. Receiver time is authoritative; `max_age` rejects a
fix whose receiver time disagrees with the host clock in either direction, and
static mode refuses to publish at all if the host clock has never been set.
That catches an *unset* clock, not a *wrong* one — OpenWrt seeds from the
firmware build date, which is undetectable.

When a recent valid GPS fix is available, **Set router time from GPS** in the
status panel manually sets the system clock. This affects all services,
including TLS and logs. It is an approximate GNSS reading, not
precision time synchronization; GPS date errors cannot be independently
detected without another trusted clock. NTP may subsequently change the clock.
Nothing is set automatically, and the service does not reconfigure NTP. The
action is unavailable with a stopped service, stale GPS data or fixed-position
mode. GPS status and manual clock setting were verified on a physical
GL-MT3000 with a live fix; disconnect and no-fix UI behavior still need
hardware testing.

## Build and test

```sh
go build ./...
go test ./...
GOOS=linux GOARCH=arm64 go build -o router-cot ./cmd/router-cot
```

One third-party dependency: `software.sslmate.com/src/go-pkcs12` (BSD-3-Clause),
pinned to v0.7.4 for its Go 1.19 floor, to read the `.p12` bundles TAK servers
issue. Everything else is standard library. The TLS stack costs about 2.2 MB
of binary (3.0 → 5.2 MB stripped, linux/arm64).

## Interop note

ATAK accepts plain CoT 2.0 XML on the mesh SA group, which is what this
publishes. ATAK itself *transmits* TAK Protocol v1 protobuf (`bf 01 bf`
header). Both encodings coexist on the group. This only matters if a receive
path is ever added — nothing here needs a protobuf encoder.

## License

MIT. See [`LICENSE`](LICENSE).

`openmanetd` (GPL-3.0) and `dmr-cot` (GPL-3.0-or-later) were used as
**clean-room reference only**: protocol facts were learned from them, no source
was copied or vendored.
