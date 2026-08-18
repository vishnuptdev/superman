package main

import (
	"strings"
	"testing"
)

// ---------------------------------------------------------------- applyLineEdits

func TestApplyLineEdits(t *testing.T) {
	cases := []struct {
		name     string
		original string
		response string
		want     string
		wantN    int
		wantErr  bool
	}{
		{
			name:     "single replace block",
			original: "line1\nline2\nline3\n",
			response: "@@ REPLACE 2-2 @@\nCHANGED\n@@ END @@\n",
			want:     "line1\nCHANGED\nline3\n",
			wantN:    1,
		},
		{
			name:     "insert via replace-with-self-plus-new",
			original: "a\nb\nc\n",
			response: "@@ REPLACE 2-2 @@\nb\nNEW\n@@ END @@\n",
			want:     "a\nb\nNEW\nc\n",
			wantN:    1,
		},
		{
			name:     "multiple blocks applied high-to-low",
			original: "1\n2\n3\n4\n5\n",
			response: "@@ REPLACE 4-4 @@\nFOUR\n@@ END @@\n@@ REPLACE 1-1 @@\nONE\n@@ END @@\n",
			want:     "ONE\n2\n3\nFOUR\n5\n",
			wantN:    2,
		},
		{
			name:     "range replace multiple lines with fewer",
			original: "a\nb\nc\nd\ne\n",
			response: "@@ REPLACE 2-4 @@\nX\n@@ END @@\n",
			want:     "a\nX\ne\n",
			wantN:    1,
		},
		{
			name:     "no blocks found",
			original: "a\nb\n",
			response: "just prose, no blocks here",
			wantErr:  true,
		},
		{
			name:     "range out of bounds",
			original: "a\nb\n",
			response: "@@ REPLACE 5-6 @@\nX\n@@ END @@\n",
			wantErr:  true,
		},
		{
			name:     "to before from is invalid",
			original: "a\nb\nc\n",
			response: "@@ REPLACE 3-1 @@\nX\n@@ END @@\n",
			wantErr:  true,
		},
		{
			name:     "missing END marker falls back to rest of response",
			original: "a\nb\nc\n",
			response: "@@ REPLACE 2-2 @@\nCHANGED",
			want:     "a\nCHANGED\nc\n",
			wantN:    1,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, n, err := applyLineEdits(c.original, c.response)
			if c.wantErr {
				if err == nil {
					t.Fatalf("expected error, got result %q", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != c.want {
				t.Errorf("got:\n%q\nwant:\n%q", got, c.want)
			}
			if n != c.wantN {
				t.Errorf("applied count = %d, want %d", n, c.wantN)
			}
		})
	}
}

func TestApplyLineEdits_PreservesTrailingNewline(t *testing.T) {
	original := "a\nb\n"
	response := "@@ REPLACE 1-1 @@\nA\n@@ END @@\n"
	got, _, err := applyLineEdits(original, response)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(got, "\n") {
		t.Errorf("expected trailing newline preserved, got %q", got)
	}
}

// ---------------------------------------------------------------- applyEditBlocks

func TestApplyEditBlocks(t *testing.T) {
	cases := []struct {
		name     string
		original string
		response string
		want     string
		wantN    int
		wantErr  bool
	}{
		{
			name:     "single unambiguous match",
			original: "func foo() {\n\treturn 1\n}\n",
			response: "<<<<<<<\n\treturn 1\n=======\n\treturn 2\n>>>>>>>\n",
			want:     "func foo() {\n\treturn 2\n}\n",
			wantN:    1,
		},
		{
			name:     "empty search means append",
			original: "line1\n",
			response: "<<<<<<<\n=======\nAPPENDED\n>>>>>>>\n",
			want:     "line1\n\nAPPENDED\n",
			wantN:    1,
		},
		{
			name:     "no blocks in response",
			original: "line1\n",
			response: "no diff markers here",
			wantErr:  true,
		},
		{
			name:     "search text matches more than once is ambiguous",
			original: "x = 1\nx = 1\n",
			response: "<<<<<<<\nx = 1\n=======\nx = 2\n>>>>>>>\n",
			wantErr:  true,
		},
		{
			name:     "search text absent falls through to loose/anchor matching and fails",
			original: "totally different content\n",
			response: "<<<<<<<\nnot present anywhere\n=======\nreplacement\n>>>>>>>\n",
			wantErr:  true,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, n, err := applyEditBlocks(c.original, c.response)
			if c.wantErr {
				if err == nil {
					t.Fatalf("expected error, got result %q", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != c.want {
				t.Errorf("got:\n%q\nwant:\n%q", got, c.want)
			}
			if n != c.wantN {
				t.Errorf("applied count = %d, want %d", n, c.wantN)
			}
		})
	}
}

func TestApplyEditBlocks_MultipleBlocksInOneResponse(t *testing.T) {
	original := "a\nb\nc\n"
	response := "<<<<<<<\na\n=======\nA\n>>>>>>>\n<<<<<<<\nc\n=======\nC\n>>>>>>>\n"
	got, n, err := applyEditBlocks(original, response)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Errorf("applied = %d, want 2", n)
	}
	want := "A\nb\nC\n"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// ---------------------------------------------------------------- looseReplace

func TestLooseReplace(t *testing.T) {
	cases := []struct {
		name    string
		content string
		search  string
		replace string
		wantOK  bool
		want    string
	}{
		{
			name:    "matches despite whitespace drift, preserves file indent",
			content: "func foo() {\n    return 1\n}\n",
			search:  "  return 1  ", // single line, extra/wrong spacing
			replace: "return 2",
			wantOK:  true,
			want:    "func foo() {\n    return 2\n}\n",
		},
		{
			name:    "preserves original indentation on first replaced line",
			content: "if true {\n\t\tdoThing()\n}\n",
			search:  "doThing()", // no leading whitespace at all
			replace: "doOtherThing()",
			wantOK:  true,
			want:    "if true {\n\t\tdoOtherThing()\n}\n",
		},
		{
			name:    "no match returns false",
			content: "abc\ndef\n",
			search:  "xyz",
			replace: "123",
			wantOK:  false,
		},
		{
			name:    "ambiguous multiple matches returns false",
			content: "dup\ndup\n",
			search:  "dup",
			replace: "single",
			wantOK:  false,
		},
		{
			name:    "empty search returns false",
			content: "abc\n",
			search:  "",
			replace: "x",
			wantOK:  false,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, ok := looseReplace(c.content, c.search, c.replace)
			if ok != c.wantOK {
				t.Fatalf("ok = %v, want %v (got=%q)", ok, c.wantOK, got)
			}
			if ok && got != c.want {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
}

// ---------------------------------------------------------------- anchorReplace

func TestAnchorReplace(t *testing.T) {
	cases := []struct {
		name    string
		content string
		search  string
		replace string
		wantOK  bool
		want    string
	}{
		{
			name: "matches on drifted interior whitespace",
			content: "func foo() {\n" +
				"\tx := 1\n" +
				"\ty := 2\n" +
				"\treturn x + y\n" +
				"}\n",
			search: "x := 1\n" +
				"y  :=  2\n" + // interior whitespace drift
				"return x + y",
			replace: "x := 10\ny := 20\nreturn x + y",
			wantOK:  true,
			want: "func foo() {\n" +
				"\tx := 10\n" +
				"y := 20\n" +
				"return x + y\n" +
				"}\n",
		},
		{
			name:    "single line search is rejected (handled elsewhere)",
			content: "a\nb\nc\n",
			search:  "b",
			replace: "B",
			wantOK:  false,
		},
		{
			name: "ambiguous endpoints (matches twice) refused",
			content: "start\nmid\nend\n" +
				"start\nmid\nend\n",
			search:  "start\nend",
			replace: "X",
			wantOK:  false,
		},
		{
			name:    "endpoints not found",
			content: "one\ntwo\nthree\n",
			search:  "nope\nnever",
			replace: "X",
			wantOK:  false,
		},
		{
			name: "interior mismatch below threshold refused",
			content: "begin\n" +
				"totally unrelated line\n" +
				"another unrelated line\n" +
				"finish\n",
			search:  "begin\nexpected interior one\nexpected interior two\nfinish",
			replace: "X",
			wantOK:  false,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, ok := anchorReplace(c.content, c.search, c.replace)
			if ok != c.wantOK {
				t.Fatalf("ok = %v, want %v (got=%q)", ok, c.wantOK, got)
			}
			if ok && got != c.want {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
}

// ---------------------------------------------------------------- looksLikeWholeFile

func TestLooksLikeWholeFile(t *testing.T) {
	before := "package main\n\nfunc main() {\n\tprintln(\"hi\")\n}\n"

	cases := []struct {
		name   string
		out    string
		wantOK bool
	}{
		{
			name:   "plausible full rewrite accepted",
			out:    "package main\n\nfunc main() {\n\tprintln(\"bye\")\n}\n",
			wantOK: true,
		},
		{
			name:   "empty output rejected",
			out:    "",
			wantOK: false,
		},
		{
			name:   "diff markers present rejected",
			out:    "<<<<<<<\nsomething\n>>>>>>>\n",
			wantOK: false,
		},
		{
			name:   "prose reply rejected",
			out:    "Here is the updated file:\npackage main\n",
			wantOK: false,
		},
		{
			name:   "wildly different size rejected",
			out:    "x",
			wantOK: false,
		},
		{
			name:   "does not share opening structure rejected",
			out:    strings.Repeat("y\n", 20),
			wantOK: false,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, ok := looksLikeWholeFile(c.out, before)
			if ok != c.wantOK {
				t.Errorf("ok = %v, want %v", ok, c.wantOK)
			}
		})
	}
}
