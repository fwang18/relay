package service

import (
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
)

// Keep the masked upstream detail while distinguishing an upstream's empty
// resource pool from a failure to select any channel on this gateway.
func relayErrorLogMessage(c *gin.Context, channelID int, err *types.NewAPIError) string {
	message := err.MaskSensitiveErrorWithStatusCode(common.UpstreamAddresses(c)...)
	if channelID <= 0 || (err.GetErrorType() != types.ErrorTypeOpenAIError && err.GetErrorType() != types.ErrorTypeClaudeError) {
		return message
	}
	text := strings.ToLower(err.Error())
	if strings.Contains(text, "可用渠道不存在") || strings.Contains(text, "无可用渠道") || strings.Contains(text, "no available channel") {
		return i18n.T(c, "relay.upstream_resource_unavailable") + ": " + message
	}
	return message
}
