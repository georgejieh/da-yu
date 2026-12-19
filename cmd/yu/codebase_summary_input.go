package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"path"
	"slices"
	"strings"

	"github.com/georgejieh/da-yu/internal/provider"
	"github.com/georgejieh/da-yu/internal/review"
	"github.com/georgejieh/da-yu/repoarch"
	"github.com/georgejieh/da-yu/repoindex"
	"github.com/georgejieh/da-yu/reviewcontext"
	"github.com/georgejieh/da-yu/syntaxanalysis"
)

// The input of a codebase summary: the facts of the commit, then the
// steering file and note, the signatures of the definitions the index ranks
// highest over the whole commit, the headings of README and docs files with
// the declared intent documents, and the first lines of entry point files.
// Each request carries them within the input bytes the smallest finder
// route's context takes, the lists cut at byte shares in that order.

const (
	// maxSummaryFileBytes bounds each file a summary reads for its input
	// or to check a citation.
	maxSummaryFileBytes = 1 << 20
	// summarySignatureCandidates is how many of the top-ranked definitions
	// a summary reads the signatures of, so that a module request has its
	// own.
	summarySignatureCandidates = 8 * review.MaxSummarySignatures
	// maxSummaryDocuments and maxSummaryEntryFiles bound the documentation
	// and entry point files a summary reads.
	maxSummaryDocuments  = 64
	maxSummaryEntryFiles = 64
)

// errSummaryDoesNotFit is a request whose facts, steering file and note
// alone pass the input bytes it may take.
var errSummaryDoesNotFit = errors.New("the facts alone do not fit the smallest finder route's context")

// summaryFiles reads the files of a commit a summary sends or cites, once
// each: a regular file of at most maxSummaryFileBytes with no NUL byte.
// excluded holds the files the map leaves out as ignored, generated or
// vendored, and steering is the steering file as read from the commit.
type summaryFiles struct {
	ctx      context.Context
	session  *indexSession
	graph    *repoindex.Graph
	entries  map[string]repoindex.FileEntry
	contents map[string][]byte
	excluded map[string]bool
	steering []byte
}

// newSummaryFiles reads the files of graph; kinds are the map's area kinds
// of graph.Files(), in that order.
func newSummaryFiles(ctx context.Context, session *indexSession, graph *repoindex.Graph, kinds []string, steering []byte) *summaryFiles {
	entries := map[string]repoindex.FileEntry{}
	excluded := map[string]bool{}
	for i, entry := range graph.Files() {
		entries[entry.Path] = entry
		if i < len(kinds) && kinds[i] != "" {
			excluded[entry.Path] = true
		}
	}
	return &summaryFiles{ctx: ctx, session: session, graph: graph, entries: entries, contents: map[string][]byte{}, excluded: excluded, steering: steering}
}

// sendable reports a file whose text a summary may send: one the map
// keeps, outside the .da-yu folder.
func (f *summaryFiles) sendable(p string) bool {
	return !f.excluded[p] && !strings.HasPrefix(p, ".da-yu/")
}

// File gives the secret scan the head file at p with its line breaks as
// LF, as the request's texts were read from it, or the steering file at
// review.SummarySteeringPath.
func (f *summaryFiles) File(_ context.Context, side review.LineSide, p string) ([]byte, error) {
	content, ok := f.steering, p == review.SummarySteeringPath
	if !ok {
		content, ok = f.text(p)
	}
	if side != review.LineSideHead || !ok {
		return nil, errors.New("the summary did not read " + p)
	}
	return bytes.ReplaceAll(content, []byte("\r\n"), []byte("\n")), nil
}

// read reads the files of paths not read yet. A file that is not text or
// cannot be read is kept as nil.
func (f *summaryFiles) read(paths []string) {
	var missing []string
	seen := map[string]bool{}
	for _, p := range paths {
		entry, ok := f.entries[p]
		if _, done := f.contents[p]; !ok || done || seen[p] {
			continue
		}
		seen[p] = true
		switch entry.Status {
		case repoindex.StatusBinary, repoindex.StatusSymlink, repoindex.StatusSubmodule, repoindex.StatusUnavailable:
			f.contents[p] = nil
		default:
			missing = append(missing, p)
		}
	}
	if len(missing) == 0 {
		return
	}
	contents, _ := readCommitFiles(f.ctx, f.session, f.graph, missing, maxSummaryFileBytes)
	for _, p := range missing {
		content := contents[p]
		if bytes.IndexByte(content, 0) >= 0 {
			content = nil
		}
		f.contents[p] = content
	}
}

// text is the content of the text file at p.
func (f *summaryFiles) text(p string) ([]byte, bool) {
	f.read([]string{p})
	content := f.contents[p]
	return content, content != nil
}

// lines is the line count of the text file at p, for the citation check.
func (f *summaryFiles) lines(p string) (int, bool) {
	content, ok := f.text(p)
	if !ok || len(content) == 0 {
		return 0, false
	}
	n := bytes.Count(content, []byte("\n"))
	if content[len(content)-1] != '\n' {
		n++
	}
	return n, true
}

// fileLines is lines start to end of content, joined with newlines.
func fileLines(content []byte, start, end int) string {
	lines := strings.Split(string(content), "\n")
	if start < 1 || start > len(lines) {
		return ""
	}
	out := lines[start-1 : min(end, len(lines))]
	for i := range out {
		out[i] = strings.TrimSuffix(out[i], "\r")
	}
	return strings.Join(out, "\n")
}

// fileExcerpt is the first lines of content, as many as fit maxBytes.
func fileExcerpt(p string, content []byte, maxBytes int) (review.CodebaseSummaryExcerpt, bool) {
	text, n := "", 0
	for _, line := range strings.Split(strings.TrimSuffix(string(content), "\n"), "\n") {
		next := strings.TrimSuffix(line, "\r")
		if n > 0 {
			next = text + "\n" + next
		}
		if len(next) > maxBytes {
			break
		}
		text, n = next, n+1
	}
	if n == 0 || strings.TrimSpace(text) == "" {
		return review.CodebaseSummaryExcerpt{}, false
	}
	return review.CodebaseSummaryExcerpt{Path: p, StartLine: 1, EndLine: n, Text: text}, true
}

// summaryLists are the repository texts a summary request may carry, each
// list in its order of rank.
type summaryLists struct {
	signatures, headings []review.CodebaseSummaryLine
	excerpts, entries    []review.CodebaseSummaryExcerpt
}

// readSummaryLists reads the signatures, documents and entry points of the
// commit of f for the map m.
func readSummaryLists(f *summaryFiles, m repoarch.Map) summaryLists {
	var lists summaryLists
	lists.signatures = summarySignatures(f)
	lists.headings, lists.excerpts = summaryDocuments(f)
	lists.entries = summaryEntryPoints(f, m)
	return lists
}

// summarySignatures are the signature lines of the definitions the index
// ranks highest over every source file, as the repository map of a review
// shows them: the first line of each, and up to two more to its name's end.
func summarySignatures(f *summaryFiles) []review.CodebaseSummaryLine {
	var seeds []string
	for _, entry := range f.graph.Files() {
		if entry.Role == repoindex.RoleSource && entry.Status == repoindex.StatusIndexed && f.sendable(entry.Path) {
			seeds = append(seeds, entry.Path)
		}
	}
	ranking, err := f.graph.Rank(f.ctx, seeds, repoindex.RankLimits{MaxWork: 1_000_000})
	if err != nil {
		return nil
	}
	type place struct {
		path       string
		start, end int
	}
	var places []place
	var paths []string
	for _, s := range ranking.Symbols {
		if len(places) == summarySignatureCandidates {
			break
		}
		if s.Score <= 0 || s.Role != repoindex.RoleSource || !reviewcontext.MapKind(s.Kind) || !f.sendable(s.Path) {
			continue
		}
		start := s.Range.Start.Line
		places, paths = append(places, place{s.Path, start, min(max(start, s.NameRange.End.Line), start+2)}), append(paths, s.Path)
	}
	f.read(paths)
	var out []review.CodebaseSummaryLine
	for _, at := range places {
		content, ok := f.text(at.path)
		if !ok {
			continue
		}
		if text := fileLines(content, at.start, at.end); strings.TrimSpace(text) != "" {
			out = append(out, review.CodebaseSummaryLine{Path: at.path, Line: at.start, Text: text})
		}
	}
	return out
}

// summaryDocuments are the ATX headings of the README and docs Markdown
// files, the top folder's README first and the rest in path order, and the
// first lines of the declared intent documents.
func summaryDocuments(f *summaryFiles) ([]review.CodebaseSummaryLine, []review.CodebaseSummaryExcerpt) {
	var docs []string
	for _, entry := range f.graph.Files() {
		extension := strings.ToLower(path.Ext(entry.Path))
		if entry.Role == repoindex.RoleDocs && (extension == ".md" || extension == ".markdown") && f.sendable(entry.Path) {
			docs = append(docs, entry.Path)
		}
	}
	topReadme := func(p string) int {
		if !strings.Contains(p, "/") && strings.HasPrefix(strings.ToLower(p), "readme") {
			return 0
		}
		return 1
	}
	slices.SortFunc(docs, func(a, b string) int { return cmp.Or(cmp.Compare(topReadme(a), topReadme(b)), strings.Compare(a, b)) })
	docs = docs[:min(len(docs), maxSummaryDocuments)]
	f.read(docs)
	var headings []review.CodebaseSummaryLine
	for _, p := range docs {
		content, ok := f.text(p)
		if !ok {
			continue
		}
		for _, h := range markdownHeadings(content) {
			headings = append(headings, review.CodebaseSummaryLine{Path: p, Line: h.line, Text: h.text})
		}
	}
	intent := slices.DeleteFunc(review.DeclaredIntentPaths(), func(p string) bool { return !f.sendable(p) })
	f.read(intent)
	var excerpts []review.CodebaseSummaryExcerpt
	for _, p := range intent {
		if content, ok := f.text(p); ok {
			if excerpt, ok := fileExcerpt(p, content, review.MaxSummaryExcerptBytes); ok {
				excerpts = append(excerpts, excerpt)
			}
		}
	}
	return headings, excerpts
}

// summaryEntryPoints are the first lines of the files of the map's
// program mains, then commands, then routes, each file once.
func summaryEntryPoints(f *summaryFiles, m repoarch.Map) []review.CodebaseSummaryExcerpt {
	var paths []string
	for _, kind := range []syntaxanalysis.EntryKind{syntaxanalysis.EntryProgramMain, syntaxanalysis.EntryCLICommand, syntaxanalysis.EntryHTTPRoute} {
		for _, feature := range m.Features {
			if feature.Kind == kind && len(paths) < maxSummaryEntryFiles && f.sendable(feature.At.Path) && !slices.Contains(paths, feature.At.Path) {
				paths = append(paths, feature.At.Path)
			}
		}
	}
	f.read(paths)
	var out []review.CodebaseSummaryExcerpt
	for _, p := range paths {
		if content, ok := f.text(p); ok {
			if excerpt, ok := fileExcerpt(p, content, review.MaxSummaryExcerptBytes); ok {
				out = append(out, excerpt)
			}
		}
	}
	return out
}

type markdownHeading struct {
	line int
	text string
}

// markdownHeadings are the ATX and setext headings of a Markdown file
// outside fenced code blocks, each as written without its indentation, a
// setext heading at the line of its text. A setext heading is read when its
// text is one line that does not open a list, quote, table or HTML block.
func markdownHeadings(content []byte) []markdownHeading {
	var out []markdownHeading
	fence := ""
	var paragraph []markdownHeading
	for i, line := range strings.Split(string(content), "\n") {
		line = strings.TrimSuffix(line, "\r")
		text := strings.TrimLeft(line, " ")
		if len(line)-len(text) > 3 {
			if len(paragraph) > 0 {
				paragraph = append(paragraph, markdownHeading{line: i + 1, text: strings.TrimSpace(text)})
			}
			continue
		}
		if fence != "" {
			if strings.HasPrefix(text, fence) && strings.Trim(text, fence[:1]+" \t") == "" {
				fence = ""
			}
			continue
		}
		if strings.HasPrefix(text, "```") || strings.HasPrefix(text, "~~~") {
			fence = text[:len(text)-len(strings.TrimLeft(text, text[:1]))]
			paragraph = nil
			continue
		}
		underline := strings.TrimRight(text, " \t")
		if len(paragraph) > 0 && underline != "" && (strings.Trim(underline, "=") == "" || strings.Trim(underline, "-") == "") {
			if len(paragraph) == 1 {
				out = append(out, paragraph[0])
			}
			paragraph = nil
			continue
		}
		level := len(text) - len(strings.TrimLeft(text, "#"))
		if level >= 1 && level <= 6 && (len(text) == level || text[level] == ' ' || text[level] == '\t') {
			if strings.Trim(text, "# \t") != "" {
				out = append(out, markdownHeading{line: i + 1, text: strings.TrimSpace(text)})
			}
			paragraph = nil
			continue
		}
		if strings.TrimSpace(text) == "" || strings.ContainsAny(text[:1], "-*+>|<") {
			paragraph = nil
			continue
		}
		paragraph = append(paragraph, markdownHeading{line: i + 1, text: strings.TrimSpace(text)})
	}
	return out
}

// summaryModuleOf returns the index of the module of modules whose root
// holds a path most closely, -1 for none.
func summaryModuleOf(modules []review.CodebaseModule) func(string) int {
	return func(p string) int {
		best, length := -1, -1
		for i, module := range modules {
			size := len(module.Root)
			if module.Root == "." {
				size = 0
			} else if p != module.Root && !strings.HasPrefix(p, module.Root+"/") {
				continue
			}
			if size > length {
				best, length = i, size
			}
		}
		return best
	}
}

// within is the entries of l in the module of index module.
func (l summaryLists) within(module int, moduleOf func(string) int) summaryLists {
	lines := func(values []review.CodebaseSummaryLine) []review.CodebaseSummaryLine {
		return slices.DeleteFunc(slices.Clone(values), func(v review.CodebaseSummaryLine) bool { return moduleOf(v.Path) != module })
	}
	excerpts := func(values []review.CodebaseSummaryExcerpt) []review.CodebaseSummaryExcerpt {
		return slices.DeleteFunc(slices.Clone(values), func(v review.CodebaseSummaryExcerpt) bool { return moduleOf(v.Path) != module })
	}
	return summaryLists{signatures: lines(l.signatures), headings: lines(l.headings), excerpts: excerpts(l.excerpts), entries: excerpts(l.entries)}
}

// summaryModuleFacts are the facts of a module request: every module,
// owner, rule and convention, and the edges, breaches, areas, features and
// public API of the module of index module.
func summaryModuleFacts(f review.CodebaseSummaryFacts, module int, moduleOf func(string) int) review.CodebaseSummaryFacts {
	out := review.CodebaseSummaryFacts{Commit: f.Commit, Complete: f.Complete, Incomplete: f.Incomplete, Modules: f.Modules, Owners: f.Owners, Rules: f.Rules, Conventions: f.Conventions}
	for _, e := range f.Edges {
		if e.From == module || e.To == module {
			out.Edges = append(out.Edges, e)
		}
	}
	for _, b := range f.Breaches {
		if b.From == module {
			out.Breaches = append(out.Breaches, b)
		}
	}
	for _, a := range f.Areas {
		if moduleOf(a.Path) == module {
			out.Areas = append(out.Areas, a)
		}
	}
	for _, feature := range f.Features {
		if feature.Module == module {
			out.Features = append(out.Features, feature)
		}
	}
	for _, p := range f.PublicAPI {
		if p.Module == module {
			out.PublicAPI = append(out.PublicAPI, p)
		}
	}
	return out
}

// summaryMergeFacts are the facts of a merge request: the modules, without
// their owners, and the edges.
func summaryMergeFacts(f review.CodebaseSummaryFacts) review.CodebaseSummaryFacts {
	modules := slices.Clone(f.Modules)
	for i := range modules {
		modules[i].Owners = nil
	}
	return review.CodebaseSummaryFacts{Commit: f.Commit, Complete: f.Complete, Incomplete: f.Incomplete, Modules: modules, Edges: f.Edges}
}

// summaryListedModules are the indexes of the modules a request lists: the
// first review.MaxSummaryModules that it accepts.
func summaryListedModules(f review.CodebaseSummaryFacts) []int {
	var listed []int
	for i, m := range f.Modules {
		if len(listed) < review.MaxSummaryModules && review.ListedCodebaseModule(m.Root, m.Languages) {
			listed = append(listed, i)
		}
	}
	return listed
}

// summaryBudget is the input bytes a summary request may take, measured on
// the wire of transport.
type summaryBudget struct {
	bytes     uint64
	transport review.ModelRequestTransport
}

// summaryRequestBytes is the input count the authorizer measures for
// request, a summary or question request, on the wire of transport, as
// review.ModelRequestBudgetForTransport does.
func summaryRequestBytes(request interface {
	ProviderRequest() (provider.Request, error)
}, transport review.ModelRequestTransport) (uint64, error) {
	sent, err := request.ProviderRequest()
	if err != nil {
		return 0, err
	}
	size := review.ModelRequestInputBytes(sent)
	if transport == review.ModelRequestTransportLocalStructuredOutput {
		size += uint64(review.ModelRequestResponseFormatBytes(sent))
	}
	return size, nil
}

// summaryTextBytes is the bytes of text as a JSON string.
func summaryTextBytes(text string) uint64 {
	encoded, _ := json.Marshal(text)
	return uint64(len(encoded))
}

// composeSummary builds the request of input bound to scope with as much
// of lists as fits budget input bytes: the request without lists first,
// then the signatures in a third of the room left, the headings and the
// intent excerpts in half of what is left then, and the entry points in the
// rest. An excerpt past its share is cut to its first lines that fit. When
// the request still passes budget, entries are dropped from the last list
// first. It returns the request, what it left out of each list, and whether
// it left nothing out for want of bytes.
func composeSummary(scope string, input review.CodebaseSummaryInput, lists summaryLists, budget summaryBudget) (review.CodebaseSummaryRequest, review.CodebaseSummaryCounts, bool, error) {
	var cut review.CodebaseSummaryCounts
	request, err := review.NewCodebaseSummaryRequest(scope, input)
	if err != nil {
		return review.CodebaseSummaryRequest{}, cut, false, err
	}
	size, err := summaryRequestBytes(request, budget.transport)
	if err != nil {
		return review.CodebaseSummaryRequest{}, cut, false, err
	}
	if size > budget.bytes {
		return review.CodebaseSummaryRequest{}, cut, false, errSummaryDoesNotFit
	}
	room := budget.bytes - size
	var used uint64
	var short [4]bool
	input.Signatures, used, short[0] = takeSummaryLines(lists.signatures, room/3, review.MaxSummarySignatures, &cut.Signatures)
	room -= used
	documents := room / 2
	input.Headings, used, short[1] = takeSummaryLines(lists.headings, documents, review.MaxSummaryHeadings, &cut.Headings)
	room, documents = room-used, documents-used
	input.Excerpts, used, short[2] = takeSummaryExcerpts(lists.excerpts, documents, review.MaxSummaryExcerpts, &cut.Excerpts)
	room -= used
	input.EntryPoints, _, short[3] = takeSummaryExcerpts(lists.entries, room, review.MaxSummaryEntryPoints, &cut.EntryPoints)
	full := short == [4]bool{}
	for {
		input.Omitted = cut
		if request, err = review.NewCodebaseSummaryRequest(scope, input); err != nil {
			return review.CodebaseSummaryRequest{}, cut, false, err
		}
		if size, err = summaryRequestBytes(request, budget.transport); err != nil || size <= budget.bytes {
			return request, cut, full, err
		}
		full = false
		switch {
		case len(input.EntryPoints) > 0:
			input.EntryPoints, cut.EntryPoints = input.EntryPoints[:len(input.EntryPoints)-1], cut.EntryPoints+1
		case len(input.Excerpts) > 0:
			input.Excerpts, cut.Excerpts = input.Excerpts[:len(input.Excerpts)-1], cut.Excerpts+1
		case len(input.Headings) > 0:
			input.Headings, cut.Headings = input.Headings[:len(input.Headings)-1], cut.Headings+1
		case len(input.Signatures) > 0:
			input.Signatures, cut.Signatures = input.Signatures[:len(input.Signatures)-1], cut.Signatures+1
		default:
			return review.CodebaseSummaryRequest{}, cut, false, errSummaryDoesNotFit
		}
	}
}

// takeSummaryLines keeps the lines of values, at most maxCount, whose JSON
// fits share bytes together, counting the rest in cut. It returns the bytes
// they take and whether a line was left out for want of bytes.
func takeSummaryLines(values []review.CodebaseSummaryLine, share uint64, maxCount int, cut *int) ([]review.CodebaseSummaryLine, uint64, bool) {
	var kept []review.CodebaseSummaryLine
	used, short := uint64(0), false
	for _, v := range values {
		size := summaryTextBytes(v.Path) + summaryTextBytes(v.Text) + 32
		if len(kept) == maxCount || used+size > share {
			short = short || len(kept) < maxCount
			*cut++
			continue
		}
		kept, used = append(kept, v), used+size
	}
	return kept, used, short
}

// takeSummaryExcerpts keeps the excerpts of values, at most maxCount, whose
// JSON fits share bytes together, an excerpt past what is left cut to its
// first lines that fit, counting those left out in cut. It returns the
// bytes they take and whether an excerpt was cut or left out for want of
// bytes.
func takeSummaryExcerpts(values []review.CodebaseSummaryExcerpt, share uint64, maxCount int, cut *int) ([]review.CodebaseSummaryExcerpt, uint64, bool) {
	var kept []review.CodebaseSummaryExcerpt
	used, short := uint64(0), false
	for _, v := range values {
		overhead := summaryTextBytes(v.Path) + 64
		size := overhead + summaryTextBytes(v.Text)
		if len(kept) < maxCount && used+size > share && used+overhead < share {
			// Half the room in raw bytes; composeSummary drops what
			// escaping still takes past the budget.
			if shorter, ok := fileExcerpt(v.Path, []byte(v.Text), int((share-used-overhead)/2)); ok {
				v, size, short = shorter, overhead+summaryTextBytes(shorter.Text), true
			}
		}
		if len(kept) == maxCount || used+size > share {
			short = short || len(kept) < maxCount
			*cut++
			continue
		}
		kept, used = append(kept, v), used+size
	}
	return kept, used, short
}

// composeMerge builds the merge request of input bound to scope within
// budget, dropping the last statements of the last module summaries first
// and counting them as left out, and a module summary left with none.
func composeMerge(scope string, input review.CodebaseSummaryInput, budget summaryBudget) (review.CodebaseSummaryRequest, error) {
	parts := make([]review.CodebaseSummaryPart, len(input.Parts))
	for i, part := range input.Parts {
		parts[i] = review.CodebaseSummaryPart{Module: part.Module, Summary: review.CodebaseSummary{Sections: slices.Clone(part.Summary.Sections)}}
	}
	input.Parts = parts
	for {
		request, err := review.NewCodebaseSummaryRequest(scope, input)
		if err != nil {
			return review.CodebaseSummaryRequest{}, err
		}
		size, err := summaryRequestBytes(request, budget.transport)
		if err != nil || size <= budget.bytes {
			return request, err
		}
		if !dropLastStatement(input.Parts) {
			return review.CodebaseSummaryRequest{}, errSummaryDoesNotFit
		}
		input.Omitted.Statements++
		input.Parts = slices.DeleteFunc(input.Parts, func(part review.CodebaseSummaryPart) bool { return summaryStatementCount(part.Summary) == 0 })
		if len(input.Parts) == 0 {
			return review.CodebaseSummaryRequest{}, errSummaryDoesNotFit
		}
	}
}

// dropLastStatement removes the last statement of the last part that has
// one, reporting whether there was one.
func dropLastStatement(parts []review.CodebaseSummaryPart) bool {
	for i := len(parts) - 1; i >= 0; i-- {
		sections := parts[i].Summary.Sections
		for j := len(sections) - 1; j >= 0; j-- {
			if n := len(sections[j].Statements); n > 0 {
				sections[j].Statements = sections[j].Statements[:n-1]
				return true
			}
		}
	}
	return false
}

// summaryStatementCount is the statements of a summary.
func summaryStatementCount(summary review.CodebaseSummary) int {
	n := 0
	for _, section := range summary.Sections {
		n += len(section.Statements)
	}
	return n
}
