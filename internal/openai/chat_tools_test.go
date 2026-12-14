package openai

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"
)

func TestChatNativeToolRequestRoundtrip(t *testing.T) {
	for _, content := range []string{`null`, `""`, `"Checking both regions"`} {
		t.Run(content, func(t *testing.T) {
			body := []byte(`{"model":"vision","tools":[{"type":"function","function":{"name":"segment","strict":true,"parameters":{"type":"object"}}}],"tool_choice":"auto","parallel_tool_calls":true,"reasoning_effort":"high","messages":[{"role":"user","content":[{"type":"text","text":"inspect"},{"type":"image_url","image_url":{"url":"data:image/png;base64,AA==","detail":"high"}}]},{"role":"assistant","content":` + content + `,"name":"judge","tool_calls":[{"id":"call_a","type":"function","function":{"name":"segment","arguments":"{\"region\":1}"}},{"id":"call_b","type":"function","function":{"name":"segment","arguments":"{\"region\":2}"}}],"vendor_field":{"preserve":true}},{"role":"tool","name":"segment","content":"mask B","tool_call_id":"call_b"},{"role":"tool","content":"mask A","tool_call_id":"call_a"}]}`)
			parsed, err := ParseChatCompletionRequest(body)
			if err != nil {
				t.Fatal(err)
			}
			normalized, err := parsed.ToIR()
			if err != nil {
				t.Fatal(err)
			}
			rebuilt, err := ChatCompletionRequestFromIR(normalized)
			if err != nil {
				t.Fatal(err)
			}
			encoded, err := json.Marshal(rebuilt)
			if err != nil {
				t.Fatal(err)
			}
			assertToolJSONEqual(t, body, encoded)
			// The single-message response helper must obey the same contract.
			messageJSON, err := json.Marshal(ChatMessageFromIR(normalized.Messages[1]))
			if err != nil {
				t.Fatal(err)
			}
			originalMessageJSON, _ := json.Marshal(parsed.Messages[1])
			assertToolJSONEqual(t, originalMessageJSON, messageJSON)
		})
	}
}

func TestChatNativeToolResponseRoundtrip(t *testing.T) {
	for _, content := range []string{`null`, `""`, `"Inspecting"`} {
		t.Run(content, func(t *testing.T) {
			body := []byte(`{"id":"response_1","object":"chat.completion","created":10,"model":"vision","choices":[{"index":0,"message":{"role":"assistant","content":` + content + `,"tool_calls":[{"id":"call_a","type":"function","function":{"name":"segment","arguments":"{}"}},{"id":"call_b","type":"function","function":{"name":"detect","arguments":"{\"label\":\"cat\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":12,"completion_tokens":8,"total_tokens":20}}`)
			var response ChatCompletionResponse
			if err := json.Unmarshal(body, &response); err != nil {
				t.Fatal(err)
			}
			normalized, err := response.ToIR(body)
			if err != nil {
				t.Fatal(err)
			}
			rebuilt, err := json.Marshal(ChatCompletionResponseFromIR(normalized, time.Unix(10, 0)))
			if err != nil {
				t.Fatal(err)
			}
			assertToolJSONEqual(t, body, rebuilt)
		})
	}
}

func TestChatMessageFieldsAreCopied(t *testing.T) {
	parsed, err := ParseChatCompletionRequest([]byte(`{"model":"vision","messages":[{"role":"assistant","content":null,"tool_calls":[{"id":"call_a"}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	normalized, err := parsed.ToIR()
	if err != nil {
		t.Fatal(err)
	}
	parsed.Messages[0].Extra["tool_calls"][0] = 'x'
	rebuilt, err := ChatCompletionRequestFromIR(normalized)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(rebuilt)
	if err != nil {
		t.Fatalf("IR must not alias parsed message fields: %v", err)
	}
	assertToolJSONEqual(t, []byte(`{"model":"vision","messages":[{"role":"assistant","content":null,"tool_calls":[{"id":"call_a"}]}]}`), encoded)
	rebuilt.Messages[0].Extra["tool_calls"][0] = 'x'
	if _, err := json.Marshal(ChatMessageFromIR(normalized.Messages[0])); err != nil {
		t.Fatalf("outgoing messages must not alias IR fields: %v", err)
	}
}

func TestChatMessageKnownFieldsWin(t *testing.T) {
	message := ChatMessage{
		Role: "tool", Name: "segment", Content: ChatMessageContent{Text: "mask"},
		Extra: map[string]json.RawMessage{
			"role": json.RawMessage(`"assistant"`), "content": json.RawMessage(`null`),
			"name": json.RawMessage(`"wrong"`), "tool_call_id": json.RawMessage(`"call_a"`),
		},
	}
	encoded, err := json.Marshal(message)
	if err != nil {
		t.Fatal(err)
	}
	assertToolJSONEqual(t, []byte(`{"role":"tool","name":"segment","content":"mask","tool_call_id":"call_a"}`), encoded)
	message.Name = ""
	encoded, err = json.Marshal(message)
	if err != nil {
		t.Fatal(err)
	}
	assertToolJSONEqual(t, []byte(`{"role":"tool","content":"mask","tool_call_id":"call_a"}`), encoded)
}

func TestChatContentNullDoesNotSurviveReuse(t *testing.T) {
	var content ChatMessageContent
	for _, body := range []string{`null`, `""`, `null`, `[{"type":"text","text":"hi"}]`} {
		if err := json.Unmarshal([]byte(body), &content); err != nil {
			t.Fatal(err)
		}
		encoded, err := json.Marshal(content)
		if err != nil {
			t.Fatal(err)
		}
		assertToolJSONEqual(t, []byte(body), encoded)
	}
}

func assertToolJSONEqual(t *testing.T, want, got []byte) {
	t.Helper()
	var a, b any
	if err := json.Unmarshal(want, &a); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(got, &b); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(a, b) {
		t.Fatalf("JSON changed\nwant: %s\n got: %s", want, got)
	}
}
