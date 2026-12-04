package helper

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestRawRelayErrorEventsHideUpstreamDetails(t *testing.T) {
	for _, tc := range []struct {
		name, payload, want string
		write               func(*gin.Context, string) error
	}{
		{"chat", `{"error":{"message":"example.invalid request id: private","type":"server_error","code":77},"request_id":"private"}`, "BL-1999", StringData},
		{"responses", `{"type":"response.failed","response":{"id":"resp_keep","error":{"message":"example.invalid","code":77}}}`, "BL-1999",
			func(c *gin.Context, payload string) error {
				return ResponseChunkData(c, dto.ResponsesStreamResponse{Type: "response.failed"}, payload)
			}},
		{"responses_flat", `{"type":"error","message":"example.invalid request id: private","code":77,"status":502}`, "BL-1301", StringData},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequest(http.MethodPost, "/", nil)
			c.Set(common.RequestIdKey, "local-trace")
			require.NoError(t, tc.write(c, tc.payload))
			require.NotContains(t, recorder.Body.String(), "example.invalid")
			require.NotContains(t, recorder.Body.String(), "private")
			// A direct client sees a vendor-style server error.
			require.Contains(t, recorder.Body.String(), "The server had an error while processing your request. Sorry about that!")
			require.Contains(t, recorder.Body.String(), `"code":"server_error"`)
			require.NotContains(t, recorder.Body.String(), "BL-")
			if tc.name == "responses" {
				require.Contains(t, recorder.Body.String(), `"id":"resp_keep"`)
			}
		})
	}
}
