# Chicago Offline — Router CoT Development Specification

**Repository:** Chicago-Offline/router-cot  
**Initial target:** GL.iNet GL-MT3000 Beryl AX  
**License:** Prefer MIT, subject to upstream license compatibility.

## 1. Objective
Develop a lightweight standalone OpenWrt service that obtains GNSS positioning from a USB GPS receiver and publishes the router's location as Cursor-on-Target (CoT) messages to ATAK. Operate without internet, cellular service, TAK server, external computer or ATAK plugin. Initially work on an ordinary Wi-Fi LAN, independently of mesh11sd and any mesh routing protocol.

## 2. Research existing implementations
Inspect these upstream projects before writing code:
- https://github.com/OpenMANET/openmanetd
- https://github.com/OpenMANET/firmware
- https://github.com/openNDS/mesh11sd
- https://github.com/openwrt/packages
- https://github.com/openwrt/ugps
- https://github.com/snstac/TAKProto
- https://github.com/deptofdefense/AndroidTacticalAssaultKit-CIV
- https://openwrt.org/toh/gl.inet/gl-mt3000
- https://dl.gl-inet.com/router/mt3000/openwrt24
- https://gpsd.io/

Investigate OpenMANET's existing Go GNSS and CoT implementation for reuse, including GPS discovery, GPSD integration, event construction, TAK serialization, multicast transport and OpenWrt packaging. Verify upstream capabilities and licenses rather than assuming compatibility. Record findings and decisions in `docs/research.md`. Prefer small reusable components over importing an entire framework.

## 3. Hardware target
GL-MT3000: MediaTek MT7981B ARM64, 512 MB RAM, 256 MB NAND, USB 3.0 host, dual-band Wi-Fi. USB GNSS chipset is initially unknown. Upstream OpenWrt target `mediatek/filogic`, profile `glinet_gl-mt3000`, architecture `aarch64_cortex-a53`. Support stock GL.iNet and upstream OpenWrt where practical. Verify actual firmware and package architecture. Do not flash firmware unless a documented incompatibility requires it. Never mix incompatible kernel modules or package repositories.

## 4. Hardware discovery and preflight
Provide a non-destructive `scripts/preflight.sh` collecting model, firmware, kernel, CPU/package architecture, storage, memory, package manager (opkg/apk), USB IDs, serial devices, loaded drivers, GPS services, interfaces, IPv4 addresses, multicast routes and clock status. Investigate kmod-usb-acm, kmod-usb-serial, kmod-usb-serial-cp210x, kmod-usb-serial-pl2303, kmod-usb-serial-ftdi and kmod-usb-serial-ch341. Recommend only drivers appropriate to the detected hardware and kernel. Do not modify networking.

## 5. Application architecture
Use Go, preferably a statically compiled Linux ARM64 binary with minimal dependencies. Separate GNSS providers, fix validation, identity, CoT construction, serialization, transport, configuration and telemetry. Keep portable to other OpenWrt routers and Linux devices.

```text
router-cot/
  cmd/router-cot/
  internal/config/
  internal/identity/
  internal/gnss/gpsd/
  internal/gnss/nmea/
  internal/cot/
  internal/transport/
  internal/telemetry/
  packaging/openwrt/Makefile
  packaging/openwrt/files/
  scripts/preflight.sh
  scripts/install.sh
  scripts/uninstall.sh
  testdata/
  docs/
  .github/workflows/
  go.mod
  Makefile
  README.md
```

## 6. GNSS acquisition
Prefer GPSD initially, subject to research; investigate ugps via supported OpenWrt interfaces. Abstract providers. Support standard serial NMEA receivers. Collect latitude, longitude, ellipsoid height, mean sea level altitude, horizontal/vertical accuracy, speed, course, fix timestamp, fix mode, satellite count and device status when available. Recover from receiver unplug/replug and GPSD restart. Reject invalid and expired fixes; never substitute 0,0 for missing data. Distinguish altitude references and do not fabricate accuracy. Avoid competing serial readers. Withhold publication until trustworthy UTC is available.

## 7. CoT generation
Generate CoT 2.0 events representing friendly communications infrastructure. Research and validate ATAK-supported symbol types; make type configurable. Do not impersonate an end-user device or advertise unsupported capabilities. Persist a randomly generated UID across reboots; configure callsign, type, publication interval and stale interval. Include model, role, firmware and GNSS status in appropriate detail fields. Avoid exposing credentials or unnecessary identifiers.

Illustrative event (validate symbol, units, detail fields and unknown-value conventions):

```xml
<event version="2.0" uid="router-cot-example-node" type="a-f-G-E" how="m-g" time="2026-01-01T12:00:00Z" start="2026-01-01T12:00:00Z" stale="2026-01-01T12:01:00Z">
  <point lat="41.9800" lon="-87.6800" hae="190.0" ce="10.0" le="15.0"/>
  <detail>
    <contact callsign="CHI-MANET-01"/>
    <remarks>Chicago Offline MANET Node</remarks>
    <track speed="0.0" course="0.0"/>
  </detail>
</event>
```

## 8. TAK transport
Default serverless UDP multicast destination `239.2.3.1:6969`. Configure multicast address, port, outbound interface, TTL and optional multiple explicit unicast destinations. Explicitly bind multicast to the intended interface; recover after interface changes. No WAN transmission by default. Investigate traditional XML datagrams and TAK Protocol v1 mesh protobuf datagrams, including correct framing. Make format configurable; do not send duplicates by default. Determine default using actual ATAK interoperability tests. TCP/TLS server connectivity is outside MVP.

## 9. Configuration
Use UCI at `/etc/config/router-cot`. Example:

```text
config router_cot 'main'
    option enabled '1'
    option callsign 'CHI-MANET-01'
    option uid ''
    option cot_type 'a-f-G-E'
    option interval '10'
    option stale_seconds '60'
    option max_fix_age '30'

config gnss 'main'
    option provider 'gpsd'
    option host '127.0.0.1'
    option port '2947'

config destination 'local_tak'
    option enabled '1'
    option transport 'multicast'
    option address '239.2.3.1'
    option port '6969'
    option interface 'lan'
    option ttl '1'
    option format 'xml'
```

Resolve logical OpenWrt network names to runtime Linux interfaces using supported mechanisms; do not hardcode br-lan. Provide standalone Linux development configuration.

## 10. Publication behavior
Publish immediately on valid fix, then every 10 seconds. Default stale interval 60 seconds and maximum fix age 30 seconds. Stop publishing expired fixes; resume automatically when valid positioning returns. Maintain the same UID to update one marker. Never refresh stale timestamps for invalid fixes. Adaptive movement-based intervals are future work.

The optional `power-cycle` reporting strategy is restricted to the
GL-MT3000. It powers the USB host for a bounded acquisition and publication
attempt, then powers it off for the configured interval, including after a
timeout. It must restore the host on shutdown and attempt recovery on a
daemon crash. It must not publish expired fixes; repeated failures can make
the last marker stale. Switching the host affects every USB device.

## 11. OpenWrt integration
Provide native package, binary, UCI configuration, procd init script, enable/disable, restart, reload, correct dependencies and clean uninstall. Use system logging (`logread -e router-cot`). Support `/etc/init.d/router-cot enable|start|stop|restart` and CLI commands `version`, `diagnose`, `status`, `validate-config`, `test-send`, `run`. Test-send requires explicit simulated position or valid fix; clearly label simulated markers. Do not automatically modify firewall, wireless, DHCP or mesh configuration.

## 12. Status and observability
Expose local machine-readable JSON with version, UID, callsign, uptime, provider, GPS connectivity, fix mode/age, satellites, position, last successful transmission, destinations, packet counts, failures and error state. Prefer ubus, Unix socket or local runtime status file. No unauthenticated network HTTP endpoint. Rate-limit repeated errors.

## 13. Testing
Unit-test GNSS parsing, invalid/expired fixes, altitude, stable UID, XML and protobuf serialization, timestamps, configuration, transport and escaping. Include recorded or synthetic GPS fixtures. Integration test: start simulated GPS provider and router-cot, receive and decode UDP, change position and verify UID stability, simulate fix loss and verify expired positions stop transmitting. Document packet capture (`tcpdump -ni br-lan udp port 6969`, adjusting interface as needed).

## 14. CI/CD
GitHub Actions: Go tests, static analysis, Linux ARM64 and AMD64 builds, checksums, native OpenWrt packages using compatible SDKs, versioned release artifacts. Support IPK and APK where practical. Verify architecture/dependency metadata; never distribute incompatible kernel modules.

## 15. MVP acceptance criteria
- Runs on physical GL-MT3000 with valid USB GPS fix.
- ATAK displays one identifiable router marker over existing Wi-Fi LAN.
- Position updates retain UID across restarts and reboots.
- Works without internet or TAK server.
- Starts automatically after reboot.
- Handles GPS disconnect/reconnect gracefully.
- Invalid/expired fixes never produce misleading positions.
- No WAN location transmission by default.
- Existing router functionality remains intact.
- Installation and removal are reproducible and documented.

Do not mark hardware-specific criteria complete without physical testing.

## 16. Future roadmap
Integrate mesh11sd, 802.11s, BATMAN-adv, OpenMANET, OpenTAKServer, Chicago Offline RF Survey, DMR-CoT, LuCI and TAK network topology visualization. Potential telemetry: neighbors, RSSI, bitrate, loss, hops, path metrics, partitions, clients, gateways, battery and GPS-correlated RF measurements. Eventually visualize router locations and direct mesh links in TAK. All outside initial MVP.

**Amendment 2026-12-09:** opt-in *node* telemetry in CoT (uptime, load, memory, temperature, addresses, Wi-Fi client count, uplink signal, interface byte counters) was pulled forward at Eric's request. Design and constraints are D12 in `docs/research.md`. Mesh telemetry (neighbors, link metrics, hops, partitions) and topology visualization remain future work.

## 17. Development approach
1. Inspect upstream implementations and licenses.
2. Create hardware preflight script.
3. Implement GNSS acquisition.
4. Generate and transmit valid CoT.
5. Validate ATAK interoperability.
6. Package for OpenWrt.
7. Automate builds and releases.

Do not begin with custom firmware, LuCI dashboard, ATAK plugin or new mesh routing implementation. Deliver a small, reliable, independently useful GPS-to-CoT service first.

Outstanding unknowns: installed firmware, USB GPS chipset, appropriate ATAK infrastructure symbol and actual wire-format compatibility. Resolve during development rather than assuming.
