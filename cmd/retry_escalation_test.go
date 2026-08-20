package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
)

// ---------------------------------------------------------------- escalateAfterRetriesExhausted
//
// These tests cover the escalation gap found by bench-compare's
// add-struct-field regression: ApplyAndCheck's local verify-retry loop
// (localFix) used to call t.fail() directly once MaxLocalRetries was
// exhausted, with no escalation ever offered - unlike workOnFile's
// escalation when the worker fails to produce an edit at all. This is the
// second, previously-missing escalation site, exercised directly rather
// than through the full ApplyAndCheck/Run stack.

// TestEscalateAfterRetriesExhausted_DeclinedRecordsEventAndReturnsFalse
// covers the decline branch: AutoEscalate=false with closed stdin means
// askYesNo hits EOF and returns false, same as the existing declined-
// escalation test for workOnFile. No guide call should happen at all.
func TestEscalateAfterRetriesExhausted_DeclinedRecordsEventAndReturnsFalse(t *testing.T) {
	oldStdin := os.Stdin
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("could not create pipe: %v", err)
	}
	w.Close()
	os.Stdin = r
	defer func() { os.Stdin = oldStdin; r.Close() }()

	dir := t.TempDir()
	if err := WriteFileRel(dir, "f.go", "package p\n"); err != nil {
		t.Fatalf("could not write sample file: %v", err)
	}

	cfg := &Config{AutoEscalate: false, MaxLocalRetries: 3}
	task := NewTask("t1", dir, "req")
	task.Changes = []Change{{File: "f.go", Approved: true, Before: "package p\n", After: "package p\n"}}

	ok := escalateAfterRetriesExhausted(cfg, task, nil, nil, nil, "some failure text")
	if ok {
		t.Error("expected false when escalation is declined")
	}
	if len(task.Escalations) != 1 {
		t.Fatalf("expected exactly 1 escalation event, got %d: %+v", len(task.Escalations), task.Escalations)
	}
	ev := task.Escalations[0]
	if !ev.Offered || ev.Taken {
		t.Errorf("expected Offered=true Taken=false, got %+v", ev)
	}
	if ev.InTokens != 0 || ev.OutTokens != 0 || ev.CostUSD != 0 {
		t.Errorf("declined escalation must carry zero token/cost, got %+v", ev)
	}
}

// TestEscalateAfterRetriesExhausted_TakenAndChecksPassReturnsTrue drives the
// real recovery path: AutoEscalate=true, a mock guide that replies with a
// working fix, and go.mod/go build/vet/test as the real verify commands (via
// DetectVerify/RunVerify) - the same detection ApplyAndCheck uses in
// production. The starting file fails to build (undefined "broken"); the
// guide's SEARCH/REPLACE fix removes it. This confirms the function applies
// the guide's fix to disk, re-runs the real checks, and reports true only
// because those checks now genuinely pass - not because escalation merely
// happened.
func TestEscalateAfterRetriesExhausted_TakenAndChecksPassReturnsTrue(t *testing.T) {
	guideSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		resp := map[string]any{
			"choices": []map[string]any{
				{"message": map[string]string{
					"role": "assistant",
					"content": "@@ REPLACE 3-3 @@\nfunc F() int { return 1 }\n@@ END @@\n",
				}},
			},
			"usage": map[string]int{"prompt_tokens": 200, "completion_tokens": 30},
		}
		json.NewEncoder(w).Encode(resp)
	}))
	defer guideSrv.Close()

	dir := t.TempDir()
	if err := WriteFileRel(dir, "go.mod", "module retrytest\n\ngo 1.21\n"); err != nil {
		t.Fatalf("could not write go.mod: %v", err)
	}
	before := "package p\n\nfunc F() int { return broken }\n"
	if err := WriteFileRel(dir, "f.go", before); err != nil {
		t.Fatalf("could not write sample file: %v", err)
	}

	cfg := &Config{
		AutoEscalate: true,
		Providers: []Provider{
			{Name: "mockguide", BaseURL: guideSrv.URL, APIKey: "k", Model: "mock-guide", Enabled: true, Weight: 100},
		},
	}
	task := NewTask("t1", dir, "req")
	task.Changes = []Change{{File: "f.go", Approved: true, Before: before, After: before}}
	plan := []Step{{File: "f.go", Instruction: "define F returning 1"}}

	cmds := DetectVerify(dir)
	if len(cmds) == 0 {
		t.Fatal("expected go.mod to be detected as a Go project")
	}
	baseline := RunVerify(dir, cmds) // pre-change baseline would already fail here in production, but the function does not depend on baseline content for this test's assertion path

	ok := escalateAfterRetriesExhausted(cfg, task, plan, cmds, baseline, "undefined: broken")
	if !ok {
		t.Fatal("expected true once the guide's fix makes the real checks pass")
	}

	on, err := ReadFileRel(dir, "f.go")
	if err != nil {
		t.Fatalf("could not read fixed file: %v", err)
	}
	if on == before {
		t.Error("expected the file on disk to be updated with the guide's fix")
	}

	if len(task.Escalations) != 1 {
		t.Fatalf("expected exactly 1 escalation event, got %d: %+v", len(task.Escalations), task.Escalations)
	}
	ev := task.Escalations[0]
	if !ev.Offered || !ev.Taken || !ev.Succeeded {
		t.Errorf("expected Offered=Taken=Succeeded=true, got %+v", ev)
	}
	if ev.InTokens != 200 || ev.OutTokens != 30 {
		t.Errorf("usage = %+v, want In=200 Out=30", ev)
	}
}

// TestEscalateAfterRetriesExhausted_GuideFailsReturnsFalse confirms that a
// failing guide call (the escalation attempted but could not help) reports
// false rather than silently claiming success - callers must still fail the
// task in that case, same as workOnFile's "local model failed AND the main
// AI could not either" branch.
func TestEscalateAfterRetriesExhausted_GuideFailsReturnsFalse(t *testing.T) {
	guideSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer guideSrv.Close()

	dir := t.TempDir()
	before := "package p\n"
	if err := WriteFileRel(dir, "f.go", before); err != nil {
		t.Fatalf("could not write sample file: %v", err)
	}

	cfg := &Config{
		AutoEscalate: true,
		Providers: []Provider{
			{Name: "mockguide", BaseURL: guideSrv.URL, APIKey: "k", Model: "mock-guide", Enabled: true, Weight: 100},
		},
	}
	task := NewTask("t1", dir, "req")
	task.Changes = []Change{{File: "f.go", Approved: true, Before: before, After: before}}

	ok := escalateAfterRetriesExhausted(cfg, task, nil, nil, nil, "some failure")
	if ok {
		t.Error("expected false when the guide call itself fails")
	}
	if len(task.Escalations) != 1 {
		t.Fatalf("expected exactly 1 escalation event, got %d: %+v", len(task.Escalations), task.Escalations)
	}
	if ev := task.Escalations[0]; !ev.Offered || !ev.Taken || ev.Succeeded {
		t.Errorf("expected Offered=Taken=true Succeeded=false, got %+v", ev)
	}
}
