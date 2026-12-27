package openai

import (
	"encoding/base64"
	"encoding/binary"
	"errors"
	"strings"

	"battle-proxy-akira/internal/ir"
)

// Keep the one-shot contract narrow. File IDs, remote URLs, raw PCM, history
// and tools need different disclosure, validation and routing decisions.
func (r ResponseRequest) validateAudio() error {
	for _, item := range r.Input.Items {
		for _, part := range item.Content.Parts {
			if part.Type == ResponseInputContentTypeAudio {
				return r.validateAudioMessage(item, part.AudioURL)
			}
		}
	}
	return nil
}

func (r ResponseRequest) validateAudioMessage(item ResponseInputItem, url string) error {
	if len(r.Input.Items) != 1 || item.Role != ir.RoleUser || (item.Type != "" && item.Type != ResponseInputItemTypeMessage) || len(item.Content.Parts) != 2 {
		return errors.New("audio requires one user message with one WAV and one prompt")
	}
	text := item.Content.Parts[0]
	if text.Type == ResponseInputContentTypeAudio {
		text = item.Content.Parts[1]
	}
	if text.Type != ResponseInputContentTypeText || strings.TrimSpace(text.Text) == "" {
		return errors.New("audio requires a nonempty input_text prompt")
	}
	for key := range r.Extra {
		if key != "store" && key != "reasoning" {
			return errors.New("unsupported option for stateless audio")
		}
	}
	if r.MaxOutputTokens == nil || *r.MaxOutputTokens < 1 || *r.MaxOutputTokens > 1024 {
		return errors.New("audio requires max_output_tokens between 1 and 1024")
	}
	if !validWAV(url) {
		return errors.New("expected inline PCM16 WAV, mono/stereo, 8-48 kHz, at most 60 seconds")
	}
	return nil
}

// e sends canonical 44-byte WAV headers without ancillary metadata chunks.
func validWAV(url string) bool {
	const max = 44 + 60*48000*4
	s, ok := strings.CutPrefix(url, "data:audio/wav;base64,")
	if !ok || len(s) > base64.StdEncoding.EncodedLen(max) || strings.ContainsAny(s, "\r\n") {
		return false
	}
	b, err := base64.StdEncoding.Strict().DecodeString(s)
	return err == nil && validPCM(b)
}

func validPCM(b []byte) bool {
	if len(b) <= 44 || string(b[:4]) != "RIFF" || string(b[8:16]) != "WAVEfmt " || string(b[36:40]) != "data" {
		return false
	}
	le := binary.LittleEndian
	if int(le.Uint32(b[4:])) != len(b)-8 || le.Uint32(b[16:]) != 16 || le.Uint16(b[20:]) != 1 || le.Uint16(b[34:]) != 16 {
		return false
	}
	n := len(b) - 44
	rate, frame := int(le.Uint32(b[24:])), 2*int(le.Uint16(b[22:]))
	if rate < 8000 || rate > 48000 || (frame != 2 && frame != 4) {
		return false
	}
	return int(le.Uint16(b[32:])) == frame && int(le.Uint32(b[28:])) == rate*frame && int(le.Uint32(b[40:])) == n && n%frame == 0 && n <= 60*rate*frame
}
