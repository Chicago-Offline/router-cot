# Research notes — router-cot

Working log of upstream findings, license checks, and design decisions.
Spec requires recording findings here before writing code (SPEC §2).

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
- **TODO:** verify license of anything reused; record here.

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
- [ ] OpenMANET/openmanetd — GNSS + CoT path, license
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

## Decisions
- **D1 (2026-12-08) — AP SSID `chioff-mesh`, open for now.** Not `openmanet`;
  see above. Open network is a deliberate temporary bench choice, NOT a shipping
  default. Must be closed before any field use.
- **D2 (2026-12-08) — LAN subnet `10.73.0.1/24`.** Chosen to avoid collision
  with common home/upstream ranges (`192.168.0/1/8.x`, `10.0.0.x`) and with
  OpenMANET's `10.41.0.0/16`. A travel router must not reuse a popular subnet.
- **D3 (2026-12-08) — packaging targets APK first** for this unit (OpenWrt
  25.12.6). IPK support per SPEC §14 remains "where practical", not primary.

## Open items
- [ ] Apply D1/D2, restore routing, confirm NTP sync.
- [ ] `apk add kmod-usb-acm` → expect `/dev/ttyACM0`; use a
      `/dev/serial/by-id/` path, never the bare node.
- [ ] Decide gpsd vs direct NMEA read vs ugps on this image.
- [ ] Confirm the u-blox 7 actually achieves a fix indoors at Jess's; may need
      the antenna near a window.
