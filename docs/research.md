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

### GPSD bench experience (Eric's hardware)
- Known-good USB GNSS on hand: **u-blox 7, USB ID `1546:01a7`**, enumerates as
  `/dev/ttyACM0` → **cdc-acm** (`kmod-usb-acm`), *not* a usb-serial chip.
  Preflight should check for this ID first.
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
