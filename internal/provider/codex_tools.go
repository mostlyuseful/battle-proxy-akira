package provider

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"battle-proxy-akira/internal/ir"
	openaiapi "battle-proxy-akira/internal/openai"
)

func codexFunctionOptions(extra map[string]json.RawMessage) (codexRequest, error) {
	var req codexRequest
	for _, key := range []string{"functions", "function_call", "reasoning", "previous_response_id", "conversation"} {
		if _, ok := extra[key]; ok {
			return req, fmt.Errorf("codex_responses does not support %s", key)
		}
	}
	if raw, ok := extra["tools"]; ok {
		var tools []json.RawMessage
		if json.Unmarshal(raw, &tools) != nil || tools == nil {
			return req, errors.New("tools must be a function array")
		}
		for i, tool := range tools {
			flattened, err := flattenCodexTool(tool)
			if err != nil {
				return req, err
			}
			tools[i] = flattened
		}
		req.Tools, _ = json.Marshal(tools)
	}
	if raw, ok := extra["tool_choice"]; ok {
		var choice string
		if json.Unmarshal(raw, &choice) == nil {
			switch choice {
			case "auto", "required", "none":
				req.ToolChoice = raw
			default:
				return req, errors.New("unsupported function tool_choice")
			}
		} else {
			var err error
			req.ToolChoice, err = flattenCodexTool(raw)
			if err != nil {
				return req, err
			}
		}
	}
	if raw, ok := extra["parallel_tool_calls"]; ok {
		var parallel *bool
		if json.Unmarshal(raw, &parallel) != nil || parallel == nil {
			return req, errors.New("parallel_tool_calls must be a boolean")
		}
		req.Parallel = raw
	}
	return req, nil
}

func flattenCodexTool(raw json.RawMessage) (json.RawMessage, error) {
	var tool struct {
		Type     string                     `json:"type"`
		Function map[string]json.RawMessage `json:"function"`
	}
	var name string
	if json.Unmarshal(raw, &tool) != nil || tool.Type != "function" || json.Unmarshal(tool.Function["name"], &name) != nil || strings.TrimSpace(name) == "" {
		return nil, errors.New("only named function tools are supported")
	}
	tool.Function["type"] = json.RawMessage(`"function"`)
	return json.Marshal(tool.Function)
}

type codexToolResult struct {
	Type   string `json:"type"`
	CallID string `json:"call_id"`
	Output string `json:"output"`
}

func appendCodexInput(input []any, message ir.Message) ([]any, error) {
	if raw := message.Extra["function_call"]; len(raw) != 0 && strings.TrimSpace(string(raw)) != "null" {
		return nil, errors.New("legacy function_call is not supported")
	}
	if message.Role == ir.RoleTool {
		var id string
		if json.Unmarshal(message.Extra["tool_call_id"], &id) != nil || strings.TrimSpace(id) == "" {
			return nil, errors.New("tool result requires a tool_call_id")
		}
		var text strings.Builder
		for _, part := range message.Content {
			if part.Type != ir.ContentTypeText {
				return nil, errors.New("only text tool results are supported")
			}
			text.WriteString(part.Text)
		}
		return append(input, codexToolResult{Type: openaiapi.ResponseItemTypeFunctionCallOutput, CallID: id, Output: text.String()}), nil
	}
	parts, err := codexMessageParts(message)
	if err != nil {
		return nil, err
	}
	var calls []openaiapi.ChatFunctionCall
	if raw := message.Extra["tool_calls"]; len(raw) != 0 && json.Unmarshal(raw, &calls) != nil {
		return nil, errors.New("invalid tool_calls")
	}
	if len(calls) != 0 && message.Role != ir.RoleAssistant {
		return nil, errors.New("tool_calls require assistant role")
	}
	if len(calls) == 0 || len(parts) > 0 {
		input = append(input, codexInputMessage{Type: "message", Role: message.Role, Content: parts})
	}
	for _, call := range calls {
		if call.Type != "function" || !validCodexCall(call.ID, call.Function.Name, call.Function.Arguments) {
			return nil, errors.New("invalid function call in history")
		}
		args := call.Function.Arguments
		input = append(input, openaiapi.ResponseOutputItem{Type: openaiapi.ResponseItemTypeFunctionCall, CallID: call.ID, Name: call.Function.Name, Arguments: &args})
	}
	return input, nil
}

func validCodexCall(id, name, args string) bool {
	return strings.TrimSpace(id) != "" && strings.TrimSpace(name) != "" && strings.HasPrefix(strings.TrimSpace(args), "{") && json.Valid([]byte(args))
}

func codexMessageParts(message ir.Message) ([]codexContentPart, error) {
	if message.Role != ir.RoleUser && message.Role != ir.RoleAssistant {
		return nil, errors.New("unsupported message role")
	}
	parts := make([]codexContentPart, 0, len(message.Content))
	for _, part := range message.Content {
		switch part.Type {
		case ir.ContentTypeText:
			if part.Text != "" {
				typ := openaiapi.ResponseInputContentTypeText
				if message.Role == ir.RoleAssistant {
					typ = openaiapi.ResponseContentTypeOutputText
				}
				parts = append(parts, codexContentPart{Type: typ, Text: part.Text})
			}
		case ir.ContentTypeInputAudio:
			if message.Role != ir.RoleUser || part.AudioURL == "" {
				return nil, errors.New("invalid audio input")
			}
			parts = append(parts, codexContentPart{Type: openaiapi.ResponseInputContentTypeAudio, AudioURL: part.AudioURL})
		case ir.ContentTypeImageURL, ir.ContentTypeInputImage:
			if message.Role != ir.RoleUser || part.ImageURL == "" {
				return nil, errors.New("image inputs require a user message and image URL")
			}
			parts = append(parts, codexContentPart{Type: openaiapi.ResponseInputContentTypeImage, ImageURL: part.ImageURL, Detail: part.Detail})
		default:
			return nil, errors.New("unsupported message content")
		}
	}
	return parts, nil
}
