package main

import (
	"cmp"
	"context"
	"path"
	"slices"
	"strings"
	"unicode"

	"github.com/georgejieh/da-yu/internal/repoconfig"
	"github.com/georgejieh/da-yu/internal/review"
	"github.com/georgejieh/da-yu/repoindex"
)

// The sources of a question: the definitions whose names hold the
// question's words, the heads of the first files whose paths do, then the
// definitions the index ranks highest around them and the heads of the
// other matched files, as excerpts of whole lines. A question that names nothing gets the
// definitions ranked highest over every source file, as a summary's
// signatures are chosen.

const (
	// maxQuestionWords bounds the distinct words of a question that are
	// matched, and minQuestionWordRunes the shortest word kept. A match on
	// one word alone needs a word of at least soloQuestionWordRunes.
	maxQuestionWords      = 24
	minQuestionWordRunes  = 3
	soloQuestionWordRunes = 5
	// maxQuestionSeeds bounds the files the ranking is seeded with.
	maxQuestionSeeds = 64
	// maxQuestionLeadingFiles bounds the matched files whose heads come
	// before the ranked definitions.
	maxQuestionLeadingFiles = 8
	// questionRankWork is the ranking's work bound, the summary's.
	questionRankWork = 1_000_000
)

// questionWalkLimit bounds the definitions and files the match walk visits.
// Tests lower it.
var questionWalkLimit = 500_000

// questionStopWords are English words a question's words leave out.
var questionStopWords = map[string]bool{
	"about": true, "after": true, "all": true, "also": true, "and": true, "any": true, "are": true, "because": true, "been": true, "before": true,
	"being": true, "between": true, "both": true, "but": true, "can": true, "could": true, "did": true, "does": true, "doing": true, "done": true,
	"each": true, "for": true, "from": true, "had": true, "has": true, "have": true, "her": true, "here": true, "him": true, "his": true, "how": true,
	"into": true, "its": true, "just": true, "more": true, "most": true, "not": true, "now": true, "off": true, "once": true, "only": true, "other": true,
	"our": true, "out": true, "over": true, "own": true, "same": true, "she": true, "should": true, "some": true, "such": true, "than": true, "that": true,
	"the": true, "their": true, "them": true, "then": true, "there": true, "these": true, "they": true, "this": true, "those": true, "through": true,
	"too": true, "under": true, "until": true, "very": true, "was": true, "were": true, "what": true, "when": true, "where": true, "which": true,
	"while": true, "who": true, "whom": true, "why": true, "will": true, "with": true, "would": true, "you": true, "your": true,
}

// splitWords splits text into lower-case words: at every character that is
// not a letter, at digits, and at case changes, so that parseHTTPRequest
// gives parse, http and request. Words under minQuestionWordRunes are
// dropped.
func splitWords(text string) []string {
	var words []string
	runes := []rune(text)
	start := -1
	flush := func(end int) {
		if start >= 0 && end-start >= minQuestionWordRunes {
			words = append(words, strings.ToLower(string(runes[start:end])))
		}
		start = -1
	}
	for i, r := range runes {
		if !unicode.IsLetter(r) {
			flush(i)
			continue
		}
		if start >= 0 && unicode.IsUpper(r) {
			previous := runes[i-1]
			lowerNext := i+1 < len(runes) && unicode.IsLower(runes[i+1])
			if unicode.IsLower(previous) || unicode.IsUpper(previous) && lowerNext {
				flush(i)
			}
		}
		if start < 0 {
			start = i
		}
	}
	flush(len(runes))
	return words
}

// questionWords are the distinct words of a question that are not stop
// words, in order, at most maxQuestionWords.
func questionWords(question string) []string {
	var words []string
	for _, word := range splitWords(question) {
		if !questionStopWords[word] && !slices.Contains(words, word) {
			if len(words) == maxQuestionWords {
				break
			}
			words = append(words, word)
		}
	}
	return words
}

// questionTerms are a question's words and, lower-cased, the names it
// holds whole: its runs of letters, digits and underscores that are not
// stop words.
type questionTerms struct {
	words []string
	names map[string]bool
}

func newQuestionTerms(question string) questionTerms {
	t := questionTerms{words: questionWords(question), names: map[string]bool{}}
	for _, name := range strings.FieldsFunc(question, func(r rune) bool { return r != '_' && !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		if name = strings.ToLower(name); !questionStopWords[name] {
			t.names[name] = true
		}
	}
	return t
}

// questionMatch scores a name against a question: exact when the name,
// lower-cased, is a name or word of it; otherwise it matches when its words
// hold every word of a run of two adjacent question words, or one word of
// at least soloQuestionWordRunes. score counts the question words its words
// hold.
func questionMatch(name string, t questionTerms) (score int, exact, ok bool) {
	words := t.words
	lower := strings.ToLower(name)
	held := map[string]bool{}
	for _, word := range splitWords(name) {
		held[word] = true
	}
	for i, word := range words {
		if !held[word] {
			continue
		}
		score++
		if len([]rune(word)) >= soloQuestionWordRunes || i+1 < len(words) && held[words[i+1]] {
			ok = true
		}
	}
	exact = len(lower) >= minQuestionWordRunes && (t.names[lower] || slices.Contains(words, lower))
	return score, exact, ok || exact
}

// questionHit is a definition or file that matches the question.
type questionHit struct {
	path       string
	start, end int
	score      int
	exact      bool
	definition bool
}

// questionRange is lines start to end of path; priority orders the ranges
// a request carries, lowest first.
type questionRange struct {
	path       string
	start, end int
	priority   int
}

// questionSources picks the excerpts a question sends from the files f may
// send, in order, at most review.MaxQuestionSources, and reports whether
// the match walk stopped at its work bound.
func questionSources(ctx context.Context, f *summaryFiles, question string) ([]review.CodebaseSummaryExcerpt, bool) {
	hits, cut := questionHits(ctx, f, newQuestionTerms(question))
	var seeds []string
	for _, hit := range hits {
		if len(seeds) == maxQuestionSeeds {
			break
		}
		if !slices.Contains(seeds, hit.path) {
			seeds = append(seeds, hit.path)
		}
	}
	if len(seeds) == 0 {
		for _, entry := range f.graph.Files() {
			if entry.Role == repoindex.RoleSource && entry.Status == repoindex.StatusIndexed && questionSendable(f, entry.Path) {
				seeds = append(seeds, entry.Path)
			}
		}
	}
	ranking, err := f.graph.Rank(ctx, seeds, repoindex.RankLimits{MaxWork: questionRankWork})
	if err != nil {
		ranking = repoindex.Ranking{}
	}
	type key struct {
		path string
		line int
	}
	ranked := map[key]int{}
	for i, s := range ranking.Symbols {
		start, _ := s.Lines()
		if _, seen := ranked[key{s.Path, start}]; !seen {
			ranked[key{s.Path, start}] = i
		}
	}
	position := func(p string, line int) int {
		if at, ok := ranked[key{p, line}]; ok {
			return at
		}
		return len(ranking.Symbols)
	}
	definitions := slices.DeleteFunc(slices.Clone(hits), func(h questionHit) bool { return !h.definition })
	slices.SortStableFunc(definitions, func(a, b questionHit) int {
		return cmp.Or(compareTrue(a.exact, b.exact), cmp.Compare(b.score, a.score), cmp.Compare(position(a.path, a.start), position(b.path, b.start)),
			strings.Compare(a.path, b.path), cmp.Compare(a.start, b.start))
	})
	var ranges []questionRange
	add := func(p string, start, end int) {
		ranges = append(ranges, questionRange{path: p, start: start, end: min(end, start+review.MaxQuestionSourceLines-1), priority: len(ranges)})
	}
	withDefinition := map[string]bool{}
	for _, d := range definitions {
		add(d.path, d.start, d.end)
		withDefinition[d.path] = true
	}
	var files []string
	for _, hit := range hits {
		if !hit.definition && !withDefinition[hit.path] {
			files = append(files, hit.path)
		}
	}
	leading := min(len(files), maxQuestionLeadingFiles)
	for _, p := range files[:leading] {
		add(p, 1, review.MaxQuestionSourceLines)
	}
	for _, s := range ranking.Symbols {
		if len(ranges) >= 4*review.MaxQuestionSources {
			break
		}
		if s.Score <= 0 || !questionSendable(f, s.Path) {
			continue
		}
		start, end := s.Lines()
		add(s.Path, start, end)
	}
	for _, p := range files[leading:] {
		add(p, 1, review.MaxQuestionSourceLines)
	}
	return questionExcerpts(f, mergeQuestionRanges(ranges)), cut
}

// questionSendable reports a file a question may send: one f may send
// whose index role is source, test or docs, that is not a binary file, a
// symbolic link, a submodule or a blob that could not be read, and that is
// not a key, certificate or .env file. The host picks a question's files,
// so it never picks configuration or credential files.
func questionSendable(f *summaryFiles, p string) bool {
	entry, ok := f.entries[p]
	return ok && f.sendable(p) && slices.Contains([]repoindex.Role{repoindex.RoleSource, repoindex.RoleTest, repoindex.RoleDocs}, entry.Role) &&
		!slices.Contains([]repoindex.Status{repoindex.StatusBinary, repoindex.StatusSymlink, repoindex.StatusSubmodule, repoindex.StatusUnavailable}, entry.Status) &&
		!repoconfig.SecurityFile(p)
}

// compareTrue orders true before false.
func compareTrue(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return -1
	}
	return 1
}

// questionHits walks the definitions and files of f once, until ctx ends
// or questionWalkLimit visits, and returns those that match terms, best
// first: exact names, then by score, then by path and line. It reports
// whether the walk was cut.
func questionHits(ctx context.Context, f *summaryFiles, terms questionTerms) ([]questionHit, bool) {
	if len(terms.words) == 0 && len(terms.names) == 0 {
		return nil, false
	}
	visits, cut := 0, false
	visit := func() bool {
		visits++
		if visits > questionWalkLimit || visits%1024 == 0 && ctx.Err() != nil {
			cut = true
			return false
		}
		return true
	}
	var hits []questionHit
	f.graph.EachDefinition(func(s repoindex.Symbol) bool {
		if !visit() {
			return false
		}
		if !questionSendable(f, s.Path) || s.Name.Empty() {
			return true
		}
		if score, exact, ok := questionMatch(s.Name.Untrusted(), terms); ok {
			start, end := s.Lines()
			hits = append(hits, questionHit{path: s.Path, start: start, end: end, score: score, exact: exact, definition: true})
		}
		return true
	})
	if !cut {
		for _, entry := range f.graph.Files() {
			if !visit() {
				break
			}
			if !questionSendable(f, entry.Path) {
				continue
			}
			best := questionHit{path: entry.Path}
			for _, segment := range strings.Split(entry.Path, "/") {
				segment = strings.TrimSuffix(segment, path.Ext(segment))
				if score, exact, ok := questionMatch(segment, terms); ok && (compareTrue(exact, best.exact) < 0 || exact == best.exact && score > best.score) {
					best.score, best.exact = score, exact
				}
			}
			if best.score > 0 || best.exact {
				hits = append(hits, best)
			}
		}
	}
	slices.SortStableFunc(hits, func(a, b questionHit) int {
		return cmp.Or(compareTrue(a.exact, b.exact), cmp.Compare(b.score, a.score), strings.Compare(a.path, b.path), cmp.Compare(a.start, b.start))
	})
	return hits, cut
}

// mergeQuestionRanges takes the ranges by priority and keeps each one
// whole against those of lower priority. A range that overlaps one kept
// range of its file joins it when the two fit review.MaxQuestionSourceLines
// and touch no other kept range; otherwise it loses the lines a kept range
// holds, and each part left is taken in turn. A joined range keeps the
// priority of the kept one. It returns the ranges by priority.
func mergeQuestionRanges(ranges []questionRange) []questionRange {
	ordered := slices.Clone(ranges)
	slices.SortStableFunc(ordered, func(a, b questionRange) int { return cmp.Compare(a.priority, b.priority) })
	overlap := func(a, b questionRange) bool { return a.path == b.path && a.start <= b.end && b.start <= a.end }
	var kept []questionRange
	for _, r := range ordered {
		if r.start < 1 || r.end < r.start {
			continue
		}
		pending := []questionRange{r}
		for len(pending) > 0 {
			p := pending[len(pending)-1]
			pending = pending[:len(pending)-1]
			at := slices.IndexFunc(kept, func(k questionRange) bool { return overlap(k, p) })
			if at < 0 {
				kept = append(kept, p)
				continue
			}
			k := kept[at]
			joined := questionRange{path: k.path, start: min(k.start, p.start), end: max(k.end, p.end), priority: k.priority}
			alone := !slices.ContainsFunc(kept, func(other questionRange) bool { return other != k && overlap(other, joined) })
			if joined.end-joined.start < review.MaxQuestionSourceLines && alone {
				kept[at] = joined
				continue
			}
			if p.end > k.end {
				pending = append(pending, questionRange{path: p.path, start: k.end + 1, end: p.end, priority: p.priority})
			}
			if p.start < k.start {
				pending = append(pending, questionRange{path: p.path, start: p.start, end: k.start - 1, priority: p.priority})
			}
		}
	}
	slices.SortFunc(kept, func(a, b questionRange) int {
		return cmp.Or(cmp.Compare(a.priority, b.priority), strings.Compare(a.path, b.path), cmp.Compare(a.start, b.start))
	})
	return kept
}

// questionExcerpts reads ranges, in order, as excerpts of whole lines
// within the file's lines and review.MaxQuestionSourceBytes, cut at a line
// end, keeping at most review.MaxQuestionSources that a request can send.
func questionExcerpts(f *summaryFiles, ranges []questionRange) []review.CodebaseSummaryExcerpt {
	var paths []string
	for _, r := range ranges[:min(len(ranges), 2*review.MaxQuestionSources)] {
		paths = append(paths, r.path)
	}
	f.read(paths)
	var out []review.CodebaseSummaryExcerpt
	for _, r := range ranges {
		if len(out) == review.MaxQuestionSources {
			break
		}
		content, ok := f.text(r.path)
		n, counted := f.lines(r.path)
		if !ok || !counted || r.start > n {
			continue
		}
		end := min(r.end, n)
		text := fileLines(content, r.start, end)
		if len(text) > review.MaxQuestionSourceBytes {
			text = text[:max(0, strings.LastIndexByte(text[:review.MaxQuestionSourceBytes+1], '\n'))]
			end = r.start + strings.Count(text, "\n")
		}
		excerpt := review.CodebaseSummaryExcerpt{Path: r.path, StartLine: r.start, EndLine: end, Text: text}
		if review.ValidCodebaseQuestionSource(excerpt) {
			out = append(out, excerpt)
		}
	}
	return out
}
