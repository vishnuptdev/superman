package main

import "testing"

func TestCheckSyntax_Go(t *testing.T) {
	valid := "package main\n\nfunc main() {\n\tprintln(\"hi\")\n}\n"
	if err := CheckSyntax("f.go", valid); err != nil {
		t.Errorf("expected valid Go to pass, got: %v", err)
	}

	invalid := "package main\n\nfunc main( {\n"
	if err := CheckSyntax("f.go", invalid); err == nil {
		t.Error("expected invalid Go to fail syntax check")
	}
}

func TestCheckSyntax_Python(t *testing.T) {
	valid := "def foo():\n    return 1\n"
	if err := CheckSyntax("f.py", valid); err != nil {
		t.Errorf("expected valid Python to pass, got: %v", err)
	}

	invalid := "def foo(:\n    return 1\n"
	if err := CheckSyntax("f.py", invalid); err == nil {
		t.Error("expected invalid Python to fail syntax check")
	}
}

func TestCheckSyntax_JavaScript(t *testing.T) {
	valid := "function foo() {\n  return 1;\n}\n"
	if err := CheckSyntax("f.js", valid); err != nil {
		t.Errorf("expected valid JS to pass, got: %v", err)
	}

	invalid := "function foo( {\n  return 1;\n"
	if err := CheckSyntax("f.js", invalid); err == nil {
		t.Error("expected invalid JS to fail syntax check")
	}
}

func TestCheckSyntax_JSON(t *testing.T) {
	if err := CheckSyntax("f.json", `{"a": 1, "b": [1,2,3]}`); err != nil {
		t.Errorf("expected valid JSON to pass, got: %v", err)
	}
	if err := CheckSyntax("f.json", `{"a": 1, "b": [1,2,3]`); err == nil {
		t.Error("expected truncated JSON to fail")
	}
	if err := CheckSyntax("f.json", `{"a": 1}}`); err == nil {
		t.Error("expected over-closed JSON to fail")
	}
}

func TestCheckSyntax_UnknownExtensionFallsBackToBalanceCheck(t *testing.T) {
	// .txt has no dedicated checker, so CheckSyntax falls back to the
	// language-agnostic bracket-balance check.
	if err := CheckSyntax("notes.txt", "balanced (parens) and [brackets] {ok}"); err != nil {
		t.Errorf("expected balanced content to pass, got: %v", err)
	}
	if err := CheckSyntax("notes.txt", "unbalanced (parens"); err == nil {
		t.Error("expected unbalanced content to fail")
	}
}

func TestCheckSyntax_BalancedIgnoresBracketsInStringsAndComments(t *testing.T) {
	// A string containing an unmatched bracket character should not trip the
	// balance checker - it's data, not structure.
	content := `x = "unmatched ( paren in a string"` + "\n# a comment with a { brace\n"
	if err := CheckSyntax("notes.txt", content); err != nil {
		t.Errorf("expected content with brackets-in-strings/comments to pass, got: %v", err)
	}
}

func TestCheckSyntax_EmptyContent(t *testing.T) {
	// An empty .go file is not valid Go (gofmt rejects it - there's no
	// package clause), so this must fail rather than be silently accepted.
	if err := CheckSyntax("f.go", ""); err == nil {
		t.Error("expected empty Go content to fail (missing package clause)")
	}
	// The language-agnostic balance checker has nothing to unbalance, so an
	// unknown extension with empty content is valid.
	if err := CheckSyntax("notes.txt", ""); err != nil {
		t.Errorf("expected empty content with no checker to pass balance check, got: %v", err)
	}
}
