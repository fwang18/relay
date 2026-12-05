package channel

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFirstResponseGatePreservesFrameBytes(t *testing.T) {
	const wire = ": heartbeat\n\nevent: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"content\":[]}}\n\n" +
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"content_block\":{\"type\":\"tool_use\"}}\n\n"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, wire)
	}))
	defer server.Close()
	req, _ := http.NewRequestWithContext(context.Background(), "POST", server.URL, nil)
	resp, err := awaitFirstResponse(server.Client(), req, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	got, err := io.ReadAll(resp.Body)
	if err != nil || string(got) != wire {
		t.Fatalf("body %q, error %v", got, err)
	}
}

func TestFirstResponseGateTimesOutAfterHeadersAndPings(t *testing.T) {
	stopped := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "event: ping\ndata: {\"type\":\"ping\"}\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
		close(stopped)
	}))
	defer server.Close()
	req, _ := http.NewRequestWithContext(context.Background(), "POST", server.URL, nil)
	_, err := awaitFirstResponse(server.Client(), req, 50*time.Millisecond)
	if !errors.Is(err, errFirstResponseTimeout) {
		t.Fatalf("expected first response timeout, got %v", err)
	}
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("upstream was not cancelled")
	}
}

func TestFirstResponseGateDetectsEmptyStream(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.Copy(w, strings.NewReader(": heartbeat\n\n"))
	}))
	defer server.Close()
	req, _ := http.NewRequestWithContext(context.Background(), "POST", server.URL, nil)
	_, err := awaitFirstResponse(server.Client(), req, time.Second)
	if !errors.Is(err, errFirstResponseDisconnected) {
		t.Fatalf("expected pre-output disconnect, got %v", err)
	}
}

// A 200 stream whose first application frame is an error reaches the relay as
// that HTTP error, so it is judged and retried before the client sees a byte.
func TestFirstResponseGateTurnsOpeningErrorFrameIntoStatus(t *testing.T) {
	for _, tc := range []struct {
		name   string
		wire   string
		status int
		body   string
	}{
		{"claude overloaded", "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"content\":[]}}\n\nevent: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"Overloaded\"}}\n\n",
			529, `{"error":{"type":"overloaded_error","message":"Overloaded"}}`},
		{"claude invalid request", "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"invalid_request_error\",\"message\":\"prompt is too long\"}}\n\n",
			http.StatusBadRequest, `{"error":{"type":"invalid_request_error","message":"prompt is too long"}}`},
		{"responses failed", "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"output\":[]}}\n\nevent: response.failed\ndata: {\"type\":\"response.failed\",\"response\":{\"error\":{\"code\":\"server_error\",\"message\":\"boom\"}}}\n\n",
			http.StatusInternalServerError, `{"error":{"code":"server_error","message":"boom"}}`},
		{"responses flat error", "data: {\"type\":\"error\",\"code\":\"rate_limit_exceeded\",\"message\":\"slow down\"}\n\n",
			http.StatusTooManyRequests, `{"error":{"code":"rate_limit_exceeded","message":"slow down","type":"error"}}`},
		{"chat error object", "data: {\"error\":{\"message\":\"upstream exploded\"}}\n\n",
			http.StatusBadGateway, `{"error":{"message":"upstream exploded"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				io.WriteString(w, tc.wire)
			}))
			defer server.Close()
			req, _ := http.NewRequestWithContext(context.Background(), "POST", server.URL, nil)
			resp, err := awaitFirstResponse(server.Client(), req, time.Second)
			require.NoError(t, err)
			defer resp.Body.Close()
			assert.Equal(t, tc.status, resp.StatusCode)
			assert.Equal(t, "application/json", resp.Header.Get("Content-Type"))
			got, err := io.ReadAll(resp.Body)
			require.NoError(t, err)
			assert.JSONEq(t, tc.body, string(got))
		})
	}
}
