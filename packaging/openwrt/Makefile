#
# SPDX-License-Identifier: MIT
#
# OpenWrt package for router-cot.
#
# This Makefile is format-agnostic: OpenWrt 24.10 and earlier emit .ipk,
# 25.12 and later emit .apk. Nothing here chooses, the buildroot does.
#
# Out-of-tree build:
#   git clone https://github.com/Chicago-Offline/router-cot
#   mkdir -p <openwrt>/package/router-cot
#   cp -r router-cot/packaging/openwrt/* <openwrt>/package/router-cot/
#   cd <openwrt> && ./scripts/feeds update -a && ./scripts/feeds install -a
#   make menuconfig          # Network -> router-cot
#   make package/router-cot/compile V=s
#
# For bench installs without a buildroot, scripts/install.sh cross-compiles
# and pushes the same files over ssh.

include $(TOPDIR)/rules.mk

PKG_NAME:=router-cot
PKG_VERSION:=0.1.0
PKG_RELEASE:=1

PKG_SOURCE_PROTO:=git
PKG_SOURCE_URL:=https://github.com/Chicago-Offline/router-cot.git
PKG_SOURCE_VERSION:=HEAD
PKG_SOURCE_SUBDIR:=$(PKG_NAME)-$(PKG_VERSION)
PKG_SOURCE:=$(PKG_NAME)-$(PKG_VERSION).tar.zst
# Pin PKG_SOURCE_VERSION to a commit and drop this before anything ships.
PKG_MIRROR_HASH:=skip

PKG_MAINTAINER:=Chicago Offline <https://github.com/Chicago-Offline>
PKG_LICENSE:=MIT
PKG_LICENSE_FILES:=LICENSE

PKG_BUILD_DEPENDS:=golang/host
PKG_BUILD_PARALLEL:=1
PKG_USE_MIPS16:=0

GO_PKG:=github.com/Chicago-Offline/router-cot
GO_PKG_LDFLAGS_X:=main.version=$(PKG_VERSION)-$(PKG_RELEASE)

include $(INCLUDE_DIR)/package.mk
include $(TOPDIR)/feeds/packages/lang/golang/golang-package.mk

define Package/router-cot
  SECTION:=net
  CATEGORY:=Network
  TITLE:=Publish router GNSS position as Cursor-on-Target
  URL:=https://github.com/Chicago-Offline/router-cot
  DEPENDS:=$(GO_ARCH_DEPENDS) +kmod-usb-acm
endef

define Package/router-cot/description
  Reads NMEA from a USB GNSS receiver and publishes the router position as
  Cursor-on-Target XML to the ATAK mesh SA multicast group, so the router
  itself appears as a marker on every ATAK client on the local network.

  Multicast egress is pinned to an explicitly named interface: there is no
  default, because an unpinned send leaves by the default route, which on a
  travel router is the WAN uplink.
endef

# /etc/config/router-cot is the operator config. The UID file is listed too
# so that package upgrades keep the node identity; sysupgrade is handled
# separately by /lib/upgrade/keep.d/router-cot, which is a different
# mechanism for a different event.
define Package/router-cot/conffiles
/etc/config/router-cot
/etc/router-cot/uid
endef

define Package/router-cot/install
	$(call GoPackage/Package/Install/Bin,$(1))
	$(INSTALL_DIR) $(1)/etc/init.d
	$(INSTALL_BIN) ./files/router-cot.init $(1)/etc/init.d/router-cot
	$(INSTALL_DIR) $(1)/etc/config
	$(INSTALL_CONF) ./files/router-cot.config $(1)/etc/config/router-cot
	$(INSTALL_DIR) $(1)/lib/upgrade/keep.d
	$(INSTALL_DATA) ./files/router-cot.keep $(1)/lib/upgrade/keep.d/router-cot
	$(INSTALL_DIR) $(1)/etc/router-cot
endef

# The service ships disabled. It publishes a physical position, so starting
# it is an operator decision, not a side effect of installing a package.
define Package/router-cot/postinst
#!/bin/sh
[ -n "$${IPKG_INSTROOT}" ] && exit 0
echo "router-cot installed. Edit /etc/config/router-cot (set enabled 1 and an"
echo "interface), then: /etc/init.d/router-cot enable; /etc/init.d/router-cot start"
exit 0
endef

define Package/router-cot/prerm
#!/bin/sh
[ -n "$${IPKG_INSTROOT}" ] && exit 0
/etc/init.d/router-cot stop 2>/dev/null
/etc/init.d/router-cot disable 2>/dev/null
exit 0
endef

$(eval $(call GoBinPackage,router-cot))
$(eval $(call BuildPackage,router-cot))
