include $(TOPDIR)/rules.mk

PKG_NAME:=net-merge
PKG_VERSION:=0.1.3
PKG_RELEASE:=1
PKG_LICENSE:=Apache-2.0 AND MIT
PKG_LICENSE_FILES:=LICENSE licenses/net-merge-MIT
PKG_BUILD_DIR:=$(BUILD_DIR)/$(PKG_NAME)-$(PKG_VERSION)

include $(INCLUDE_DIR)/package.mk

# Go already stripped the binary. sstrip truncates Go's ELF string table.
RSTRIP:=:

define Package/net-merge
  SECTION:=net
  CATEGORY:=Network
  TITLE:=Net Merge kernel multi-WAN controller
  URL:=https://github.com/nekoneko2872/net-merge-for-OpenWrt
  DEPENDS:=+nftables-json +kmod-nft-core +kmod-nf-conntrack +netifd +rpcd +procd +ubus +uci +jsonfilter +uclient-fetch +ca-bundle
endef

define Package/net-merge/conffiles
/etc/config/net-merge
endef

define Package/luci-app-net-merge
  SECTION:=luci
  CATEGORY:=LuCI
  TITLE:=LuCI support for Net Merge
  PKGARCH:=all
  DEPENDS:=+net-merge
  EXTRA_DEPENDS:=luci-base (>=0)
endef

define Package/luci-i18n-net-merge-ja
  SECTION:=luci
  CATEGORY:=LuCI
  TITLE:=Net Merge Japanese translation
  PKGARCH:=all
  DEPENDS:=+luci-app-net-merge
endef

define Build/Prepare
	$(INSTALL_DIR) $(PKG_BUILD_DIR)
	$(CP) $(CURDIR)/files $(CURDIR)/bin $(CURDIR)/LICENSE $(CURDIR)/licenses $(PKG_BUILD_DIR)/
endef

define Build/Configure
endef
define Build/Compile
endef

define Package/net-merge/install
	$(INSTALL_DIR) $(1)/usr/sbin $(1)/etc/config $(1)/etc/init.d $(1)/etc/net-merge $(1)/etc/hotplug.d/iface $(1)/usr/libexec/rpcd $(1)/usr/share/licenses/net-merge
	$(INSTALL_DIR) $(1)/usr/share/net-merge
	printf '%s\n' '$(PKG_VERSION)-r$(PKG_RELEASE)' > $(1)/usr/share/net-merge/package-version
	$(INSTALL_BIN) $(PKG_BUILD_DIR)/bin/net-merge $(1)/usr/sbin/net-merge
	$(INSTALL_DATA) $(PKG_BUILD_DIR)/files/net-merge.config $(1)/etc/config/net-merge
	$(INSTALL_BIN) $(PKG_BUILD_DIR)/files/net-merge.init $(1)/etc/init.d/net-merge
	$(INSTALL_BIN) $(PKG_BUILD_DIR)/files/net-merge-update.init $(1)/etc/init.d/net-merge-update
	$(INSTALL_BIN) $(PKG_BUILD_DIR)/files/net-merge-update-timer $(1)/usr/libexec/net-merge-update-timer
	$(INSTALL_BIN) $(PKG_BUILD_DIR)/files/net-merge.rpc $(1)/usr/libexec/rpcd/net-merge
	$(INSTALL_DATA) $(PKG_BUILD_DIR)/files/net-merge.hotplug $(1)/etc/hotplug.d/iface/95-net-merge
	$(INSTALL_DATA) $(PKG_BUILD_DIR)/LICENSE $(1)/usr/share/licenses/net-merge/LICENSE
	$(INSTALL_DATA) $(PKG_BUILD_DIR)/licenses/* $(1)/usr/share/licenses/net-merge/
endef

define Package/net-merge/postinst
#!/bin/sh
if [ -z "$$IPKG_INSTROOT" ]; then
	# OpenWrt skips newly added disabled init scripts on package upgrade.
	# Enable the timer on first migration only; respect later manual disable.
	if [ ! -e /etc/net-merge/.update-timer-initialized ]; then
		/etc/init.d/net-merge-update enable && /etc/init.d/net-merge-update start && touch /etc/net-merge/.update-timer-initialized || exit 1
	fi
	/etc/init.d/rpcd reload
fi
exit 0
endef

define Package/luci-app-net-merge/install
	$(INSTALL_DIR) $(1)/www/luci-static/resources/view $(1)/usr/share/rpcd/acl.d $(1)/usr/share/luci/menu.d
	$(INSTALL_DATA) $(PKG_BUILD_DIR)/files/net-merge.js $(1)/www/luci-static/resources/view/net-merge.js
	$(INSTALL_DATA) $(PKG_BUILD_DIR)/files/acl.json $(1)/usr/share/rpcd/acl.d/luci-app-net-merge.json
	$(INSTALL_DATA) $(PKG_BUILD_DIR)/files/menu.json $(1)/usr/share/luci/menu.d/luci-app-net-merge.json
endef

define Package/luci-app-net-merge/postinst
#!/bin/sh
[ -n "$$IPKG_INSTROOT" ] || /etc/init.d/rpcd reload
exit 0
endef

define Package/luci-i18n-net-merge-ja/install
	$(INSTALL_DIR) $(1)/usr/lib/lua/luci/i18n
	$(INSTALL_DATA) $(PKG_BUILD_DIR)/bin/net-merge.ja.lmo $(1)/usr/lib/lua/luci/i18n/net-merge.ja.lmo
endef

$(eval $(call BuildPackage,net-merge))
$(eval $(call BuildPackage,luci-app-net-merge))
$(eval $(call BuildPackage,luci-i18n-net-merge-ja))
