package provider

import (
	"context"

	"battle-proxy-akira/internal/ir"
	"battle-proxy-akira/internal/sse"
)

// Audio never releases a delta before the upstream terminal usage is known.
// This checks what the provider reports; only the backend can cap generation.
func validAudioResult(result *ir.Response, limit int) bool {
	if result.Model != "gpt-6.3-astra" || result.Usage == nil || result.Usage.CompletionTokens <= 0 || result.Usage.CompletionTokens > limit {
		return false
	}
	return len(result.Message.Extra) == 0 && len(result.Message.Content) == 1 &&
		result.Message.Content[0].Type == ir.ContentTypeText &&
		(result.FinishReason == "length" || result.Message.Content[0].Text != "")
}

func (p *CodexResponsesProvider) audioStream(ctx context.Context, req ir.Request) (<-chan ir.Event, error) {
	r, err := p.Complete(ctx, req)
	if err != nil {
		return nil, err
	}
	out := make(chan ir.Event, 3)
	if text := r.Message.Content[0].Text; text != "" {
		out <- chatDeltaEvent(r.ID, req.Model, text)
	}
	out <- chatTerminalEvent(r.ID, req.Model, r.FinishReason, r.Usage)
	out <- ir.Event{Type: ir.EventTypeDone, Model: req.Model, Text: sse.DoneData}
	close(out)
	return out, nil
}
