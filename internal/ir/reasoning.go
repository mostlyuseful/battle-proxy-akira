package ir

import (
	"encoding/json"
	"errors"
)

// ReasoningEffort distinguishes omission (zero value) from explicit "none".
type ReasoningEffort string

func (e ReasoningEffort) Valid() bool {
	switch e {
	case "none", "minimal", "low", "medium", "high", "xhigh":
		return true
	}
	return false
}

// ResolveReasoningEffort reads the normalized Chat option without mutating
// shared request fields. Each fallback attempt supplies its own model default.
func ResolveReasoningEffort(extra map[string]json.RawMessage, fallback ReasoningEffort) (ReasoningEffort, error) {
	raw, ok := extra["reasoning_effort"]
	if !ok {
		return fallback, nil
	}
	var effort ReasoningEffort
	if err := json.Unmarshal(raw, &effort); err != nil {
		return "", err
	}
	return effort, nil
}

// UnmarshalJSON rejects explicit null and empty strings, not just unknown levels.
func (e *ReasoningEffort) UnmarshalJSON(data []byte) error {
	var value string
	if json.Unmarshal(data, &value) != nil || !ReasoningEffort(value).Valid() {
		return errors.New("reasoning_effort must be none, minimal, low, medium, high or xhigh")
	}
	*e = ReasoningEffort(value)
	return nil
}
