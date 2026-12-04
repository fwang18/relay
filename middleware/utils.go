package middleware

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/logger"
	pluginruntime "github.com/QuantumNous/new-api/pkg/jsplugin"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
)

func abortWithOpenAiMessage(c *gin.Context, statusCode int, message string, code ...types.ErrorCode) {
	codeStr := ""
	if len(code) > 0 {
		codeStr = string(code[0])
	}
	userId := c.GetInt("id")
	fault := common.BanlvFaultOf(statusCode, codeStr, "new_api_error", message, false)
	claudePath := strings.HasPrefix(c.Request.URL.Path, "/v1/messages")
	_, preparedPluginRoute := c.Get(pluginruntime.ContextKeyRouteRequest)
	banlv := strings.HasPrefix(c.GetString("token_name"), "办侣-") || c.GetHeader("X-Banlv-Run-Id") != ""
	view, viewStatus := fault, statusCode
	if banlv {
		viewStatus = fault.Status
	} else {
		// Direct clients get the vendor-style view on every route; a task
		// plugin route renders it from the fault in RespondTaskPluginError.
		view = fault.ForDirectClient(claudePath, false, common.UpstreamErrorFields{Status: statusCode})
		viewStatus = view.Status
		c.Set(common.RelayErrorProjectedKey, true)
		common.ApplyClientRequestIDHeaders(c)
	}
	c.Header("x-should-retry", fmt.Sprint(view.Retry))
	if fault.Code == "BL-1105" && c.Writer.Header().Get("Retry-After") == "" {
		c.Header("Retry-After", "1")
	}
	requestID := c.GetString(common.RequestIdKey)
	taskStatus := statusCode
	if banlv {
		taskStatus = viewStatus
	}
	if !preparedPluginRoute || !RespondTaskPluginError(c, &dto.TaskError{
		Code:       fault.Code,
		Message:    fault.PublicMessage(requestID, false),
		StatusCode: taskStatus,
	}) {
		if claudePath {
			c.JSON(viewStatus, gin.H{"type": "error", "error": view.ClaudeError(requestID), "request_id": view.EnvelopeRequestID(requestID)})
		} else {
			c.JSON(viewStatus, gin.H{"error": view.OpenAIError(requestID)})
		}
	}
	c.Abort()
	logger.LogError(c.Request.Context(), common.LogText("user %d | %s", userId, message))
}

// invalidRequestStatus is the status of a request whose body could not be
// read or parsed: 413 when the body exceeds MAX_REQUEST_BODY_MB, else 400.
func invalidRequestStatus(err error) int {
	if common.IsRequestBodyTooLargeError(err) {
		return http.StatusRequestEntityTooLarge
	}
	return http.StatusBadRequest
}

func abortWithMidjourneyMessage(c *gin.Context, statusCode int, code int, description string) {
	fault := common.BanlvFaultOf(statusCode, "", "new_api_error", description, false)
	message := fault.PublicMessage(c.GetString(common.RequestIdKey), false)
	c.JSON(statusCode, gin.H{
		"description": message,
		"message":     message,
		"banlv_code":  fault.Code,
		"request_id":  c.GetString(common.RequestIdKey),
		"type":        "banlv_error",
		"code":        code,
	})
	c.Abort()
	logger.LogError(c.Request.Context(), description)
}
