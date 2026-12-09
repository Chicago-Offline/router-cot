#
# SPDX-License-Identifier: MIT
#
# LuCI web UI for router-cot.
#
# Client-side JS view (LuCI 2 style), which is what OpenWrt 21.02 and later
# ship. There is no Lua CBI here.

include $(TOPDIR)/rules.mk

PKG_VERSION:=0.1.0
PKG_RELEASE:=1
PKG_LICENSE:=MIT
PKG_MAINTAINER:=Chicago Offline <https://github.com/Chicago-Offline>

LUCI_TITLE:=LuCI interface for router-cot
LUCI_DESCRIPTION:=Configure the router-cot Cursor-on-Target beacon from LuCI.
LUCI_DEPENDS:=+router-cot
LUCI_PKGARCH:=all

include $(TOPDIR)/feeds/luci/luci.mk

# call BuildPackage - OpenWrt buildroot signature
