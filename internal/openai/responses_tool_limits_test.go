package openai

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"battle-proxy-akira/internal/ir"
)

func testFunctionDelta(index int, args string) ChatFunctionDelta {
	return ChatFunctionDelta{Index: &index, ChatFunctionCall: ChatFunctionCall{
		ID: fmt.Sprintf("call_%d", index), Type: "function", Function: ChatFunctionArgs{Name: "inspect", Arguments: args},
	}}
}

func TestResponsesToolFinishParity(t *testing.T) {
	delta := testFunctionDelta(0, "{}")
	message := ir.Message{ContentNull: true, Extra: map[string]json.RawMessage{"tool_calls": rawJSON([]ChatFunctionCall{delta.ChatFunctionCall})}}
	for _, tc := range []struct{ reason, status string }{
		{"tool_calls", "completed"}, {"length", "incomplete"}, {"max_output_tokens", "incomplete"},
		{"", ""}, {"stop", ""}, {"content_filter", ""}, {"unknown", ""},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			resp, err := ResponseFromIR(ir.Response{Message: message, FinishReason: tc.reason}, time.Time{})
			if (err != nil) != (tc.status == "") || resp.Status != tc.status {
				t.Fatalf("non-streaming: status %q, err %v", resp.Status, err)
			}
			tr := NewResponsesStreamTranslator("r", "m", "test", 1)
			var buf bytes.Buffer
			choice := ChatCompletionChunkChoice{Delta: ChatCompletionChunkDelta{ToolCalls: []ChatFunctionDelta{delta}}, FinishReason: &tc.reason}
			if err := tr.translateChoice(&buf, choice); err != nil {
				t.Fatal(err)
			}
			err = tr.WriteClosing(&buf)
			if (err != nil) != (tc.status == "") || strings.Contains(buf.String(), "event: response.completed\n") != (tc.status == "completed") || strings.Contains(buf.String(), "event: response.incomplete\n") != (tc.status == "incomplete") {
				t.Fatalf("stream: %v, %s", err, buf.String())
			}
		})
	}
}

func TestResponsesToolCountLimit(t *testing.T) {
	tr := NewResponsesStreamTranslator("r", "m", "test", 1)
	var calls []ChatFunctionCall
	for i := 0; i <= 128; i++ {
		delta := testFunctionDelta(i, "{}")
		calls = append(calls, delta.ChatFunctionCall)
		if err := tr.translateCall(io.Discard, delta); (err != nil) != (i == 128) {
			t.Fatalf("stream call %d: %v", i+1, err)
		}
	}
	for _, n := range []int{128, 129} {
		msg := ir.Message{Extra: map[string]json.RawMessage{"tool_calls": rawJSON(calls[:n])}}
		if _, err := responseOutputItems(ir.Response{Message: msg, FinishReason: "tool_calls"}); (err != nil) != (n == 129) {
			t.Fatalf("non-streaming %d calls: %v", n, err)
		}
	}
}

func TestResponsesToolByteLimit(t *testing.T) {
	tr := NewResponsesStreamTranslator("r", "m", "test", 1)
	for i := 0; i < 2; i++ {
		if err := tr.translateCall(io.Discard, testFunctionDelta(i, strings.Repeat("é", 2<<20))); err != nil {
			t.Fatal(err)
		}
	}
	var buf bytes.Buffer
	if err := tr.translateCall(&buf, testFunctionDelta(0, "x")); err == nil || buf.Len() != 0 || tr.calls[0].arguments.Len() != 4<<20 {
		t.Fatal("excess byte buffered or forwarded")
	}
}
