package openai

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"battle-proxy-akira/internal/ir"
	"battle-proxy-akira/internal/sse"
)

// Responses streaming event types supported by the text/function translator.
const (
	EventResponseCreated           = "response.created"
	EventResponseInProgress        = "response.in_progress"
	EventResponseOutputItemAdded   = "response.output_item.added"
	EventResponseContentPartAdded  = "response.content_part.added"
	EventResponseOutputTextDelta   = "response.output_text.delta"
	EventResponseOutputTextDone    = "response.output_text.done"
	EventResponseContentPartDone   = "response.content_part.done"
	EventResponseOutputItemDone    = "response.output_item.done"
	EventResponseCompleted         = "response.completed"
	EventResponseIncomplete        = "response.incomplete"
	EventResponseFunctionArgsDelta = "response.function_call_arguments.delta"
	EventResponseFunctionArgsDone  = "response.function_call_arguments.done"
	EventResponseFailed            = "response.failed"
	EventResponseError             = "error"
)

// ChatCompletionChunk is the OpenAI-compatible streaming chunk shape emitted by
// upstream providers. It is used to extract text deltas and finish reasons when
// translating a Chat Completions stream into Responses SSE events.
type ChatCompletionChunk struct {
	ID      string                      `json:"id,omitempty"`
	Object  string                      `json:"object,omitempty"`
	Created int64                       `json:"created,omitempty"`
	Model   string                      `json:"model,omitempty"`
	Choices []ChatCompletionChunkChoice `json:"choices,omitempty"`
	Usage   *ChatCompletionUsage        `json:"usage,omitempty"`
	Error   json.RawMessage             `json:"error,omitempty"`
}

// ChatCompletionChunkChoice is one choice in a streaming chunk.
type ChatCompletionChunkChoice struct {
	Index        int                      `json:"index"`
	Delta        ChatCompletionChunkDelta `json:"delta"`
	FinishReason *string                  `json:"finish_reason"`
}

// ChatCompletionChunkDelta is the incremental delta within a streaming chunk.
type ChatCompletionChunkDelta struct {
	Role         string              `json:"role,omitempty"`
	Content      string              `json:"content,omitempty"`
	ToolCalls    []ChatFunctionDelta `json:"tool_calls,omitempty"`
	FunctionCall json.RawMessage     `json:"function_call,omitempty"`
}

// ChatFunctionDelta adds the per-choice tool index to a Chat function fragment.
type ChatFunctionDelta struct {
	Index *int `json:"index"`
	ChatFunctionCall
}

// ParseChatCompletionChunk decodes an upstream Chat Completions streaming chunk.
func ParseChatCompletionChunk(data []byte) (ChatCompletionChunk, error) {
	var chunk ChatCompletionChunk
	if err := json.Unmarshal(data, &chunk); err != nil {
		return ChatCompletionChunk{}, err
	}
	return chunk, nil
}

// responsesContentPart is the output_text content part shape used in streaming events.
type responsesContentPart struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// responsesStreamItem is the message item shape used in streaming output_item events.
type responsesStreamItem struct {
	ID      string                 `json:"id"`
	Type    string                 `json:"type"`
	Role    string                 `json:"role"`
	Status  string                 `json:"status"`
	Content []responsesContentPart `json:"content"`
}

type responseCreatedEvent struct {
	Type     string   `json:"type"`
	Response Response `json:"response"`
}

type responseOutputItemEvent struct {
	Type        string `json:"type"`
	OutputIndex int    `json:"output_index"`
	Item        any    `json:"item"`
}

type responseContentPartAddedEvent struct {
	Type         string               `json:"type"`
	ItemID       string               `json:"item_id"`
	OutputIndex  int                  `json:"output_index"`
	ContentIndex int                  `json:"content_index"`
	Part         responsesContentPart `json:"part"`
}

type responseOutputTextDeltaEvent struct {
	Type         string `json:"type"`
	ItemID       string `json:"item_id"`
	OutputIndex  int    `json:"output_index"`
	ContentIndex int    `json:"content_index"`
	Delta        string `json:"delta"`
}

type responseOutputTextDoneEvent struct {
	Type         string `json:"type"`
	ItemID       string `json:"item_id"`
	OutputIndex  int    `json:"output_index"`
	ContentIndex int    `json:"content_index"`
	Text         string `json:"text"`
}

type responseContentPartDoneEvent struct {
	Type         string               `json:"type"`
	ItemID       string               `json:"item_id"`
	OutputIndex  int                  `json:"output_index"`
	ContentIndex int                  `json:"content_index"`
	Part         responsesContentPart `json:"part"`
}

type responseCompletedEvent struct {
	Type     string   `json:"type"`
	Response Response `json:"response"`
}

type responseErrorEvent struct {
	Type    string `json:"type"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// ResponsesStreamTranslator translates provider-neutral ir.Events (which carry
// raw Chat Completions streaming chunks) into OpenAI Responses API SSE events.
type ResponsesStreamTranslator struct {
	responseID    string
	itemID        string
	model         string
	createdAtUnix int64
	fullText      strings.Builder
	finishReason  string
	usage         *ResponseUsage
	opened        bool
	sequence      int
	output        []ResponseOutputItem
	textIndex     *int
	budget        ToolCallBudget
	calls         map[int]*responsesCallStream // indexed by upstream Chat call index
}

// NewResponsesStreamTranslator creates a translator for one streaming response.
// responseID and itemID are used as stable identifiers in the emitted events.
// model is the client-requested model name returned in response metadata.
func NewResponsesStreamTranslator(responseID, itemID, model string, createdAtUnix int64) *ResponsesStreamTranslator {
	return &ResponsesStreamTranslator{
		responseID:    responseID,
		itemID:        itemID,
		model:         model,
		createdAtUnix: createdAtUnix,
	}
}

// WriteOpening emits response.created once. Items open on their first delta.
func (t *ResponsesStreamTranslator) WriteOpening(w io.Writer) error {
	if t.opened {
		return nil
	}
	t.opened = true

	created := Response{
		ID:        t.responseID,
		Object:    ResponseObject,
		CreatedAt: t.createdAtUnix,
		Model:     t.model,
		Status:    ResponseStatusInProgress,
		Output:    []ResponseOutputItem{},
	}
	return t.writeEvent(w, EventResponseCreated, responseCreatedEvent{Type: EventResponseCreated, Response: created})
}

func (t *ResponsesStreamTranslator) openText(w io.Writer) error {
	if t.textIndex != nil {
		return nil
	}
	index := len(t.output)
	t.textIndex = &index
	t.output = append(t.output, ResponseOutputItem{})
	item := responsesStreamItem{
		ID:      t.itemID,
		Type:    ResponseItemTypeMessage,
		Role:    ir.RoleAssistant,
		Status:  ResponseStatusInProgress,
		Content: []responsesContentPart{},
	}
	if err := t.writeItem(w, EventResponseOutputItemAdded, index, item); err != nil {
		return err
	}

	part := responsesContentPart{Type: ResponseContentTypeOutputText, Text: ""}
	return t.writeEvent(w, EventResponseContentPartAdded, responseContentPartAddedEvent{
		Type:         EventResponseContentPartAdded,
		ItemID:       t.itemID,
		OutputIndex:  index,
		ContentIndex: 0,
		Part:         part,
	})
}

// Translate consumes one provider event and emits text or function-call deltas.
func (t *ResponsesStreamTranslator) Translate(w io.Writer, event ir.Event) error {
	if event.Type == ir.EventTypeDone {
		return nil
	}
	if event.Type == ir.EventTypeError || event.Error != nil {
		return nil
	}

	// Provider events carry raw Chat Completions chunk JSON in Text/Raw.
	data := event.Raw
	if len(data) == 0 {
		data = json.RawMessage(event.Text)
	}
	if len(data) == 0 {
		return nil
	}

	chunk, err := ParseChatCompletionChunk(data)
	if err != nil {
		// Preserve plain-text tolerance, but never silently lose tool bytes.
		if len(t.calls) > 0 || strings.Contains(string(data), `"tool_calls"`) || strings.Contains(string(data), `"function_call"`) {
			return fmt.Errorf("invalid tool-bearing upstream stream chunk")
		}
		return nil
	}
	if nonNullJSON(chunk.Error) {
		return fmt.Errorf("upstream Chat stream returned an error")
	}
	if chunk.Usage != nil {
		t.usage = &ResponseUsage{
			InputTokens:  chunk.Usage.PromptTokens,
			OutputTokens: chunk.Usage.CompletionTokens,
			TotalTokens:  chunk.Usage.TotalTokens,
		}
	}
	for _, choice := range chunk.Choices {
		if choice.Index == 0 {
			return t.translateChoice(w, choice)
		}
	}
	return nil
}

func (t *ResponsesStreamTranslator) translateChoice(w io.Writer, choice ChatCompletionChunkChoice) error {
	if t.finishReason != "" && (len(choice.Delta.ToolCalls) != 0 || choice.FinishReason != nil && *choice.FinishReason != "" && *choice.FinishReason != t.finishReason) {
		return fmt.Errorf("inconsistent upstream data after finish reason")
	}
	if choice.FinishReason != nil && *choice.FinishReason != "" {
		t.finishReason = *choice.FinishReason
	}
	if nonNullJSON(choice.Delta.FunctionCall) || t.finishReason == "function_call" {
		return fmt.Errorf("legacy Chat function_call is not supported on Responses")
	}
	if text := choice.Delta.Content; text != "" {
		if err := t.openText(w); err != nil {
			return err
		}
		t.fullText.WriteString(text)
		if err := t.writeEvent(w, EventResponseOutputTextDelta, responseOutputTextDeltaEvent{
			Type: EventResponseOutputTextDelta, ItemID: t.itemID, OutputIndex: *t.textIndex, Delta: text,
		}); err != nil {
			return err
		}
	}
	for _, call := range choice.Delta.ToolCalls {
		if err := t.translateCall(w, call); err != nil {
			return err
		}
	}
	return nil
}

// FullText returns the accumulated output text so far.
func (t *ResponsesStreamTranslator) FullText() string {
	return t.fullText.String()
}

// WriteClosing finalizes all opened items and emits the terminal response.
func (t *ResponsesStreamTranslator) WriteClosing(w io.Writer) error {
	status := responseStatusForFinishReason(t.finishReason)
	if err := t.finishCalls(w, status); err != nil {
		return err
	}
	if len(t.output) == 0 {
		// Preserve the existing empty-text lifecycle for an empty, non-tool stream.
		if err := t.openText(w); err != nil {
			return err
		}
	}
	if t.textIndex != nil {
		if err := t.finishText(w, status); err != nil {
			return err
		}
	}
	result := Response{
		ID: t.responseID, Object: ResponseObject, CreatedAt: t.createdAtUnix,
		Model: t.model, Status: status, Output: t.output, Usage: t.usage,
	}
	kind := EventResponseCompleted
	if status == ResponseStatusIncomplete {
		kind = EventResponseIncomplete
	}
	return t.writeEvent(w, kind, responseCompletedEvent{Type: kind, Response: result})
}

func (t *ResponsesStreamTranslator) finishText(w io.Writer, status string) error {
	text, index := t.fullText.String(), *t.textIndex
	if err := t.writeEvent(w, EventResponseOutputTextDone, responseOutputTextDoneEvent{
		Type: EventResponseOutputTextDone, ItemID: t.itemID, OutputIndex: index, Text: text,
	}); err != nil {
		return err
	}
	part := responsesContentPart{Type: ResponseContentTypeOutputText, Text: text}
	if err := t.writeEvent(w, EventResponseContentPartDone, responseContentPartDoneEvent{
		Type: EventResponseContentPartDone, ItemID: t.itemID, OutputIndex: index, Part: part,
	}); err != nil {
		return err
	}
	item := ResponseOutputItem{ID: t.itemID, Type: ResponseItemTypeMessage, Role: ir.RoleAssistant,
		Status: status, Content: []ResponseOutputContent{{Type: ResponseContentTypeOutputText, Text: text}}}
	t.output[index] = item
	return t.writeItem(w, EventResponseOutputItemDone, index, item)
}

// WriteError emits an error SSE event for a mid-stream failure.
func (t *ResponsesStreamTranslator) WriteError(w io.Writer, code, message string) error {
	return t.writeEvent(w, EventResponseError, responseErrorEvent{
		Type:    EventResponseError,
		Code:    code,
		Message: message,
	})
}

func (t *ResponsesStreamTranslator) writeItem(w io.Writer, kind string, index int, item any) error {
	return t.writeEvent(w, kind, responseOutputItemEvent{Type: kind, OutputIndex: index, Item: item})
}

func (t *ResponsesStreamTranslator) writeEvent(w io.Writer, eventType string, payload any) error {
	encoded, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("encode %s event: %w", eventType, err)
	}
	// All payloads above are structs, encoded as non-empty JSON objects.
	wire := fmt.Sprintf(`{"sequence_number":%d,%s`, t.sequence, encoded[1:])
	t.sequence++
	return sse.WriteTypedEvent(w, eventType, wire)
}
