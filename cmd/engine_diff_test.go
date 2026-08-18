package main

import "testing"

// ---------------------------------------------------------------- lcsDiff

// render turns diff ops back into a compact string for easy comparison in
// tests, e.g. " a\n+ b\n- c\n".
func renderOps(ops []diffOp) string {
	out := ""
	for _, op := range ops {
		out += string(op.kind) + op.text + "\n"
	}
	return out
}

func TestLcsDiff(t *testing.T) {
	cases := []struct {
		name string
		a, b []string
		want string
	}{
		{
			name: "identical slices collapse to a single context marker",
			a:    []string{"one", "two", "three"},
			b:    []string{"one", "two", "three"},
			// collapseContext keeps 3 lines of context around each change; with
			// zero changes the whole unchanged run collapses to "...".
			want: " ...\n",
		},
		{
			name: "single line changed in the middle",
			a:    []string{"one", "two", "three"},
			b:    []string{"one", "TWO", "three"},
			want: " one\n-two\n+TWO\n three\n",
		},
		{
			name: "line appended at the end",
			a:    []string{"one", "two"},
			b:    []string{"one", "two", "three"},
			want: " one\n two\n+three\n",
		},
		{
			name: "line removed from the end",
			a:    []string{"one", "two", "three"},
			b:    []string{"one", "two"},
			want: " one\n two\n-three\n",
		},
		{
			name: "everything replaced",
			a:    []string{"old1", "old2"},
			b:    []string{"new1", "new2"},
			want: "-old1\n-old2\n+new1\n+new2\n",
		},
		{
			name: "empty before, content after is a pure insert",
			a:    []string{},
			b:    []string{"new"},
			want: "+new\n",
		},
		{
			name: "content before, empty after is a pure delete",
			a:    []string{"old"},
			b:    []string{},
			want: "-old\n",
		},
		{
			name: "both empty produces no ops",
			a:    []string{},
			b:    []string{},
			want: "",
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := renderOps(lcsDiff(c.a, c.b))
			if got != c.want {
				t.Errorf("got:\n%s\nwant:\n%s", got, c.want)
			}
		})
	}
}

func TestLcsDiff_ContextCollapsedOnLongUnchangedRuns(t *testing.T) {
	// collapseContext(ops, 3) should reduce a long run of unchanged lines to
	// "..." once it is more than 3 lines away from any change.
	a := []string{"1", "2", "3", "4", "5", "6", "7", "8", "9", "10", "CHANGE"}
	b := []string{"1", "2", "3", "4", "5", "6", "7", "8", "9", "10", "CHANGED"}
	ops := lcsDiff(a, b)

	sawEllipsis := false
	for _, op := range ops {
		if op.kind == ' ' && op.text == "..." {
			sawEllipsis = true
		}
	}
	if !sawEllipsis {
		t.Errorf("expected collapsed context marker '...' in ops: %+v", ops)
	}
}

// ---------------------------------------------------------------- makeDiff

func TestMakeDiff_NoChangeReturnsEmpty(t *testing.T) {
	if got := makeDiff("f.go", "same\n", "same\n"); got != "" {
		t.Errorf("expected empty diff for identical content, got %q", got)
	}
}

func TestMakeDiff_IncludesHeaderAndChangedLine(t *testing.T) {
	got := makeDiff("f.go", "a\nb\n", "a\nB\n")
	if got == "" {
		t.Fatal("expected non-empty diff")
	}
	wantHeader := "--- f.go\n+++ f.go\n"
	if len(got) < len(wantHeader) || got[:len(wantHeader)] != wantHeader {
		t.Errorf("missing expected header, got:\n%s", got)
	}
}
