package controller

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestRelayStreamErrorHidesUpstreamDetails(t *testing.T) {
	for _, format := range []types.RelayFormat{types.RelayFormatOpenAI, types.RelayFormatClaude} {
		t.Run(string(format), func(t *testing.T) {
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequest(http.MethodPost, "/", nil)
			c.Set(common.RequestIdKey, "local-trace")
			c.Status(http.StatusOK)
			c.Writer.WriteHeaderNow()
			const private = "ExampleRelay failed. Visit https://example.invalid or mail help@example.invalid (request id: upstream-trace)"
			err := types.WithOpenAIError(types.OpenAIError{
				Message: private, Type: "server_error", Code: "server_error",
				Metadata: []byte(`{"provider_name":"ExampleRelay"}`),
			}, http.StatusBadGateway)
			writeRelayStreamError(c, format, err)
			require.Equal(t, http.StatusOK, recorder.Code)
			for _, value := range []string{"ExampleRelay", "example.invalid", "upstream-trace"} {
				require.NotContains(t, recorder.Body.String(), value)
			}
			require.Contains(t, recorder.Body.String(), "模型服务暂时繁忙，请稍后重试。 (request id: local-trace)")
			require.Contains(t, recorder.Body.String(), `"type":"server_error"`)
			if format == types.RelayFormatOpenAI {
				require.Contains(t, recorder.Body.String(), `"code":"server_error"`)
			}
			require.Equal(t, http.StatusBadGateway, err.StatusCode)
			require.Contains(t, err.Error(), private)
		})
	}
}
