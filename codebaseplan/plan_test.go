package codebaseplan

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/georgejieh/da-yu/handlers/target"
	"github.com/georgejieh/da-yu/internal/evidence"
	"github.com/georgejieh/da-yu/internal/syntaxwasm"
	"github.com/georgejieh/da-yu/repoarch"
	"github.com/georgejieh/da-yu/repoindex"
	"github.com/georgejieh/da-yu/semanticimpact"
	"github.com/georgejieh/da-yu/syntaxanalysis"
)

var update = flag.Bool("update", false, "rewrite the golden files")

// memoryTree is a head commit held in memory. Links are tree entries of
// kind link, and a missing file's blob cannot be read.
type memoryTree struct {
	files   map[string]string
	links   []string
	missing []string
	// order is the walk order, path order unless a test changes it.
	order []string
	blobs map[string][]byte
}

func newTree(files map[string]string, links, missing []string) *memoryTree {
	t := &memoryTree{files: files, links: links, missing: missing, blobs: map[string][]byte{}}
	for p, content := range files {
		t.order = append(t.order, p)
		if !slices.Contains(missing, p) {
			t.blobs[blobID(content)] = []byte(content)
		}
	}
	slices.Sort(t.order)
	return t
}

func blobID(content string) string {
	digest := sha1.Sum([]byte(fmt.Sprintf("blob %d\x00%s", len(content), content)))
	return hex.EncodeToString(digest[:])
}

var testCommit = strings.Repeat("2", 40)

func (t *memoryTree) Algorithm() string { return string(evidence.RevisionAlgorithmSHA1) }
func (t *memoryTree) Commit() string    { return testCommit }

func (t *memoryTree) Walk(ctx context.Context, maxEntries int, visit func(repoindex.TreeEntry) error) (repoindex.TreeWalk, error) {
	for i, p := range t.order {
		if i == maxEntries {
			return repoindex.TreeWalk{Entries: i, Truncated: true}, nil
		}
		kind := repoindex.EntryFile
		if slices.Contains(t.links, p) {
			kind = repoindex.EntrySymlink
		}
		if err := visit(repoindex.TreeEntry{Path: p, Kind: kind, Object: blobID(t.files[p])}); err != nil {
			return repoindex.TreeWalk{}, err
		}
	}
	return repoindex.TreeWalk{Entries: len(t.order)}, nil
}

func (t *memoryTree) ReadBlobs(ctx context.Context, next func() (string, bool), deliver func([]byte, error) error) error {
	return t.ReadBlobsWithin(ctx, 0, next, deliver)
}

func (t *memoryTree) ReadBlobsWithin(ctx context.Context, maxBytes int, next func() (string, bool), deliver func([]byte, error) error) error {
	for {
		object, ok := next()
		if !ok {
			return nil
		}
		content, found := t.blobs[object]
		var err error
		switch {
		case !found:
			err = errors.New("the blob is missing")
		case maxBytes > 0 && len(content) > maxBytes:
			content, err = nil, repoindex.ErrBlobTooLarge
		}
		if err := deliver(bytes.Clone(content), err); err != nil {
			return err
		}
	}
}

func testHead(t *testing.T) evidence.RevisionIdentity {
	t.Helper()
	head, err := evidence.NewRevisionIdentity(evidence.RevisionKindGitCommit, evidence.RevisionAlgorithmSHA1, testCommit)
	if err != nil {
		t.Fatal(err)
	}
	return head
}

var (
	wasmOnce     sync.Once
	wasmAnalyzer *syntaxwasm.Analyzer
	wasmErr      error
)

// indexGraph indexes a tree with the analyzers the syntax workers run.
func indexGraph(t *testing.T, tree *memoryTree) *repoindex.Graph {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the fixture store needs an owner-only folder")
	}
	wasmOnce.Do(func() { wasmAnalyzer, wasmErr = syntaxwasm.New(context.Background(), syntaxwasm.Config{}) })
	if wasmErr != nil {
		t.Fatal(wasmErr)
	}
	if !wasmAnalyzer.Available() {
		t.Skip("the wazero compiler does not run on this platform")
	}
	goAnalyzer, err := semanticimpact.NewGoSyntaxAnalyzer(syntaxanalysis.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	store, err := repoindex.NewStore(filepath.Join(t.TempDir(), "index"), [32]byte{9}, repoindex.DefaultStoreLimits())
	if err != nil {
		t.Fatal(err)
	}
	graph, _, err := repoindex.Builder{Store: store, Analyzer: syntaxanalysis.NewDispatcher(goAnalyzer, wasmAnalyzer), Parallelism: 2}.Load(context.Background(), tree)
	if err != nil {
		t.Fatal(err)
	}
	return graph
}

func build(t *testing.T, in Input) Plan {
	t.Helper()
	plan, err := Build(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	return plan
}

func input(t *testing.T, tree *memoryTree, graph *repoindex.Graph, unitBytes int) Input {
	return Input{Head: testHead(t), Tree: tree, Graph: graph, Path: ".", Limits: DefaultLimits(unitBytes)}
}

// checkGolden compares a plan's canonical encoding, indented, and its
// digest with testdata/name.json. Run with -update to write it.
func checkGolden(t *testing.T, name string, plan Plan) {
	t.Helper()
	encoded, err := plan.Encode()
	if err != nil {
		t.Fatal(err)
	}
	var indented bytes.Buffer
	if err := json.Indent(&indented, encoded, "", "  "); err != nil {
		t.Fatal(err)
	}
	got := indented.String() + "\ndigest: " + plan.Digest + "\n"
	path := filepath.Join("testdata", name+".json")
	if *update {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(want) != got {
		t.Fatalf("%s differs from the golden file:\n%s", name, got)
	}
}

// checkPlan checks what holds for every plan: units within their bounds
// and valid as specs, a source unit within one module, every line of a
// reviewed file in exactly one range of one unit, and every file of the
// tree in a unit or left out once.
func checkPlan(t *testing.T, plan Plan, tree *memoryTree) {
	t.Helper()
	covered := map[string][]int{}
	parts := map[string][]int{}
	for i, u := range plan.Units {
		if u.ID != fmt.Sprintf("u%d", i+1) || len(u.Ranges) == 0 || len(u.Ranges) > plan.Limits.MaxUnitRanges || u.Bytes > plan.Limits.UnitBytes {
			t.Fatalf("unit %d: %+v", i, u)
		}
		if _, err := u.Target(plan.Head); err != nil {
			t.Fatalf("unit %s is not a valid spec: %v", u.ID, err)
		}
		total := 0
		for _, r := range u.Ranges {
			total += r.Bytes
			if !u.Config && !within(r.Path, u.Module) && u.Module != "." {
				t.Fatalf("unit %s of module %s holds %s", u.ID, u.Module, r.Path)
			}
			content := tree.files[r.Path]
			lines := strings.SplitAfter(content, "\n")
			if lines[len(lines)-1] == "" {
				lines = lines[:len(lines)-1]
			}
			if covered[r.Path] == nil {
				covered[r.Path] = make([]int, len(lines))
			}
			if r.StartLine < 1 || r.EndLine > len(lines) || r.Bytes != len(strings.Join(lines[r.StartLine-1:r.EndLine], "")) || r.FileBytes != len(content) {
				t.Fatalf("unit %s: range %+v of a file of %d lines", u.ID, r, len(lines))
			}
			for line := r.StartLine; line <= r.EndLine; line++ {
				covered[r.Path][line-1]++
			}
			parts[r.Path] = append(parts[r.Path], r.Part, r.Parts)
		}
		if total != u.Bytes {
			t.Fatalf("unit %s counts %d bytes, its ranges %d", u.ID, u.Bytes, total)
		}
	}
	for p, lines := range covered {
		if slices.ContainsFunc(lines, func(n int) bool { return n != 1 }) {
			t.Fatalf("%s: lines covered %v times", p, lines)
		}
		// Each range carries its part and the file's count of parts.
		var numbers []int
		for i := 0; i < len(parts[p]); i += 2 {
			if parts[p][i+1] != len(parts[p])/2 {
				t.Fatalf("%s: parts %v", p, parts[p])
			}
			numbers = append(numbers, parts[p][i])
		}
		slices.Sort(numbers)
		for i, n := range numbers {
			if n != i+1 {
				t.Fatalf("%s: parts %v", p, parts[p])
			}
		}
	}
	left := 0
	for _, l := range plan.LeftOut {
		left += l.Files
		for _, p := range l.Paths {
			if _, ok := covered[p]; ok {
				t.Fatalf("%s is both reviewed and left out as %s", p, l.Reason)
			}
		}
	}
	if plan.Files != len(tree.order) || len(covered)+left != plan.Files {
		t.Fatalf("%d files: %d reviewed and %d left out", plan.Files, len(covered), left)
	}
}

const unitBytes = 200

// goModule is a Go module of several packages: main imports auth and store,
// auth imports store, store imports calc.
var goModule = map[string]string{
	"go.mod":          "module example.com/m\n\ngo 1.22\n",
	"calc/calc.go":    "package calc\n\n// Add adds.\nfunc Add(a, b int) int { return a + b }\n\n// Sub subtracts.\nfunc Sub(a, b int) int { return a - b }\n",
	"calc/acc.go":     "package calc\n\n// Acc sums.\ntype Acc struct{ total int }\n\n// Push adds v.\nfunc (a *Acc) Push(v int) { a.total = Add(a.total, v) }\n",
	"store/store.go":  "package store\n\nimport \"example.com/m/calc\"\n\n// Save stores a sum.\nfunc Save(v int) int { return calc.Add(v, 1) }\n",
	"auth/token.go":   "package auth\n\nimport \"example.com/m/store\"\n\n// Check checks a token.\nfunc Check(v int) bool { return store.Save(v) > 0 }\n",
	"cmd/app/main.go": "package main\n\nimport (\n\t\"example.com/m/auth\"\n\t\"example.com/m/store\"\n)\n\nfunc main() {\n\t_ = auth.Check(store.Save(1))\n}\n",
}

// bigGo is a Go file of eight functions, larger than one unit.
var bigGo = func() string {
	var b strings.Builder
	b.WriteString("package big\n\n")
	for i := range 8 {
		fmt.Fprintf(&b, "// F%d returns %d.\nfunc F%d() int {\n\tx := %d\n\n\treturn x\n}\n\n", i, i, i, i)
	}
	return b.String()
}()

// mixed is a repository of several languages and modules, with
// repository configuration and a file that splits.
var mixed = map[string]string{
	".github/workflows/ci.yml": "name: ci\non: [push]\njobs:\n  test:\n    runs-on: ubuntu-latest\n    steps:\n      - run: go test ./...\n",
	"Dockerfile":               "FROM golang:1.26\nCOPY . /src\nRUN go build ./...\n",
	"AGENTS.md":                "Run the tests before you commit.\n",
	"README.md":                "# Mixed\n",
	"web/package.json":         "{\n  \"name\": \"web\"\n}\n",
	"web/src/app.ts":           "import { format } from \"./util\";\n\nexport function show(): string {\n  return format(1);\n}\n",
	"web/src/util.ts":          "export function format(value: number): string {\n  return String(value);\n}\n",
	"py/pyproject.toml":        "[project]\nname = \"svc\"\n",
	"py/svc/handler.py":        "def handle(request):\n    return request\n",
	"big/big.go":               bigGo,
}

// leftOut holds a file for most reasons a plan leaves one out.
var leftOut = map[string]string{
	".da-yu/ignore":       "legacy/\n",
	"app/main.go":         "package main\n\nfunc main() {}\n",
	"app/main_test.go":    "package main\n\nimport \"testing\"\n\nfunc TestMain(t *testing.T) {}\n",
	"app/api.pb.go":       "package main\n",
	"app/gen.go":          "// Code generated by tool. DO NOT EDIT.\n\npackage main\n",
	"app/empty.go":        "",
	"app/binary.go":       "package main\x00\n",
	"app/line.go":         "package main\n\n// " + strings.Repeat("x", unitBytes) + "\n",
	"app/huge.go":         "package main\n\n" + strings.Repeat("// a comment line\n", 500),
	"app/link.go":         "main.go",
	"app/missing.go":      "package main\n\nconst Missing = 1\n",
	"vendor/dep/dep.go":   "package dep\n",
	"legacy/old.go":       "package legacy\n",
	"scratch/s.go":        "package scratch\n",
	"docs/guide.md":       "# Guide\n",
	"lib/" + longName:     "package lib\n",
	"tool/tool.go":        "package tool\n\nfunc Run() {}\n",
	"tool/other/other.go": "package other\n\nfunc Other() {}\n",
}

var longName = strings.Repeat("n", 520) + ".go"

func leftOutInput(t *testing.T) (*memoryTree, Input) {
	tree := newTree(leftOut, []string{"app/link.go"}, []string{"app/missing.go"})
	in := input(t, tree, nil, unitBytes)
	in.Exclude = []string{"scratch/**"}
	in.Limits.MaxFileBytes = 4 << 10
	return tree, in
}

func TestPlanGoldens(t *testing.T) {
	tree := newTree(goModule, nil, nil)
	plan := build(t, input(t, tree, indexGraph(t, tree), unitBytes))
	checkPlan(t, plan, tree)
	checkGolden(t, "go_module", plan)

	tree = newTree(mixed, nil, nil)
	plan = build(t, input(t, tree, indexGraph(t, tree), 160))
	checkPlan(t, plan, tree)
	checkGolden(t, "mixed", plan)
	if !plan.Units[0].Config {
		t.Fatalf("the first unit is not the configuration unit: %+v", plan.Units[0])
	}

	tree, in := leftOutInput(t)
	plan = build(t, in)
	checkPlan(t, plan, tree)
	checkGolden(t, "left_out", plan)
}

// A file over the unit splits at the ends of its top-level definitions
// with an index, and at blank lines without one.
func TestPlanSplitsAtDefinitionsWithAnIndex(t *testing.T) {
	tree := newTree(mixed, nil, nil)
	graph := indexGraph(t, tree)
	var ends []int
	graph.EachTopLevelDefinition(func(s repoindex.Symbol) bool {
		if s.Path == "big/big.go" {
			_, end := s.Lines()
			ends = append(ends, end)
		}
		return true
	})
	if len(ends) < 8 {
		t.Fatalf("big/big.go has %d top-level definitions", len(ends))
	}
	for name, test := range map[string]struct {
		graph *repoindex.Graph
		ends  []int
	}{"with an index": {graph, ends}, "without one": {nil, nil}} {
		plan := build(t, input(t, tree, test.graph, 160))
		checkPlan(t, plan, tree)
		var got []target.Range
		for _, u := range plan.Units {
			for _, r := range u.Ranges {
				if r.Path == "big/big.go" {
					got = append(got, r.Range)
				}
			}
		}
		slices.SortFunc(got, func(a, b target.Range) int { return a.StartLine - b.StartLine })
		want, err := target.SplitRanges("big/big.go", []byte(bigGo), 160, test.ends)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) < 2 || !slices.Equal(got, want) {
			t.Fatalf("%s: parts %v, want %v", name, got, want)
		}
		for _, r := range got[:len(got)-1] {
			if test.graph != nil && !slices.Contains(ends, r.EndLine) {
				t.Fatalf("%s: part %+v does not end at a definition", name, r)
			}
		}
	}
}

// The same input gives the same plan and digest, whatever order the tree
// lists its files in.
func TestPlanIsDeterministic(t *testing.T) {
	tree := newTree(goModule, nil, nil)
	graph := indexGraph(t, tree)
	first := build(t, input(t, tree, graph, unitBytes))
	again := build(t, input(t, tree, graph, unitBytes))
	slices.Reverse(tree.order)
	reversed := build(t, input(t, tree, graph, unitBytes))
	for name, plan := range map[string]Plan{"again": again, "reversed": reversed} {
		a, _ := first.Encode()
		b, _ := plan.Encode()
		if !bytes.Equal(a, b) || first.Digest != plan.Digest || first.Digest == "" {
			t.Fatalf("%s: the plan differs\n%s\n%s", name, a, b)
		}
	}
	other := build(t, input(t, tree, graph, unitBytes-1))
	if other.Digest == first.Digest {
		t.Fatal("plans of different unit bytes share a digest")
	}
}

// Units of equal score are in path order, and so are modules and packages
// of equal rank.
func TestPlanBreaksTiesByPath(t *testing.T) {
	files := map[string]string{"b/x.go": "package b\n", "a/y.go": "package a\n", "c/p/z.go": "package p\n", "c/o/w.go": "package o\n"}
	for _, order := range [][]string{{"a/y.go", "b/x.go", "c/o/w.go", "c/p/z.go"}, {"c/p/z.go", "c/o/w.go", "b/x.go", "a/y.go"}} {
		tree := newTree(files, nil, nil)
		tree.order = order
		plan := build(t, input(t, tree, nil, unitBytes))
		checkPlan(t, plan, tree)
		var got []string
		for _, u := range plan.Units {
			for _, r := range u.Ranges {
				got = append(got, r.Path)
			}
		}
		if want := []string{"a/y.go", "b/x.go", "c/o/w.go", "c/p/z.go"}; !slices.Equal(got, want) {
			t.Fatalf("walk %v: units hold %v, want %v", order, got, want)
		}
	}
}

// --path restricts the units to a folder and leaves every file's rank as
// it is without it.
func TestPlanPathKeepsTheRanks(t *testing.T) {
	tree := newTree(goModule, nil, nil)
	graph := indexGraph(t, tree)
	whole := build(t, input(t, tree, graph, unitBytes))
	ranks := map[string]Rank{}
	for _, u := range whole.Units {
		for _, r := range u.Ranges {
			ranks[r.Path] = r.Rank
		}
	}
	in := input(t, tree, graph, unitBytes)
	in.Path = "calc"
	plan := build(t, in)
	checkPlan(t, plan, tree)
	reviewed := 0
	for _, u := range plan.Units {
		for _, r := range u.Ranges {
			reviewed++
			if !strings.HasPrefix(r.Path, "calc/") || r.Rank != ranks[r.Path] || r.Rank.File == 0 {
				t.Fatalf("%s ranks %+v with --path, %+v without", r.Path, r.Rank, ranks[r.Path])
			}
		}
	}
	if reviewed != 2 || plan.LeftOutOf(ReasonPath).Files != len(goModule)-2 {
		t.Fatalf("reviewed %d ranges; left out %+v", reviewed, plan.LeftOut)
	}
}

// Each reason leaves out the file that has it.
func TestPlanLeavesFilesOutWithTheirReason(t *testing.T) {
	tree, in := leftOutInput(t)
	plan := build(t, in)
	checkPlan(t, plan, tree)
	for reason, paths := range map[string][]string{
		ReasonIgnored:    {"legacy/old.go"},
		ReasonVendored:   {"vendor/dep/dep.go"},
		ReasonGenerated:  {"app/api.pb.go", "app/gen.go"},
		ReasonTest:       {"app/main_test.go"},
		ReasonNotSource:  {"docs/guide.md"},
		ReasonPathFilter: {"scratch/s.go"},
		ReasonUnnameable: {"lib/" + longName},
		ReasonNotText:    {"app/binary.go", "app/empty.go", "app/link.go"},
		ReasonUnreadable: {"app/missing.go"},
		ReasonFileSize:   {"app/huge.go", "app/line.go"},
	} {
		if got := plan.LeftOutOf(reason); got.Files != len(paths) || !slices.Equal(got.Paths, paths) {
			t.Fatalf("%s: %+v, want %v", reason, got, paths)
		}
	}
	for name, test := range map[string]struct {
		edit   func(*Input)
		reason string
		paths  []string
	}{
		"path": {func(in *Input) { in.Path = "tool" }, ReasonPath, nil},
		// The map reads .da-yu/ignore, and the plan tool/tool.go.
		"read limit": {func(in *Input) { in.Path, in.Limits.MaxReadFiles = "tool", 2 }, ReasonReadLimit, []string{"tool/other/other.go"}},
		// The configuration unit and the unit of app are the two units.
		"unit cap": {func(in *Input) { in.Limits.MaxUnits = 2 }, ReasonUnitCap, []string{"tool/other/other.go", "tool/tool.go"}},
	} {
		tree, in := leftOutInput(t)
		test.edit(&in)
		plan := build(t, in)
		checkPlan(t, plan, tree)
		got := plan.LeftOutOf(test.reason)
		if test.paths != nil && !slices.Equal(got.Paths, test.paths) || got.Files == 0 {
			t.Fatalf("%s: %+v", name, got)
		}
	}
	// A tree cut by the entry limit leaves the plan incomplete.
	in.Limits.MaxEntries = 3
	if plan := build(t, in); !slices.Contains(plan.Incomplete, IncompleteTree) || plan.Files != 3 {
		t.Fatalf("cut tree: %+v", plan)
	}
}

// A file larger than the bytes left to read is left out past the read
// limit, not as too large, and no read passes MaxReadBytes.
func TestPlanReadsWithinTheBytesLeft(t *testing.T) {
	tree, in := leftOutInput(t)
	// The map reads .da-yu/ignore, 8 bytes; 20 are left, less than either
	// file of tool.
	in.Path, in.Limits.MaxReadBytes = "tool", 28
	plan := build(t, in)
	checkPlan(t, plan, tree)
	if got := plan.LeftOutOf(ReasonReadLimit); got.Files != 2 || len(plan.Units) != 0 {
		t.Fatalf("read limit %+v, %d units", got, len(plan.Units))
	}
	if got := plan.LeftOutOf(ReasonFileSize); got.Files != 0 {
		t.Fatalf("too large %+v", got)
	}
}

// A .da-yu/ignore that cannot be applied in full stops the plan: no units,
// and an error that names the bound it passed.
func TestPlanRefusesAnIgnoreFileItCannotApply(t *testing.T) {
	limits := repoarch.DefaultLimits()
	var rules strings.Builder
	for i := range limits.MaxIgnoreRules + 1 {
		fmt.Fprintf(&rules, "dir%d/\n", i)
	}
	for name, test := range map[string]struct {
		ignore, reason, words string
	}{
		"rules":     {rules.String(), repoarch.ReasonIgnoreRules, fmt.Sprintf("more than %d rules", limits.MaxIgnoreRules)},
		"file size": {strings.Repeat("#", limits.MaxFileBytes+1) + "\n", repoarch.ReasonIgnoreFile, fmt.Sprintf("its bound of %d KiB", limits.MaxFileBytes>>10)},
	} {
		files := maps.Clone(leftOut)
		files[".da-yu/ignore"] = test.ignore
		in := input(t, newTree(files, nil, nil), nil, unitBytes)
		plan, err := Build(context.Background(), in)
		var refused *IgnoreNotAppliedError
		if !errors.As(err, &refused) || !slices.Contains(refused.Reasons, test.reason) || !strings.Contains(err.Error(), test.words) || len(plan.Units) != 0 {
			t.Fatalf("%s: %v, %d units", name, err, len(plan.Units))
		}
	}
}

// When the map lists fewer modules than the commit has, a file is still in
// the module of the nearest folder with a manifest: two small modules past
// the list are a unit each, not part of the root module.
func TestPlanFindsModulesPastTheMapsList(t *testing.T) {
	files := map[string]string{"go.mod": "module root\n", "main.go": "package main\n\nfunc main() {}\n",
		"z/c1/go.mod": "module c1\n", "z/c1/x.go": "package c1\n\nfunc X() {}\n",
		"z/c2/go.mod": "module c2\n", "z/c2/y.go": "package c2\n\nfunc Y() {}\n"}
	for i := range repoarch.DefaultLimits().MaxModules {
		files[fmt.Sprintf("a%04d/go.mod", i)] = fmt.Sprintf("module a%d\n", i)
	}
	tree := newTree(files, nil, nil)
	in := input(t, tree, nil, unitBytes)
	in.Path = "z"
	plan := build(t, in)
	checkPlan(t, plan, tree)
	if !slices.Contains(plan.Incomplete, repoarch.ReasonModules) {
		t.Fatalf("the map's list of modules was not cut: %v", plan.Incomplete)
	}
	modules, sources := map[string]string{}, 0
	for _, u := range plan.Units {
		if u.Config {
			continue
		}
		sources++
		for _, r := range u.Ranges {
			modules[r.Path] = u.Module
		}
	}
	if sources != 2 || modules["z/c1/x.go"] != "z/c1" || modules["z/c2/y.go"] != "z/c2" {
		t.Fatalf("units %+v", plan.Units)
	}
}

func TestPlanRefusesInvalidInput(t *testing.T) {
	tree := newTree(goModule, nil, nil)
	for name, edit := range map[string]func(*Input){
		"no tree":       func(in *Input) { in.Tree = nil },
		"unit too big":  func(in *Input) { in.Limits.UnitBytes = target.MaxUnitBytes + 1 },
		"no unit bytes": func(in *Input) { in.Limits.UnitBytes = 0 },
		"path above":    func(in *Input) { in.Path = "../x" },
		"other head": func(in *Input) {
			in.Head, _ = evidence.NewRevisionIdentity(evidence.RevisionKindGitCommit, evidence.RevisionAlgorithmSHA1, strings.Repeat("3", 40))
		},
	} {
		in := input(t, tree, nil, unitBytes)
		edit(&in)
		if _, err := Build(context.Background(), in); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("%s: err=%v", name, err)
		}
	}
}
