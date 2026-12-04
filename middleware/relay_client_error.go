package middleware

import (
	"bytes"
	"net/http"
	"strconv"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
)

// relayClientErrorWriter projects JSON errors at the public HTTP boundary.
// Relay JSON renderers write complete objects. Stream frames use their own
// protocol writers and status and headers still flow through Gin.
type relayClientErrorWriter struct {
	gin.ResponseWriter
	context *gin.Context
}

func (w *relayClientErrorWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func (w *relayClientErrorWriter) Write(data []byte) (int, error) {
	if w.Written() || w.context.GetBool(common.RelayErrorProjectedKey) || !strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") ||
		!bytes.Contains(data, []byte(`"error"`)) {
		return w.ResponseWriter.Write(data)
	}

	upstream := len(w.context.GetStringSlice("use_channel")) > 0 || w.context.GetString(common.UpstreamRequestIdKey) != ""
	if origin, ok := w.context.Get(common.RelayErrorTypeKey); ok {
		switch origin {
		case types.ErrorTypeNewAPIError:
			upstream = false
		case types.ErrorTypeOpenAIError, types.ErrorTypeClaudeError, types.ErrorTypeUpstreamError:
			upstream = true
		}
	}
	safe := common.MaskRelayErrorJSONFor(data, w.Status(), w.context.GetString(common.RequestIdKey), upstream, !common.IsBanlvClient(w.context))
	if bytes.Equal(safe, data) {
		return w.ResponseWriter.Write(data)
	}
	if upstream {
		w.Header().Del(common.UpstreamRequestIdKey)
		w.Header().Del("X-Request-ID")
		w.Header().Del("Request-ID")
		common.ApplyClientRequestIDHeaders(w.context)
	}
	if w.Header().Get("Content-Length") != "" {
		w.Header().Set("Content-Length", strconv.Itoa(len(safe)))
	}
	count, err := w.ResponseWriter.Write(safe)
	if err == nil && count == len(safe) {
		return len(data), nil
	}
	return min(count, len(data)), err
}

func (w *relayClientErrorWriter) WriteString(data string) (int, error) {
	return w.Write([]byte(data))
}
