package reviewcontext

import (
	"path"
	"slices"

	"github.com/georgejieh/da-yu/internal/review"
	"github.com/georgejieh/da-yu/repoarch"
)

// TargetFacts returns the facts of one unit of a codebase review from the
// map of its head, files being the unit's ranges in order of path and line.
// The module is set when every file lies in the same module that the
// codebase object lists, its index counting only the listed modules before
// it, as the codebase object numbers them; the package is set when every
// file lies in the same package directory of that module and the directory
// can be named. The features and breaches are those of the map on the
// unit's lines. The unit and commit IDs are left for the caller.
func TargetFacts(head repoarch.Map, files []review.ReviewTargetFile) review.ReviewTargetFacts {
	facts := review.ReviewTargetFacts{Files: slices.Clone(files)}
	if len(files) == 0 {
		return facts
	}
	root, ok := head.ModuleOf(files[0].Path)
	dir := path.Dir(files[0].Path)
	for _, file := range files[1:] {
		other, found := head.ModuleOf(file.Path)
		ok = ok && found && other == root
		if path.Dir(file.Path) != dir {
			dir = ""
		}
	}
	listed := func(m repoarch.Module) bool { return review.ListedCodebaseModule(m.Root, m.Languages) }
	if index := slices.IndexFunc(head.Modules, func(m repoarch.Module) bool { return m.Root == root }); ok && index >= 0 && listed(head.Modules[index]) {
		module := head.Modules[index]
		number := 0
		for _, earlier := range head.Modules[:index] {
			if listed(earlier) {
				number++
			}
		}
		facts.Module = &review.ReviewTargetModule{Index: number, Root: module.Root, Level: module.Level}
		for _, owner := range module.Owners {
			facts.Module.Owners = append(facts.Module.Owners, owner.Untrusted())
		}
		if dir != "" && review.ValidReviewTargetPackage(dir) && slices.ContainsFunc(module.Packages, func(p repoarch.Package) bool { return p.Path == dir }) {
			facts.Package = dir
		}
	}
	on := func(filePath string, line int) bool {
		return slices.ContainsFunc(files, func(f review.ReviewTargetFile) bool {
			return f.Path == filePath && f.StartLine <= line && line <= f.EndLine
		})
	}
	for _, f := range head.Features {
		if on(f.At.Path, f.At.Line) {
			facts.Features = append(facts.Features, review.ReviewTargetFeature{Kind: string(f.Kind), Framework: f.Framework, Method: f.Method.Untrusted(), Name: f.Name.Untrusted(),
				Dynamic: f.Dynamic, FromPath: f.FromPath, Path: f.At.Path, Line: f.At.Line})
		}
	}
	for _, b := range head.Breaches {
		if on(b.At.Path, b.At.Line) {
			facts.Breaches = append(facts.Breaches, review.ReviewTargetBreach{Rule: b.Rule, Path: b.At.Path, Line: b.At.Line, Import: b.Package})
		}
	}
	return facts
}
