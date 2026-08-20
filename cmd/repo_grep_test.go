package main

import (
	"os"
	"path/filepath"
	"testing"
)

// writeRepoFiles creates a temp dir populated with the given path->content
// map and returns a RepoMap built over it, mirroring what BuildRepoMap
// would produce for a real project.
func writeRepoFiles(t *testing.T, files map[string]string) *RepoMap {
	t.Helper()
	root := t.TempDir()
	rm := &RepoMap{Root: root}
	for rel, content := range files {
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		rm.Files = append(rm.Files, FileInfo{Path: rel, Size: int64(len(content))})
	}
	return rm
}

// GrepScored weights each term by rarity across the corpus (document
// frequency): a term in <=30% of files gets weight 1.0 ("rare and
// informative"), 30-60% gets 0.4, >60% gets 0.05 ("near-useless"). Score is
// int(weight * occurrences [+ 30*weight if the term is in the filename]),
// and results below a relative cutoff (best/3, floor 2) are dropped. These
// fixtures use a 4-file corpus so a term appearing in exactly one file lands
// in the informative (<=30% document frequency) tier, matching how a real
// project-sized candidate pool behaves.

func TestGrepScored_RareRepeatedTermRanksDefinitionFileHighest(t *testing.T) {
	rm := writeRepoFiles(t, map[string]string{
		"auth/security.py": "def verify_access_token(token):\n" +
			"    verify_access_token(token)\n" +
			"    return verify_access_token\n",
		"unrelated/a.py": "def foo(): pass\n",
		"unrelated/b.py": "def bar(): pass\n",
		"unrelated/c.py": "def baz(): pass\n",
	})

	hits := rm.GrepScored([]string{"verify_access_token"}, 5)
	if len(hits) == 0 {
		t.Fatal("expected at least one hit")
	}
	if hits[0].Path != "auth/security.py" {
		t.Errorf("top hit = %q, want auth/security.py (hits: %+v)", hits[0].Path, hits)
	}
	for _, h := range hits {
		if h.Path == "unrelated/a.py" {
			t.Errorf("unrelated file should not match: %+v", hits)
		}
	}
}

func TestGrepScored_FilenameMatchOutranksBodyMentionOnly(t *testing.T) {
	rm := writeRepoFiles(t, map[string]string{
		"app/webhook.py": "def handler():\n    pass\n",
		"app/other.py":   "def something():\n    pass\n",
	})

	hits := rm.GrepScored([]string{"webhook"}, 5)
	if len(hits) == 0 {
		t.Fatal("expected hits")
	}
	if hits[0].Path != "app/webhook.py" {
		t.Errorf("expected filename match to rank first, got %+v", hits)
	}
	for _, h := range hits {
		if h.Path == "app/other.py" {
			t.Errorf("file with no mention at all should not match: %+v", hits)
		}
	}
}

func TestGrepScored_NoMatchesReturnsEmpty(t *testing.T) {
	rm := writeRepoFiles(t, map[string]string{
		"x.py": "def foo(): pass\n",
	})
	hits := rm.GrepScored([]string{"zzz_nonexistent_term"}, 5)
	if len(hits) != 0 {
		t.Errorf("expected no hits, got %+v", hits)
	}
}

func TestGrepScored_RelativeCutoffDropsWeakMatches(t *testing.T) {
	rm := writeRepoFiles(t, map[string]string{
		// target.py: filename match AND heavy repetition -> high score.
		"target.py": "target target target target target target\n",
		// weak.py: the term appears just once, no filename match -> should
		// fall below the relative cutoff (best/3) once target.py's score
		// pulls the bar up.
		"weak.py": "mentions target once\n",
		"c.py":    "def c(): pass\n",
		"d.py":    "def d(): pass\n",
	})
	hits := rm.GrepScored([]string{"target"}, 5)
	if len(hits) == 0 {
		t.Fatal("expected at least the strong match")
	}
	if hits[0].Path != "target.py" {
		t.Errorf("expected target.py first, got %+v", hits)
	}
	for _, h := range hits {
		if h.Path == "weak.py" {
			t.Errorf("expected weak.py to be cut off as noise, got %+v", hits)
		}
	}
}

func TestGrepScored_SingleOccurrenceWithNoFilenameMatchStillSurfacesAsSoleCandidate(t *testing.T) {
	// The relative-cutoff floor exists to filter noise when several
	// documents score - with only one candidate document there is nothing
	// to filter against, so a rare term's only real occurrence must still
	// surface rather than being discarded outright. A guide asked about a
	// symbol that appears exactly once in the whole project should still be
	// shown that file, not nothing.
	//
	// Four files (not two) so "verify_access_token"'s document frequency
	// (1/4 = 0.25) lands in the rare/informative weight tier (<=0.3) rather
	// than the weaker 0.4 tier a smaller corpus would give it - a single
	// occurrence needs that stronger weight to round to a nonzero score at
	// all, since int(0.4*1 + 0.5) still rounds down to 0.
	rm := writeRepoFiles(t, map[string]string{
		"auth/security.py": "def verify_access_token(token):\n    return jwt.decode(token)\n",
		"unrelated/a.py":   "def foo(): pass\n",
		"unrelated/b.py":   "def bar(): pass\n",
		"unrelated/c.py":   "def baz(): pass\n",
	})
	hits := rm.GrepScored([]string{"verify_access_token"}, 5)
	if len(hits) != 1 || hits[0].Path != "auth/security.py" {
		t.Errorf("expected the sole matching file to surface, got %+v", hits)
	}
}

// TestGrepScored_WeakSingleOccurrenceStillDroppedEvenAsSoleCandidate documents
// the floor that remains even after the sole-candidate bypass: a term whose
// document frequency lands it in the weaker 0.4 weight tier, matched only
// once, rounds to a zero contribution and is filtered as noise - being the
// only candidate does not rescue a signal too weak to be one in the first
// place. This is the boundary the fix does NOT cross.
func TestGrepScored_WeakSingleOccurrenceStillDroppedEvenAsSoleCandidate(t *testing.T) {
	rm := writeRepoFiles(t, map[string]string{
		"auth/security.py":  "def verify_access_token(token):\n    return jwt.decode(token)\n",
		"unrelated/math.py": "def add(a, b):\n    return a + b\n",
	})
	hits := rm.GrepScored([]string{"verify_access_token"}, 5)
	if len(hits) != 0 {
		t.Errorf("expected a weight-0.4 single occurrence to still round to zero and be dropped, got %+v", hits)
	}
}

func TestGrep_ReturnsPathsOnly(t *testing.T) {
	rm := writeRepoFiles(t, map[string]string{
		"marker_term.py": "def marker_term(): pass\n",
		"a.py":           "def a(): pass\n",
		"b.py":           "def b(): pass\n",
		"c.py":           "def c(): pass\n",
	})
	paths := rm.Grep([]string{"marker_term"}, 5)
	if len(paths) != 1 || paths[0] != "marker_term.py" {
		t.Errorf("got %v, want [marker_term.py]", paths)
	}
}
