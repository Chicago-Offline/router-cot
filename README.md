# router-cot

Standalone OpenWrt service: USB GNSS → Cursor-on-Target, published to ATAK over
serverless UDP multicast. No internet, no TAK server, no ATAK plugin.

**Initial hardware target:** GL.iNet GL-MT3000 Beryl AX (`mediatek/filogic`,
profile `glinet_gl-mt3000`, `aarch64_cortex-a53`).

- **Resuming work? Start with [`HANDOFF.md`](HANDOFF.md).**
- Full specification: [`docs/SPEC.md`](docs/SPEC.md)
- Research & prior-art notes: [`docs/research.md`](docs/research.md)
- Agent/contributor guidance: [`AGENTS.md`](AGENTS.md)

## Status

Pre-MVP. Spec and research phase. Nothing here runs yet.

## License

MIT intended. Final confirmation pending the upstream license review tracked in
`docs/research.md` (no incompatible code may be vendored).
