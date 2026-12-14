package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"battle-proxy-akira/internal/sse"
)

func buildProxyTestBinary(t *testing.T) string {
	t.Helper()
	binary := filepath.Join(t.TempDir(), "llm-proxy")
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	build := exec.CommandContext(ctx, "go", "build", "-o", binary, ".")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build production CLI: %v\n%s", err, output)
	}
	return binary
}

// This test uses the real CLI and plugs in a local HTTP upstream in place of a model.
func TestNativeToolCLIRoundtrip(t *testing.T) {
	binary := buildProxyTestBinary(t)
	for _, stream := range []bool{false, true} {
		for _, text := range []string{"", "Inspecting both regions"} {
			t.Run(fmt.Sprintf("stream=%t/mixed=%t", stream, text != ""), func(t *testing.T) {
				runNativeToolDialog(t, binary, stream, text)
			})
		}
	}
	t.Run("interrupted/early-EOF", func(t *testing.T) {
		testNativeToolStreamInterruption(t, binary, false, false)
	})
	t.Run("interrupted/after-tool-delta", func(t *testing.T) {
		testNativeToolStreamInterruption(t, binary, true, false)
	})
	t.Run("interrupted/read-error-after-tool-delta", func(t *testing.T) {
		testNativeToolStreamInterruption(t, binary, true, true)
	})
	t.Run("unsupported-thinking", func(t *testing.T) {
		testNativeToolUnsupportedThinking(t, binary)
	})
}

func testNativeToolStreamInterruption(t *testing.T, binary string, emitDelta, shortBody bool) {
	t.Helper()
	const partialCall = `{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_partial","type":"function","function":{"name":"segment","arguments":"{"}}]}}]}`
	const backupChunk = `{"choices":[{"index":0,"delta":{"content":"backup"}}]}`
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Model string `json:"model"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		var chunks []string
		switch req.Model {
		case "vision":
			if shortBody {
				// Declare more bytes than we send to make the read fail rather than end at clean EOF.
				w.Header().Set("Content-Length", fmt.Sprint(len("data: "+partialCall+"\n\n")+1))
			}
			if emitDelta {
				chunks = []string{partialCall}
			}
		case "backup":
			if emitDelta {
				t.Error("proxy contacted fallback after a visible tool delta")
			}
			chunks = []string{backupChunk, sse.DoneData}
		default:
			t.Errorf("unexpected upstream model %q", req.Model)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		for _, chunk := range chunks {
			if err := sse.WriteData(w, chunk); err != nil {
				t.Error(err)
				return
			}
		}
	}))
	defer upstream.Close()
	baseURL, _ := startNativeToolCLI(t, binary, upstream.URL)
	body := postNativeToolRequest(t, baseURL, map[string]any{
		"model": "judge", "stream": true,
		"messages": []any{map[string]any{"role": "user", "content": "inspect"}},
		"tools":    json.RawMessage(`[{"type":"function","function":{"name":"segment","parameters":{"type":"object"}}}]`),
	})
	if !emitDelta {
		assertNativeToolSSE(t, body, []string{backupChunk, sse.DoneData})
		return
	}
	reader := sse.NewReader(bytes.NewReader(body))
	first, err := reader.Read()
	if err != nil || first.Data != partialCall {
		t.Fatalf("first SSE event = %q, err = %v; want partial tool call", first.Data, err)
	}
	last, err := reader.Read()
	var failure struct {
		Error struct{ Code string } `json:"error"`
	}
	if err != nil || json.Unmarshal([]byte(last.Data), &failure) != nil || failure.Error.Code != "stream_interrupted" {
		t.Fatalf("second SSE event = %q, err = %v; want stream_interrupted", last.Data, err)
	}
	if extra, err := reader.Read(); err != io.EOF {
		t.Fatalf("event after interruption = %q, err = %v; want EOF", extra.Data, err)
	}
}

func testNativeToolUnsupportedThinking(t *testing.T, binary string) {
	t.Helper()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Model           string `json:"model"`
			ReasoningEffort string `json:"reasoning_effort"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		if req.Model != "vision" || req.ReasoningEffort != "high" {
			t.Errorf("unexpected upstream model/thinking or fallback: %+v", req)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":{"code":"unsupported_parameter","param":"reasoning_effort"}}`)
	}))
	defer upstream.Close()
	baseURL, _ := startNativeToolCLI(t, binary, upstream.URL)
	status, body := doNativeToolRequest(t, baseURL, map[string]any{
		"model": "judge", "stream": true, "reasoning_effort": "high",
		"messages": []any{map[string]any{"role": "user", "content": "inspect"}},
	})
	var failure struct {
		Error struct{ Code string } `json:"error"`
	}
	if status != http.StatusBadRequest || json.Unmarshal(body, &failure) != nil || failure.Error.Code != "invalid_request" {
		t.Fatalf("CLI response status=%d body=%s, want a JSON invalid_request error", status, body)
	}
}

func runNativeToolDialog(t *testing.T, binary string, stream bool, text string) {
	t.Helper()
	calls := json.RawMessage(`[{"id":"call_a","type":"function","function":{"name":"segment","arguments":"{\"region\":1}"}},{"id":"call_b","type":"function","function":{"name":"detect","arguments":"{\"label\":\"cat\"}"}}]`)
	assistant := map[string]any{"role": "assistant", "content": nil, "tool_calls": calls}
	if text != "" {
		assistant["content"] = text
	}
	captured := make(chan []byte, 4)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer offline-upstream-sentinel" {
			t.Errorf("unexpected upstream boundary: %s %s or auth mismatch", r.Method, r.URL.Path)
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		captured <- body
		var req struct {
			Messages []json.RawMessage `json:"messages"`
		}
		if err := json.Unmarshal(body, &req); err != nil {
			t.Error(err)
			return
		}
		final := len(req.Messages) > 1
		if stream {
			w.Header().Set("Content-Type", "text/event-stream")
			for _, data := range nativeToolChunks(final, text) {
				if err := sse.WriteData(w, data); err != nil {
					t.Error(err)
					return
				}
			}
			return
		}
		message := assistant
		finish := "tool_calls"
		if final {
			message = map[string]any{"role": "assistant", "content": "Both regions verified"}
			finish = "stop"
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "offline-response", "model": "vision", "object": "chat.completion",
			"choices": []any{map[string]any{"index": 0, "message": message, "finish_reason": finish}},
			"usage":   map[string]int{"prompt_tokens": 12, "completion_tokens": 8, "total_tokens": 20},
		})
	}))
	defer upstream.Close()
	baseURL, logs := startNativeToolCLI(t, binary, upstream.URL)
	request := map[string]any{
		"model": "judge", "stream": stream,
		"tools":       json.RawMessage(`[{"type":"function","function":{"name":"segment","parameters":{"type":"object"}}},{"type":"function","function":{"name":"detect","parameters":{"type":"object"}}}]`),
		"tool_choice": "auto", "parallel_tool_calls": true, "reasoning_effort": "high",
		"messages": []any{map[string]any{"role": "user", "content": json.RawMessage(`[{"type":"text","text":"inspect"},{"type":"image_url","image_url":{"url":"data:image/png;base64,AA==","detail":"high"}}]`)}},
	}
	first := postNativeToolRequest(t, baseURL, request)
	assertNativeToolUpstream(t, captured, request)
	history := nativeToolHistory(t, first, stream, text, assistant, calls)
	// Replay the received assistant turn and supply client-generated results
	// out of order. Neither proxy nor test infers call IDs from result order.
	request["messages"] = append(request["messages"].([]any), history...)
	second := postNativeToolRequest(t, baseURL, request)
	assertNativeToolUpstream(t, captured, request)
	if stream {
		assertNativeToolSSE(t, second, nativeToolChunks(true, text))
	} else {
		assertNativeToolResponse(t, second, map[string]any{"role": "assistant", "content": "Both regions verified"}, "stop")
	}
	select {
	case <-captured:
		t.Fatal("unexpected extra upstream request/tool execution")
	default:
	}
	// Metadata-only logs must not acquire credentials or image content as a
	// consequence of native tool support. Tool bodies are not newly logged.
	logBody, err := os.ReadFile(logs)
	if err != nil {
		t.Fatal(err)
	}
	if records := bytes.Count(bytes.TrimSpace(logBody), []byte("\n")) + 1; records != 2 {
		t.Fatalf("metadata log has %d records, want two dialog requests", records)
	}
	for _, secret := range []string{"offline-upstream-sentinel", "offline-client-sentinel", "data:image", "AA==", `\"region\"`, "cat located", "mask A"} {
		if bytes.Contains(logBody, []byte(secret)) {
			t.Fatalf("metadata log leaked %q", secret)
		}
	}
}

func startNativeToolCLI(t *testing.T, binary, upstream string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	logPath := filepath.Join(dir, "requests.jsonl")
	cfg := map[string]any{
		"client_auth": map[string]any{"mode": "static_bearer", "tokens_env": "NATIVE_TOOL_CLIENT_TOKEN"},
		"logging":     map[string]any{"enabled": true, "mode": "metadata_only", "path": logPath},
		"providers": map[string]any{"local": map[string]any{
			"type": "openai_compatible", "base_url": upstream + "/v1",
			"auth": map[string]any{"type": "bearer_env", "env": "NATIVE_TOOL_UPSTREAM_TOKEN"},
			"models": map[string]any{
				"vision": map[string]any{"modalities": []string{"text", "image"}},
				"backup": map[string]any{"modalities": []string{"text", "image"}},
			},
		}},
		"synthetic_models": map[string]any{"judge": map[string]any{"strategy": "first_available", "candidates": []string{"local:vision", "local:backup"}, "expose": true}},
	}
	env := append(os.Environ(), "NATIVE_TOOL_CLIENT_TOKEN=offline-client-sentinel", "NATIVE_TOOL_UPSTREAM_TOKEN=offline-upstream-sentinel")
	return startProxyTestCLI(t, binary, cfg, env, 20*time.Second, false), logPath
}

func startProxyTestCLI(t *testing.T, binary string, cfg map[string]any, env []string, lifetime time.Duration, quiet bool) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	cfg["server"] = map[string]any{"addr": addr}
	configJSON, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal("encode temporary proxy config")
	}
	configPath := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(configPath, configJSON, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), lifetime)
	cmd := exec.CommandContext(ctx, binary, "--config", configPath)
	cmd.Env = env
	var output bytes.Buffer
	if !quiet {
		cmd.Stdout, cmd.Stderr = &output, &output
	}
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Signal(os.Interrupt)
		err := cmd.Wait()
		cancel()
		if err != nil {
			t.Errorf("CLI exit: %v\n%s", err, output.String())
		}
	})
	baseURL := "http://" + addr
	client := &http.Client{Timeout: 200 * time.Millisecond}
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		resp, err := client.Get(baseURL + "/healthz")
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return baseURL
			}
		}
	}
	t.Fatal("CLI did not become ready within 5s")
	return ""
}

func postNativeToolRequest(t *testing.T, baseURL string, request map[string]any) []byte {
	t.Helper()
	status, body := doNativeToolRequest(t, baseURL, request)
	if status != http.StatusOK {
		t.Fatalf("CLI response status=%d body=%s", status, body)
	}
	return body
}

func doNativeToolRequest(t *testing.T, baseURL string, request map[string]any) (int, []byte) {
	t.Helper()
	return doOfflineToolRequest(t, baseURL+"/v1/chat/completions", request)
}

func doOfflineToolRequest(t *testing.T, endpoint string, request map[string]any) (int, []byte) {
	t.Helper()
	body, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer offline-client-sentinel")
	req.Header.Set("X-Request-ID", "native-tool-offline")
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	result, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Header.Get("X-Request-ID") != "native-tool-offline" {
		t.Fatalf("CLI response status=%d request_id=%q body=%s", resp.StatusCode, resp.Header.Get("X-Request-ID"), result)
	}
	return resp.StatusCode, result
}

func assertNativeToolUpstream(t *testing.T, captured <-chan []byte, original map[string]any) {
	t.Helper()
	var body []byte
	select {
	case body = <-captured:
	case <-time.After(time.Second):
		t.Fatal("no real upstream HTTP invocation")
	}
	expected := make(map[string]any, len(original))
	for k, v := range original {
		expected[k] = v
	}
	expected["model"] = "vision" // Alias resolves independently of thinking.
	// Existing request encoding omits false stream, which is equivalent to false.
	if expected["stream"] == false {
		delete(expected, "stream")
	}
	want, _ := json.Marshal(expected)
	assertNativeJSON(t, want, body)
}

func assertNativeToolResponse(t *testing.T, body []byte, message map[string]any, finish string) json.RawMessage {
	t.Helper()
	var response struct {
		Model   string `json:"model"`
		Choices []struct {
			Message json.RawMessage `json:"message"`
			Finish  string          `json:"finish_reason"`
		} `json:"choices"`
		Usage struct {
			Total int `json:"total_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(body, &response); err != nil {
		t.Fatal(err)
	}
	if response.Model != "judge" || len(response.Choices) != 1 || response.Choices[0].Finish != finish || response.Usage.Total != 20 {
		t.Fatalf("unexpected response: %s", body)
	}
	want, _ := json.Marshal(message)
	assertNativeJSON(t, want, response.Choices[0].Message)
	return response.Choices[0].Message
}

func nativeToolChunks(final bool, text string) []string {
	var chunks []string
	if final {
		chunks = append(chunks, `{"choices":[{"index":0,"delta":{"content":"Both regions verified"}}]}`)
	} else {
		if text != "" {
			encoded, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"content": text}}}})
			chunks = append(chunks, string(encoded))
		}
		chunks = append(chunks,
			`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_a","type":"function","function":{"name":"segment","arguments":"{\"re"}},{"index":1,"id":"call_b","type":"function","function":{"name":"detect","arguments":"{\"label\":"}}]}}]}`,
			`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"function":{"arguments":"\"cat\"}"}}]}}]}`,
			`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"gion\":1}"}}]}}]}`)
	}
	finish := "tool_calls"
	if final {
		finish = "stop"
	}
	return append(chunks, fmt.Sprintf(`{"choices":[{"index":0,"delta":{},"finish_reason":%q}],"usage":{"prompt_tokens":12,"completion_tokens":8,"total_tokens":20}}`, finish), sse.DoneData)
}

func assertNativeToolSSE(t *testing.T, body []byte, expected []string) {
	t.Helper()
	reader := sse.NewReader(bytes.NewReader(body))
	var actual []string
	for {
		event, err := reader.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		actual = append(actual, event.Data)
	}
	if !reflect.DeepEqual(expected, actual) {
		t.Fatalf("SSE fragments changed\nwant: %v\n got: %v", expected, actual)
	}
}

func nativeToolHistory(t *testing.T, body []byte, stream bool, text string, assistant map[string]any, calls json.RawMessage) []any {
	t.Helper()
	var message json.RawMessage
	if stream {
		assertNativeToolSSE(t, body, nativeToolChunks(false, text))
		received := assembleNativeToolCalls(t, body)
		assertNativeJSON(t, calls, received)
		encoded, err := json.Marshal(map[string]any{"role": "assistant", "content": assistant["content"], "tool_calls": received})
		if err != nil {
			t.Fatal(err)
		}
		message = encoded
	} else {
		message = assertNativeToolResponse(t, body, assistant, "tool_calls")
	}
	var history struct {
		Calls []struct {
			ID       string                `json:"id"`
			Function struct{ Name string } `json:"function"`
		} `json:"tool_calls"`
	}
	if err := json.Unmarshal(message, &history); err != nil || len(history.Calls) != 2 {
		t.Fatalf("expected two returned tool calls, got %s (decode error: %v)", message, err)
	}
	return []any{message,
		map[string]any{"role": "tool", "tool_call_id": history.Calls[1].ID, "name": history.Calls[1].Function.Name, "content": "cat located"},
		map[string]any{"role": "tool", "tool_call_id": history.Calls[0].ID, "name": history.Calls[0].Function.Name, "content": "mask A"},
	}
}

func assembleNativeToolCalls(t *testing.T, body []byte) json.RawMessage {
	t.Helper()
	type call struct {
		Index    int    `json:"index"`
		ID       string `json:"id"`
		Type     string `json:"type"`
		Function struct {
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		} `json:"function"`
	}
	var assembled [2]call
	reader := sse.NewReader(bytes.NewReader(body))
	for {
		event, err := reader.Read()
		if err == io.EOF || event.IsDone() {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		var chunk struct {
			Choices []struct {
				Delta struct {
					Calls []call `json:"tool_calls"`
				} `json:"delta"`
			} `json:"choices"`
		}
		if err := json.Unmarshal([]byte(event.Data), &chunk); err != nil {
			t.Fatal(err)
		}
		for _, choice := range chunk.Choices {
			for _, fragment := range choice.Delta.Calls {
				if fragment.Index < 0 || fragment.Index >= len(assembled) {
					t.Fatalf("unexpected call index %d", fragment.Index)
				}
				target := &assembled[fragment.Index]
				target.ID += fragment.ID
				target.Type += fragment.Type
				target.Function.Name += fragment.Function.Name
				target.Function.Arguments += fragment.Function.Arguments
			}
		}
	}
	// Remove streaming-only indices before comparing the reconstructed calls.
	encoded, _ := json.Marshal(assembled)
	var calls []map[string]any
	_ = json.Unmarshal(encoded, &calls)
	for _, c := range calls {
		delete(c, "index")
	}
	encoded, _ = json.Marshal(calls)
	return encoded
}

func assertNativeJSON(t *testing.T, want, got []byte) {
	t.Helper()
	var a, b any
	if err := json.Unmarshal(want, &a); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(got, &b); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(a, b) {
		t.Fatalf("JSON mismatch\nwant: %s\n got: %s", strings.TrimSpace(string(want)), strings.TrimSpace(string(got)))
	}
}
