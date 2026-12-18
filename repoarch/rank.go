package repoarch

import (
	"context"

	"github.com/georgejieh/da-yu/repoindex"
)

// RankModules returns the PageRank of each module of a map, in the order of
// m.Modules: rank flows from a module to the modules it imports, in
// proportion to its imports of each. The ranks sum to one.
func RankModules(m Map) []float64 {
	roots := make([]string, len(m.Modules))
	for i, module := range m.Modules {
		roots[i] = module.Root
	}
	return rankNodes(roots, m.Edges)
}

// RankPackages returns the PageRank of each package of a module, in the
// order of module.Packages, over the imports between them as RankModules
// ranks modules.
func RankPackages(module Module) []float64 {
	paths := make([]string, len(module.Packages))
	for i, p := range module.Packages {
		paths[i] = p.Path
	}
	return rankNodes(paths, module.Edges)
}

func rankNodes(nodes []string, edges []Edge) []float64 {
	if len(nodes) == 0 {
		return []float64{}
	}
	index := make(map[string]int32, len(nodes))
	for i, n := range nodes {
		index[n] = int32(i)
	}
	links := make([][]repoindex.RankLink, len(nodes))
	totals := make([]float64, len(nodes))
	for _, e := range edges {
		from, ok := index[e.From]
		to, found := index[e.To]
		if !ok || !found || from == to || e.Imports <= 0 {
			continue
		}
		links[from] = append(links[from], repoindex.RankLink{To: to, Weight: float64(e.Imports)})
		totals[from] += float64(e.Imports)
	}
	for i := range links {
		for k := range links[i] {
			links[i][k].Weight /= totals[i]
		}
	}
	personal := make([]float64, len(nodes))
	for i := range personal {
		personal[i] = 1 / float64(len(nodes))
	}
	// A context that is never canceled leaves PageRank no error to return.
	rank, _ := repoindex.PageRank(context.Background(), personal, links)
	return rank
}
