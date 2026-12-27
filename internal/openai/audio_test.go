package openai

import (
	"encoding/base64"
	"encoding/json"
	"testing"
)

func TestRejectInvalidAudio(t *testing.T) {
	wav := "data:audio/wav;base64," + base64.StdEncoding.EncodeToString([]byte("RIFF&\x00\x00\x00WAVEfmt \x10\x00\x00\x00\x01\x00\x01\x00\x40\x1f\x00\x00\x80\x3e\x00\x00\x02\x00\x10\x00data\x02\x00\x00\x00\x10\x01"))
	if !validWAV(wav) {
		t.Fatal("invalid fixture")
	}
	for _, change := range []func(map[string]any, map[string]any, map[string]any){
		func(req, msg, sound map[string]any) { sound["audio_url"] = "https://example.invalid/audio.wav" },
		func(req, msg, sound map[string]any) { sound["audio_url"] = wav + "\n" },
		func(req, msg, sound map[string]any) { sound["audio_url"] = "data:audio/wav;base64,QQ==" },
		func(req, msg, sound map[string]any) { sound["file_id"] = "file-1" },
		func(req, msg, sound map[string]any) { msg["role"] = "assistant" },
		func(req, msg, sound map[string]any) { msg["content"] = []any{sound, sound} },
		func(req, msg, sound map[string]any) { req["input"] = []any{msg, msg} },
		func(req, msg, sound map[string]any) { req["max_output_tokens"] = 1025 },
		func(req, msg, sound map[string]any) { req["max_output_tokens"] = 0 },
	} {
		sound := map[string]any{"type": "input_audio", "audio_url": wav}
		msg := map[string]any{"role": "user", "content": []any{map[string]any{"type": "input_text", "text": "test"}, sound}}
		req := map[string]any{"input": []any{msg}, "model": "codex:gpt-6.3-astra", "max_output_tokens": 512}
		change(req, msg, sound)
		raw, _ := json.Marshal(req)
		parsed, err := ParseResponseRequest(raw)
		if err == nil {
			if _, err = parsed.ToIR(); err == nil {
				t.Error("accepted invalid audio")
			}
		}
	}
}
