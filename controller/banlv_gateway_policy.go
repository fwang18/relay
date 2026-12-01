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

func banlvGatewayPolicy(mode, allowedIDs, allowedGroups, excludedIDs string, userID int, group string) banlvRemoteConnection {
	id := strconv.Itoa(userID)
	if listContains(excludedIDs, id) {
		return banlvRemoteConnection{}
	}
	var enabled bool
	switch mode {
	case "all", "":
		enabled = true
	case "allowlist":
		enabled = listContains(allowedIDs, id) || (group != "" && listContains(allowedGroups, group))
	}
	return banlvRemoteConnection{Visible: enabled, Enabled: enabled}
}

func currentBanlvGatewayPolicy(userID int, group string) banlvRemoteConnection {
	common.OptionMapRWMutex.RLock()
	defer common.OptionMapRWMutex.RUnlock()
	return banlvGatewayPolicy(
		common.OptionMap["BanlvGatewayMode"],
		common.OptionMap["BanlvGatewayAllowUserIDs"],
		common.OptionMap["BanlvGatewayAllowGroups"],
		common.OptionMap["BanlvGatewayExcludeUserIDs"],
		userID, group,
	)
}
