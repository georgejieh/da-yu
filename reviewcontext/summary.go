package reviewcontext

import (
	"slices"

	"github.com/georgejieh/da-yu/internal/review"
	"github.com/georgejieh/da-yu/repoarch"
	"github.com/georgejieh/da-yu/repoprofile"
	"github.com/georgejieh/da-yu/syntaxanalysis"
)

// SummaryFacts returns the facts of a codebase summary of the commit of m,
// from m and its conventions c: modules, edges and owners as Codebase gives
// them, the boundary rules checked and their breaches, areas, features,
// public API symbols, and each naming style, library and call marker with
// its first example. The facts are incomplete when the map or its feature
// map is. Repository text leaves its Text wrapper here, as data for the
// request.
func SummaryFacts(m repoarch.Map, c repoprofile.Conventions) review.CodebaseSummaryFacts {
	facts := review.CodebaseSummaryFacts{Commit: m.Commit, Complete: m.Complete && len(m.FeaturesIncomplete) == 0, Incomplete: slices.Concat(m.Incomplete, m.FeaturesIncomplete), Rules: slices.Clone(m.Rules)}
	owners, ownerIndexes := mapOwners(m)
	facts.Owners = owners
	modules := map[string]int{}
	for i, module := range m.Modules {
		modules[module.Root] = i
		facts.Modules = append(facts.Modules, review.CodebaseModule{Root: module.Root, Level: module.Level, Languages: slices.Clone(module.Languages), Files: module.Files, Owners: ownerIndexes(module.Owners)})
	}
	moduleIndex := func(root string) int {
		if i, ok := modules[root]; ok {
			return i
		}
		return -1
	}
	for _, e := range m.Edges {
		facts.Edges = append(facts.Edges, review.CodebaseEdge{From: moduleIndex(e.From), To: moduleIndex(e.To), Imports: e.Imports})
	}
	for _, b := range m.Breaches {
		facts.Breaches = append(facts.Breaches, review.CodebaseSummaryBreach{Rule: b.Rule, Path: b.At.Path, Line: b.At.Line, Import: b.Package, From: moduleIndex(b.From), To: moduleIndex(b.To)})
	}
	for _, a := range m.Areas {
		facts.Areas = append(facts.Areas, review.CodebaseSummaryArea{Kind: a.Kind, Path: a.Path, Files: a.Files})
	}
	for _, f := range m.Features {
		facts.Features = append(facts.Features, review.CodebaseSummaryFeature{Kind: string(f.Kind), Framework: f.Framework, Method: f.Method.Untrusted(), Name: f.Name.Untrusted(),
			Dynamic: f.Dynamic, FromPath: f.FromPath, Path: f.At.Path, Line: f.At.Line, Module: moduleIndex(f.Module)})
	}
	for _, p := range m.PublicAPI {
		facts.PublicAPI = append(facts.PublicAPI, review.CodebaseSummarySymbol{Name: p.Name.Untrusted(), Kind: string(p.Kind), Path: p.At.Path, Line: p.At.Line, Module: moduleIndex(p.Module),
			Declared: p.Declared, Users: p.Users})
	}
	facts.Conventions = ConventionFacts(c)
	return facts
}

// ConventionFacts returns each naming style, library and call marker of c
// as a convention placed at its first example, in that order.
func ConventionFacts(c repoprofile.Conventions) []review.CodebaseSummaryConvention {
	var conventions []review.CodebaseSummaryConvention
	for _, n := range c.Naming {
		convention := review.CodebaseSummaryConvention{Kind: "naming", Language: n.Language, Subject: n.Kind, Value: n.Style, Count: n.Count, Of: n.Of}
		conventions = append(conventions, withExample(convention, n.Examples))
	}
	for _, list := range []struct {
		kind string
		uses []repoprofile.Use
	}{{"library", c.Libraries}, {"marker", c.Markers}} {
		for _, u := range list.uses {
			convention := review.CodebaseSummaryConvention{Kind: list.kind, Language: u.Language, Subject: u.Purpose, Value: u.Name, Count: u.Count}
			conventions = append(conventions, withExample(convention, u.Examples))
		}
	}
	return conventions
}

// ReviewConventions returns the conventions of c, as ConventionFacts gives
// them, in the languages of paths, for the codebase facts of a review of
// those files.
func ReviewConventions(c repoprofile.Conventions, paths []string) []review.CodebaseSummaryConvention {
	languages := map[string]bool{}
	for _, p := range paths {
		if language, ok := syntaxanalysis.LanguageForPath(p); ok {
			languages[string(repoprofile.ConventionLanguage(language))] = true
		}
	}
	return slices.DeleteFunc(ConventionFacts(c), func(convention review.CodebaseSummaryConvention) bool { return !languages[convention.Language] })
}

// withExample places a convention at the first of its examples.
func withExample(c review.CodebaseSummaryConvention, examples []repoprofile.Location) review.CodebaseSummaryConvention {
	if len(examples) > 0 {
		c.Path, c.Line = examples[0].Path, examples[0].Line
	}
	return c
}
