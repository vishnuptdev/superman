package main

import (
	"encoding/json"
	"testing"
)

// ---------------------------------------------------------------- extractJSON

func TestExtractJSON(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "bare object",
			in:   `{"a":1}`,
			want: `{"a":1}`,
		},
		{
			name: "wrapped in prose",
			in:   "Here is the instruction:\n```json\n{\"a\":1}\n```\nLet me know if you need more.",
			want: `{"a":1}`,
		},
		{
			name: "nested braces",
			in:   `{"steps":[{"file":"a.go","instruction":"do {x}"}]}`,
			want: `{"steps":[{"file":"a.go","instruction":"do {x}"}]}`,
		},
		{
			name: "braces inside strings ignored",
			in:   `{"note":"use {curly} braces in prose"}`,
			want: `{"note":"use {curly} braces in prose"}`,
		},
		{
			name: "escaped quote inside string does not break scan",
			in:   `{"note":"she said \"hi {there}\""}`,
			want: `{"note":"she said \"hi {there}\""}`,
		},
		{
			name: "leading and trailing prose stripped",
			in:   "sure, here you go: {\"ok\":true} thanks!",
			want: `{"ok":true}`,
		},
		{
			name: "think block stripped before scanning",
			in:   "<think>reasoning about the task</think>{\"ok\":true}",
			want: `{"ok":true}`,
		},
		{
			name: "no object present returns trimmed input",
			in:   "  no json here  ",
			want: "no json here",
		},
		{
			name: "unbalanced braces returns best-effort remainder",
			in:   `{"a":1`,
			want: `{"a":1`,
		},
		{
			// A guide that ignores "reply with JSON only" and answers with a
			// code block still has a '{' in it (the function body) before any
			// real JSON. Taking the first brace blindly extracts Go/JS code,
			// not JSON - this is the exact shape of a real Anthropic
			// claude-opus-5 response observed in practice.
			name: "code block brace before real JSON is skipped in favour of the valid one",
			in: "Here's what you need:\n\nfunc TestAdd(t *testing.T) {\n\tAdd(2, 3)\n}\n\n" +
				`{"summary":"add TestAdd","steps":[{"file":"a_test.go","action":"modify","instruction":"add it","must_have":["TestAdd"]}]}`,
			want: `{"summary":"add TestAdd","steps":[{"file":"a_test.go","action":"modify","instruction":"add it","must_have":["TestAdd"]}]}`,
		},
		{
			// A code-block brace with no real JSON anywhere in the reply
			// cannot be recovered by extraction - there is nothing valid to
			// find. This documents that extractJSON returns its best-effort
			// (first) candidate rather than silently producing something
			// that looks plausible; the caller's json.Unmarshal is expected
			// to fail on it, which is what triggers AskGuideJSON's retry.
			name: "prose with only a non-JSON brace returns that as the best-effort candidate",
			in:   "file: a_test.go\n     1: func TestAdd(t *testing.T) {\n     2:     Add(2, 3)\n     3: }",
			want: "{\n     2:     Add(2, 3)\n     3: }",
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := extractJSON(c.in)
			if got != c.want {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
}

// ---------------------------------------------------------------- Plan unmarshalling

func TestPlanUnmarshal_FullPlan(t *testing.T) {
	raw := `{
		"already_done": false,
		"need_files": [],
		"question": "",
		"summary": "add retry logic",
		"steps": [
			{"file": "a.go", "action": "modify", "instruction": "wrap in retry", "must_have": ["retry"]}
		]
	}`
	var p Plan
	if err := json.Unmarshal([]byte(extractJSON(raw)), &p); err != nil {
		t.Fatalf("unmarshal failed: %v", err)
	}
	if p.AlreadyDone {
		t.Error("expected AlreadyDone = false")
	}
	if p.Summary != "add retry logic" {
		t.Errorf("summary = %q", p.Summary)
	}
	if len(p.Steps) != 1 {
		t.Fatalf("expected 1 step, got %d", len(p.Steps))
	}
	s := p.Steps[0]
	if s.File != "a.go" || s.Action != "modify" || s.Instruction != "wrap in retry" {
		t.Errorf("unexpected step: %+v", s)
	}
	if len(s.MustHave) != 1 || s.MustHave[0] != "retry" {
		t.Errorf("unexpected must_have: %v", s.MustHave)
	}
}

func TestPlanUnmarshal_AlreadyDone(t *testing.T) {
	raw := `{"already_done": true, "summary": "already wrapped", "steps": []}`
	var p Plan
	if err := json.Unmarshal([]byte(extractJSON(raw)), &p); err != nil {
		t.Fatalf("unmarshal failed: %v", err)
	}
	if !p.AlreadyDone {
		t.Error("expected AlreadyDone = true")
	}
	if len(p.Steps) != 0 {
		t.Errorf("expected no steps, got %d", len(p.Steps))
	}
}

func TestPlanUnmarshal_NeedFiles(t *testing.T) {
	raw := `{"need_files": ["b.go", "c.go"], "steps": []}`
	var p Plan
	if err := json.Unmarshal([]byte(extractJSON(raw)), &p); err != nil {
		t.Fatalf("unmarshal failed: %v", err)
	}
	if len(p.NeedFiles) != 2 || p.NeedFiles[0] != "b.go" || p.NeedFiles[1] != "c.go" {
		t.Errorf("unexpected need_files: %v", p.NeedFiles)
	}
}

func TestPlanUnmarshal_Question(t *testing.T) {
	raw := `{"question": "which endpoint do you mean?", "steps": []}`
	var p Plan
	if err := json.Unmarshal([]byte(extractJSON(raw)), &p); err != nil {
		t.Fatalf("unmarshal failed: %v", err)
	}
	if p.Question != "which endpoint do you mean?" {
		t.Errorf("question = %q", p.Question)
	}
}

func TestPlanUnmarshal_MalformedFromModelWrapping(t *testing.T) {
	raw := "Sure, here's the plan:\n```json\n" +
		`{"summary":"fix bug","steps":[{"file":"x.py","action":"modify","instruction":"fix it","must_have":[]}]}` +
		"\n```\nHope that helps!"
	var p Plan
	if err := json.Unmarshal([]byte(extractJSON(raw)), &p); err != nil {
		t.Fatalf("unmarshal failed: %v", err)
	}
	if p.Summary != "fix bug" || len(p.Steps) != 1 {
		t.Errorf("unexpected plan: %+v", p)
	}
}
