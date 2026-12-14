package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync/atomic"
	"testing"
	"time"
)

func TestThinkingFormatsCLI(t *testing.T) {
	binary := buildProxyTestBinary(t)
	for _, tc := range []struct {
		name   string
		api    liveAPI
		stream bool
		level  string
		want   []string
	}{
		{"defaults", liveChat, false, "", []string{`{"reasoning":{"effort":"medium"}}`, `{"reasoning_effort":"high"}`}},
		{"responses-high", liveResponses, false, "high", []string{`{"reasoning":{"effort":"high"}}`, `{"reasoning_effort":"high"}`}},
		{"disable", liveResponses, true, "none", []string{`{"reasoning":{"effort":"none"}}`, `{"thinking":{"type":"disabled"}}`}},
		{"override", liveChat, true, "low", []string{`{"reasoning":{"effort":"low"}}`, `{"reasoning_effort":"low"}`}},
		{"unsupported-fallback", liveResponses, false, "xhigh", []string{`{"reasoning":{"effort":"xhigh"}}`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var attempts atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				i := int(attempts.Add(1)) - 1
				if i >= len(tc.want) {
					t.Error("unexpected upstream attempt")
					w.WriteHeader(400)
					return
				}
				checkThinkingRequest(t, r, []string{"openrouter", "deepseek"}[i], tc.want[i], tc.stream)
				if i == 0 {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				if tc.stream {
					w.Header().Set("Content-Type", "text/event-stream")
					fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"answer\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
				} else {
					fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"answer"},"finish_reason":"stop"}]}`)
				}
			}))
			defer upstream.Close()
			base := startThinkingCLI(t, binary, upstream.URL)
			req := map[string]any{"model": "pool", "stream": tc.stream, "custom": "preserved"}
			if tc.api == liveChat {
				req["messages"] = []any{map[string]string{"role": "user", "content": "test"}}
				if tc.level != "" {
					req["reasoning_effort"] = tc.level
				}
			} else {
				req["input"] = "test"
				req["reasoning"] = map[string]string{"effort": tc.level}
			}
			status, body := doOfflineToolRequest(t, base+tc.api.path(), req)
			wantStatus, contains := 200, "answer"
			if len(tc.want) == 1 {
				wantStatus, contains = 400, "invalid_request"
			}
			if status != wantStatus || !bytes.Contains(body, []byte(contains)) || int(attempts.Load()) != len(tc.want) {
				t.Fatalf("status=%d attempts=%d body=%s", status, attempts.Load(), body)
			}
		})
	}
}

func TestThinkingFormatsOmitUnsetCLI(t *testing.T) {
	var attempts atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		for _, key := range []string{"reasoning", "reasoning_effort", "thinking", "include_reasoning"} {
			if _, ok := body[key]; ok {
				t.Errorf("unexpected %s without a configured effort", key)
			}
		}
		fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"answer"},"finish_reason":"stop"}]}`)
	}))
	defer upstream.Close()
	base := startThinkingCLI(t, buildProxyTestBinary(t), upstream.URL)
	for _, model := range []string{"openrouter:unset", "deepseek:unset"} {
		status, _ := doOfflineToolRequest(t, base+liveResponses.path(), map[string]any{"model": model, "input": "hello"})
		if status != 200 {
			t.Errorf("%s status=%d", model, status)
		}
	}
	if attempts.Load() != 2 {
		t.Fatal("missing upstream request")
	}
}

func TestThinkingFormatRejectionsCLI(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("rejected reasoning request reached upstream")
		w.WriteHeader(400)
	}))
	defer upstream.Close()
	base := startThinkingCLI(t, buildProxyTestBinary(t), upstream.URL)
	for _, controls := range []map[string]any{
		{"model": "deepseek:m", "reasoning_effort": "minimal"},
		{"model": "deepseek:m", "reasoning_effort": "medium", "stream": true},
		{"model": "deepseek:m", "thinking": map[string]string{"type": "enabled"}, "reasoning_effort": "none"},
		{"model": "openrouter:m", "reasoning": map[string]int{"max_tokens": 500}},
		{"model": "openrouter:m", "include_reasoning": true, "reasoning_effort": "none"},
	} {
		controls["messages"] = []any{map[string]string{"role": "user", "content": "test"}}
		status, body := doOfflineToolRequest(t, base+liveChat.path(), controls)
		if status != 400 || !bytes.Contains(body, []byte("unsupported reasoning level")) {
			t.Errorf("controls=%v status=%d body=%s", controls, status, body)
		}
	}
}

func startThinkingCLI(t *testing.T, binary, upstream string) string {
	t.Helper()
	providers := map[string]any{}
	for format, level := range map[string]string{"openrouter": "medium", "deepseek": "high"} {
		providers[format] = map[string]any{
			"type": "openai_compatible", "base_url": upstream + "/" + format, "reasoning_format": format,
			"auth": map[string]string{"type": "bearer_env", "env": "UPSTREAM_TOKEN"},
			"models": map[string]any{
				"m":     map[string]any{"modalities": []string{"text"}, "reasoning_effort": level},
				"unset": map[string]any{"modalities": []string{"text"}},
			},
		}
	}
	cfg := map[string]any{
		"providers":        providers,
		"client_auth":      map[string]string{"mode": "static_bearer", "tokens_env": "CLIENT_TOKEN"},
		"synthetic_models": map[string]any{"pool": map[string]any{"strategy": "first_available", "expose": true, "candidates": []string{"openrouter:m", "deepseek:m"}}},
	}
	return startProxyTestCLI(t, binary, cfg, []string{"CLIENT_TOKEN=offline-client-sentinel", "UPSTREAM_TOKEN=fixture"}, 20*time.Second, false)
}

func checkThinkingRequest(t *testing.T, r *http.Request, format, want string, stream bool) {
	t.Helper()
	var body, expected map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		t.Error(err)
		return
	}
	if r.URL.Path != "/"+format+"/chat/completions" || body["model"] != "m" || body["custom"] != "preserved" || (body["stream"] == true) != stream {
		t.Errorf("unexpected upstream request %s: %v", r.URL.Path, body)
	}
	if err := json.Unmarshal([]byte(want), &expected); err != nil {
		t.Error(err)
		return
	}
	for _, key := range []string{"reasoning_effort", "thinking", "reasoning", "include_reasoning"} {
		v, ok := body[key]
		w, present := expected[key]
		if ok != present || !reflect.DeepEqual(v, w) {
			t.Errorf("%s: %s=%v want %v", format, key, v, w)
		}
	}
}
