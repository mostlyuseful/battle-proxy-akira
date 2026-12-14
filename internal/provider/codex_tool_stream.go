package provider

import (
	"encoding/json"
	"errors"
	"strings"

	"battle-proxy-akira/internal/ir"
	openaiapi "battle-proxy-akira/internal/openai"
)

type codexStreamCall struct {
	index         int
	upstreamIndex *int
	id, name      string
	args          strings.Builder
	done          bool
}

func (s *codexStreamState) consumeCallItem(event codexEvent) error {
	item := event.Item
	if item.Type != openaiapi.ResponseItemTypeFunctionCall {
		return nil
	}
	if event.Type == openaiapi.EventResponseOutputItemAdded {
		if s.calls[item.ID] != nil {
			return errors.New("duplicate Codex function item")
		}
		_, err := s.openCall(item, event.OutputIndex)
		return err
	}
	call := s.calls[item.ID]
	if call == nil || !call.matchesIndex(event.OutputIndex) || call.id != item.CallID || call.name != item.Name || item.Arguments == nil {
		return errors.New("Codex function item identity mismatch")
	}
	return s.finishArguments(call, *item.Arguments)
}

func (s *codexStreamState) openCall(item openaiapi.ResponseOutputItem, index *int) (*codexStreamCall, error) {
	if strings.TrimSpace(item.ID) == "" || strings.TrimSpace(item.CallID) == "" || strings.TrimSpace(item.Name) == "" || s.callIDs[item.CallID] {
		return nil, errors.New("invalid or duplicate Codex function call identity")
	}
	if s.calls == nil {
		s.calls = make(map[string]*codexStreamCall)
		s.callIDs = make(map[string]bool)
	}
	c := &codexStreamCall{index: len(s.calls), upstreamIndex: index, id: item.CallID, name: item.Name}
	s.calls[item.ID], s.callIDs[item.CallID] = c, true
	if item.Arguments != nil {
		c.args.WriteString(*item.Arguments)
	}
	s.deltas = append(s.deltas, openaiapi.ChatFunctionDelta{Index: &c.index, ChatFunctionCall: openaiapi.ChatFunctionCall{
		ID: c.id, Type: "function", Function: openaiapi.ChatFunctionArgs{Name: c.name, Arguments: c.args.String()},
	}})
	return c, nil
}

func (c *codexStreamCall) matchesIndex(index *int) bool {
	return index == nil || c.upstreamIndex == nil || *index == *c.upstreamIndex
}

func (s *codexStreamState) consumeCallArguments(event codexEvent) error {
	call := s.calls[event.ItemID]
	if call == nil || !call.matchesIndex(event.OutputIndex) {
		return errors.New("Codex arguments do not identify a known function item")
	}
	if event.Type == openaiapi.EventResponseFunctionArgsDone {
		if event.Arguments == nil {
			return errors.New("Codex arguments.done has no arguments")
		}
		return s.finishArguments(call, *event.Arguments)
	}
	if call.done {
		return errors.New("Codex sent argument deltas after completion")
	}
	s.appendArgs(call, event.Delta)
	return nil
}

func (s *codexStreamState) appendArgs(call *codexStreamCall, fragment string) {
	if fragment == "" {
		return
	}
	call.args.WriteString(fragment)
	s.deltas = append(s.deltas, openaiapi.ChatFunctionDelta{Index: &call.index, ChatFunctionCall: openaiapi.ChatFunctionCall{Function: openaiapi.ChatFunctionArgs{Arguments: fragment}}})
}

func (s *codexStreamState) finishArguments(call *codexStreamCall, args string) error {
	// Repair a missing entire delta sequence from a snapshot, but do not
	// conceal a mismatch after emitting any argument bytes to the client.
	if call.args.Len() == 0 && !call.done {
		s.appendArgs(call, args)
	}
	if call.args.String() != args {
		return errors.New("Codex final function arguments disagree with streamed deltas")
	}
	call.done = true
	return nil
}

func (s *codexStreamState) complete(event codexEvent) error {
	r := event.Response
	if r.Error != nil || r.Status != "" && r.Status != openaiapi.ResponseStatusCompleted && r.Status != openaiapi.ResponseStatusIncomplete {
		return errors.New("invalid Codex terminal response")
	}
	status := r.Status
	if event.Type == openaiapi.EventResponseIncomplete {
		status = openaiapi.ResponseStatusIncomplete
	}
	if err := s.completeText(r.Output); err != nil {
		return err
	}
	calls, err := s.completeCalls(r.Output, status == openaiapi.ResponseStatusIncomplete)
	if err != nil {
		return err
	}
	message := ir.Message{Role: ir.RoleAssistant}
	if s.text.Len() > 0 || len(calls) == 0 {
		message.Content = []ir.ContentPart{{Type: ir.ContentTypeText, Text: s.text.String()}}
	} else {
		message.ContentNull = true
	}
	finish := "stop"
	if len(calls) > 0 {
		encoded, _ := json.Marshal(calls)
		message.Extra = map[string]json.RawMessage{"tool_calls": encoded}
		finish = "tool_calls"
	}
	if status == openaiapi.ResponseStatusIncomplete {
		finish = "length"
	}
	if r.ID != "" {
		s.id = r.ID
	}
	if r.Model != "" {
		s.model = r.Model
	}
	rawResponse, _ := json.Marshal(r)
	s.final = &ir.Response{ID: s.id, Model: s.model, Message: message, FinishReason: finish, RawBody: rawResponse}
	if r.Usage != nil {
		s.final.Usage = &ir.Usage{PromptTokens: r.Usage.InputTokens, CompletionTokens: r.Usage.OutputTokens, TotalTokens: r.Usage.TotalTokens}
	}
	return nil
}

func (s *codexStreamState) completeText(items []openaiapi.ResponseOutputItem) error {
	var text strings.Builder
	for _, item := range items {
		switch item.Type {
		case openaiapi.ResponseItemTypeMessage:
			for _, part := range item.Content {
				if part.Type == openaiapi.ResponseContentTypeOutputText {
					text.WriteString(part.Text)
				}
			}
		case openaiapi.ResponseItemTypeFunctionCall, "reasoning":
			// Reasoning output stays private; native function calls are handled separately.
		default:
			return errors.New("unsupported Codex terminal output item")
		}
	}
	if s.text.Len() == 0 {
		s.text.WriteString(text.String())
	} else if text.Len() > 0 && text.String() != s.text.String() {
		return errors.New("Codex final text disagrees with streamed deltas")
	}
	return nil
}

func (s *codexStreamState) completeCalls(items []openaiapi.ResponseOutputItem, incomplete bool) ([]openaiapi.ChatFunctionCall, error) {
	seen := make(map[string]bool)
	for i, item := range items {
		if item.Type != openaiapi.ResponseItemTypeFunctionCall {
			continue
		}
		if seen[item.ID] || item.Arguments == nil {
			return nil, errors.New("invalid Codex terminal function item")
		}
		seen[item.ID] = true
		call := s.calls[item.ID]
		if call == nil {
			opened, err := s.openCall(item, &i)
			if err != nil {
				return nil, err
			}
			call = opened
		}
		if !call.matchesIndex(&i) || call.id != item.CallID || call.name != item.Name {
			return nil, errors.New("Codex terminal function identity changed")
		}
		if err := s.finishArguments(call, *item.Arguments); err != nil {
			return nil, err
		}
	}
	if len(seen) != len(s.calls) {
		return nil, errors.New("Codex terminal response omitted a streamed function call")
	}
	out := make([]openaiapi.ChatFunctionCall, len(s.calls))
	for _, call := range s.calls {
		args := call.args.String()
		if !incomplete && !validCodexCall(call.id, call.name, args) {
			return nil, errors.New("invalid Codex function arguments")
		}
		out[call.index] = openaiapi.ChatFunctionCall{ID: call.id, Type: "function", Function: openaiapi.ChatFunctionArgs{Name: call.name, Arguments: args}}
	}
	return out, nil
}
