package channel

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
)

var (
	errFirstResponseTimeout      = errors.New("upstream first response timed out")
	errFirstResponseDisconnected = errors.New("upstream disconnected before response output")
)

const maxOpeningStreamBytes = 32 * 1024

type gatedResponseBody struct {
	io.Reader
	body   io.ReadCloser
	cancel context.CancelCauseFunc
}

func (b gatedResponseBody) Close() error {
	b.cancel(nil)
	return b.body.Close()
}

// Keep headers and opening metadata private until the first potentially useful
// application frame. Pings and empty setup events do not satisfy the deadline.
func awaitFirstResponse(client *http.Client, req *http.Request, deadline time.Duration) (*http.Response, error) {
	ctx, cancel := context.WithCancelCause(req.Context())
	fired := make(chan struct{})
	timer := time.AfterFunc(deadline, func() { cancel(errFirstResponseTimeout); close(fired) })
	resp, err := client.Do(req.WithContext(ctx))
	if err == nil && resp.StatusCode == http.StatusOK && strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		var opening bytes.Buffer
		reader := bufio.NewReaderSize(resp.Body, maxOpeningStreamBytes)
		for opening.Len() < maxOpeningStreamBytes {
			line, readErr := reader.ReadSlice('\n')
			opening.Write(line)
			// An oversized or unrecognized event may contain output. Hand it off to
			// the real adaptor and permanently close the replay window.
			if errors.Is(readErr, bufio.ErrBufferFull) || isFirstOutputLine(line) {
				break
			}
			if readErr != nil {
				err = errFirstResponseDisconnected
				break
			}
		}
		resp.Body = gatedResponseBody{Reader: io.MultiReader(&opening, reader), body: resp.Body, cancel: cancel}
	} else if resp != nil {
		resp.Body = gatedResponseBody{Reader: resp.Body, body: resp.Body, cancel: cancel}
	}
	if !timer.Stop() {
		<-fired
	}
	if errors.Is(context.Cause(ctx), errFirstResponseTimeout) {
		err = errFirstResponseTimeout
	}
	if err != nil {
		cancel(nil)
		if resp != nil {
			_ = resp.Body.Close()
		}
		return nil, err
	}
	return resp, nil
}

func isFirstOutputLine(line []byte) bool {
	data, ok := bytes.CutPrefix(bytes.TrimSpace(line), []byte("data:"))
	if !ok {
		return false
	}
	var frame struct {
		Type    string `json:"type"`
		Message struct {
			Content []json.RawMessage `json:"content"`
		} `json:"message"`
		Item struct {
			Type             string            `json:"type"`
			Content          []json.RawMessage `json:"content"`
			Summary          []json.RawMessage `json:"summary"`
			EncryptedContent string            `json:"encrypted_content"`
		} `json:"item"`
		ContentBlock struct {
			Type     string `json:"type"`
			Text     string `json:"text"`
			Thinking string `json:"thinking"`
		} `json:"content_block"`
		Part struct {
			Type    string `json:"type"`
			Text    string `json:"text"`
			Refusal string `json:"refusal"`
		} `json:"part"`
		Response struct {
			Output []json.RawMessage `json:"output"`
		} `json:"response"`
	}
	if json.Unmarshal(bytes.TrimSpace(data), &frame) != nil {
		return true
	}
	switch frame.Type {
	case "ping":
		return false
	case "message_start":
		return len(frame.Message.Content) > 0
	case "response.created", "response.in_progress":
		return len(frame.Response.Output) > 0
	case "response.output_item.added":
		return (frame.Item.Type != "message" && frame.Item.Type != "reasoning") ||
			len(frame.Item.Content) > 0 || len(frame.Item.Summary) > 0 || frame.Item.EncryptedContent != ""
	case "response.content_part.added":
		return (frame.Part.Type != "output_text" && frame.Part.Type != "refusal") || frame.Part.Text != "" || frame.Part.Refusal != ""
	case "content_block_start":
		return (frame.ContentBlock.Type != "text" && frame.ContentBlock.Type != "thinking") || frame.ContentBlock.Text != "" || frame.ContentBlock.Thinking != ""
	default:
		return true
	}
}
