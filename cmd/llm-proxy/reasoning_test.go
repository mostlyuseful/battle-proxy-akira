package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestReasoningFallbackCLI(t *testing.T) {
	binary := buildProxyTestBinary(t)
	for _, tc := range []struct {
		name, primary, backup string
		request               map[string]any
		api                   liveAPI
	}{
		{"model-defaults", "low", "high", nil, liveChat},
		{"explicit-none", "none", "none", map[string]any{"reasoning_effort": "none"}, liveChat},
		{"responses-override", "minimal", "minimal", map[string]any{"reasoning": map[string]string{"effort": "minimal"}}, liveResponses},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var attempts atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body struct {
					Model     string
					Effort    string `json:"reasoning_effort"`
					Reasoning json.RawMessage
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				switch attempts.Add(1) {
				case 1:
					if body.Model != "first" || body.Effort != tc.primary || body.Reasoning != nil {
						t.Errorf("unexpected primary: %+v", body)
					}
					w.WriteHeader(http.StatusServiceUnavailable)
				case 2:
					if body.Model != "second" || body.Effort != tc.backup || body.Reasoning != nil {
						t.Errorf("unexpected fallback: %+v", body)
					}
					fmt.Fprint(w, `{"model":"second","choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
				default:
					t.Error("unexpected retry")
				}
			}))
			defer upstream.Close()
			cfg := map[string]any{
				"client_auth": map[string]any{"mode": "static_bearer", "tokens_env": "CLIENT_TOKEN"},
				"providers": map[string]any{"local": map[string]any{
					"type": "openai_compatible", "base_url": upstream.URL,
					"auth": map[string]any{"type": "bearer_env", "env": "UPSTREAM_TOKEN"},
					"models": map[string]any{
						"first":  map[string]any{"modalities": []string{"text"}, "reasoning_effort": "low"},
						"second": map[string]any{"modalities": []string{"text"}, "reasoning_effort": "high"},
					},
				}},
				"synthetic_models": map[string]any{"pool": map[string]any{"strategy": "first_available", "expose": true, "candidates": []string{"local:first", "local:second"}}},
			}
			base := startProxyTestCLI(t, binary, cfg, []string{"CLIENT_TOKEN=offline-client-sentinel", "UPSTREAM_TOKEN=fixture"}, 20*time.Second, false)
			request := map[string]any{"model": "pool"}
			if tc.api == liveChat {
				request["messages"] = []any{map[string]string{"role": "user", "content": "hello"}}
			} else {
				request["input"] = "hello"
			}
			for k, v := range tc.request {
				request[k] = v
			}
			status, body := doOfflineToolRequest(t, base+tc.api.path(), request)
			if status != 200 || attempts.Load() != 2 {
				t.Fatalf("status=%d attempts=%d body=%s", status, attempts.Load(), body)
			}
		})
	}
}

func TestInvalidReasoningCLI(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("invalid effort reached upstream")
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer upstream.Close()
	base, _ := startNativeToolCLI(t, buildProxyTestBinary(t), upstream.URL)
	for _, value := range []any{nil, "", "HIGH", "ultra", 1, true} {
		for api, req := range map[liveAPI]map[string]any{
			liveChat:      {"model": "judge", "messages": []any{map[string]string{"role": "user", "content": "hello"}}, "reasoning_effort": value},
			liveResponses: {"model": "judge", "input": "hello", "reasoning": map[string]any{"effort": value}},
		} {
			status, _ := doOfflineToolRequest(t, base+api.path(), req)
			if status != 400 {
				t.Errorf("%s effort=%v: HTTP %d", api, value, status)
			}
		}
	}
}
