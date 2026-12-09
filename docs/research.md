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

## Decisions
(none yet)
