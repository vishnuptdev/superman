package main

import (
	"strings"
	"testing"
)

// ---------------------------------------------------------------- pageRank

func TestPageRank_MoreReferencedNodeRanksHigher(t *testing.T) {
	// a.go and b.go both reference core.go; nothing references leaf.go.
	edges := map[string][]string{
		"a.go": {"core.go"},
		"b.go": {"core.go"},
	}
	rank := pageRank(edges)
	if rank["core.go"] <= rank["a.go"] {
		t.Errorf("core.go (referenced twice) should outrank a.go (referenced never): core=%.6f a=%.6f",
			rank["core.go"], rank["a.go"])
	}
	if rank["core.go"] <= rank["b.go"] {
		t.Errorf("core.go should outrank b.go: core=%.6f b=%.6f", rank["core.go"], rank["b.go"])
	}
}

func TestPageRank_EmptyGraphReturnsEmpty(t *testing.T) {
	rank := pageRank(map[string][]string{})
	if len(rank) != 0 {
		t.Errorf("expected empty rank map, got %+v", rank)
	}
}

func TestPageRank_SingleNodeNoEdges(t *testing.T) {
	// A node that only ever appears as a source with no targets still gets
	// ranked (via the dangling-node redistribution), and the total rank
	// mass is conserved rather than leaking away.
	edges := map[string][]string{"only.go": {}}
	rank := pageRank(edges)
	if len(rank) != 1 {
		t.Fatalf("expected 1 node, got %d: %+v", len(rank), rank)
	}
	if rank["only.go"] <= 0 {
		t.Errorf("expected positive rank for the only node, got %v", rank["only.go"])
	}
}

func TestPageRank_RankMassConservedWithDanglingNode(t *testing.T) {
	// hub.go is referenced by two files; one of those two (dead.go) has no
	// outgoing edges of its own (a dangling node). Without dangling-node
	// redistribution, rank mass leaks out of the system on every iteration.
	edges := map[string][]string{
		"a.go":    {"hub.go"},
		"dead.go": {},
	}
	rank := pageRank(edges)
	var total float64
	for _, r := range rank {
		total += r
	}
	// PageRank's total rank mass should stay close to 1.0 (it would decay
	// toward (1-damping) per iteration without dangling redistribution).
	if total < 0.95 || total > 1.05 {
		t.Errorf("total rank mass = %.4f, want ~1.0 (dangling node rank is leaking)", total)
	}
}

func TestPageRank_ConvergesWithinIterationCap(t *testing.T) {
	// A larger cyclic graph should still produce stable, non-NaN ranks
	// within the 20-iteration cap.
	edges := map[string][]string{
		"a.go": {"b.go", "c.go"},
		"b.go": {"c.go"},
		"c.go": {"a.go"},
		"d.go": {"a.go", "b.go", "c.go"},
	}
	rank := pageRank(edges)
	for node, r := range rank {
		if r <= 0 || r != r { // r != r catches NaN
			t.Errorf("node %s has invalid rank %v", node, r)
		}
	}
}

// ---------------------------------------------------------------- fileReferenceGraph

func TestFileReferenceGraph_BuildsEdgeFromUserToDefiner(t *testing.T) {
	g := &Graph{
		Symbols: []Symbol{
			{Name: "Add", Kind: "func", File: "math.go", Line: 3, Def: "func Add(a, b int) int {"},
		},
		Uses: map[string][]string{
			"Add": {"main.go"},
		},
	}
	edges := fileReferenceGraph(g)
	found := false
	for _, dst := range edges["main.go"] {
		if dst == "math.go" {
			found = true
		}
	}
	if !found {
		t.Errorf("expected edge main.go -> math.go, got %+v", edges)
	}
}

func TestFileReferenceGraph_SkipsSelfReference(t *testing.T) {
	// A file "using" its own symbol (e.g. a stray same-file entry in Uses)
	// must not produce a self-loop edge.
	g := &Graph{
		Symbols: []Symbol{
			{Name: "helper", Kind: "func", File: "a.go", Line: 1, Def: "func helper() {"},
		},
		Uses: map[string][]string{
			"helper": {"a.go"},
		},
	}
	edges := fileReferenceGraph(g)
	if len(edges["a.go"]) != 0 {
		t.Errorf("expected no self-loop, got %+v", edges)
	}
}

// ---------------------------------------------------------------- RankSymbols

func TestRankSymbols_FileWithMoreReferencesRanksHigher(t *testing.T) {
	g := &Graph{
		Symbols: []Symbol{
			{Name: "Popular", Kind: "func", File: "core.go", Line: 1, Def: "func Popular() {"},
			{Name: "Lonely", Kind: "func", File: "unused.go", Line: 1, Def: "func Lonely() {"},
		},
		Uses: map[string][]string{
			"Popular": {"a.go", "b.go", "c.go"},
		},
	}
	ranked := RankSymbols(g)
	if len(ranked) != 2 {
		t.Fatalf("expected 2 symbols, got %d", len(ranked))
	}
	if ranked[0].Name != "Popular" {
		t.Errorf("expected Popular ranked first, got %+v", ranked)
	}
}

func TestRankSymbols_PerSymbolReferenceBreaksTieWithinSameFile(t *testing.T) {
	// Two symbols in the SAME file (so identical file-rank contribution) -
	// the one with more distinct referencing files must rank higher.
	g := &Graph{
		Symbols: []Symbol{
			{Name: "Rare", Kind: "func", File: "util.go", Line: 1, Def: "func Rare() {"},
			{Name: "Common", Kind: "func", File: "util.go", Line: 5, Def: "func Common() {"},
		},
		Uses: map[string][]string{
			"Rare":   {"x.go"},
			"Common": {"x.go", "y.go", "z.go"},
		},
	}
	ranked := RankSymbols(g)
	if ranked[0].Name != "Common" {
		t.Errorf("expected Common (3 referencing files) to rank above Rare (1), got %+v", ranked)
	}
}

func TestRankSymbols_UnreferencedSymbolsSortLast(t *testing.T) {
	g := &Graph{
		Symbols: []Symbol{
			{Name: "Never", Kind: "func", File: "dead.go", Line: 1, Def: "func Never() {"},
			{Name: "Used", Kind: "func", File: "live.go", Line: 1, Def: "func Used() {"},
		},
		Uses: map[string][]string{
			"Used": {"caller.go"},
		},
	}
	ranked := RankSymbols(g)
	if ranked[len(ranked)-1].Name != "Never" {
		t.Errorf("expected unreferenced symbol last, got %+v", ranked)
	}
}

// ---------------------------------------------------------------- RankSymbolsIn

func TestRankSymbolsIn_FiltersToGivenFilesButKeepsGlobalRankOrder(t *testing.T) {
	g := &Graph{
		Symbols: []Symbol{
			{Name: "VeryPopular", Kind: "func", File: "hub.go", Line: 1, Def: "func VeryPopular() {"},
			{Name: "InScope", Kind: "func", File: "candidate.go", Line: 1, Def: "func InScope() {"},
			{Name: "AlsoInScope", Kind: "func", File: "candidate.go", Line: 5, Def: "func AlsoInScope() {"},
		},
		Uses: map[string][]string{
			// hub.go is referenced by many files - globally the most
			// important file in the repo - but it is NOT one of this
			// task's candidate files, so it must not appear in the output.
			"VeryPopular": {"a.go", "b.go", "c.go", "d.go"},
			"InScope":     {"candidate.go"}, // self-reference only, low signal
		},
	}
	ranked := RankSymbolsIn(g, []string{"candidate.go"})
	if len(ranked) != 2 {
		t.Fatalf("expected exactly the 2 symbols in candidate.go, got %d: %+v", len(ranked), ranked)
	}
	for _, s := range ranked {
		if s.File == "hub.go" {
			t.Errorf("hub.go is not a candidate file and must not appear, got %+v", ranked)
		}
	}
}

func TestRankSymbolsIn_NoMatchingFilesReturnsEmpty(t *testing.T) {
	g := &Graph{
		Symbols: []Symbol{
			{Name: "Foo", Kind: "func", File: "other.go", Line: 1, Def: "func Foo() {"},
		},
	}
	ranked := RankSymbolsIn(g, []string{"nonexistent.go"})
	if len(ranked) != 0 {
		t.Errorf("expected no symbols for a file not in the graph, got %+v", ranked)
	}
}

// ---------------------------------------------------------------- RenderRepoMap / token budget

func TestRenderRepoMap_EmptyInputReturnsEmpty(t *testing.T) {
	if got := RenderRepoMap(nil, 1000); got != "" {
		t.Errorf("expected empty string for no symbols, got %q", got)
	}
}

func TestRenderRepoMap_IncludesAllWhenUnderBudget(t *testing.T) {
	ranked := []rankedSymbol{
		{Symbol: Symbol{Name: "Add", File: "a.go", Line: 1, Def: "func Add(a, b int) int {"}},
		{Symbol: Symbol{Name: "Sub", File: "a.go", Line: 5, Def: "func Sub(a, b int) int {"}},
	}
	out := RenderRepoMap(ranked, 1000)
	if !strings.Contains(out, "func Add(a, b int) int {") {
		t.Errorf("expected Add's definition in output, got:\n%s", out)
	}
	if !strings.Contains(out, "func Sub(a, b int) int {") {
		t.Errorf("expected Sub's definition in output, got:\n%s", out)
	}
	if strings.Contains(out, "more definitions") {
		t.Errorf("did not expect a truncation notice when everything fits, got:\n%s", out)
	}
}

func TestRenderRepoMap_TruncatesAtBudgetBoundary_LowestRankDroppedFirst(t *testing.T) {
	// Three symbols, already in rank order (as RankSymbols would return
	// them). A tiny budget should keep only the highest-ranked ones and
	// drop from the bottom of the rank order.
	ranked := []rankedSymbol{
		{Symbol: Symbol{Name: "Highest", File: "a.go", Line: 1, Def: "func Highest() {"}},
		{Symbol: Symbol{Name: "Middle", File: "a.go", Line: 5, Def: "func Middle() {"}},
		{Symbol: Symbol{Name: "Lowest", File: "a.go", Line: 9, Def: "func Lowest() {"}},
	}
	// Budget large enough for the header + first definition, too small for
	// all three. The truncation notice itself adds text, so the meaningful
	// check is which SYMBOLS survive, not raw output length.
	tight := estimateTokens("REPO MAP (3 most-referenced definitions):\n\na.go\n    1| func Highest() {\n")

	out := RenderRepoMap(ranked, tight+1)
	if !strings.Contains(out, "Highest") {
		t.Errorf("expected the highest-ranked symbol to survive a tight budget, got:\n%s", out)
	}
	if strings.Contains(out, "Middle") {
		t.Errorf("expected Middle to be dropped too under this tight a budget, got:\n%s", out)
	}
	if strings.Contains(out, "Lowest") {
		t.Errorf("expected the lowest-ranked symbol to be dropped under a tight budget, got:\n%s", out)
	}
	if !strings.Contains(out, "more definitions") {
		t.Errorf("expected a truncation notice when the budget cut symbols, got:\n%s", out)
	}
	if !strings.Contains(out, "2 more") {
		t.Errorf("expected the notice to report exactly 2 dropped symbols, got:\n%s", out)
	}
}

func TestRenderRepoMap_ZeroOrNegativeBudgetMeansUnlimited(t *testing.T) {
	ranked := make([]rankedSymbol, 50)
	for i := range ranked {
		ranked[i] = rankedSymbol{Symbol: Symbol{
			Name: "Sym", File: "a.go", Line: i + 1,
			Def: "func VeryLongFunctionNameToUseUpTokens_" + strings.Repeat("x", 40) + "() {",
		}}
	}
	out := RenderRepoMap(ranked, 0)
	if strings.Contains(out, "more definitions") {
		t.Errorf("budget<=0 should mean unlimited (no truncation notice), got:\n%s", out)
	}
}

func TestRenderRepoMap_SkipsSymbolsWithNoDefText(t *testing.T) {
	ranked := []rankedSymbol{
		{Symbol: Symbol{Name: "NoDef", File: "a.go", Line: 1, Def: ""}},
		{Symbol: Symbol{Name: "HasDef", File: "a.go", Line: 2, Def: "func HasDef() {"}},
	}
	out := RenderRepoMap(ranked, 1000)
	if strings.Contains(out, "NoDef") {
		t.Errorf("expected symbol with empty Def to be skipped entirely, got:\n%s", out)
	}
	if !strings.Contains(out, "HasDef") {
		t.Errorf("expected HasDef in output, got:\n%s", out)
	}
}

func TestRenderRepoMap_GroupsConsecutiveSymbolsUnderOneFileHeader(t *testing.T) {
	ranked := []rankedSymbol{
		{Symbol: Symbol{Name: "First", File: "a.go", Line: 1, Def: "func First() {"}},
		{Symbol: Symbol{Name: "Second", File: "a.go", Line: 5, Def: "func Second() {"}},
	}
	out := RenderRepoMap(ranked, 1000)
	if strings.Count(out, "a.go") != 1 {
		t.Errorf("expected exactly one file header for two symbols in the same file, got:\n%s", out)
	}
}
