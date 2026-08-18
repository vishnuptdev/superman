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

func TestGrepScored_SingleWeakOccurrenceWithNoFilenameMatchIsDropped(t *testing.T) {
	// Documents the real floor of the ranking function: a term that appears
	// exactly once, in content only, with no filename signal, does not
	// clear the score-2 floor even when it is the rarest possible term.
	rm := writeRepoFiles(t, map[string]string{
		"auth/security.py":  "def verify_access_token(token):\n    return jwt.decode(token)\n",
		"unrelated/math.py": "def add(a, b):\n    return a + b\n",
	})
	hits := rm.GrepScored([]string{"verify_access_token"}, 5)
	if len(hits) != 0 {
		t.Errorf("expected a single occurrence with no filename match to be dropped, got %+v", hits)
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
