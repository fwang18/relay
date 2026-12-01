package controller

import (
	"strconv"
	"strings"

	"github.com/QuantumNous/new-api/common"
)

type banlvRemoteConnection struct {
	Visible bool `json:"visible"`
	Enabled bool `json:"enabled"`
}

func listContains(raw, item string) bool {
	for _, value := range strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == '\n' || r == ' ' || r == '\t' }) {
		if value == item {
			return true
		}
	}
	return false
}

type banlvGatewayConfig struct {
	Mode, AllowUserIDs, AllowGroups, ExcludeUserIDs string
	// Regions lists the region codes that use the gateway; empty means no
	// region filter. RegionUnknown "off" closes it when the region is unknown.
	Regions, RegionUnknown string
}

// banlvGatewayPolicy decides, in order: exclusion list, kill switch, allow
// list, allowlist mode, then the client's region.
func banlvGatewayPolicy(cfg banlvGatewayConfig, userID int, group, region string) banlvRemoteConnection {
	id := strconv.Itoa(userID)
	var enabled bool
	switch {
	case listContains(cfg.ExcludeUserIDs, id):
	case cfg.Mode != "all" && cfg.Mode != "" && cfg.Mode != "allowlist":
	case listContains(cfg.AllowUserIDs, id) || (group != "" && listContains(cfg.AllowGroups, group)):
		enabled = true
	case cfg.Mode == "allowlist":
	case strings.TrimSpace(strings.ReplaceAll(cfg.Regions, ",", "")) == "":
		enabled = true
	case region == "":
		enabled = !strings.EqualFold(strings.TrimSpace(cfg.RegionUnknown), "off")
	default:
		enabled = listContains(strings.ToUpper(cfg.Regions), region)
	}
	return banlvRemoteConnection{Visible: enabled, Enabled: enabled}
}

func currentBanlvGatewayConfig() banlvGatewayConfig {
	common.OptionMapRWMutex.RLock()
	defer common.OptionMapRWMutex.RUnlock()
	return banlvGatewayConfig{
		Mode:           common.OptionMap["BanlvGatewayMode"],
		AllowUserIDs:   common.OptionMap["BanlvGatewayAllowUserIDs"],
		AllowGroups:    common.OptionMap["BanlvGatewayAllowGroups"],
		ExcludeUserIDs: common.OptionMap["BanlvGatewayExcludeUserIDs"],
		Regions:        common.OptionMap["BanlvGatewayRegions"],
		RegionUnknown:  common.OptionMap["BanlvGatewayRegionUnknown"],
	}
}
