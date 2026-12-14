package provider

import (
	"encoding/json"

	"battle-proxy-akira/internal/config"
	"battle-proxy-akira/internal/ir"
	openaiapi "battle-proxy-akira/internal/openai"
)

// applyReasoning modifies only the attempt-local copy made by ChatCompletionRequestFromIR.
// Explicit formats own the thinking controls; opaque vendor switches could override
// the selected level, including an explicit request to disable reasoning.
func (p *OpenAICompatibleProvider) applyReasoning(req *openaiapi.ChatCompletionRequest) error {
	rejected := &Error{Code: ErrorInvalidRequest, Provider: p.name, ReasoningRejected: true}
	if p.reasoningFormat != "" {
		for _, key := range []string{"reasoning", "thinking", "include_reasoning"} {
			if _, present := req.Extra[key]; present {
				return rejected
			}
		}
	}
	effort, err := ir.ResolveReasoningEffort(req.Extra, p.models[req.Model].ReasoningEffort)
	if err != nil {
		return rejected
	}
	if effort == "" {
		return nil
	}
	if !p.reasoningFormat.SupportsEffort(effort) {
		return rejected
	}
	if req.Extra == nil {
		req.Extra = make(map[string]json.RawMessage)
	}
	delete(req.Extra, "reasoning_effort")
	switch {
	case p.reasoningFormat == config.ReasoningOpenRouter:
		req.Extra["reasoning"], _ = json.Marshal(map[string]ir.ReasoningEffort{"effort": effort})
	case p.reasoningFormat == config.ReasoningDeepSeek && effort == "none":
		req.Extra["thinking"] = json.RawMessage(`{"type":"disabled"}`)
	default:
		// DeepSeek low/high already enable thinking. A separate switch takes precedence.
		req.Extra["reasoning_effort"], _ = json.Marshal(effort)
	}
	return nil
}
