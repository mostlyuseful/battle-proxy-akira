package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"battle-proxy-akira/internal/api"
	"battle-proxy-akira/internal/auth"
	"battle-proxy-akira/internal/config"
	"battle-proxy-akira/internal/provider"
	"battle-proxy-akira/internal/router"
)

// Canonical, synthetic 8 kHz 16-bit mono WAV.
var audioURL = "data:audio/wav;base64," + base64.StdEncoding.EncodeToString([]byte("RIFF&\x00\x00\x00WAVEfmt \x10\x00\x00\x00\x01\x00\x01\x00\x40\x1f\x00\x00\x80\x3e\x00\x00\x02\x00\x10\x00data\x02\x00\x00\x00\x10\x01"))

func audioRequest(stream bool) map[string]any {
	parts := []map[string]string{{"type": "input_audio", "audio_url": audioURL}, {"type": "input_text", "text": "fixture-private-prompt"}}
	return map[string]any{"model": "codex:gpt-6.3-astra", "input": []map[string]any{{"role": "user", "content": parts}}, "store": false, "stream": stream, "max_output_tokens": 512}
}

func checkAudioPayload(t *testing.T, r *http.Request) {
	t.Helper()
	var body struct {
		Model         string
		Store, Stream *bool
		Limit         int `json:"max_output_tokens"`
		Input         []struct {
			Role    string
			Content []map[string]string
		}
	}
	if r.Method != "POST" || r.URL.Path != "/backend-api/codex/responses" || json.NewDecoder(r.Body).Decode(&body) != nil {
		t.Error("wrong wire request")
		return
	}
	if body.Model != "gpt-6.3-astra" || body.Store == nil || *body.Store || body.Stream == nil || !*body.Stream || body.Limit != 512 || len(body.Input) != 1 || body.Input[0].Role != "user" {
		t.Error("wrong route/store/stream/limit")
		return
	}
	p := body.Input[0].Content
	if len(p) != 2 || len(p[0]) != 2 || p[0]["type"] != "input_audio" || p[0]["audio_url"] != audioURL || p[1]["type"] != "input_text" || p[1]["text"] != "fixture-private-prompt" {
		t.Error("changed audio or prompt")
	}
}

func TestCodexAudioOffline(t *testing.T) {
	var count atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := count.Add(1)
		checkAudioPayload(t, r)
		usage := `,"usage":{"input_tokens":18,"output_tokens":5,"total_tokens":23}`
		switch n {
		case 3:
			usage = `,"usage":{"output_tokens":513}`
		case 4:
			usage = ""
		case 5:
			http.Redirect(w, r, "/other", 307)
			return
		case 6:
			http.Error(w, "unsupported max_output_tokens", 400)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"private-result\"}\n\n")
		fmt.Fprintf(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"audio\",\"status\":\"completed\",\"model\":\"gpt-6.3-astra\",\"output\":[]%s}}\n\n", usage)
	}))
	defer upstream.Close()
	logPath := filepath.Join(t.TempDir(), "audio.jsonl")
	cfg := map[string]any{
		"logging": map[string]any{"enabled": true, "mode": "invasive", "path": logPath},
		"providers": map[string]any{"codex": map[string]any{
			"type": "codex_responses", "base_url": upstream.URL + "/backend-api/codex", "allow_redirects": true,
			"auth":   map[string]string{"type": "bearer_env", "env": "FAKE_TOKEN"},
			"models": map[string]any{"gpt-6.3-astra": map[string]any{"modalities": []string{"text", "image"}}},
		}},
	}
	token := fixtureToken()
	base := startProxyTestCLI(t, buildProxyTestBinary(t), cfg, []string{"FAKE_TOKEN=" + token}, 20*time.Second, false)
	for i, want := range []int{200, 200, 502, 502, 502, 400} {
		req := audioRequest(i != 1)
		status, body := doOfflineToolRequest(t, base+"/v1/responses", req)
		if status != want || count.Load() != int32(i+1) || bytes.Contains(body, []byte("private-result")) != (want == 200) {
			t.Fatalf("request %d returned %d (want %d), %d dispatches", i+1, status, want, count.Load())
		}
	}
	for key, value := range map[string]any{"model": "alias", "max_output_tokens": nil, "store": true, "tools": []string{}} {
		req := audioRequest(true)
		req[key] = value
		status, _ := doOfflineToolRequest(t, base+"/v1/responses", req)
		if status < 400 || count.Load() != 6 {
			t.Errorf("failed to block %s", key)
		}
	}
	log, err := os.ReadFile(logPath)
	if err != nil || len(log) == 0 || bytes.Contains(log, []byte("private-")) || bytes.Contains(log, []byte("UklGR")) || bytes.Contains(log, []byte("transcript")) {
		t.Error("missing metadata or leaked audio transcript")
	}
}

func fixtureToken() string {
	return "fixture." + base64.RawURLEncoding.EncodeToString([]byte(`{"https://api.openai.com/auth":{"chatgpt_account_id":"fixture-account"}}`)) + ".offline"
}

type offlineAudioTransport struct {
	t     *testing.T
	calls int
}

func (tr *offlineAudioTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	defer req.Body.Close()
	tr.calls++
	if req.URL.String() != "https://chatgpt.com/backend-api/codex/responses" || req.Header.Get("Authorization") != "Bearer "+fixtureToken() {
		tr.t.Error("unexpected route or credentials")
	}
	checkAudioPayload(tr.t, req)
	const events = "data: " + `{"type":"response.completed","response":{"status":"completed","model":"gpt-6.3-astra","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"fixture-result"}]}],"usage":{"input_tokens":18,"output_tokens":5,"total_tokens":23}}}` + "\n\n"
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(events)), Header: http.Header{"Content-Type": {"text/event-stream"}}}, nil
}

// Operator-only pre-install check. Read the actual systemd config without
// starting a listener, calling the auth command or contacting any provider.
func TestServiceAudioConfig(t *testing.T) {
	path := os.Getenv("AKIRA_TEST_SERVICE_CONFIG")
	if path == "" {
		t.Skip("requires explicit service configuration")
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal("cannot read or validate the service config")
	}
	p := cfg.Providers["codex"]
	if p.Type != config.ProviderTypeCodexResponses || strings.TrimRight(p.BaseURL, "/") != "https://chatgpt.com/backend-api/codex" {
		t.Fatal("unexpected Codex route; inspect locally")
	}
	if _, ok := p.Models["gpt-6.3-astra"]; !ok {
		t.Fatal("Astra is not configured")
	}
	if cfg.Server.Addr != "127.0.0.1:21012" || cfg.Server.MaxBodyBytes < 5400000 || cfg.ClientAuth.Mode == config.ClientAuthModeNone || cfg.ClientAuth.Mode == "" {
		t.Fatal("verify loopback address, request capacity and client authentication")
	}
	// Run the real parser, router, provider and SSE translator in process.
	// Do not open production logs or look up a token, even on failure.
	tr := &offlineAudioTransport{t: t}
	source, err := auth.NewStaticBearerTokenSource(fixtureToken())
	if err != nil {
		t.Fatal("invalid fixture")
	}
	codex, err := provider.NewCodexResponses("codex", p, source, &http.Client{Transport: tr})
	if err != nil {
		t.Fatal("invalid provider configuration")
	}
	routes := router.NewStatic(*cfg, map[string]provider.Provider{"codex": codex})
	server := api.NewServer(api.WithResponsesRouter(routes), api.WithServerConfig(cfg.Server))
	body, _ := json.Marshal(audioRequest(true))
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(body)))
	if rec.Code != 200 || tr.calls != 1 || !strings.Contains(rec.Body.String(), "fixture-result") || !strings.Contains(rec.Body.String(), `"output_tokens":5`) {
		t.Fatalf("service config: status=%d dispatches=%d, expected one bounded request", rec.Code, tr.calls)
	}
}
