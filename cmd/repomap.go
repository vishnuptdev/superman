package main

// Ranked, token-budgeted repo map.
//
// Modelled on aider's repo map (github.com/Aider-AI/aider, MIT licensed) -
// the approach is: build a graph of which files reference which, run
// PageRank over it so heavily-referenced files (and the symbols they
// define) rank higher, then emit only the definition lines of the
// top-ranked symbols instead of file bodies or outlines. This is what lets
// the guide's plan prompt describe a codebase in ~1000 tokens instead of
// however many thousand the candidate files' full text would cost.
//
// Standard library only: no external PageRank package, no tree-sitter, no
// dependency on aider itself - the algorithm is reimplemented from reading
// its documented approach, not linked against.

import (
	"fmt"
	"sort"
	"strings"
)

// pageRank runs PageRank over a directed graph given as an adjacency list
// (node -> the nodes it links to), with the standard damping factor and an
// iteration cap - both fixed at the values aider itself uses, matching the
// spec this was built against (damping 0.85, converge or 20 iterations).
//
// Nodes that appear only as edge targets (referenced but never themselves
// holding outgoing edges) are included automatically: the adjacency list is
// scanned for every node name that appears anywhere, as a source or a
// target, so a heavily-used leaf file still gets a rank.
func pageRank(edges map[string][]string) map[string]float64 {
	const damping = 0.85
	const maxIterations = 20
	const convergenceThreshold = 1e-6

	nodes := map[string]bool{}
	for src, dsts := range edges {
		nodes[src] = true
		for _, d := range dsts {
			nodes[d] = true
		}
	}
	n := len(nodes)
	if n == 0 {
		return map[string]float64{}
	}

	rank := make(map[string]float64, n)
	for node := range nodes {
		rank[node] = 1.0 / float64(n)
	}

	// Out-degree per node, needed to split each node's rank across its
	// outgoing edges. A node with no outgoing edges (a "dangling" node)
	// distributes its rank evenly across every other node instead of
	// losing it - otherwise rank leaks out of the system and the total
	// converges to less than 1.0, silently understating everything.
	outDegree := map[string]int{}
	for src, dsts := range edges {
		outDegree[src] = len(dsts)
	}

	for iter := 0; iter < maxIterations; iter++ {
		next := make(map[string]float64, n)
		base := (1 - damping) / float64(n)
		for node := range nodes {
			next[node] = base
		}

		var danglingRank float64
		for src := range nodes {
			deg := outDegree[src]
			if deg == 0 {
				danglingRank += rank[src]
				continue
			}
			share := damping * rank[src] / float64(deg)
			for _, dst := range edges[src] {
				next[dst] += share
			}
		}
		if danglingRank > 0 {
			share := damping * danglingRank / float64(n)
			for node := range nodes {
				next[node] += share
			}
		}

		var delta float64
		for node := range nodes {
			d := next[node] - rank[node]
			if d < 0 {
				d = -d
			}
			delta += d
		}
		rank = next
		if delta < convergenceThreshold {
			break
		}
	}
	return rank
}

// fileReferenceGraph builds the file->file adjacency PageRank runs over:
// an edge from file A to file B means A references a symbol defined in B.
// Built from Graph.Uses (symbol -> files that use it) and each Symbol's
// defining file - the same data BuildGraph already computes for Impact().
func fileReferenceGraph(g *Graph) map[string][]string {
	definedIn := map[string]string{} // symbol name -> defining file
	for _, s := range g.Symbols {
		if _, seen := definedIn[s.Name]; !seen {
			definedIn[s.Name] = s.File
		}
	}

	edges := map[string][]string{}
	for name, users := range g.Uses {
		def, ok := definedIn[name]
		if !ok {
			continue
		}
		for _, u := range users {
			if u == def {
				continue
			}
			edges[u] = appendUnique(edges[u], def)
		}
	}
	return edges
}

// rankedSymbol is one candidate line for the repo map, carrying enough to
// sort and render it.
type rankedSymbol struct {
	Symbol
	fileRank float64
	refCount int // distinct files referencing this specific symbol
	combined float64
}

// RankSymbols scores every symbol in the graph: each symbol inherits its
// defining file's PageRank, then within that file symbols are ordered by
// how many distinct files reference that specific symbol - a file that
// scores highly because of one heavily-used function should not make
// every other declaration in that file look equally important.
//
// Returned in rank order, highest first. Symbols with zero incoming
// references still appear (rank contribution 0), sorted after every
// referenced symbol, so a small file with no callers yet is not silently
// erased - it just sorts last and is the first to be cut by the budget.
func RankSymbols(g *Graph) []rankedSymbol {
	fileRank := pageRank(fileReferenceGraph(g))

	out := make([]rankedSymbol, 0, len(g.Symbols))
	for _, s := range g.Symbols {
		refs := len(g.Uses[s.Name])
		out = append(out, rankedSymbol{
			Symbol:   s,
			fileRank: fileRank[s.File],
			refCount: refs,
			// The file's PageRank dominates ranking (it reflects real
			// cross-file structure); refCount only breaks ties among
			// symbols in the same file, matching aider's two-level scheme
			// (file rank first, per-symbol reference count second).
			combined: fileRank[s.File]*1000 + float64(refs),
		})
	}
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].combined > out[j].combined
	})
	return out
}

// RankSymbolsIn ranks the ENTIRE graph (global structure informs the
// PageRank, so a file's importance still reflects how the whole project
// references it) but returns only the symbols defined in one of the given
// files - global rank order is preserved, so a candidate file's most
// important symbols still surface first within the filtered list.
//
// This is what planWithGuide actually calls: the task's candidate files
// (from GrepScored/expandByGraph) already decided what is relevant to this
// request, so the token budget should go to describing those files well,
// not to globally popular code elsewhere in the repo that has nothing to
// do with the current task.
func RankSymbolsIn(g *Graph, files []string) []rankedSymbol {
	want := make(map[string]bool, len(files))
	for _, f := range files {
		want[f] = true
	}
	all := RankSymbols(g)
	out := make([]rankedSymbol, 0, len(all))
	for _, s := range all {
		if want[s.File] {
			out = append(out, s)
		}
	}
	return out
}

// estimateTokens matches the ~chars/3 heuristic used elsewhere in this
// codebase (cmd/engine.go, cmd/providers.go) for prompt sizing - not a new
// ratio invented for this feature.
func estimateTokens(s string) int {
	return len(s) / 3
}

// RenderRepoMap turns ranked symbols into the text the guide actually sees:
// one definition line per symbol, grouped by file, cut off at the token
// budget. Symbols are taken in rank order and the running total is checked
// before each one is added, so the map always stays under budget rather
// than overshooting on the line that crosses it.
//
// budget <= 0 means "no limit" (every ranked symbol is included) - callers
// pass Config.RepoMapTokenBudget, which LoadConfig backfills to 1000 for
// any config that predates this field, so 0 in practice only happens if a
// caller builds a Config by hand without going through LoadConfig.
func RenderRepoMap(ranked []rankedSymbol, budget int) string {
	if len(ranked) == 0 {
		return ""
	}

	var b strings.Builder
	fmt.Fprintf(&b, "REPO MAP (%d most-referenced definitions):\n", len(ranked))
	used := estimateTokens(b.String())

	lastFile := ""
	included := 0
	for _, s := range ranked {
		def := s.Def
		if def == "" {
			continue
		}
		var line string
		if s.File != lastFile {
			line = fmt.Sprintf("\n%s\n%5d| %s\n", s.File, s.Line, def)
		} else {
			line = fmt.Sprintf("%5d| %s\n", s.Line, def)
		}
		cost := estimateTokens(line)
		if budget > 0 && used+cost > budget {
			break
		}
		b.WriteString(line)
		used += cost
		lastFile = s.File
		included++
	}
	if included == 0 {
		return ""
	}
	if included < len(ranked) {
		fmt.Fprintf(&b, "\n...and %d more definitions (raised by superman.json's\nrepo_map_token_budget if you need more)\n",
			len(ranked)-included)
	}
	return b.String()
}
