package service

import (
	"errors"
	"net/http/httptest"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestRelayErrorLogIdentifiesUpstreamResourceFailure(t *testing.T) {
	require.NoError(t, i18n.Init())
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("POST", "/v1/messages", nil)
	c.Request.Header.Set("Accept-Language", "zh-CN")
	common.SetContextKey(c, constant.ContextKeyChannelBaseUrl, "https://private.example.com")
	upstream := types.NewOpenAIError(errors.New("分组 auto 下模型 claude-sonnet-5-5 的可用渠道不存在（retry） https://private.example.com/path?token=private-test"), types.ErrorCode("unknown_error"), 500)
	got := relayErrorLogMessage(c, 2, upstream)
	require.Contains(t, got, "上游资源不可用")
	require.Contains(t, got, "本站已选中渠道")
	require.NotContains(t, got, "private-test")
	local := types.NewError(errors.New("分组 cc 无可用渠道"), types.ErrorCodeGetChannelFailed)
	require.Equal(t, local.MaskSensitiveErrorWithStatusCode(), relayErrorLogMessage(c, 0, local))
	ordinary := types.NewOpenAIError(errors.New("timeout"), types.ErrorCode("unknown_error"), 504)
	require.Equal(t, ordinary.MaskSensitiveErrorWithStatusCode(), relayErrorLogMessage(c, 2, ordinary))
}
