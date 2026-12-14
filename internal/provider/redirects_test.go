package provider

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"battle-proxy-akira/internal/config"
)

func TestProviderRedirectPolicy(t *testing.T) {
	var replayed atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		replayed.Add(1)
		switch r.URL.Path {
		case "/responses":
			fmt.Fprintf(w, "data: %s\n\n", codexCompletedEvent("r", "test", "ok"))
		case "/models":
			fmt.Fprint(w, `{"data":[{"id":"test"}]}`)
		default:
			fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
		}
	}))
	defer target.Close()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	defer upstream.Close()
	shared := upstream.Client()
	for _, allow := range []bool{false, true} {
		cfg := config.ProviderConfig{BaseURL: upstream.URL, AllowRedirects: allow}
		chat, err := NewOpenAICompatible("chat", cfg, staticTokenSource("fixture"), shared)
		if err != nil {
			t.Fatal(err)
		}
		codex, err := NewCodexResponses("codex", cfg, staticTokenSource(codexTestJWT(t, "fixture")), shared)
		if err != nil {
			t.Fatal(err)
		}
		ctx := context.Background()
		_, chatErr := chat.Complete(ctx, textCodexRequest())
		_, modelsErr := chat.Models(ctx)
		_, codexErr := codex.Complete(ctx, textCodexRequest())
		for name, err := range map[string]error{"chat": chatErr, "models": modelsErr, "codex": codexErr} {
			if (err == nil) != allow {
				t.Errorf("%s allow=%t: %v", name, allow, err)
			}
		}
		if got := replayed.Load(); (!allow && got != 0) || (allow && got != 3) {
			t.Fatalf("allow=%t: %d requests reached redirect target", allow, got)
		}
	}
}
