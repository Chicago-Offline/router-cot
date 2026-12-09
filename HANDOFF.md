# HANDOFF — router-cot

**Last updated:** 2026-12-08 ~21:10 CST, by Relay (chioff agent, MuehlMini).
Read `docs/SPEC.md` for the goal and `docs/research.md` for verified findings
and decisions D1–D4.

## State: hardware bring-up DONE. No Go code yet.

The GL-MT3000 is on the network, time-synced, and **streaming real NMEA from
the u-blox**. The blocker that stopped the previous session is resolved. The
next person can start writing `internal/gnss` against a live receiver.

### Current router config (applied, verified, persisted)
| item | value |
|---|---|
| LAN | `10.73.0.1/24` (D2) |
| 2.4 GHz AP SSID | `chioff-mesh`, **open / no encryption** (D1) |
| DHCP lease | 10m |
| uplink | 5 GHz STA → upstream, NAT via `wan` zone |
| GNSS | `/dev/ttyACM0`, `kmod-usb-acm 6.12.112-r1` installed |
| clock | NTP-synced |

🔴 **The AP is open.** Eric's deliberate bench choice. Must be closed before
any field use.

## Access path

```
MuehlMini  --ssh/tailscale-->  m2uehlair  --USB ethernet (en6)-->  GL-MT3000
```

The router has **no route from MuehlMini**. Always go through m2uehlair.

```sh
# from m2uehlair:
ssh -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null root@10.73.0.1
```

- m2uehlair `en6` → `10.73.0.170`; router → `10.73.0.1`.
- Interface pinning (`ssh -b`) is **no longer needed** — D2 removed the
  `192.168.1.1` ambiguity. There is no `known_hosts` entry for the router, so
  pass `StrictHostKeyChecking=no` or accept the key once.
- Key auth works from m2uehlair. `scp` does **not** — dropbear has no
  sftp-server. Use `scp -O`, or pipe: `ssh ... 'cat > /root/f' < f`.
- m2uehlair has **no passwordless sudo**.
- m2uehlair sleeps and drops off Tailscale. If `100.115.51.25` is 100% loss,
  ask Eric to wake it (`caffeinate` keeps it up).

### 🔴 Shell-quoting trap on the double hop
`ssh mac "ssh router '...'"` expands `$(...)` **on the Mac**, not the router.
`$(cut -d. -f1 /proc/uptime)` silently becomes empty because macOS has no
`/proc`. Either escape it, or — better — ship a script file and run that.

### 🔴 Missing busybox applets on this firmware
No `timeout`, no `stty`. A `timeout 20 cat /dev/ttyACM0` looks exactly like
"the receiver sent nothing". Use `head -c N /dev/ttyACM0` for bounded reads.

## Changing the network config remotely — use the safety net

`scripts/arm.sh` / `netrestore.sh` / `disarm.sh` implement a cron-driven
dead-man restore, and `scripts/applyd1d2.sh` is the worked example of applying
a self-severing change **from cron** so it survives losing your own link.
Deadlines are measured in `/proc/uptime`, never wall clock.

```sh
sh /root/arm.sh 1800        # back up + arm, 30 min
# ... schedule the change via cron, let it run, verify ...
sh /root/disarm.sh          # keep it
```

This already saved the session once. Details in `docs/research.md`.

## Settled facts (don't re-derive)

- **Upstream OpenWrt 25.12.6**, kernel 6.12.112, `mediatek/filogic`, `aarch64`.
  Not stock GL.iNet.
- **Package manager is `apk`**, not opkg → target APK first (D3).
- **GNSS is `1546:01a7` u-blox 7**, native USB → cdc-acm. `$GP` talker only,
  ~1 Hz GGA. No `$GN`/`$GL`.
- **`/dev/serial/by-id/` does not exist** — OpenWrt has no udev. Device
  identification strategy is an open decision (see research.md).
- **Multicast is fine:** `br-lan` has MULTICAST, IGMP v3 active.
- **openmanetd is GPL-3.0** (D4) — read it, never copy it. router-cot is MIT.
- Their shipping CoT type is **`a-f-G-E-S`**, not the spec's `a-f-G-E`.
- **Multicast egress must be interface-pinned**, or a router with a WAN uplink
  sends the marker out the WAN. Non-negotiable for a travel router.
- Prior art is local: `~/src/dmr-cot` (working CoT XML + TAK protobuf codec,
  verified ATAK interop), `~/src/openmanet-*`, `~/src/openwrt`.

## Secrets — keep them out of this repo
`uci show wireless` contains the upstream Wi-Fi PSK in cleartext. Nothing
sensitive has ever been committed. **Do not commit raw `uci show`, preflight
output, or NMEA captures** — the NMEA contains a residential address.
Summarize instead.

## Next steps, in order
1. Decide the device-identification strategy (no `by-id` on OpenWrt).
2. Write `internal/gnss`: read `/dev/ttyACM0`, parse GGA/RMC/GSA/GSV, expose a
   fix with validity, SV count, HDOP, MSL + geoid → HAE. Test against a
   captured `$GP` sentence corpus.
3. Then `internal/cot` — port codec knowledge from `~/src/dmr-cot`
   (Python; port, don't vendor), default type `a-f-G-E-S` pending ATAK check.
4. Then multicast egress with **mandatory interface binding**.
5. Validate against real ATAK before fixing the default wire format (SPEC §8).
   Modern ATAK defaults to TAK protobuf mesh datagrams; XML is still accepted.

## Standing rules
- 🔴 Do not create GitHub issues or PRs without Eric's explicit per-filing
  approval (workspace rule, set 2026-12-02).
- Hardware acceptance criteria (SPEC §15) require physical testing. Do not mark
  them done from emulation.
- Never fabricate GNSS values — no 0,0 substitution, no invented accuracy.
