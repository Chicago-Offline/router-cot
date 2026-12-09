# HANDOFF — router-cot

**Last updated:** 2026-12-09, after adding the upstream TAK server path.
Read `docs/SPEC.md` for the goal and `docs/research.md` for verified findings
and decisions D1–D11. `README.md` is current and describes the shipped service.

## State: shipped and running on hardware; TAK server path written, untested live

| area | status |
|---|---|
| GNSS (`internal/gnss/nmea`) | done, live on the u-blox 7, sysfs device selection |
| fixed position (`internal/gnss/static`) | done, D10 |
| CoT builder (`internal/cot`) | done, validated against ATAK-CIV on a Tab Active3 |
| pinned multicast + unicast (`internal/transport`) | done; unicast not yet exercised on hardware |
| adaptive reporting (`internal/report`) | done, quality-gated |
| **TAK server client + `enroll` (`internal/takserver`)** | **live against takserver.steintak.com:8089 from the GL-MT3000; enrolled via tak:// link** |
| procd service + UCI + install scripts | done, verified on the GL-MT3000 |
| LuCI app | done and verified on hardware; **new TAK server tab and file upload not yet clicked on the router** |
| SPEC §12 status JSON, §14 CI | not started |

## What was just added (2026-12-09)

`option tak_server host:port` streams the same CoT XML to a TAK server over
TLS (client cert from a `.p12`) or plain TCP. Design is D11 in research.md;
the short version: opt-in, latest-event-only (bounded memory), never blocks
local publishing, drains inbound, reconnects forever. One new dependency,
`go-pkcs12` v0.7.4 (BSD-3). Binary grew 3.0 → 5.2 MB; RSS +2.8 MB measured on the router.

Server-only mode is now legal: `tak_server` set and no `interface`.

### 🔴 Finding worth knowing before you debug it
Under TLS 1.3 a rejected client certificate surfaces as a *read* error right
after a *successful* write. The client re-queues the last write when a
connection dies inside 10 s so the event is retried, not lost. The log line
carries a hint. See D11.

## Next steps, in order

1. Confirm from the server side that CHIOFF-RTR appears (server UI or an
   ATAK connected to steintak). The bench router is currently configured
   to stream there with the enrolled cert `chioff-mesh-01muehl` (expires
   2028-12-06) in `/etc/router-cot/`.
2. Click through the LuCI **TAK server** tab on the router: upload a `.p12`
   via the file widget, confirm it lands in `/etc/router-cot/` and the saved
   path is what the init script passes.
3. Unicast delivery on hardware (still unexercised).
4. SPEC §12 status output; SPEC §14 CI.
5. **Future, deliberately deferred (2026-12-09):** `tak://com.atakmap.app/preference?keyN&typeN&valueN`
   links (ATAK preference bundles; the server operator can issue one with the
   enrolment QR). Only `locationCallsign` maps to anything we have
   (`callsign`). Do **not** emit `locationTeam`/`atakRoleType` as `<__group>`:
   the marker is equipment, not a user, and a human role on a router is the
   impersonation SPEC §7 forbids. The update-server keys are ATAK APK plumbing.
   Shape when it is wanted: `router-cot preference -url '…'` that maps known
   keys to printed `uci set` lines (D9) and lists the rest as ignored; later a
   channel for remarks/interval/stale pushed from the server side.

## Access path (unchanged)

```
MuehlMini  --ssh/tailscale-->  m2uehlair  --USB ethernet (en6)-->  GL-MT3000 10.73.0.1
```

- From m2uehlair: `ssh root@10.73.0.1` (key installed). From MuehlMini:
  `ssh -J m2uehlair root@10.73.0.1` works now that the Mac's key is on the
  router (ProxyJump authenticates from the originating host — see research.md).
- `scp` needs `-O` (dropbear has no sftp-server), or pipe through `ssh ... 'cat > f'`.
- No `timeout`, no `stty` in this busybox. `head -c N /dev/ttyACM0` for bounded reads.
- `scripts/install.sh -H root@10.73.0.1` cross-compiles and pushes everything,
  including the LuCI app; it never overwrites an existing `/etc/config/router-cot`,
  so **new UCI options must be added by hand** on an already-installed router.
- `scripts/arm.sh` / `disarm.sh` are the dead-man restore for network changes.

## Settled facts (don't re-derive)

- Upstream **OpenWrt 25.12.6**, `apk`, `mediatek/filogic`, aarch64. Not stock GL.iNet.
- GNSS `1546:01a7` u-blox 7, cdc-acm, `$GP` only, ~1 Hz. No `/dev/serial/by-id`.
- ATAK accepts our plain XML on `239.2.3.1:6969`; ATAK itself transmits
  TAK Protocol v1 protobuf. Both coexist on the group.
- Multicast egress is interface-pinned; there is no default interface.
  `router-cot interfaces` on this box lists `phy1-sta0` (the WAN STA) too.
- procd: stdout → `daemon.info`, stderr → `daemon.err`. `logread -p` does
  not filter on 25.12; grep the text.
- openmanetd and dmr-cot are GPL-3.0 — read, never copy (D4, D7).
- The daemon has no UCI parser (D9). Every option needs a line in
  `router-cot.init` or it does nothing.
- 🔴 The bench AP `chioff-mesh` is **open**. Close before field use.
- The macOS app firewall silently drops inbound payloads to unsigned
  binaries on m2uehlair; run test peers on the router, not the Mac.
- `~/src/openwrt` and `~/src/openmanet-*` from AGENTS.md live on MuehlMini,
  not m2uehlair; fetch upstream files from GitHub raw when working here.

## Secrets — keep them out of this repo
`uci show wireless` has the upstream PSK; NMEA captures contain a residential
address; `/etc/config/router-cot` now may contain a `.p12` password. Summarize,
never paste raw.

## Standing rules
- 🔴 No GitHub issues or PRs without Eric's explicit per-filing approval.
- Hardware acceptance criteria (SPEC §15) require physical testing.
- Never fabricate GNSS values — no 0,0, no invented accuracy.
- No WAN transmission by default. `tak_server` is the deliberate exception
  and must stay opt-in.
