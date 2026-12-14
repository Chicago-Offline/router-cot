# HANDOFF — router-cot

**Last updated:** 2026-12-14, after implementing SPEC §12 runtime status.
Read `docs/SPEC.md` for the goal and `docs/research.md` for verified findings
and decisions D1–D12. `README.md` is current and describes the shipped service.

## State: shipped and running on hardware; TAK server path written, untested live

| area | status |
|---|---|
| GNSS (`internal/gnss/nmea`) | done, live on the u-blox 7, sysfs device selection |
| fixed position (`internal/gnss/static`) | done, D10 |
| CoT builder (`internal/cot`) | done, validated against ATAK-CIV on a Tab Active3 |
| pinned multicast + unicast (`internal/transport`) | done; unicast not yet exercised on hardware |
| adaptive reporting (`internal/report`) | done, quality-gated |
| **TAK server client + `enroll` (`internal/takserver`)** | **done: enrolled via tak:// link, streaming to takserver.steintak.com:8089, marker confirmed on a server-connected ATAK** |
| procd service + UCI + install scripts | done, verified on the GL-MT3000 |
| LuCI app | Router info tab checked on the router; 🔴 the form could not save at all until the `interface` validator was fixed (D12). **TAK server tab file upload still not clicked** |
| **router telemetry (`internal/telemetry`, `<__routercot>`)** | **deployed on the GL-MT3000 and captured on the wire (1027 B); rendering in ATAK not yet confirmed** |
| SPEC §12 status JSON | implemented: private `/var/run/router-cot/status.json`, `router-cot status`; unit-tested, not yet deployed on hardware |
| SPEC §14 CI | not started |

The bench router is currently streaming to steintak with the enrolled cert
`chioff-mesh-01muehl` (expires 2028-12-06) in `/etc/router-cot/`.

## What was just added: router telemetry (2026-12-09, D12)

`list telemetry '<field>'` (flag `-telemetry`) adds router stats to every
event: a summary appended to `<remarks>` and a machine-readable
`<__routercot v="1">` element. Fields: `uptime load memory temperature
clients uplink traffic lan_ip wan_ip`. Off unless listed; no `all`.

- Sampled every 30 s on its own goroutine; never delays or triggers a
  position. Unreadable values are omitted, never zero.
- Dropped from an event that would exceed 1400 bytes (position wins).
- **The bench router now runs build `2c142f8-dirty` with all nine fields
  on**, at Eric's request. That includes `lan_ip`/`wan_ip`, which go to the
  steintak server too since `tak_server` is set. To turn telemetry off:
  `uci delete router-cot.main.telemetry && uci commit router-cot &&
  /etc/init.d/router-cot restart`.
- The previous binary and config are in `/tmp/router-cot.prev` and
  `/tmp/router-cot.config.prev` on the router until it reboots.
- First event 1029 bytes (531 before); a datagram captured from the Mac on
  `en6` carried both the remarks summary and the element.
- Decided with Eric: graphs happen outside ATAK (it has none), and the
  `<sensor>` FOV cone is not used.

## Added before that: upstream TAK server (2026-12-09)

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

0. Telemetry in ATAK: open the CHIOFF-RTR marker and confirm the remarks
   render, on a mesh client and on a server-connected one (relay). Then
   press **Save & Apply** once from LuCI and confirm the service restarts
   with the same flags.
1. Click through the LuCI **TAK server** tab on the router: upload a `.p12`
   via the file widget, confirm it lands in `/etc/router-cot/` and the saved
   path is what the init script passes.
2. Unicast delivery on hardware (still unexercised).
3. Deploy and inspect SPEC §12 status output on the GL-MT3000; verify local permissions and the live fix/send fields. Then implement SPEC §14 CI.
4. **Future, deliberately deferred (2026-12-09):** `tak://com.atakmap.app/preference?keyN&typeN&valueN`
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
  binaries on m2uehlair; run test peers on the router, not the Mac. The
  system `python3` is signed and does receive the CoT group on `en6`.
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
