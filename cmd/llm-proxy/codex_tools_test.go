package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"battle-proxy-akira/internal/sse"
)

const codexFixtureCall = `{"type":"function_call","id":"fc_fixture","call_id":"call_fixture","name":"record_color","arguments":%q,"status":%q}`

func TestCodexToolMatrixOffline(t *testing.T) {
	var count atomic.Int32
	token := "fixture." + base64.RawURLEncoding.EncodeToString([]byte(`{"https://api.openai.com/auth":{"chatgpt_account_id":"fixture-account"}}`)) + ".offline"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count.Add(1)
		if r.URL.Path != "/backend-api/codex/responses" || r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer "+token || r.Header.Get("ChatGPT-Account-ID") != "fixture-account" {
			t.Error("Codex HTTP boundary or auth mismatch")
		}
		if err := serveCodexToolFixture(w, r); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer upstream.Close()
	runLiveModelMatrix(t, buildProxyTestBinary(t), []liveModel{{BaseURL: upstream.URL + "/backend-api/codex", Model: "fixture-codex", Provider: "codex_responses", Thinking: "xhigh", token: token}})
	if count.Load() != 8 {
		t.Errorf("expected eight Codex calls, got %d", count.Load())
	}
}

type codexFixtureRequest struct {
	Model, Instructions string
	Reasoning           struct{ Effort string }
	FlatEffort          json.RawMessage `json:"reasoning_effort"`
	MaxOutputTokens     int             `json:"max_output_tokens"`
	Stream, Store       bool
	Choice              string `json:"tool_choice"`
	Parallel            *bool  `json:"parallel_tool_calls"`
	Tools               []struct{ Type, Name string }
	Input               []struct {
		Type, Role              string
		CallID                  string `json:"call_id"`
		Name, Arguments, Output string
		Content                 []struct {
			Type, Text string
			ImageURL   string `json:"image_url"`
		}
	}
}

func (r codexFixtureRequest) validOptions() bool {
	return r.MaxOutputTokens == 2048 && r.Reasoning.Effort == "xhigh" && r.FlatEffort == nil && r.Model == "fixture-codex" && r.Stream && !r.Store && r.Instructions != "" && r.Parallel != nil && !*r.Parallel && len(r.Tools) == 1 && r.Tools[0].Type == "function" && r.Tools[0].Name == "record_color"
}

func serveCodexToolFixture(w http.ResponseWriter, r *http.Request) error {
	var req codexFixtureRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		return err
	}
	if !req.validOptions() {
		return fmt.Errorf("invalid Codex model, tools or options")
	}
	if len(req.Input) == 0 || len(req.Input[0].Content) != 2 || req.Input[0].Content[1].Type != "input_image" {
		return fmt.Errorf("Codex image history missing")
	}
	parts, _ := json.Marshal([]any{map[string]string{"type": "text"}, map[string]any{"type": "image_url", "image_url": map[string]string{"url": req.Input[0].Content[1].ImageURL}}})
	color, err := fixtureImageColor(parts)
	if err != nil {
		return err
	}
	args := fmt.Sprintf(`{"color":%q}`, color)
	if len(req.Input) == 1 && req.Choice == "required" {
		return writeCodexFixtureCall(w, args)
	}
	if len(req.Input) != 3 || req.Choice != "none" {
		return fmt.Errorf("wrong Codex replay length or tool choice")
	}
	call, result := req.Input[1], req.Input[2]
	if call.Type != "function_call" || call.CallID != "call_fixture" || call.Name != "record_color" || call.Arguments != args || result.Type != "function_call_output" || result.CallID != call.CallID || !strings.HasPrefix(result.Output, "ACK-") {
		return fmt.Errorf("wrong Codex function history")
	}
	w.Header().Set("Content-Type", "text/event-stream")
	if err := sse.WriteData(w, fmt.Sprintf(`{"type":"response.output_text.delta","delta":%q}`, result.Output)); err != nil {
		return err
	}
	return writeCodexFixtureTerminal(w, fmt.Sprintf(`{"type":"message","role":"assistant","content":[{"type":"output_text","text":%q}]}`, result.Output))
}

func writeCodexFixtureCall(w http.ResponseWriter, args string) error {
	w.Header().Set("Content-Type", "text/event-stream")
	final := fmt.Sprintf(codexFixtureCall, args, "completed")
	for _, data := range []string{
		`{"type":"response.created","response":{"id":"resp_fixture","model":"fixture-codex"}}`,
		fmt.Sprintf(`{"type":"response.output_item.added","output_index":1,"item":%s}`, fmt.Sprintf(codexFixtureCall, "", "in_progress")),
		fmt.Sprintf(`{"type":"response.function_call_arguments.delta","item_id":"fc_fixture","output_index":1,"delta":%q}`, args[:5]),
		fmt.Sprintf(`{"type":"response.function_call_arguments.delta","item_id":"fc_fixture","output_index":1,"delta":%q}`, args[5:]),
		fmt.Sprintf(`{"type":"response.function_call_arguments.done","item_id":"fc_fixture","output_index":1,"arguments":%q}`, args),
		fmt.Sprintf(`{"type":"response.output_item.done","output_index":1,"item":%s}`, final),
	} {
		if err := sse.WriteData(w, data); err != nil {
			return err
		}
	}
	return writeCodexFixtureTerminal(w, `{"type":"reasoning","id":"rs_fixture"},`+final)
}

func writeCodexFixtureTerminal(w http.ResponseWriter, items string) error {
	return sse.WriteData(w, fmt.Sprintf(`{"type":"response.completed","response":{"id":"resp_fixture","model":"fixture-codex","status":"completed","output":[%s],"usage":{"input_tokens":2,"output_tokens":1,"total_tokens":3}}}`, items))
}
