package vision

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"computer-use/internal/action"
	"computer-use/internal/x11"
)

func TestOpenAIClientFallbackAndRetry(t *testing.T) {
	t.Run("json_mode_fallback_and_grid1000", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := calls.Add(1)
			var req map[string]any
			_ = json.NewDecoder(r.Body).Decode(&req)

			if n == 1 && req["response_format"] != nil {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":{"message":"response_format json_object is not supported"}}`))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"choices":[{"message":{"content":"` + "```json\\n{\\\"type\\\":\\\"click\\\",\\\"x\\\":500,\\\"y\\\":200,\\\"thought\\\":\\\"click ok\\\"}\\n```" + `"}}],
				"usage":{"prompt_tokens":100,"completion_tokens":20,"total_tokens":120}
			}`))
		}))
		defer srv.Close()

		cli, err := NewOpenAIClient(OpenAIConfig{
			BaseURL:    srv.URL,
			APIKey:     "test-key",
			Model:      "test-vlm",
			CoordScale: action.ScaleGrid1000,
			MaxRetries: 1,
		})
		if err != nil {
			t.Fatalf("NewOpenAIClient: %v", err)
		}
		cli.retryBaseBackoff = time.Millisecond

		resp, err := cli.NextAction(context.Background(), DecisionRequest{
			Task:        "open settings",
			Step:        1,
			MaxSteps:    10,
			Monitor:     x11.Monitor{Width: 1920, Height: 1080},
			ImageBytes:  []byte{0xff, 0xd8, 0xff},
			ImageFormat: "jpeg",
			ImageWidth:  1280,
			ImageHeight: 720,
		})
		if err != nil {
			t.Fatalf("NextAction failed: %v", err)
		}
		if resp.Action.Type != action.ActClick || *resp.Action.X != 0.5 || *resp.Action.Y != 0.2 {
			t.Fatalf("unexpected action: %+v", resp.Action)
		}
		if resp.Usage.TotalTokens != 120 {
			t.Fatalf("unexpected usage: %+v", resp.Usage)
		}
		if !cli.disableJSONMode.Load() {
			t.Fatalf("expected disableJSONMode to be cached true")
		}
	})

	t.Run("bad_json_recovers_on_repair_or_degrades_to_fail", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"definitely not json"}}],"usage":{"total_tokens":10}}`))
		}))
		defer srv.Close()

		cli, _ := NewOpenAIClient(OpenAIConfig{BaseURL: srv.URL, Model: "m"})
		cli.retryBaseBackoff = time.Millisecond

		resp, err := cli.NextAction(context.Background(), DecisionRequest{
			Task:       "t",
			Step:       1,
			MaxSteps:   5,
			ImageBytes: []byte{1, 2, 3},
		})
		if err != nil {
			t.Fatalf("expected graceful fail action, got error: %v", err)
		}
		if resp.Action.Type != action.ActFail {
			t.Fatalf("expected ActFail, got %q", resp.Action.Type)
		}
		if calls.Load() != 2 {
			t.Fatalf("expected 1 initial + 1 repair call, got %d", calls.Load())
		}
	})

	t.Run("retries_on_429", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if calls.Add(1) == 1 {
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(`rate limited`))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"type\":\"done\",\"reason\":\"ok\"}"}}]}`))
		}))
		defer srv.Close()

		cli, _ := NewOpenAIClient(OpenAIConfig{BaseURL: srv.URL, Model: "m", MaxRetries: 2})
		cli.retryBaseBackoff = time.Millisecond

		resp, err := cli.NextAction(context.Background(), DecisionRequest{
			Task:       "t",
			Step:       1,
			MaxSteps:   5,
			ImageBytes: []byte{1},
		})
		if err != nil {
			t.Fatalf("NextAction after 429 retry failed: %v", err)
		}
		if resp.Action.Type != action.ActDone {
			t.Fatalf("expected done, got %q", resp.Action.Type)
		}
	})

	t.Run("repair_cancel_propagates_error", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if calls.Add(1) == 1 {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"not json"}}]}`))
				return
			}
			cancel()
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer srv.Close()

		cli, _ := NewOpenAIClient(OpenAIConfig{BaseURL: srv.URL, Model: "m", MaxRetries: 1})
		cli.retryBaseBackoff = time.Millisecond

		_, err := cli.NextAction(ctx, DecisionRequest{
			Task:       "t",
			Step:       1,
			MaxSteps:   5,
			ImageBytes: []byte{1},
		})
		if err == nil {
			t.Fatalf("expected context cancellation error during repair, got nil")
		}
	})

	t.Run("base_url_with_chat_completions_suffix", func(t *testing.T) {
		var gotPath string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotPath = r.URL.Path
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"type\":\"done\"}"}}]}`))
		}))
		defer srv.Close()

		cli, _ := NewOpenAIClient(OpenAIConfig{BaseURL: srv.URL + "/v1/chat/completions", Model: "m"})
		if _, err := cli.NextAction(context.Background(), DecisionRequest{Task: "t", Step: 1, MaxSteps: 1, ImageBytes: []byte{1}}); err != nil {
			t.Fatalf("NextAction failed: %v", err)
		}
		if gotPath != "/v1/chat/completions" {
			t.Fatalf("got path %q, want /v1/chat/completions", gotPath)
		}
	})

	t.Run("repair_api_500_propagates_error", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if calls.Add(1) == 1 {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"not json"}}]}`))
				return
			}
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`upstream failure`))
		}))
		defer srv.Close()

		cli, _ := NewOpenAIClient(OpenAIConfig{BaseURL: srv.URL, Model: "m", MaxRetries: -1})
		cli.retryBaseBackoff = time.Millisecond

		if _, err := cli.NextAction(context.Background(), DecisionRequest{Task: "t", Step: 1, MaxSteps: 1, ImageBytes: []byte{1}}); err == nil {
			t.Fatalf("expected upstream 500 error during repair to propagate, got nil")
		}
	})
}

func TestOpenAIClientRetryClassificationAndURL(t *testing.T) {
	doneResp := `{"choices":[{"message":{"content":"{\"type\":\"done\"}"}}],"usage":{"total_tokens":7}}`

	t.Run("2xx_bad_json_is_not_retried", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"not json"}}]}`))
		}))
		defer srv.Close()
		cli, err := NewOpenAIClient(OpenAIConfig{BaseURL: srv.URL, Model: "m", MaxRetries: 3})
		if err != nil {
			t.Fatal(err)
		}
		cli.retryBaseBackoff = time.Millisecond
		resp, err := cli.NextAction(context.Background(), DecisionRequest{Task: "t", Step: 1, MaxSteps: 1, ImageBytes: []byte{1}})
		if err != nil {
			t.Fatalf("expected graceful fail, got %v", err)
		}
		if resp.Action.Type != action.ActFail {
			t.Fatalf("expected fail action, got %q", resp.Action.Type)
		}
		if calls.Load() != 2 {
			t.Fatalf("expected exactly initial + repair calls (2), got %d", calls.Load())
		}
	})

	t.Run("400_is_not_retried", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"bad request"}}`))
		}))
		defer srv.Close()
		cli, _ := NewOpenAIClient(OpenAIConfig{BaseURL: srv.URL, Model: "m", MaxRetries: 3})
		cli.retryBaseBackoff = time.Millisecond
		if _, err := cli.NextAction(context.Background(), DecisionRequest{Task: "t", Step: 1, MaxSteps: 1, ImageBytes: []byte{1}}); err == nil {
			t.Fatal("expected 400 error")
		}
		if calls.Load() != 1 {
			t.Fatalf("expected 1 call, got %d", calls.Load())
		}
	})

	t.Run("500_retried_then_success", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if calls.Add(1) == 1 {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`oops`))
				return
			}
			_, _ = w.Write([]byte(doneResp))
		}))
		defer srv.Close()
		cli, _ := NewOpenAIClient(OpenAIConfig{BaseURL: srv.URL, Model: "m", MaxRetries: 2})
		cli.retryBaseBackoff = time.Millisecond
		resp, err := cli.NextAction(context.Background(), DecisionRequest{Task: "t", Step: 1, MaxSteps: 1, ImageBytes: []byte{1}})
		if err != nil || resp.Action.Type != action.ActDone {
			t.Fatalf("expected done after retry, err=%v action=%q", err, resp.Action.Type)
		}
		if calls.Load() != 2 {
			t.Fatalf("expected 2 calls, got %d", calls.Load())
		}
	})

	t.Run("base_url_query_preserved", func(t *testing.T) {
		var gotPath, gotQuery string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotPath, gotQuery = r.URL.Path, r.URL.RawQuery
			_, _ = w.Write([]byte(doneResp))
		}))
		defer srv.Close()
		cli, err := NewOpenAIClient(OpenAIConfig{BaseURL: srv.URL + "/v1?api-version=2024", Model: "m"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := cli.NextAction(context.Background(), DecisionRequest{Task: "t", Step: 1, MaxSteps: 1, ImageBytes: []byte{1}}); err != nil {
			t.Fatalf("NextAction: %v", err)
		}
		if gotPath != "/v1/chat/completions" || gotQuery != "api-version=2024" {
			t.Fatalf("got path=%q query=%q", gotPath, gotQuery)
		}
	})

	t.Run("api_error_sanitized_and_truncated", func(t *testing.T) {
		long := strings.Repeat("x", 2000)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"message":"bad key\n` + long + `"}}`))
		}))
		defer srv.Close()
		cli, _ := NewOpenAIClient(OpenAIConfig{BaseURL: srv.URL, Model: "m", MaxRetries: 0})
		_, err := cli.NextAction(context.Background(), DecisionRequest{Task: "t", Step: 1, MaxSteps: 1, ImageBytes: []byte{1}})
		if err == nil {
			t.Fatal("expected error")
		}
		msg := err.Error()
		if strings.Contains(msg, "\n") {
			t.Fatalf("error message must not contain newlines: %q", msg)
		}
		if len(msg) > 700 {
			t.Fatalf("error message too long: %d bytes", len(msg))
		}
		if !strings.Contains(msg, "bad key") {
			t.Fatalf("expected provider message in error, got %q", msg)
		}
	})

	t.Run("usage_kept_when_repair_fails", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if calls.Add(1) == 1 {
				_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"not json"}}],"usage":{"total_tokens":10}}`))
				return
			}
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`upstream`))
		}))
		defer srv.Close()
		cli, _ := NewOpenAIClient(OpenAIConfig{BaseURL: srv.URL, Model: "m", MaxRetries: 0})
		resp, err := cli.NextAction(context.Background(), DecisionRequest{Task: "t", Step: 1, MaxSteps: 1, ImageBytes: []byte{1}})
		if err == nil {
			t.Fatal("expected repair failure")
		}
		if resp.Usage.TotalTokens != 10 {
			t.Fatalf("expected first-call usage 10, got %+v", resp.Usage)
		}
	})

	t.Run("invalid_coord_scale_rejected", func(t *testing.T) {
		if _, err := NewOpenAIClient(OpenAIConfig{BaseURL: "http://127.0.0.1:1", Model: "m", CoordScale: "bogus"}); err == nil {
			t.Fatal("expected invalid coord scale error")
		}
	})

	t.Run("helpers", func(t *testing.T) {
		if d := parseRetryAfter("2"); d != 2*time.Second {
			t.Fatalf("parseRetryAfter(2) = %s", d)
		}
		ep, err := chatEndpoint("https://example.com/v1?api-version=1")
		if err != nil || ep != "https://example.com/v1/chat/completions?api-version=1" {
			t.Fatalf("chatEndpoint = %q err=%v", ep, err)
		}
		if got := endpointForLog("https://example.com/v1?key=secret"); strings.Contains(got, "secret") {
			t.Fatalf("endpointForLog leaked query: %q", got)
		}
	})
}
