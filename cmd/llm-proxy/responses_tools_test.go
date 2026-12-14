package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"battle-proxy-akira/internal/sse"
)

func TestResponsesToolCLIRoundtrip(t *testing.T) {
	binary := buildProxyTestBinary(t)
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			responsesToolDialog(t, binary, stream)
		})
	}
	const partial = `{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_a","type":"function","function":{"name":"segment","arguments":"{"}}]}}]}`
	const finish = `{"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`
	for _, tc := range []struct {
		name   string
		chunks []string
	}{
		{"missing-finish", []string{partial, sse.DoneData}},
		{"conflicting-finish", []string{partial, `{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"}"}}]},"finish_reason":"content_filter"}]}`, finish, sse.DoneData}},
		{"invalid-fragment", []string{partial, `{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":99}}]}}]}`, finish, sse.DoneData}},
		{"truncated-arguments", []string{partial, finish, sse.DoneData}},
		{"transport-interrupted", []string{partial}},
	} {
		t.Run(tc.name, func(t *testing.T) { testResponsesBrokenToolStream(t, binary, tc.chunks) })
	}
	t.Run("invalid-history", func(t *testing.T) { testResponsesInvalidHistory(t, binary) })
}

func testResponsesBrokenToolStream(t *testing.T, binary string, chunks []string) {
	t.Helper()
	var count atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		for _, chunk := range chunks {
			_ = sse.WriteData(w, chunk)
		}
	}))
	defer upstream.Close()
	base, _ := startNativeToolCLI(t, binary, upstream.URL)
	raw := postOfflineResponses(t, base, map[string]any{
		"model": "judge", "stream": true, "input": "inspect", "tools": json.RawMessage(offlineResponsesTools),
	})
	if !bytes.Contains(raw, []byte("event: error\n")) || !bytes.Contains(raw, []byte("event: response.function_call_arguments.delta\n")) ||
		bytes.Contains(raw, []byte("event: response.completed\n")) || bytes.Contains(raw, []byte("event: response.function_call_arguments.done\n")) || count.Load() != 1 {
		t.Fatalf("broken tool stream should fail after first delta without fallback: %s (%d calls)", raw, count.Load())
	}
}

func testResponsesInvalidHistory(t *testing.T, binary string) {
	t.Helper()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("invalid request reached the upstream model")
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer upstream.Close()
	base, _ := startNativeToolCLI(t, binary, upstream.URL)
	const call = `{"type":"function_call","call_id":"a","name":"f","arguments":"{}"}`
	const result = `{"type":"function_call_output","call_id":"a","output":"ok"}`
	for _, input := range []string{"[" + result + "]", "[" + call + "]", "[" + call + "," + call + "," + result + "]", "[" + call + "," + result + "," + result + "]"} {
		status, body := doOfflineToolRequest(t, base+"/v1/responses", map[string]any{"model": "judge", "input": json.RawMessage(input)})
		if status != 400 || !bytes.Contains(body, []byte(`"code":"invalid_request"`)) {
			t.Errorf("invalid tool history received %d: %s", status, body)
		}
	}
}

const offlineResponsesTools = `[{"type":"function","name":"segment","parameters":{"type":"object"},"strict":true},{"type":"function","name":"detect","parameters":{"type":"object"}}]`
const offlineChatTools = `[{"type":"function","function":{"name":"segment","parameters":{"type":"object"},"strict":true}},{"type":"function","function":{"name":"detect","parameters":{"type":"object"}}}]`
const offlineImageURL = "data:image/png;base64,AA=="

func responsesToolDialog(t *testing.T, binary string, stream bool) {
	t.Helper()
	var count atomic.Int32
	requests := make(chan []byte, 4)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		if r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer offline-upstream-sentinel" {
			t.Error("expected authenticated Chat upstream request")
		}
		select {
		case requests <- body:
		default:
			t.Error("unexpected extra upstream request")
		}
		writeResponsesTestUpstream(w, stream, count.Add(1) > 1)
	}))
	defer upstream.Close()
	baseURL, _ := startNativeToolCLI(t, binary, upstream.URL)
	initial := json.RawMessage(`{"role":"user","content":[{"type":"input_text","text":"inspect"},{"type":"input_image","image_url":"` + offlineImageURL + `"}]}`)
	request := map[string]any{
		"model": "judge", "stream": stream, "input": []json.RawMessage{initial},
		"tools": json.RawMessage(offlineResponsesTools), "tool_choice": "required", "parallel_tool_calls": true,
		"reasoning": map[string]any{"effort": "high"},
	}
	first := postOfflineResponses(t, baseURL, request)
	firstUpstream := assertResponsesUpstreamRequest(t, receiveResponsesUpstream(t, requests), stream)
	assertNativeJSON(t, []byte(`[{"role":"user","content":[{"type":"text","text":"inspect"},{"type":"image_url","image_url":{"url":"`+offlineImageURL+`"}}]}]`), firstUpstream)
	output := responsesDialogOutput(t, first, stream, true)
	calls := assertOfflineResponseCalls(t, output)
	input := append([]json.RawMessage{initial}, output...)
	input = append(input, dialogToolResult(calls[1].CallID, "found cat"), dialogToolResult(calls[0].CallID, "mask A"))
	request["input"] = input
	request["tool_choice"] = "none"
	second := postOfflineResponses(t, baseURL, request)
	followup := assertResponsesUpstreamRequest(t, receiveResponsesUpstream(t, requests), stream)
	assertOfflineResponseReplay(t, firstUpstream, followup)
	final := responsesDialogOutput(t, second, stream, false)
	if len(final) != 1 || !bytes.Contains(final[0], []byte("Both regions verified")) || count.Load() != 2 {
		t.Fatalf("unexpected final output or request count: %s (%d requests)", final, count.Load())
	}
}

func receiveResponsesUpstream(t *testing.T, requests <-chan []byte) []byte {
	t.Helper()
	select {
	case raw := <-requests:
		return raw
	case <-time.After(time.Second):
		t.Fatal("no upstream request observed")
		return nil
	}
}

func assertOfflineResponseCalls(t *testing.T, output []json.RawMessage) []dialogResponseItem {
	t.Helper()
	var calls []dialogResponseItem
	for _, raw := range output {
		var item dialogResponseItem
		if err := json.Unmarshal(raw, &item); err != nil {
			t.Fatal(err)
		}
		if item.Type == "function_call" {
			calls = append(calls, item)
		}
	}
	if len(output) != 3 || len(calls) != 2 || calls[0].CallID != "call_a" || calls[0].Name != "segment" || calls[0].Arguments != `{"region":1}` || calls[1].CallID != "call_b" || calls[1].Name != "detect" || calls[1].Arguments != `{"label":"cat"}` {
		t.Fatalf("expected mixed text and both intact function calls, got %s", output)
	}
	return calls
}

func assertOfflineResponseReplay(t *testing.T, firstUpstream, followup json.RawMessage) {
	t.Helper()
	var messages []json.RawMessage
	if err := json.Unmarshal(followup, &messages); err != nil || len(messages) != 4 {
		t.Fatalf("expected image history, mixed assistant turn and both tool results, got %s", followup)
	}
	var original []json.RawMessage
	if err := json.Unmarshal(firstUpstream, &original); err != nil {
		t.Fatal(err)
	}
	assertNativeJSON(t, original[0], messages[0])
	assertNativeJSON(t, []byte(`{"role":"assistant","content":"Inspecting both regions","tool_calls":[{"type":"function","id":"call_a","function":{"name":"segment","arguments":"{\"region\":1}"}},{"type":"function","id":"call_b","function":{"name":"detect","arguments":"{\"label\":\"cat\"}"}}]}`), messages[1])
	assertNativeJSON(t, []byte(`{"role":"tool","tool_call_id":"call_b","content":"found cat"}`), messages[2])
	assertNativeJSON(t, []byte(`{"role":"tool","tool_call_id":"call_a","content":"mask A"}`), messages[3])
}

func writeResponsesTestUpstream(w http.ResponseWriter, stream, final bool) {
	if stream {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, chunk := range nativeToolChunks(final, "Inspecting both regions") {
			_ = sse.WriteData(w, chunk)
		}
		return
	}
	message, finish := `{"role":"assistant","content":"Both regions verified"}`, "stop"
	if !final {
		message, finish = `{"role":"assistant","content":"Inspecting both regions","tool_calls":[{"id":"call_a","type":"function","function":{"name":"segment","arguments":"{\"region\":1}"}},{"id":"call_b","type":"function","function":{"name":"detect","arguments":"{\"label\":\"cat\"}"}}]}`, "tool_calls"
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = fmt.Fprintf(w, `{"id":"chat_test","model":"vision","choices":[{"index":0,"message":%s,"finish_reason":%q}],"usage":{"prompt_tokens":12,"completion_tokens":8,"total_tokens":20}}`, message, finish)
}

func assertResponsesUpstreamRequest(t *testing.T, raw []byte, stream bool) json.RawMessage {
	t.Helper()
	var request struct {
		Model           string
		Stream          bool
		Tools, Messages json.RawMessage
		Parallel        bool   `json:"parallel_tool_calls"`
		Effort          string `json:"reasoning_effort"`
		Choice          string `json:"tool_choice"`
	}
	if err := json.Unmarshal(raw, &request); err != nil {
		t.Fatal(err)
	}
	if request.Model != "vision" || request.Stream != stream || !request.Parallel || request.Effort != "high" {
		t.Fatalf("unexpected translated request metadata: %s", raw)
	}
	assertNativeJSON(t, []byte(offlineChatTools), request.Tools)
	var messages []json.RawMessage
	_ = json.Unmarshal(request.Messages, &messages)
	if len(messages) == 1 && request.Choice != "required" || len(messages) > 1 && request.Choice != "none" {
		t.Fatalf("unexpected tool_choice: %s", raw)
	}
	return request.Messages
}

func postOfflineResponses(t *testing.T, base string, body map[string]any) []byte {
	t.Helper()
	status, raw := doOfflineToolRequest(t, base+"/v1/responses", body)
	if status != 200 {
		t.Fatalf("Responses status %d: %s", status, raw)
	}
	return raw
}

type dialogResponseItem struct {
	Type      string `json:"type"`
	CallID    string `json:"call_id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

func dialogToolResult(id, output string) json.RawMessage {
	data, _ := json.Marshal(map[string]string{"type": "function_call_output", "call_id": id, "output": output})
	return data
}

func responsesDialogOutput(t *testing.T, raw []byte, stream, tools bool) []json.RawMessage {
	t.Helper()
	var response struct {
		Status, Model string
		Output        []json.RawMessage
		Usage         struct {
			Total int `json:"total_tokens"`
		}
	}
	if stream {
		if tools {
			assertResponsesToolLifecycle(t, raw)
		}
		reader := sse.NewReader(bytes.NewReader(raw))
		for {
			e, err := reader.Read()
			if err == io.EOF {
				break
			}
			var payload struct {
				Type     string
				Response json.RawMessage
			}
			if err != nil || json.Unmarshal([]byte(e.Data), &payload) != nil {
				t.Fatalf("invalid SSE: %q, %v", e.Data, err)
			}
			if payload.Type == "response.completed" {
				raw = payload.Response
				break
			}
		}
	}
	if err := json.Unmarshal(raw, &response); err != nil || response.Status != "completed" || response.Model != "judge" || response.Usage.Total != 20 {
		t.Fatalf("expected completed response with alias and usage: %s (%v)", raw, err)
	}
	return response.Output
}

type responseToolEvent struct {
	Type, Delta, Arguments string
	Response               json.RawMessage
	Sequence               int    `json:"sequence_number"`
	Index                  int    `json:"output_index"`
	ItemID                 string `json:"item_id"`
	Item                   struct {
		dialogResponseItem
		ID, Status string
	}
}

type responseToolProgress struct {
	id, callID, arguments string
	deltas                int
	done, closed          bool
}

func assertResponsesToolLifecycle(t *testing.T, raw []byte) {
	t.Helper()
	calls := make(map[int]*responseToolProgress)
	sequence := 0
	readLiveSSE(t, raw, func(data string) {
		var e responseToolEvent
		if json.Unmarshal([]byte(data), &e) != nil || e.Sequence != sequence || !strings.Contains(string(raw), "event: "+e.Type+"\n") {
			t.Fatalf("invalid lifecycle frame at sequence %d: %s", sequence, data)
		}
		sequence++
		if err := trackResponseCallEvent(calls, e); err != nil {
			t.Fatalf("%v: %+v", err, e)
		}
	})
	if len(calls) != 2 || calls[1] == nil || calls[2] == nil || calls[1].id == calls[2].id ||
		calls[1].callID != "call_a" || calls[2].callID != "call_b" ||
		calls[1].arguments != `{"region":1}` || calls[2].arguments != `{"label":"cat"}` {
		t.Fatalf("tool event indexes or argument streams do not match the output")
	}
	for _, call := range calls {
		if call.deltas != 2 || !call.done || !call.closed {
			t.Fatalf("incomplete call lifecycle: %+v", call)
		}
	}
}

func trackResponseCallEvent(calls map[int]*responseToolProgress, e responseToolEvent) error {
	call := calls[e.Index]
	switch e.Type {
	case "response.output_item.added":
		if e.Item.Type == "function_call" {
			if call != nil || e.Item.ID == "" || e.Item.Status != "in_progress" {
				return fmt.Errorf("invalid function call opening")
			}
			calls[e.Index] = &responseToolProgress{id: e.Item.ID, callID: e.Item.CallID}
		}
	case "response.function_call_arguments.delta", "response.function_call_arguments.done":
		if call == nil || call.id != e.ItemID || call.done {
			return fmt.Errorf("invalid argument event identity or order")
		}
		if e.Type == "response.function_call_arguments.delta" {
			call.arguments += e.Delta
			call.deltas++
		} else {
			if call.arguments != e.Arguments {
				return fmt.Errorf("arguments.done did not match concatenated argument fragments")
			}
			call.done = true
		}
	case "response.output_item.done":
		if e.Item.Type == "function_call" {
			return closeTrackedResponseCall(call, e)
		}
	}
	return nil
}

func closeTrackedResponseCall(call *responseToolProgress, e responseToolEvent) error {
	if call == nil || !call.done || call.closed || call.id != e.Item.ID || call.callID != e.Item.CallID || call.arguments != e.Item.Arguments || e.Item.Status != "completed" {
		return fmt.Errorf("invalid call completion")
	}
	call.closed = true
	return nil
}
