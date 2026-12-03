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
