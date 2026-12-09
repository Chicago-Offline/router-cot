# AGENTS.md — router-cot

Read `docs/SPEC.md` (authoritative spec) and `docs/research.md` (findings log)
before writing code.

## Ground rules
- Research-first: SPEC §2 upstream inspection and license verification happen
  before implementation. Record everything in `docs/research.md`.
- Go, static linux/arm64 binary, minimal deps. Layout per SPEC §5.
- Never substitute 0,0 or fabricated accuracy for missing GNSS data.
- Send-only multicast in MVP. If you ever add an RX socket on the SA group,
  read the multicast-loopback trap in `docs/research.md` first.
- No firewall/wireless/DHCP/mesh config changes from the service or installer.
- Hardware-specific acceptance criteria (SPEC §15) are only "done" after
  physical GL-MT3000 testing — do not mark them complete from emulation.

## Local resources (Eric's machine)
- `~/src/openmanet-openmanetd`, `~/src/openmanet-docs`,
  `~/src/openmanet-protobufs` — local clones for SPEC §2 inspection.
- `~/src/dmr-cot` — prior Chicago Offline CoT work; proven codec + ATAK
  multicast interop lessons.
- `~/src/openwrt` — upstream openwrt/openwrt clone (master, current as of
  2026-12-08): target defs, kmod names, procd/init conventions, ugps source.
- GNSS for the Beryl: u-blox **UBX-G7020KT** dongle on order (USB attachment
  unconfirmed — see `docs/research.md`). Bench fallback: u-blox 7
  `1546:01a7`, cdc-acm. GL-MT3000 availability: ask Eric.

## Conventions
- GitHub org is `Chicago-Offline` (hyphenated).
- Chicago Offline colors if any UI ever appears: Signal Cyan #00E5FF,
  Beacon Amber #FFB300, Mesh Green #39FF14.
