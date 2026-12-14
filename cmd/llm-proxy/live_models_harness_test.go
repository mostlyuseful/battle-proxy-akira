package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"battle-proxy-akira/internal/sse"
)

func TestLiveModelConfig(t *testing.T) {
	const good = `{"base_url":"https://models.example.invalid/v1","model":"test-model","token_env":"FIXTURE_TOKEN","thinking":"high"}`
	resolve := func(name string) (string, bool) { return "fixture-token", name == "FIXTURE_TOKEN" }
	profiles := `[` + good + `,{"base_url":"https://other.example.invalid/v1","model":"other-model","token_env":"FIXTURE_TOKEN"}]`
	if models, err := loadLiveModels(profiles, resolve); err != nil || len(models) != 2 || models[0].Thinking != "high" {
		t.Fatalf("valid config rejected: %v", err)
	}
	for _, level := range []string{"none", "minimal", "low", "medium", "high", "xhigh"} {
		profile := `[{"provider":"codex_responses",` + strings.Replace(good[1:], "high", level, 1) + `]`
		if _, err := loadLiveModels(profile, resolve); err != nil {
			t.Errorf("Codex thinking=%s: %v", level, err)
		}
	}
	for _, tc := range []struct{ name, config string }{
		{"missing", ""},
		{"duplicate", `[` + good + `,` + good + `]`},
		{"exceeds-budget", `[` + good + `,` + good + `,` + good + `]`},
		{"embedded-secret", `[` + strings.Replace(good, "https://", "https://embedded-secret@", 1) + `]`},
		{"embedded-token-field", `[{"token":"embedded-secret",` + good[1:] + `]`},
		{"query", `[` + strings.Replace(good, "/v1", "/v1?credential=embedded-secret", 1) + `]`},
		{"no-token", `[` + strings.Replace(good, "FIXTURE_TOKEN", "MISSING_TOKEN", 1) + `]`},
		{"plaintext", `[` + strings.Replace(good, "https://", "http://", 1) + `]`},
		{"thinking", `[` + strings.Replace(good, "high", "invalid", 1) + `]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := loadLiveModels(tc.config, resolve); err == nil || strings.Contains(err.Error(), "embedded-secret") {
				t.Fatalf("config did not fail safely: %v", err)
			}
		})
	}
}

// Exercise the exact live runner with two configured models but no external
// model, credentials, or opt-in env. The stub consumes the image and tool reply
// so all 16 calls must traverse the real CLI and production Chat adapter.
func TestLiveModelMatrixOffline(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if err := writeLiveFixtureCompletion(w, r); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer upstream.Close()
	models := []liveModel{
		{BaseURL: upstream.URL + "/v1", Model: "fixture-one", Thinking: "high", token: "one-offline-token"},
		{BaseURL: upstream.URL + "/v1", Model: "fixture-two", token: "two-offline-token"},
	}
	runLiveModelMatrix(t, buildProxyTestBinary(t), models)
	if count := calls.Load(); count != liveCallLimit {
		t.Errorf("two-model matrix made %d upstream calls; want %d", count, liveCallLimit)
	}
}

type liveFixtureRequest struct {
	Model               string
	ReasoningEffort     string `json:"reasoning_effort"`
	MaxCompletionTokens int    `json:"max_completion_tokens"`
	ToolChoice          string `json:"tool_choice"`
	Stream              bool
	Store               *bool
	Messages            []liveFixtureMessage
}

type liveFixtureMessage struct {
	Role       string
	Content    json.RawMessage
	ToolCallID string          `json:"tool_call_id"`
	ToolCalls  json.RawMessage `json:"tool_calls"`
}

func writeLiveFixtureCompletion(w http.ResponseWriter, r *http.Request) error {
	var req liveFixtureRequest
	if r.Method != http.MethodPost || r.URL.Path != "/v1/chat/completions" || json.NewDecoder(r.Body).Decode(&req) != nil {
		return fmt.Errorf("invalid offline live-fixture upstream request")
	}
	if err := validateFixtureProfile(req, r.Header.Get("Authorization")); err != nil {
		return err
	}
	if req.Store == nil || *req.Store || req.MaxCompletionTokens != 2048 {
		return fmt.Errorf("unexpected storage or output-token settings")
	}
	if len(req.Messages) == 1 && req.ToolChoice == "required" {
		dominant, err := fixtureImageColor(req.Messages[0].Content)
		if err != nil {
			return err
		}
		writeLiveFixtureAnswer(w, req.Stream, "", dominant)
		return nil
	}
	if len(req.Messages) != 3 || req.ToolChoice != "none" || req.Messages[2].Role != "tool" || req.Messages[2].ToolCallID != "call_fixture" {
		return fmt.Errorf("wrong replay or tool call association")
	}
	if err := validateFixtureAssistant(req.Messages[1]); err != nil {
		return err
	}
	var receipt string
	if json.Unmarshal(req.Messages[2].Content, &receipt) != nil || !strings.HasPrefix(receipt, "ACK-") {
		return fmt.Errorf("tool result was not received")
	}
	writeLiveFixtureAnswer(w, req.Stream, receipt, "")
	return nil
}

func validateFixtureProfile(req liveFixtureRequest, authorization string) error {
	var token, effort string
	switch req.Model {
	case "fixture-one":
		token, effort = "one-offline-token", "high"
	case "fixture-two":
		token = "two-offline-token"
	default:
		return fmt.Errorf("unexpected model")
	}
	if authorization != "Bearer "+token || req.ReasoningEffort != effort {
		return fmt.Errorf("profile did not preserve isolated auth and thinking")
	}
	return nil
}

func validateFixtureAssistant(msg liveFixtureMessage) error {
	var calls []map[string]json.RawMessage
	if msg.Role != "assistant" || json.Unmarshal(msg.ToolCalls, &calls) != nil || len(calls) != 1 {
		return fmt.Errorf("missing replayed assistant tool call")
	}
	call := calls[0]
	if len(call) != 3 || string(call["id"]) != `"call_fixture"` || string(call["type"]) != `"function"` {
		return fmt.Errorf("wrong Chat tool call wire fields")
	}
	var function map[string]json.RawMessage
	if json.Unmarshal(call["function"], &function) != nil || len(function) != 2 || string(function["name"]) != `"record_color"` || len(function["arguments"]) == 0 {
		return fmt.Errorf("wrong Chat function wire fields")
	}
	return nil
}

func fixtureImageColor(raw json.RawMessage) (string, error) {
	var parts []struct {
		Type     string
		ImageURL struct{ URL string } `json:"image_url"`
	}
	if json.Unmarshal(raw, &parts) != nil || len(parts) != 2 || parts[0].Type != "text" || parts[1].Type != "image_url" {
		return "", fmt.Errorf("expected both image and text at Chat upstream")
	}
	data, ok := strings.CutPrefix(parts[1].ImageURL.URL, "data:image/png;base64,")
	if !ok {
		return "", fmt.Errorf("invalid PNG data URL")
	}
	pixels, err := base64.StdEncoding.DecodeString(data)
	if err != nil {
		return "", fmt.Errorf("invalid base64 fixture")
	}
	img, err := png.Decode(bytes.NewReader(pixels))
	if err != nil {
		return "", fmt.Errorf("invalid PNG fixture")
	}
	r, g, b, _ := img.At(0, 0).RGBA()
	switch {
	case r > 0 && g > 0:
		return "yellow", nil
	case r > 0:
		return "red", nil
	case b > 0:
		return "blue", nil
	case g > 0:
		return "green", nil
	default:
		return "", fmt.Errorf("unknown fixture color")
	}
}

func writeLiveFixtureAnswer(w http.ResponseWriter, stream bool, receipt, color string) {
	text := fmt.Sprintf(`"content":%q`, receipt)
	call := fmt.Sprintf(`{"id":"call_fixture","type":"function","function":{"name":"record_color","arguments":%q}}`, fmt.Sprintf(`{"color":%q}`, color))
	finish := "stop"
	if color != "" {
		finish = "tool_calls"
		text = `"content":null,"tool_calls":[` + call + `]`
	}
	if !stream {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"id":"fixture","choices":[{"index":0,"message":{"role":"assistant",%s},"finish_reason":%q}]}`, text, finish)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	if color != "" {
		text = `"tool_calls":[{"index":0,` + call[1:] + `]`
	}
	_ = sse.WriteData(w, `{"choices":[{"index":0,"delta":{`+text+`}}]}`)
	_ = sse.WriteData(w, fmt.Sprintf(`{"choices":[{"index":0,"delta":{},"finish_reason":%q}]}`, finish))
	_ = sse.WriteData(w, sse.DoneData)
}

func TestLiveModelStopsOnRedirect(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path == "/v1/chat/completions" {
			http.Redirect(w, r, "/must-not-replay", http.StatusTemporaryRedirect)
			return
		}
		t.Error("upstream redirect was followed")
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer upstream.Close()
	base := startLiveProxy(t, buildProxyTestBinary(t), liveModel{
		BaseURL: upstream.URL + "/v1", Model: "fixture-one", token: "one-offline-token",
	}, "offline-client-sentinel")
	status, body := doOfflineToolRequest(t, base+"/v1/chat/completions", map[string]any{
		"model": "live:fixture-one", "messages": []any{map[string]string{"role": "user", "content": "hello"}},
	})
	if status != http.StatusBadGateway || !strings.Contains(string(body), `"code":"upstream_error"`) || calls.Load() != 1 {
		t.Errorf("redirect: status=%d, body=%s, calls=%d", status, body, calls.Load())
	}
}
