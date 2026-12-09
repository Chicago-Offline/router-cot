# OpenWrt packaging

Two ways to install. The Makefile is what ships; `scripts/install.sh` is what you
use on the bench when you do not want to stand up a buildroot.

## Bench install over ssh

```sh
scripts/install.sh -H root@192.168.8.1        # install, leave stopped
scripts/install.sh -H root@192.168.8.1 -s     # install, enable and start
scripts/uninstall.sh -H root@192.168.8.1      # remove, keep config and UID
scripts/uninstall.sh -H root@192.168.8.1 -p   # remove and purge identity
```

It probes `uname -m` on the router, cross-compiles for that target, and pushes the
same files the package installs. It never overwrites an existing
`/etc/config/router-cot`, and it touches no network, firewall or wireless config.

### SSH_OPTS and jump hosts

```sh
SSH_OPTS="-J jumphost" scripts/install.sh -H root@10.73.0.1
```

⚠️ ProxyJump forwards TCP but **authenticates from your local machine**. If the
router's key lives on the jump host rather than on your laptop, this fails with
a permission error that looks like the router rejecting you. Either install your
public key on the router, or run the script from the host that already has
access. This cost real time on the first bench run.

## Package build

The Makefile is format-agnostic: OpenWrt 24.10 and earlier emit `.ipk`, 25.12 and
later emit `.apk`. Nothing in here chooses; the buildroot does.

```sh
mkdir -p <openwrt>/package/router-cot
cp -r packaging/openwrt/* <openwrt>/package/router-cot/
cd <openwrt>
./scripts/feeds update -a && ./scripts/feeds install -a
make menuconfig            # Network -> router-cot
make package/router-cot/compile V=s
```

🔴 `PKG_MIRROR_HASH:=skip` and `PKG_SOURCE_VERSION:=HEAD` are placeholders. Pin the
commit and compute a real hash before anything is distributed.

## What gets installed

| Path | Purpose |
|---|---|
| `/usr/bin/router-cot` | the daemon |
| `/etc/init.d/router-cot` | procd init; the only thing that reads UCI |
| `/etc/config/router-cot` | operator config |
| `/etc/router-cot/uid` | persistent CoT identity |
| `/lib/upgrade/keep.d/router-cot` | keeps the UID across sysupgrade |

### Why two preservation mechanisms

They fire on different events and neither covers the other:

- `conffiles` in the Makefile protects a file from being replaced during a
  **package upgrade**.
- `/lib/upgrade/keep.d/` protects it during a **sysupgrade**, which rebuilds the
  whole filesystem. `/etc/config/*` is kept automatically there; `/etc/router-cot/uid`
  is not, because it is not a UCI file.

Losing the UID is not cosmetic: every ATAK client draws a **new** marker for the
new identity and keeps the old one on screen until it goes stale.

## The service ships disabled

Installing does not start it. This daemon publishes the router's physical
position, so that is an operator decision:

```sh
uci set router-cot.main.enabled=1
uci commit router-cot
/etc/init.d/router-cot enable
/etc/init.d/router-cot start
logread -f -e router-cot
```

## No UCI parser in the daemon

Decision D9. The init script reads UCI and passes flags; the binary only knows
flags. That keeps the daemon testable on a laptop and portable to anything that
is not OpenWrt, and it keeps the config schema in one reviewable file.

## Log severities

procd maps a service's stdout to `daemon.info` and its stderr to `daemon.err`, so
the daemon writes routine progress to stdout and only genuine faults to stderr:

```sh
logread -e router-cot            # everything
logread -e router-cot -p err     # only actual problems
```
