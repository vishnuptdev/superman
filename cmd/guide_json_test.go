package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// AskGuideJSON exists because a guide model can ignore a "reply with JSON
// only" instruction and answer in prose instead - observed in practice on
// Anthropic's claude-opus-5, but the fix here is deliberately provider-
// agnostic (a corrective retry, not anything specific to one API's request
// shape), since any guide model can do this.

// TestAskGuideJSON_ValidFirstReplyNeedsNoRetry confirms the common case
// costs exactly one call - the retry path must never fire when the first
// reply was already valid JSON.
func TestAskGuideJSON_ValidFirstReplyNeedsNoRetry(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		resp := map[string]any{
			"choices": []map[string]any{
				{"message": map[string]string{"role": "assistant", "content": `{"ok":true}`}},
			},
			"usage": map[string]int{"prompt_tokens": 10, "completion_tokens": 5},
		}
		json.NewEncoder(w).Encode(resp)
	}))
	defer srv.Close()

	cfg := &Config{Providers: []Provider{
		{Name: "mock", BaseURL: srv.URL, APIKey: "k", Model: "mock-model", Enabled: true, Weight: 100},
	}}

	out, usage, err := AskGuideJSON(cfg, "system", "user", 100)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if out != `{"ok":true}` {
		t.Errorf("out = %q", out)
	}
	if usage.In != 10 || usage.Out != 5 {
		t.Errorf("usage = %+v, want In=10 Out=5 (single call, no retry)", usage)
	}
	if calls != 1 {
		t.Errorf("calls = %d, want 1 - the retry path must not fire on a valid first reply", calls)
	}
}

// TestAskGuideJSON_RecoversFromProseOnRetry is the core regression test: a
// guide that answers in prose on its first attempt (no parseable JSON
// anywhere in the reply) must be re-asked once with a corrective prompt, and
// a valid second reply must succeed - with the combined usage of BOTH calls
// reported, since both were real, billable requests.
func TestAskGuideJSON_RecoversFromProseOnRetry(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	var sawCorrection bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()

		var req chatReq
		json.NewDecoder(r.Body).Decode(&req)

		if n == 1 {
			// Simulate a guide that ignores the "JSON only" instruction and
			// free-forms an answer with an unrelated brace in it (a code
			// block), the exact shape observed from claude-opus-5.
			resp := map[string]any{
				"choices": []map[string]any{
					{"message": map[string]string{"role": "assistant", "content": "Here's the fix:\n\nfunc TestAdd(t *testing.T) {\n\tAdd(2, 3)\n}"}},
				},
				"usage": map[string]int{"prompt_tokens": 20, "completion_tokens": 15},
			}
			json.NewEncoder(w).Encode(resp)
			return
		}

		// Second call: confirm the retry prompt actually explains what was
		// wrong, then answer correctly.
		for _, m := range req.Messages {
			if m.Role == "user" && strings.Contains(m.Content, "was not valid JSON") {
				sawCorrection = true
			}
		}
		resp := map[string]any{
			"choices": []map[string]any{
				{"message": map[string]string{"role": "assistant", "content": `{"summary":"add TestAdd","steps":[]}`}},
			},
			"usage": map[string]int{"prompt_tokens": 30, "completion_tokens": 10},
		}
		json.NewEncoder(w).Encode(resp)
	}))
	defer srv.Close()

	cfg := &Config{Providers: []Provider{
		{Name: "mock", BaseURL: srv.URL, APIKey: "k", Model: "mock-model", Enabled: true, Weight: 100},
	}}

	out, usage, err := AskGuideJSON(cfg, "system", "user request", 100)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if out != `{"summary":"add TestAdd","steps":[]}` {
		t.Errorf("out = %q", out)
	}
	if calls != 2 {
		t.Fatalf("calls = %d, want 2 (original + one retry)", calls)
	}
	if !sawCorrection {
		t.Error("retry prompt did not explain that the previous reply was not valid JSON")
	}
	// Usage must be the SUM of both calls - 20+30 in, 15+10 out - not just
	// the successful retry's numbers, since the first call was real and
	// billable even though it failed.
	if usage.In != 50 || usage.Out != 25 {
		t.Errorf("usage = %+v, want In=50 Out=25 (sum of both calls)", usage)
	}
}

// TestAskGuideJSON_FailsCleanlyWhenRetryAlsoFails confirms a guide that
// never produces JSON, even after correction, surfaces a clear error rather
// than silently returning something unusable.
func TestAskGuideJSON_FailsCleanlyWhenRetryAlsoFails(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		resp := map[string]any{
			"choices": []map[string]any{
				{"message": map[string]string{"role": "assistant", "content": "I refuse to output JSON."}},
			},
			"usage": map[string]int{"prompt_tokens": 5, "completion_tokens": 5},
		}
		json.NewEncoder(w).Encode(resp)
	}))
	defer srv.Close()

	cfg := &Config{Providers: []Provider{
		{Name: "mock", BaseURL: srv.URL, APIKey: "k", Model: "mock-model", Enabled: true, Weight: 100},
	}}

	_, usage, err := AskGuideJSON(cfg, "system", "user", 100)
	if err == nil {
		t.Fatal("expected an error when the guide never produces valid JSON")
	}
	// Both calls still count toward usage even on failure.
	if usage.In != 10 || usage.Out != 10 {
		t.Errorf("usage = %+v, want In=10 Out=10 (sum of both failed calls)", usage)
	}
}
