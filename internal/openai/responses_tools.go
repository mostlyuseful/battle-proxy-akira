package openai

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"battle-proxy-akira/internal/ir"
)

const functionToolType = "function"

// ToolCallBudget tracks unique calls and decoded argument bytes for one
// translated response. A repeated final snapshot is not a new fragment.
type ToolCallBudget struct {
	ids   map[string]bool
	bytes int
}

// Open registers an upstream call before any of its deltas are emitted.
func (b *ToolCallBudget) Open(id string) error {
	if b.ids[id] {
		return errors.New("duplicate upstream function call ID")
	}
	if len(b.ids) >= 128 {
		return errors.New("upstream response exceeds 128 function calls")
	}
	if b.ids == nil {
		b.ids = make(map[string]bool)
	}
	b.ids[id] = true
	return nil
}

// AddArguments charges one new fragment before buffering it.
func (b *ToolCallBudget) AddArguments(fragment string) error {
	if len(fragment) > (8<<20)-b.bytes {
		return errors.New("upstream function arguments exceed 8 MiB")
	}
	b.bytes += len(fragment)
	return nil
}

func validateCallFinish(count int, reason string) error {
	if count == 0 && reason == "tool_calls" {
		return errors.New("upstream finished with tool_calls but sent none")
	}
	if count > 0 && reason != "tool_calls" && responseStatusForFinishReason(reason) != ResponseStatusIncomplete {
		return errors.New("missing or inconsistent upstream function call finish reason")
	}
	return nil
}

// ChatFunctionCall is the Chat wire shape shared by the Responses translators.
type ChatFunctionCall struct {
	ID       string           `json:"id,omitempty"`
	Type     string           `json:"type,omitempty"`
	Function ChatFunctionArgs `json:"function"`
}

// ChatFunctionArgs contains the function name and raw JSON argument string.
type ChatFunctionArgs struct {
	Name      string `json:"name,omitempty"`
	Arguments string `json:"arguments"`
}

func appendResponsesHistory(messages []ir.Message, input []ResponseInputItem) ([]ir.Message, error) {
	if err := validateResponsesCallHistory(input); err != nil {
		return nil, err
	}
	var calls []ChatFunctionCall
	flush := func() {
		if len(calls) > 0 {
			messages[len(messages)-1].Extra = map[string]json.RawMessage{"tool_calls": rawJSON(calls)}
			calls = nil
		}
	}
	for index, item := range input {
		var err error
		if item.Type == ResponseItemTypeFunctionCall {
			if len(messages) == 0 || messages[len(messages)-1].Role != ir.RoleAssistant {
				messages = append(messages, ir.Message{Role: ir.RoleAssistant, ContentNull: true})
			}
			calls, err = appendResponsesCall(calls, item)
		} else if len(calls) > 0 && isResponsesAssistantMessage(item) && messages[len(messages)-1].ContentNull {
			// The text item may follow the calls when they appeared first in SSE.
			message := &messages[len(messages)-1]
			message.Content, err = item.Content.ToIRContentParts()
			message.ContentNull = false
		} else {
			flush()
			messages, err = appendResponsesNonCall(messages, item)
		}
		if err != nil {
			return nil, fmt.Errorf("responses input item %d: %w", index, err)
		}
	}
	flush()
	return messages, nil
}

// Stateless replays need each tool result to resolve to one pending call in
// the same assistant turn. Result order is independent of call order.
func validateResponsesCallHistory(input []ResponseInputItem) error {
	pending := make(map[string]bool)
	seen := make(map[string]bool)
	resultsStarted := false
	for _, item := range input {
		switch item.Type {
		case ResponseItemTypeFunctionCall:
			if seen[item.CallID] {
				return errors.New("duplicate function_call call_id")
			}
			if resultsStarted && len(pending) > 0 {
				return errors.New("function call results must finish before the next call turn")
			}
			pending[item.CallID], seen[item.CallID] = true, true
			resultsStarted = false
		case ResponseItemTypeFunctionCallOutput:
			if !pending[item.CallID] {
				return errors.New("function_call_output has no matching pending function_call")
			}
			delete(pending, item.CallID)
			resultsStarted = true
		default:
			if len(pending) > 0 && (resultsStarted || !isResponsesAssistantMessage(item)) {
				return errors.New("function call results must finish before the next message")
			}
		}
	}
	if len(pending) > 0 {
		return errors.New("function_call history requires a result for each call")
	}
	return nil
}

func isResponsesAssistantMessage(item ResponseInputItem) bool {
	return item.Role == ir.RoleAssistant && (item.Type == "" || item.Type == ResponseInputItemTypeMessage)
}

func appendResponsesNonCall(messages []ir.Message, item ResponseInputItem) ([]ir.Message, error) {
	switch item.Type {
	case ResponseItemTypeFunctionCallOutput:
		if strings.TrimSpace(item.CallID) == "" || item.Output == nil {
			return nil, errors.New("function_call_output requires call_id and a string output")
		}
		return append(messages, ir.Message{
			Role: ir.RoleTool, Content: []ir.ContentPart{{Type: ir.ContentTypeText, Text: *item.Output}},
			Extra: map[string]json.RawMessage{"tool_call_id": rawJSON(item.CallID)},
		}), nil
	case "", ResponseInputItemTypeMessage:
		return appendResponsesMessage(messages, item)
	default:
		return nil, fmt.Errorf("unsupported type %q", item.Type)
	}
}

func appendResponsesMessage(messages []ir.Message, item ResponseInputItem) ([]ir.Message, error) {
	switch item.Role {
	case ir.RoleAssistant, ir.RoleUser, ir.RoleSystem, ResponseRoleDeveloper:
	default:
		return nil, errors.New("message role must be user, assistant, system or developer")
	}
	content, err := item.Content.ToIRContentParts()
	if err != nil {
		return nil, err
	}
	return append(messages, ir.Message{Role: item.Role, Content: content}), nil
}

func appendResponsesCall(calls []ChatFunctionCall, item ResponseInputItem) ([]ChatFunctionCall, error) {
	if strings.TrimSpace(item.CallID) == "" || strings.TrimSpace(item.Name) == "" || item.Arguments == nil {
		return nil, errors.New("function_call requires call_id, name and a string arguments field")
	}
	return append(calls, ChatFunctionCall{ID: item.CallID, Type: functionToolType,
		Function: ChatFunctionArgs{Name: item.Name, Arguments: *item.Arguments}}), nil
}

func chatCalls(raw json.RawMessage) ([]ChatFunctionCall, error) {
	var calls []ChatFunctionCall
	if len(raw) != 0 && json.Unmarshal(raw, &calls) != nil {
		return nil, errors.New("invalid upstream tool_calls")
	}
	return calls, nil
}

func functionOutputItem(responseID string, index int, call ChatFunctionCall, status string) ResponseOutputItem {
	return ResponseOutputItem{
		ID: fmt.Sprintf("fc_%s_%d", responseID, index), Type: ResponseItemTypeFunctionCall,
		Status: status, CallID: call.ID, Name: call.Function.Name, Arguments: &call.Function.Arguments,
	}
}

func responseOutputItems(resp ir.Response) ([]ResponseOutputItem, error) {
	calls, err := chatCalls(resp.Message.Extra["tool_calls"])
	if err != nil {
		return nil, err
	}
	if resp.FinishReason == "function_call" || nonNullJSON(resp.Message.Extra["function_call"]) {
		return nil, errors.New("missing or unsupported upstream function calls")
	}
	if err := validateCallFinish(len(calls), resp.FinishReason); err != nil {
		return nil, err
	}
	var items []ResponseOutputItem
	if len(calls) == 0 || !resp.Message.ContentNull && !emptyResponseText(resp.Message.Content) {
		message := responseOutputItemFromIR(resp.Message, resp.FinishReason)
		message.ID = "msg_" + resp.ID
		items = append(items, message)
	}
	status := responseStatusForFinishReason(resp.FinishReason)
	var budget ToolCallBudget
	for _, call := range calls {
		if !completeCallIdentity(call) {
			return nil, errors.New("invalid upstream function call identity")
		}
		if err := budget.Open(call.ID); err != nil {
			return nil, err
		}
		if err := budget.AddArguments(call.Function.Arguments); err != nil {
			return nil, err
		}
		if status == ResponseStatusCompleted && !validCallArguments(call.Function.Arguments) {
			return nil, errors.New("upstream function call has incomplete or invalid arguments")
		}
		items = append(items, functionOutputItem(resp.ID, len(items), call, status))
	}
	return items, nil
}

func emptyResponseText(parts []ir.ContentPart) bool {
	for _, part := range parts {
		if part.Type == ir.ContentTypeText && part.Text != "" {
			return false
		}
	}
	return true
}

func nonNullJSON(raw json.RawMessage) bool {
	trimmed := strings.TrimSpace(string(raw))
	return trimmed != "" && trimmed != "null"
}

func validCallArguments(arguments string) bool {
	trimmed := strings.TrimSpace(arguments)
	return strings.HasPrefix(trimmed, "{") && json.Valid([]byte(trimmed))
}

func completeCallIdentity(call ChatFunctionCall) bool {
	return call.Type == functionToolType && strings.TrimSpace(call.ID) != "" && strings.TrimSpace(call.Function.Name) != ""
}

// The Responses endpoint is a stateless edge over the Chat provider path.
// Translate known incompatible shapes and reject ones that cannot be mapped.
func responsesChatOptions(fields map[string]json.RawMessage) (map[string]json.RawMessage, error) {
	out := cloneRawMap(fields)
	for _, key := range []string{"previous_response_id", "conversation", "background", "include", "reasoning_effort", "functions", "function_call"} {
		if _, present := out[key]; present {
			return nil, fmt.Errorf("responses parameter %s is not supported", key)
		}
	}
	// Keep explicit store=false for Chat upstreams; local history is stateless.
	if raw, ok := out["store"]; ok && strings.TrimSpace(string(raw)) != "false" {
		return nil, errors.New("responses storage is not supported; use store=false and replay the input items")
	}
	if err := translateResponsesTools(out); err != nil {
		return nil, err
	}
	if reasoning, ok := out["reasoning"]; ok {
		var fields map[string]json.RawMessage
		if json.Unmarshal(reasoning, &fields) != nil || len(fields) != 1 || fields["effort"] == nil {
			return nil, errors.New("responses reasoning supports only effort")
		}
		var effort ir.ReasoningEffort
		if err := json.Unmarshal(fields["effort"], &effort); err != nil {
			return nil, err
		}
		out["reasoning_effort"] = fields["effort"]
		delete(out, "reasoning")
	}
	return out, nil
}

func translateResponsesTools(out map[string]json.RawMessage) error {
	if raw, ok := out["tools"]; ok {
		var tools []map[string]json.RawMessage
		if json.Unmarshal(raw, &tools) != nil || tools == nil {
			return errors.New("responses tools must be an array of function definitions")
		}
		wrapped := make([]json.RawMessage, 0, len(tools))
		for _, tool := range tools {
			fn, err := wrapResponsesFunction(tool)
			if err != nil {
				return err
			}
			wrapped = append(wrapped, fn)
		}
		out["tools"] = rawJSON(wrapped)
	}
	if raw, ok := out["tool_choice"]; ok {
		var choice string
		if json.Unmarshal(raw, &choice) == nil {
			if choice != "auto" && choice != "required" && choice != "none" {
				return errors.New("responses tool_choice must be auto, required, none, or a named function")
			}
		} else {
			var fn map[string]json.RawMessage
			if json.Unmarshal(raw, &fn) != nil || len(fn) != 2 {
				return errors.New("responses tool_choice only supports a named function object")
			}
			wrapped, err := wrapResponsesFunction(fn)
			if err != nil {
				return err
			}
			out["tool_choice"] = wrapped
		}
	}
	if raw, ok := out["parallel_tool_calls"]; ok {
		var value *bool
		if json.Unmarshal(raw, &value) != nil || value == nil {
			return errors.New("responses parallel_tool_calls must be a boolean")
		}
	}
	return nil
}

func wrapResponsesFunction(fn map[string]json.RawMessage) (json.RawMessage, error) {
	var name, typ string
	if json.Unmarshal(fn["type"], &typ) != nil || typ != functionToolType || json.Unmarshal(fn["name"], &name) != nil || strings.TrimSpace(name) == "" {
		return nil, errors.New("responses supports only named function tools")
	}
	delete(fn, "type")
	return rawJSON(map[string]json.RawMessage{"type": rawJSON(typ), "function": rawJSON(fn)}), nil
}

// Only used for strings, structs, and raw values already decoded as JSON.
func rawJSON(value any) json.RawMessage {
	encoded, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return encoded
}
