package codebaseplan

import (
	"cmp"
	"context"
	"math"
	"slices"
	"strings"

	"github.com/georgejieh/da-yu/repoarch"
	"github.com/georgejieh/da-yu/repoindex"
)

// fileRankLimits bound one ranking of a package's files; MaxFiles and
// MaxEdges keep the index's defaults.
var fileRankLimits = repoindex.RankLimits{MaxWork: 1_000_000}

// rank orders the source files: modules by their PageRank over the module
// graph, packages within a module by theirs over the module's package
// graph, files within a package by the index's ranking seeded with the
// package's files, each with ties by path. Files without a rank follow in
// path order. Every rank is computed over the whole head, so the plan's
// Path changes none.
func (p *planner) rank(ctx context.Context) error {
	moduleRanks := repoarch.RankModules(p.m)
	moduleRank, packageRank := map[string]float64{}, map[[2]string]float64{}
	for i, module := range p.m.Modules {
		moduleRank[module.Root] = moduleRanks[i]
		for j, r := range repoarch.RankPackages(module) {
			packageRank[[2]string{module.Root, module.Packages[j].Path}] = r
		}
	}
	for _, c := range p.sources {
		c.moduleRank, c.packageRank = moduleRank[c.module], packageRank[[2]string{c.module, c.pkg}]
	}
	slices.SortFunc(p.sources, func(a, b *candidate) int {
		return cmp.Or(cmp.Compare(fixed(b.moduleRank), fixed(a.moduleRank)), strings.Compare(a.module, b.module),
			cmp.Compare(fixed(b.packageRank), fixed(a.packageRank)), strings.Compare(a.pkg, b.pkg), strings.Compare(a.path, b.path))
	})
	ranked := 0
	for start := 0; start < len(p.sources); {
		end := start + 1
		for end < len(p.sources) && sameGroup(p.sources[start], p.sources[end]) {
			end++
		}
		group := p.sources[start:end]
		start = end
		if p.in.Graph == nil {
			continue
		}
		ranked++
		if !slices.ContainsFunc(group, func(c *candidate) bool { return c.in }) {
			continue
		}
		if ranked > p.limits.MaxRankedPackages {
			p.incomplete[IncompleteFileRank] = true
			continue
		}
		seeds := make([]string, len(group))
		for i, c := range group {
			seeds[i] = c.path
		}
		ranking, err := p.in.Graph.Rank(ctx, seeds, fileRankLimits)
		if err != nil {
			return err
		}
		if !ranking.Complete {
			p.incomplete[IncompleteFileRank] = true
		}
		for _, c := range group {
			c.fileRank = ranking.Files[c.path]
		}
		slices.SortStableFunc(group, func(a, b *candidate) int { return cmp.Compare(fixed(b.fileRank), fixed(a.fileRank)) })
	}
	if p.in.Graph != nil {
		p.definitionEnds()
	}
	return nil
}

// definitionEnds gives each source file within the plan's Path the last
// lines of its top-level definitions.
func (p *planner) definitionEnds() {
	files := map[string]*candidate{}
	for _, c := range p.sources {
		if c.in {
			files[c.path] = c
		}
	}
	p.in.Graph.EachTopLevelDefinition(func(s repoindex.Symbol) bool {
		if c, ok := files[s.Path]; ok {
			_, end := s.Lines()
			c.ends = append(c.ends, end)
		}
		return true
	})
}

// fixed is a rank or score in units of 1e-12. The ranks and scores are
// computed with every product rounded explicitly, so no platform fuses
// operations into one with another rounding, and plans compare and record
// them as these integers.
func fixed(x float64) int64 { return int64(math.Round(float64(x * 1e12))) }
