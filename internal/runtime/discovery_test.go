package runtime

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"battle-proxy-akira/internal/config"
	"battle-proxy-akira/internal/ir"
)

func TestDiscoveryReloadRetainsAndReplacesCatalog(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch calls.Add(1) {
		case 1:
			fmt.Fprint(w, `{"data":[{"id":"old"}]}`)
		case 2:
			http.Error(w, "private upstream failure", 503)
		case 3:
			fmt.Fprint(w, `{"data":[]}`)
		default:
			fmt.Fprint(w, `{"data":[{"id":"new"}]}`)
		}
	}))
	defer srv.Close()
	var logs bytes.Buffer
	m, err := NewManagerWithLogger(func() (*config.Config, error) { return validDynamicConfig(srv.URL), nil }, srv.Client(), slog.New(slog.NewTextHandler(&logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if err := m.Reload(); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := m.Resolve(ctx, ir.Request{Model: "openai_api:old"}); err != nil {
		t.Fatal(err)
	}
	// Listing during publication must see either the entire previous catalog
	// or its replacement. No list call should trigger an HTTP request.
	deadline := time.Now().Add(6 * time.Second)
	for {
		models, err := m.Models(ctx)
		if err != nil || containsModelID(models, "old") == containsModelID(models, "new") {
			t.Fatalf("catalog=%v err=%v", models, err)
		}
		if containsModelID(models, "new") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("catalog did not recover")
		}
		time.Sleep(5 * time.Millisecond)
	}
	m.workers.Wait()
	if calls.Load() != 4 || !strings.Contains(logs.String(), "retry_in=2s") || !strings.Contains(logs.String(), "discovery recovered") || strings.Contains(logs.String(), "private upstream failure") {
		t.Fatalf("attempts=%d logs=%s", calls.Load(), logs.String())
	}
	if _, err := m.Resolve(ctx, ir.Request{Model: "openai_api:new"}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Resolve(ctx, ir.Request{Model: "openai_api:old"}); err == nil {
		t.Fatal("retired model still routable")
	}
}

func TestDiscoveryReloadNeverReusesChangedProvider(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			fmt.Fprint(w, `{"data":[{"id":"private"}]}`)
			return
		}
		w.WriteHeader(503)
	}))
	defer srv.Close()
	url := srv.URL + "/original"
	m, err := NewManager(func() (*config.Config, error) { return validDynamicConfig(url), nil }, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	url = srv.URL + "/different"
	if err := m.Reload(); err != nil {
		t.Fatal(err)
	}
	models, err := m.Models(context.Background())
	if err != nil || containsModelID(models, "private") {
		t.Fatalf("cross-provider catalog reuse: %v %v", models, err)
	}
}

func TestDiscoveryCancelInFlight(t *testing.T) {
	for _, action := range []string{"reload", "shutdown"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			started, canceled := make(chan struct{}), make(chan struct{})
			var attempts atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch attempts.Add(1) {
				case 1:
					w.WriteHeader(503)
					return
				case 2:
					close(started)
				default:
					t.Error("overlapping discovery")
					w.WriteHeader(503)
					return
				}
				<-r.Context().Done()
				close(canceled)
			}))
			defer srv.Close()
			dynamic := true
			m, err := NewManager(func() (*config.Config, error) {
				if dynamic {
					return validDynamicConfig(srv.URL), nil
				}
				return validConfig(""), nil
			}, srv.Client())
			if err != nil {
				t.Fatal(err)
			}
			defer m.Close()
			select {
			case <-started:
			case <-time.After(4 * time.Second):
				t.Fatal("no retry")
			}
			// A lazy request joins the pending HTTP attempt but may abandon
			// its own wait without canceling the worker or issuing a second GET.
			ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
			defer cancel()
			if _, err := m.Current().Providers["openai_api"].Models(ctx); err != context.DeadlineExceeded || attempts.Load() != 2 {
				t.Fatalf("concurrent discovery err=%v attempts=%d", err, attempts.Load())
			}
			deadline := time.After(2 * time.Second)
			if action == "reload" {
				dynamic = false
				if err := m.Reload(); err != nil {
					t.Fatal(err)
				}
			} else {
				m.Close()
			}
			select {
			case <-canceled:
			case <-deadline:
				t.Fatal("retry not canceled promptly")
			}
		})
	}
}
