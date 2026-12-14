package provider

import (
	"encoding/json"
	"fmt"
	"testing"

	openaiapi "battle-proxy-akira/internal/openai"
)

func TestCodexInterleavedFunctionArguments(t *testing.T) {
	const item = `{"type":"function_call","id":%q,"call_id":%q,"name":"f","arguments":%q}`
	a, b := fmt.Sprintf(item, "fc_a", "call_a", `{"a":1}`), fmt.Sprintf(item, "fc_b", "call_b", `{"b":2}`)
	state := codexStreamState{}
	frames := []string{
		fmt.Sprintf(`{"type":"response.output_item.added","output_index":1,"item":%s}`, fmt.Sprintf(item, "fc_a", "call_a", "")),
		fmt.Sprintf(`{"type":"response.output_item.added","output_index":2,"item":%s}`, fmt.Sprintf(item, "fc_b", "call_b", "")),
		codexArgFrame("fc_a", 1, `{"a":`), codexArgFrame("fc_b", 2, `{"b":`), codexArgFrame("fc_b", 2, `2}`), codexArgFrame("fc_a", 1, `1}`),
		fmt.Sprintf(`{"type":"response.completed","response":{"status":"completed","output":[{"type":"reasoning"},%s,%s]}}`, a, b),
	}
	var assembled [2]string
	for _, frame := range frames {
		if err := state.consume([]byte(frame)); err != nil {
			t.Fatal(err)
		}
		for _, delta := range state.deltas {
			assembled[*delta.Index] += delta.Function.Arguments
		}
	}
	var calls []openaiapi.ChatFunctionCall
	if state.final == nil || state.final.FinishReason != "tool_calls" || !state.final.Message.ContentNull || json.Unmarshal(state.final.Message.Extra["tool_calls"], &calls) != nil || len(calls) != 2 {
		t.Fatal("missing tool-only terminal response")
	}
	for i, want := range []struct{ id, args string }{{"call_a", `{"a":1}`}, {"call_b", `{"b":2}`}} {
		if calls[i].ID != want.id || calls[i].Function.Arguments != want.args || assembled[i] != want.args {
			t.Fatalf("call %d has mismatched identity or arguments", i)
		}
	}
}

func codexArgFrame(id string, index int, fragment string) string {
	return fmt.Sprintf(`{"type":"response.function_call_arguments.delta","item_id":%q,"output_index":%d,"delta":%q}`, id, index, fragment)
}

func TestCodexRejectsInconsistentToolTerminal(t *testing.T) {
	for _, tc := range []struct{ name, frame string }{
		{"wrong-index", codexArgFrame("fc_a", 6, `}`)},
		{"wrong-item", codexArgFrame("unknown", 0, `}`)},
		{"missing-call", `{"type":"response.completed","response":{"status":"completed","output":[]}}`},
		{"changed-arguments", `{"type":"response.function_call_arguments.done","item_id":"fc_a","output_index":0,"arguments":"{}"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := codexStreamState{}
			for _, frame := range []string{`{"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","id":"fc_a","call_id":"call_a","name":"f","arguments":""}}`, codexArgFrame("fc_a", 0, `{"a":`)} {
				if err := state.consume([]byte(frame)); err != nil {
					t.Fatal(err)
				}
			}
			if err := state.consume([]byte(tc.frame)); err == nil || state.final != nil {
				t.Fatal("inconsistent upstream event was not rejected")
			}
		})
	}
}
