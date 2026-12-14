package openai

import (
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
)

type responsesCallStream struct {
	call        ChatFunctionCall
	outputIndex int
	arguments   strings.Builder
}

type responseFunctionArgsDelta struct {
	Type        string `json:"type"`
	ItemID      string `json:"item_id"`
	OutputIndex int    `json:"output_index"`
	Delta       string `json:"delta"`
}

type responseFunctionArgsDone struct {
	Type        string `json:"type"`
	ItemID      string `json:"item_id"`
	OutputIndex int    `json:"output_index"`
	Name        string `json:"name"`
	Arguments   string `json:"arguments"`
}

func (t *ResponsesStreamTranslator) translateCall(w io.Writer, delta ChatFunctionDelta) error {
	if delta.Index == nil || *delta.Index < 0 {
		return errors.New("upstream function-call delta is missing its index")
	}
	index := *delta.Index
	state := t.calls[index]
	if state == nil {
		var err error
		state, err = t.openCall(w, index, delta.ChatFunctionCall)
		if err != nil {
			return err
		}
	} else if err := checkCallIdentity(state.call, delta.ChatFunctionCall); err != nil {
		return err
	}
	fragment := delta.Function.Arguments
	if fragment == "" {
		return nil
	}
	state.arguments.WriteString(fragment)
	item := t.output[state.outputIndex]
	return t.writeEvent(w, EventResponseFunctionArgsDelta, responseFunctionArgsDelta{
		Type: EventResponseFunctionArgsDelta, ItemID: item.ID, OutputIndex: state.outputIndex, Delta: fragment,
	})
}

func (t *ResponsesStreamTranslator) openCall(w io.Writer, index int, call ChatFunctionCall) (*responsesCallStream, error) {
	if !completeCallIdentity(call) {
		return nil, errors.New("upstream function-call delta lacks a supported identity")
	}
	for _, existing := range t.calls {
		if existing.call.ID == call.ID {
			return nil, errors.New("duplicate upstream function call ID")
		}
	}
	call.Function.Arguments = ""
	state := &responsesCallStream{call: call, outputIndex: len(t.output)}
	if t.calls == nil {
		t.calls = make(map[int]*responsesCallStream)
	}
	t.calls[index] = state
	item := functionOutputItem(t.responseID, state.outputIndex, call, ResponseStatusInProgress)
	t.output = append(t.output, item)
	return state, t.writeItem(w, EventResponseOutputItemAdded, state.outputIndex, item)
}

func checkCallIdentity(first, next ChatFunctionCall) error {
	if next.ID != "" && next.ID != first.ID || next.Type != "" && next.Type != first.Type || next.Function.Name != "" && next.Function.Name != first.Function.Name {
		return errors.New("upstream function-call identity changed within one index")
	}
	return nil
}

func (t *ResponsesStreamTranslator) finishCalls(w io.Writer, status string) error {
	if len(t.calls) == 0 {
		if t.finishReason == "tool_calls" {
			return fmt.Errorf("upstream finished with tool_calls but sent none")
		}
		return nil
	}
	if status == ResponseStatusCompleted && t.finishReason != "tool_calls" {
		return errors.New("upstream function-call stream is missing a tool_calls finish reason")
	}
	// Use first-seen output order, independent of upstream call indexes.
	states := make([]*responsesCallStream, 0, len(t.calls))
	for _, state := range t.calls {
		states = append(states, state)
	}
	sort.Slice(states, func(i, j int) bool { return states[i].outputIndex < states[j].outputIndex })
	if status == ResponseStatusCompleted {
		for _, state := range states {
			if !validCallArguments(state.arguments.String()) {
				return errors.New("upstream function call has incomplete or invalid arguments")
			}
		}
	}
	for _, state := range states {
		if err := t.finishCall(w, state, status); err != nil {
			return err
		}
	}
	return nil
}

func (t *ResponsesStreamTranslator) finishCall(w io.Writer, state *responsesCallStream, status string) error {
	call := state.call
	call.Function.Arguments = state.arguments.String()
	item := functionOutputItem(t.responseID, state.outputIndex, call, status)
	t.output[state.outputIndex] = item
	if status == ResponseStatusCompleted {
		if err := t.writeEvent(w, EventResponseFunctionArgsDone, responseFunctionArgsDone{
			Type: EventResponseFunctionArgsDone, ItemID: item.ID, OutputIndex: state.outputIndex,
			Name: call.Function.Name, Arguments: call.Function.Arguments,
		}); err != nil {
			return err
		}
	}
	return t.writeItem(w, EventResponseOutputItemDone, state.outputIndex, item)
}
