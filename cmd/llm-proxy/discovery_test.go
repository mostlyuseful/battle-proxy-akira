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

func TestDiscoveryRecoversAfterOfflineBootCLI(t *testing.T) {
	var online atomic.Bool
	var calls atomic.Int32
	recovered := make(chan struct{}, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/models" || r.Header.Get("Authorization") != "Bearer fixture" {
			t.Errorf("unexpected upstream request: %s %s", r.Method, r.URL.Path)
		}
		calls.Add(1)
		if !online.Load() {
			http.Error(w, "offline", http.StatusServiceUnavailable)
			return
		}
		fmt.Fprint(w, `{"data":[{"id":"recovered"}]}`)
		select {
		case recovered <- struct{}{}:
		default:
		}
	}))
	t.Cleanup(upstream.Close)
	cfg := map[string]any{"providers": map[string]any{
		"dynamic": map[string]any{"type": "openai_compatible", "base_url": upstream.URL + "/v1", "auth": map[string]string{"type": "bearer_env", "env": "TOKEN"}},
		"static":  map[string]any{"type": "openai_compatible", "base_url": upstream.URL + "/static", "auth": map[string]string{"type": "bearer_env", "env": "TOKEN"}, "models": map[string]any{"ready": map[string]any{"modalities": []string{"text"}}}},
	}}
	base := startProxyTestCLI(t, buildProxyTestBinary(t), cfg, []string{"TOKEN=fixture"}, 20*time.Second, false)
	client := &http.Client{Timeout: time.Second}
	listed := func() bool {
		t.Helper()
		resp, err := client.Get(base + "/v1/models")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var list struct{ Data []struct{ ID string } }
		if err := json.NewDecoder(resp.Body).Decode(&list); err != nil || resp.StatusCode != 200 {
			t.Fatalf("model list: %d %v", resp.StatusCode, err)
		}
		if len(list.Data) == 0 || list.Data[len(list.Data)-1].ID != "static:ready" {
			t.Fatalf("static model lost: %v", list)
		}
		return list.Data[0].ID == "dynamic:recovered"
	}
	if listed() || calls.Load() == 0 {
		t.Fatal("expected offline startup discovery")
	}
	online.Store(true)
	// No downstream requests, reload or model invocation to trigger recovery.
	select {
	case <-recovered:
	case <-time.After(5 * time.Second):
		t.Fatal("no autonomous discovery retry")
	}
	for deadline := time.Now().Add(time.Second); !listed(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("recovered model missing from /v1/models")
		}
	}
}
