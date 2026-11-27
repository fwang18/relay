package plugins_test

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/QuantumNous/new-api/pkg/jsplugin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The Modelflare video plugin is uploaded to a gateway, not embedded, so it
// lives outside plugins/tasks. These tests load it the way an upload does and
// pin the billing contract: facts are derived from the normalized intent that
// is sent upstream, and values outside a model's published options are
// rejected before billing.
func loadModelflarePlugin(t *testing.T) *jsplugin.LoadedPlugin {
	t.Helper()
	source, err := os.ReadFile("thirdparty/modelflare/plugin.js")
	require.NoError(t, err)
	plugin, err := jsplugin.NewRegistry().RegisterFactory(string(source), jsplugin.Options{Key: "modelflare"})
	require.NoError(t, err)
	return plugin
}

func toMap(t *testing.T, value any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(value)
	require.NoError(t, err)
	out := map[string]any{}
	require.NoError(t, json.Unmarshal(raw, &out))
	return out
}

func modelflareDecode(t *testing.T, plugin *jsplugin.LoadedPlugin, model string, body map[string]any) (map[string]any, error) {
	t.Helper()
	value, err := plugin.Engine.CallPath(t.Context(), "protocols", []string{"openai_video", "decodeRequest"}, map[string]any{
		"model": model,
		"body":  map[string]any{"kind": "json", "value": body},
	})
	if err != nil {
		return nil, err
	}
	return toMap(t, value), nil
}

func modelflareDriverCtx(model string, intent any) map[string]any {
	return map[string]any{
		"model":       model,
		"baseUrl":     "https://modelflare.dev",
		"apiKey":      "sk-test",
		"action":      "text_to_video",
		"requestBody": intent,
	}
}

func TestModelflarePluginBuildsFamilyBodiesAndFacts(t *testing.T) {
	plugin := loadModelflarePlugin(t)
	assert.ElementsMatch(t, []string{"MiniMax-H3", "kling-2.5-turbo", "kling-3.0", "seedance-2.0-fast", "seedance-2.5", "wan3.0-video"}, plugin.Meta.Models)

	cases := []struct {
		name      string
		model     string
		body      map[string]any
		wantBody  map[string]any
		wantFacts map[string]any
		wantAct   string
	}{
		{
			name:      "minimax text defaults",
			model:     "MiniMax-H3",
			body:      map[string]any{"model": "MiniMax-H3", "prompt": "a kite", "quality": "high", "n": 4},
			wantBody:  map[string]any{"model": "MiniMax-H3", "prompt": "a kite", "duration": float64(5), "seconds": "5", "resolution": "768P", "ratio": "16:9"},
			wantFacts: map[string]any{"seconds": float64(5), "resolution": "768p", "audio": "off"},
			wantAct:   "text_to_video",
		},
		{
			name:  "minimax first frame",
			model: "MiniMax-H3",
			body:  map[string]any{"model": "MiniMax-H3", "prompt": "move", "image": "https://cdn.example/a.png", "resolution": "2K", "seconds": "10"},
			wantBody: map[string]any{"model": "MiniMax-H3", "duration": float64(10), "seconds": "10", "resolution": "2K", "ratio": "adaptive",
				"content": []any{
					map[string]any{"type": "text", "text": "move"},
					map[string]any{"type": "image_url", "image_url": map[string]any{"url": "https://cdn.example/a.png"}, "role": "first_frame"},
				}},
			wantFacts: map[string]any{"seconds": float64(10), "resolution": "2k", "audio": "off"},
			wantAct:   "image_to_video",
		},
		{
			name:      "kling 3.0 with sound",
			model:     "kling-3.0",
			body:      map[string]any{"model": "kling-3.0", "prompt": "rain", "duration": 3, "resolution": "1080p", "aspect_ratio": "9:16", "audio": true},
			wantBody:  map[string]any{"model": "kling-3.0", "model_name": "kling-3.0", "prompt": "rain", "duration": "3", "mode": "pro", "aspect_ratio": "9:16", "sound": "on"},
			wantFacts: map[string]any{"seconds": float64(3), "resolution": "1080p", "audio": "on"},
			wantAct:   "text_to_video",
		},
		{
			name:      "kling 2.5 has no sound field",
			model:     "kling-2.5-turbo",
			body:      map[string]any{"model": "kling-2.5-turbo", "prompt": "boat"},
			wantBody:  map[string]any{"model": "kling-2.5-turbo", "model_name": "kling-2.5-turbo", "prompt": "boat", "duration": "5", "mode": "std", "aspect_ratio": "16:9"},
			wantFacts: map[string]any{"seconds": float64(5), "resolution": "720p", "audio": "off"},
			wantAct:   "text_to_video",
		},
		{
			name:  "seedance first frame forces adaptive",
			model: "seedance-2.5",
			body:  map[string]any{"model": "seedance-2.5", "prompt": "walk", "first_frame": "https://cdn.example/f.jpg", "ratio": "16:9", "resolution": "480p", "seconds": 4},
			wantBody: map[string]any{"model": "seedance-2.5", "duration": float64(4), "seconds": "4", "resolution": "480p", "ratio": "adaptive", "generate_audio": false,
				"content": []any{
					map[string]any{"type": "text", "text": "walk"},
					map[string]any{"type": "image_url", "image_url": map[string]any{"url": "https://cdn.example/f.jpg"}, "role": "first_frame"},
				}},
			wantFacts: map[string]any{"seconds": float64(4), "resolution": "480p", "audio": "off"},
			wantAct:   "image_to_video",
		},
		{
			name:      "wan text",
			model:     "wan3.0-video",
			body:      map[string]any{"model": "wan3.0-video", "prompt": "city", "seconds": 2, "resolution": "480P"},
			wantBody:  map[string]any{"model": "wan3.0-video", "prompt": "city", "duration": float64(2), "seconds": "2", "resolution": "480p", "ratio": "16:9", "audio": false},
			wantFacts: map[string]any{"seconds": float64(2), "resolution": "480p", "audio": "off"},
			wantAct:   "text_to_video",
		},
		{
			name:  "wan first frame uses input envelope",
			model: "wan3.0-video",
			body:  map[string]any{"model": "wan3.0-video", "prompt": "zoom", "input_reference": "https://cdn.example/w.png", "audio": "true"},
			wantBody: map[string]any{"model": "wan3.0-video",
				"input":      map[string]any{"prompt": "zoom", "media": []any{map[string]any{"type": "first_frame", "url": "https://cdn.example/w.png"}}},
				"parameters": map[string]any{"duration": float64(5), "resolution": "720P", "ratio": "adaptive", "audio": true}},
			wantFacts: map[string]any{"seconds": float64(5), "resolution": "720p", "audio": "on"},
			wantAct:   "image_to_video",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			decoded, err := modelflareDecode(t, plugin, tc.model, tc.body)
			require.NoError(t, err)
			assert.Equal(t, "submit", decoded["kind"])
			assert.Equal(t, tc.wantAct, decoded["action"])
			intent := decoded["requestBody"]

			// Decoders must tolerate repeated calls on their own output.
			again, err := modelflareDecode(t, plugin, tc.model, toMap(t, intent))
			require.NoError(t, err)
			assert.Equal(t, intent, again["requestBody"])

			request, err := plugin.Engine.Call(t.Context(), "buildSubmitRequest", modelflareDriverCtx(tc.model, intent))
			require.NoError(t, err)
			req := toMap(t, request)
			assert.Equal(t, "https://modelflare.dev/v1/videos", req["url"])
			assert.Equal(t, "POST", req["method"])
			assert.Equal(t, tc.wantBody, req["body"])

			facts, err := plugin.Engine.Call(t.Context(), "extractUsage", modelflareDriverCtx(tc.model, intent))
			require.NoError(t, err)
			assert.Equal(t, tc.wantFacts, toMap(t, facts))
		})
	}
}

func TestModelflarePluginRejectsOutOfRangeBillingInputs(t *testing.T) {
	plugin := loadModelflarePlugin(t)
	for name, tc := range map[string]struct {
		model string
		body  map[string]any
	}{
		"missing prompt":          {"MiniMax-H3", map[string]any{"model": "MiniMax-H3"}},
		"duration not offered":    {"MiniMax-H3", map[string]any{"model": "MiniMax-H3", "prompt": "x", "seconds": 7}},
		"auto duration":           {"seedance-2.5", map[string]any{"model": "seedance-2.5", "prompt": "x", "duration": -1}},
		"huge duration":           {"wan3.0-video", map[string]any{"model": "wan3.0-video", "prompt": "x", "duration": 3600}},
		"fractional duration":     {"wan3.0-video", map[string]any{"model": "wan3.0-video", "prompt": "x", "duration": 5.5}},
		"resolution not offered":  {"seedance-2.0-fast", map[string]any{"model": "seedance-2.0-fast", "prompt": "x", "resolution": "1080p"}},
		"seedance 2.5 1080p off":  {"seedance-2.5", map[string]any{"model": "seedance-2.5", "prompt": "x", "resolution": "1080p"}},
		"kling 3.0 4k off":        {"kling-3.0", map[string]any{"model": "kling-3.0", "prompt": "x", "resolution": "4k"}},
		"audio on silent model":   {"kling-2.5-turbo", map[string]any{"model": "kling-2.5-turbo", "prompt": "x", "audio": true}},
		"ratio not offered":       {"kling-3.0", map[string]any{"model": "kling-3.0", "prompt": "x", "ratio": "21:9"}},
		"base64 first frame":      {"kling-3.0", map[string]any{"model": "kling-3.0", "prompt": "x", "image": "data:image/png;base64,AAAA"}},
		"unknown model":           {"sora-2", map[string]any{"model": "sora-2", "prompt": "x"}},
		"non boolean audio value": {"kling-3.0", map[string]any{"model": "kling-3.0", "prompt": "x", "audio": "loud"}},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := modelflareDecode(t, plugin, tc.model, tc.body)
			assert.Error(t, err)
		})
	}
}

func TestModelflarePluginMapsTaskStatuses(t *testing.T) {
	plugin := loadModelflarePlugin(t)
	for status, want := range map[string]string{"queued": "QUEUED", "in_progress": "IN_PROGRESS", "completed": "SUCCESS", "failed": "FAILURE", "weird": "UNKNOWN"} {
		value, err := plugin.Engine.Call(t.Context(), "parseTaskResult", map[string]any{}, map[string]any{"status": status, "progress": 30, "error_message": "bad prompt"})
		require.NoError(t, err)
		result := toMap(t, value)
		assert.Equal(t, want, result["status"], status)
		if want == "FAILURE" {
			assert.Equal(t, "bad prompt", result["reason"])
		}
	}
	assert.False(t, plugin.Engine.HasExport("extractUsageOnComplete"), "reserved facts must settle unchanged")
}
