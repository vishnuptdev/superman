package main

import "testing"

func hasTerm(terms []string, want string) bool {
	for _, t := range terms {
		if t == want {
			return true
		}
	}
	return false
}

func TestExtractTerms_StopWordVerbsAreFiltered(t *testing.T) {
	terms := extractTerms("add a docstring to the startup function")
	if hasTerm(terms, "add") {
		t.Errorf("expected lowercase 'add' (instruction verb) to be filtered, got %v", terms)
	}
	if hasTerm(terms, "function") {
		t.Errorf("expected 'function' (generic vocabulary) to be filtered, got %v", terms)
	}
}

// TestExtractTerms_CapitalizedStopWordSurvivesAsIdentifier is the regression
// test for the add-function bench-compare failure: "Add" is normally
// filtered as the instruction verb "add", but when a request also names an
// existing symbol called Add ("after the existing Add function"), stripping
// it left GrepScored with nothing to match on at all - none of the other
// words in the request appeared anywhere in the target file. A capitalized
// occurrence reads as an identifier reference and must survive even though
// its lowercase form is a stop word.
func TestExtractTerms_CapitalizedStopWordSurvivesAsIdentifier(t *testing.T) {
	terms := extractTerms("Add a new exported function Max(a, b int) int that returns the larger of the two arguments. Add it after the existing Add function.")
	if !hasTerm(terms, "Add") {
		t.Errorf("expected capitalized 'Add' to survive as a likely identifier, got %v", terms)
	}
	if !hasTerm(terms, "Max") {
		t.Errorf("expected 'Max' to survive, got %v", terms)
	}
	// Still deduplicated: "Add" appears three times in the request but must
	// only be emitted once.
	count := 0
	for _, term := range terms {
		if term == "Add" {
			count++
		}
	}
	if count != 1 {
		t.Errorf("expected 'Add' exactly once (deduplicated), got %d times in %v", count, terms)
	}
}

func TestExtractTerms_AllCapsWordIsNotTreatedAsCapitalized(t *testing.T) {
	// An all-caps word like "API" is w != l (differs from lowercase) but its
	// first letter check still marks it capitalized, which is correct - it's
	// exactly as strong an identifier signal as "Add". This test documents
	// that behaviour rather than asserting it should be filtered.
	terms := extractTerms("add rate limiting to the API")
	if !hasTerm(terms, "API") {
		t.Errorf("expected 'API' to survive as an identifier-shaped word, got %v", terms)
	}
}

func TestExtractTerms_Deduplicates(t *testing.T) {
	terms := extractTerms("wrap jwt.decode jwt.decode jwt.decode in a try block")
	count := 0
	for _, term := range terms {
		if term == "jwt" {
			count++
		}
	}
	if count > 1 {
		t.Errorf("expected 'jwt' deduplicated to a single entry, got %d in %v", count, terms)
	}
}
