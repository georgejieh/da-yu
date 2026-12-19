package main

import (
	"errors"
	"sort"

	"github.com/georgejieh/da-yu/internal/review"
)

// A question request fits the input bytes of the smallest finder route, as
// a summary request does: the question and the earlier turns first, then
// the facts in at most a quarter of the room left, then the kept summary
// within its own bound and the room left after the facts, then the sources
// in the rest, the last ones dropped first. Sources never displace the kept
// summary; it is cut, statement by statement from its end, only by its own
// bound and the room the facts leave.

// errQuestionDoesNotFit is a question whose text and earlier turns alone
// pass the input bytes its request may take.
var errQuestionDoesNotFit = errors.New("the question and the earlier turns alone do not fit the smallest finder route's context")

// questionCut is what composeQuestion left out to fit: fact entries and
// sources.
type questionCut struct {
	facts, sources int
}

// composeQuestion builds the question request of input for commit, bound
// to scope, with as much of the facts, summary and sources as fits budget.
// input carries the question, the earlier turns, all the facts and all the
// sources; summary is the kept summary or zero.
func composeQuestion(scope, commit string, input review.CodebaseQuestionInput, summary review.ContextCodebaseSummary, budget summaryBudget) (review.CodebaseQuestionRequest, questionCut, error) {
	var cut questionCut
	build := func(dropped int, s review.ContextCodebaseSummary, sources int) (review.CodebaseQuestionRequest, uint64, error) {
		value := input
		value.Facts, value.FactsOmitted = questionFactsCut(input.Facts, dropped)
		value.Summary, value.Sources, value.SourcesOmitted = s, input.Sources[:sources], len(input.Sources)-sources
		request, err := review.NewCodebaseQuestionRequest(scope, commit, value)
		if err != nil {
			return review.CodebaseQuestionRequest{}, 0, err
		}
		size, err := summaryRequestBytes(request, budget.transport)
		return request, size, err
	}
	total := questionFactsCount(input.Facts)
	_, fixed, err := build(total, review.ContextCodebaseSummary{}, 0)
	if err != nil {
		return review.CodebaseQuestionRequest{}, cut, err
	}
	if fixed > budget.bytes {
		return review.CodebaseQuestionRequest{}, cut, errQuestionDoesNotFit
	}
	share := fixed + (budget.bytes-fixed)/4
	// The fewest fact entries dropped whose request fits the share.
	cut.facts = sort.Search(total, func(dropped int) bool {
		_, size, err := build(dropped, review.ContextCodebaseSummary{}, 0)
		return err == nil && size <= share
	})
	_, withFacts, err := build(cut.facts, review.ContextCodebaseSummary{}, 0)
	if err != nil {
		return review.CodebaseQuestionRequest{}, cut, err
	}
	kept := summary
	if !kept.IsZero() {
		room := int(min(budget.bytes-withFacts, review.MaxContextSummaryBytes))
		for kept = summary.Fit(room, review.MaxSummaryStatements+1); !kept.IsZero(); kept = summary.Fit(room, review.MaxSummaryStatements+1) {
			_, size, err := build(cut.facts, kept, 0)
			if err == nil && size <= budget.bytes {
				break
			}
			// The summary's own measure leaves out the escaping its text
			// takes on the wire, so it is fitted again into less room.
			if room -= max(1, room/8); room <= 0 {
				kept = review.ContextCodebaseSummary{}
				break
			}
		}
	}
	sources := sort.Search(len(input.Sources)+1, func(n int) bool {
		if n == 0 {
			return false
		}
		_, size, err := build(cut.facts, kept, n)
		return err != nil || size > budget.bytes
	}) - 1
	cut.sources = len(input.Sources) - sources
	request, _, err := build(cut.facts, kept, sources)
	if err != nil {
		return review.CodebaseQuestionRequest{}, cut, err
	}
	return request, cut, nil
}

// questionFactsCount is the entries of the lists of f.
func questionFactsCount(f review.CodebaseSummaryFacts) int {
	return len(f.Modules) + len(f.Edges) + len(f.Owners) + len(f.Rules) + len(f.Breaches) + len(f.Areas) + len(f.Features) + len(f.PublicAPI) + len(f.Conventions)
}

// questionFactsCut drops n entries of f from the ends of its lists, the
// conventions first, then the public API, features, areas, breaches,
// boundary rules, edges, owners and modules, and counts them.
func questionFactsCut(f review.CodebaseSummaryFacts, n int) (review.CodebaseSummaryFacts, review.CodebaseSummaryCounts) {
	var cut review.CodebaseSummaryCounts
	keep := func(length int, count *int) int {
		k := min(n, length)
		n -= k
		*count += k
		return length - k
	}
	f.Conventions = f.Conventions[:keep(len(f.Conventions), &cut.Conventions)]
	f.PublicAPI = f.PublicAPI[:keep(len(f.PublicAPI), &cut.PublicAPI)]
	f.Features = f.Features[:keep(len(f.Features), &cut.Features)]
	f.Areas = f.Areas[:keep(len(f.Areas), &cut.Areas)]
	f.Breaches = f.Breaches[:keep(len(f.Breaches), &cut.Boundaries)]
	f.Rules = f.Rules[:keep(len(f.Rules), &cut.Boundaries)]
	f.Edges = f.Edges[:keep(len(f.Edges), &cut.Edges)]
	f.Owners = f.Owners[:keep(len(f.Owners), &cut.Owners)]
	f.Modules = f.Modules[:keep(len(f.Modules), &cut.Modules)]
	return f, cut
}
