# HANDOFF — router-cot

**Last updated:** 2026-12-08 ~20:40 CST, by Relay (chioff agent, MuehlMini).
Pick up here. Read `docs/SPEC.md` for the goal and `docs/research.md` for
verified findings and decisions D1–D3.

## State: pre-MVP. No Go code written yet. Nothing is half-applied.

The GL-MT3000 is in its **original configuration** — no settings were changed,
no packages installed. Only two non-mutating things happened to it:
`scripts/preflight.sh` was run (read-only), and an SSH public key for
**m2uehlair** was appended to `/etc/dropbear/authorized_keys`.

## What is already settled (don't re-derive)

See `docs/research.md` for detail and evidence.

- **Firmware is upstream OpenWrt 25.12.6**, kernel 6.12.112, `mediatek/filogic`,
  `aarch64`. Not stock GL.iNet.
- **Package manager is `apk`, not opkg.** SPEC §11/§14 assume IPK — for this
  device, target **APK first** (decision D3).
- **GNSS chipset resolved:** `1546:01a7` u-blox 7, native USB → **cdc-acm**.
  Only `kmod-usb-acm` is needed. It is NOT installed and `cdc-acm` is not
  present under `/lib/modules`. `gpsd` and `ugps` are also absent.
- **Multicast is fine:** `br-lan` has the MULTICAST flag, IGMP v3 active.
  No blocker for `239.2.3.1:6969`.
- **Prior art is local, not hypothetical:** `~/src/dmr-cot` has a working
  CoT XML + TAK protobuf codec with verified ATAK interop. `~/src/openmanet-*`
  and `~/src/openwrt` are cloned. Read those before writing new code.

## The blocking problem (diagnosed, NOT yet fixed)

The router's LAN and the upstream network both use `192.168.1.0/24`, and both
gateways are `192.168.1.1`. Its default route therefore points at its own
`br-lan`:

```
default via 192.168.1.1 dev phy1-sta0  src 192.168.1.23
192.168.1.0/24 dev br-lan    scope link  src 192.168.1.1
192.168.1.0/24 dev phy1-sta0 scope link  src 192.168.1.23
```

Result: no internet, DNS `REFUSED`, no NTP (clock sits at the Oct 17 firmware
build date), and `apk` cannot reach the repos. **Everything downstream is
blocked on this.**

### Agreed fix (approved by Eric, not yet applied)
```sh
uci set network.lan.ipaddr='10.73.0.1'        # D2: avoids 192.168.0/1/8.x,
                                              # 10.0.0.x, and OpenMANET 10.41/16
uci set wireless.default_radio0.ssid='chioff-mesh'   # D1
# encryption stays 'none' — Eric's explicit temporary bench choice.
# 🔴 This AP is OPEN. Must be closed before any field use.
uci commit && reload_config
```

Then: verify route → DNS → NTP sync → `apk update && apk add kmod-usb-acm` →
expect `/dev/ttyACM0` → read raw NMEA for a first fix.

⚠️ Always address the receiver by its `/dev/serial/by-id/` path; `ttyACM`
numbering floats across replug.

## Access path (this is the fiddly part)

The router has **no route from MuehlMini**. Reach it only via m2uehlair:

```
MuehlMini  --ssh/tailscale-->  m2uehlair  --USB ethernet (en6)-->  GL-MT3000
```

- m2uehlair: `192.168.1.185` on Wi-Fi (upstream), `192.168.1.170` on `en6`.
- Router: **`192.168.1.1` reachable only out `en6`**. Its upstream-side address
  `192.168.1.23` is firewalled (WAN zone REJECTs input) — do not target it.
- 🔴 Both the router and the upstream gateway answer to `192.168.1.1`. You MUST
  pin the interface or you will talk to the wrong device:
  - `ssh -b 192.168.1.170 root@192.168.1.1`
  - `curl --interface en6 http://192.168.1.1/`
  - This ambiguity disappears once D2 is applied.
- Key auth works from m2uehlair. `scp` does **not** — dropbear has no
  sftp-server. Use `scp -O`, or pipe: `cat f | ssh ... 'cat > /tmp/f'`.
- After applying D2, m2uehlair's `en6` holds a stale 12h DHCP lease and will
  not renew itself. Nudge it: System Settings → Network → en6 → Renew DHCP
  Lease, or replug the adapter.

**As of this writing m2uehlair is unreachable** (Tailscale `100.115.51.25`,
100% loss — laptop asleep or moved). That is the only thing stopping progress.

## Secrets — keep them out of this repo
`uci show wireless` contains the upstream Wi-Fi PSK in cleartext. A config dump
was briefly written to `docs/` and deleted before any commit; nothing sensitive
has ever been committed. **Do not commit raw `uci show` or preflight output.**
Summarize findings instead. The router admin password lives with Eric, not here.

## Suggested next steps, in order
1. Apply D1/D2 with a backup + timed auto-restore (you may drop your own link).
2. Install `kmod-usb-acm`; confirm a real fix from the u-blox before any CoT work.
3. Only then start Go: `internal/gnss` first, per SPEC §5 layout.
4. Port the CoT codec knowledge from `~/src/dmr-cot` (Python — port, don't vendor).
5. Validate against real ATAK before fixing the default wire format (SPEC §8).
   Modern ATAK defaults to TAK protobuf mesh datagrams; XML is still accepted.
   The spec's `a-f-G-E` example type is **unvalidated** — verify it.

## Standing rules
- 🔴 Do not create GitHub issues or PRs without Eric's explicit per-filing
  approval (workspace rule, set 2026-12-02).
- Hardware acceptance criteria (SPEC §15) require physical testing. Do not mark
  them done from emulation.
- Never fabricate GNSS values — no 0,0 substitution, no invented accuracy.
