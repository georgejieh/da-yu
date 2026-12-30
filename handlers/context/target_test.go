package context

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/georgejieh/da-yu/artifact"
	"github.com/georgejieh/da-yu/audit"
	"github.com/georgejieh/da-yu/controlplane"
	modelhandler "github.com/georgejieh/da-yu/handlers/model"
	sourcehandler "github.com/georgejieh/da-yu/handlers/source"
	targethandler "github.com/georgejieh/da-yu/handlers/target"
	"github.com/georgejieh/da-yu/internal/evidence"
	"github.com/georgejieh/da-yu/internal/review"
	"github.com/georgejieh/da-yu/internal/scm"
	"github.com/georgejieh/da-yu/internal/testsupport"
)

// disagreeingTargetIndex plans a unit with items over the unit's own lines,
// facts that name other files, and codebase facts that describe a change.
type disagreeingTargetIndex struct{}

func (disagreeingTargetIndex) Identity() string { return strings.Repeat("8", 64) }

func (disagreeingTargetIndex) ContextPlan(context.Context, evidence.RepositoryIdentity, evidence.RevisionIdentity, evidence.RevisionIdentity) (review.ContextPlan, error) {
	return review.ContextPlan{}, errors.New("a codebase review plans its unit")
}

func (disagreeingTargetIndex) TargetContextPlan(context.Context, evidence.RepositoryIdentity, evidence.RevisionIdentity, []review.ReviewTargetFile) (review.ContextPlan, review.ReviewTargetFacts, error) {
	plan := review.ContextPlan{
		State: review.ContextIndexUsed, Complete: true, Dependents: 3,
		Coverage: review.ContextIndexCoverage{Files: 3, Indexed: 3},
		Items: []review.ContextPlanItem{
			{Stage: review.ContextStageEnclosingSymbol, Path: "a.go", StartLine: 1, EndLine: 3, Rank: 1},
			{Stage: review.ContextStageDirectReference, Path: "a.go", StartLine: 2, EndLine: 2, Rank: 1, Depth: 1},
			{Stage: review.ContextStageDirectReference, Path: "use.go", StartLine: 2, EndLine: 2, Rank: 2, Depth: 1},
		},
		Changed: []review.ContextPlanDefinition{{Path: "a.go", StartLine: 1, EndLine: 3, Dependents: 3}},
		Codebase: &review.CodebaseFacts{BaseCommit: strings.Repeat("2", 40), Complete: true, Modules: []review.CodebaseModule{{Root: ".", Languages: []string{"go"}, Files: 2}},
			Change: review.CodebaseChange{Files: []review.CodebaseFile{{Path: "a.go", Module: 0}}}},
	}
	facts := review.ReviewTargetFacts{
		UnitID: "other", CommitID: strings.Repeat("9", 40),
		Files:    []review.ReviewTargetFile{{Path: "use.go", StartLine: 1, EndLine: 2, Part: 1, Parts: 1}},
		Features: []review.ReviewTargetFeature{{Kind: "main", Framework: "go", Path: "use.go", Line: 1}},
	}
	return plan, facts, nil
}

// targetGenerationPayload runs a source, target and context task over a head
// holding contents, with index as the context's index source and runs as its
// check results, and returns the context packet the context task built.
func targetGenerationPayload(t *testing.T, contents map[string][]byte, ranges []targethandler.Range, index IndexContextSource, runs ...review.TargetCheckRuns) []byte {
	t.Helper()
	repository, _ := evidence.NewRepositoryIdentity("github.com", []string{"owner"}, "repo")
	head, _ := evidence.NewRevisionIdentity(evidence.RevisionKindGitCommit, evidence.RevisionAlgorithmSHA1, strings.Repeat("2", 40))
	adapterIdentity, _ := evidence.NewSourceAdapterIdentity(evidence.SourceAdapterKindGit, "test-source", "1.0.0", []evidence.SourceAdapterCapability{evidence.SourceCapabilityReadManifest, evidence.SourceCapabilityReadContent})
	adapter := &contextTestSource{identity: adapterIdentity, results: map[string]scm.SourceAdapterResult{head.Identity(): makeSourceResult(t, contents)}}
	store, _ := artifact.NewMemoryStore(artifact.ProtectionProcessPrivate, 100)
	scope, _ := audit.NewReviewScope("tenant", "repository", "run")
	headInput, _ := sourcehandler.NewInput(repository, head, adapterIdentity)
	headArtifact, _ := sourcehandler.NewInputArtifact(scope, headInput, artifact.ClassificationConfidential, artifact.ProtectionProcessPrivate, []string{strings.Repeat("b", 64)}, time.UnixMilli(50), time.UnixMilli(10000))
	unit, err := targethandler.NewUnit(head, "u1", ranges)
	if err != nil {
		t.Fatal(err)
	}
	unitArtifact, err := targethandler.NewUnitArtifact(scope, unit, artifact.ClassificationConfidential, artifact.ProtectionProcessPrivate, []string{strings.Repeat("b", 64)}, time.UnixMilli(50), time.UnixMilli(10000))
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []artifact.Artifact{headArtifact, unitArtifact} {
		if _, err := store.Put(context.Background(), value, time.UnixMilli(50)); err != nil {
			t.Fatal(err)
		}
	}
	sourceTaskHandler, _ := sourcehandler.NewHandler(store, adapter, contextTestClock{time.UnixMilli(200)})
	targetTaskHandler, _ := targethandler.NewHandler(store, contextTestClock{time.UnixMilli(210)})
	contextTaskHandler, err := NewHandler(store, contextTestClock{time.UnixMilli(230)}, contextTestAuthorizer{identity: strings.Repeat("5", 64)}, testsupport.FileCheckingGenerationSanitizer{})
	if err != nil {
		t.Fatal(err)
	}
	if index != nil {
		if contextTaskHandler, err = contextTaskHandler.WithRepositoryContext(index, review.DefaultContextBudget()); err != nil {
			t.Fatal(err)
		}
	}
	if contextTaskHandler, err = contextTaskHandler.WithReviewTarget(""); err != nil {
		t.Fatal(err)
	}
	for _, runs := range runs {
		if contextTaskHandler, err = contextTaskHandler.WithTargetCheckRuns(runs); err != nil {
			t.Fatal(err)
		}
	}
	headTask, _ := controlplane.NewTaskDefinition("source-head", controlplane.TaskAcquireSource, headArtifact.Identity(), sourceTaskHandler.HandlerIdentity(), nil, 1, 1000, 30000, true)
	targetTask, _ := controlplane.NewTaskDefinition("target", controlplane.TaskBuildChange, unitArtifact.Identity(), targetTaskHandler.HandlerIdentity(), []string{"source-head"}, 1, 1000, 30000, true)
	contextTask, _ := controlplane.NewTaskDefinition("context", controlplane.TaskAssembleContext, strings.Repeat("4", 64), contextTaskHandler.HandlerIdentity(), []string{"target"}, 1, 1000, 30000, true)
	plan, err := controlplane.NewReviewRunPlan(scope, strings.Repeat("e", 64), strings.Repeat("f", 64), controlplane.ReviewRunAdvisory, []controlplane.TaskDefinition{headTask, targetTask, contextTask})
	if err != nil {
		t.Fatal(err)
	}
	coordinator, _ := controlplane.NewCoordinator(controlplane.NewMemoryRunJournal())
	if _, err := coordinator.Open(context.Background(), plan, time.UnixMilli(100)); err != nil {
		t.Fatal(err)
	}
	var output string
	for i, step := range []struct {
		task    controlplane.TaskDefinition
		handler controlplane.TaskHandler
	}{{headTask, sourceTaskHandler}, {targetTask, targetTaskHandler}, {contextTask, contextTaskHandler}} {
		at := time.UnixMilli(int64(101 + 2*i))
		state, err := coordinator.Advance(context.Background(), plan, at)
		if err != nil {
			t.Fatal(err)
		}
		lease, acquired, err := coordinator.ClaimTask(context.Background(), plan, step.task.Key(), step.task.HandlerIdentity(), "worker", at)
		if err != nil || !acquired {
			t.Fatalf("claim %s=(%v,%v)", step.task.Key(), acquired, err)
		}
		dependencies, err := controlplane.TaskDependencyOutputsFromState(state, step.task)
		if err != nil {
			t.Fatal(err)
		}
		request, err := controlplane.NewTaskExecutionRequestWithDependencies(plan, step.task, lease, dependencies)
		if err != nil {
			t.Fatal(err)
		}
		completion := step.handler.Execute(context.Background(), request)
		if completion.Status() != controlplane.TaskCompletionSucceeded {
			t.Fatalf("%s completion=%#v failure=%s", step.task.Key(), completion, completion.Failure())
		}
		if _, err := coordinator.CompleteTask(context.Background(), plan, lease, completion, at.Add(time.Millisecond)); err != nil {
			t.Fatal(err)
		}
		output = completion.OutputIdentity()
	}
	generation, err := store.Get(context.Background(), scope, output, time.UnixMilli(231))
	if err != nil {
		t.Fatal(err)
	}
	input, err := modelhandler.ParseGenerationInput(generation.Payload())
	if err != nil {
		t.Fatal(err)
	}
	packet, err := store.Get(context.Background(), scope, input.ContextArtifactIdentity(), time.UnixMilli(231))
	if err != nil {
		t.Fatal(err)
	}
	return packet.Payload()
}

type targetPacketWire struct {
	Task   string `json:"task"`
	Memory struct {
		RetrievalIdentity string            `json:"retrieval_identity"`
		Items             []json.RawMessage `json:"items"`
	} `json:"memory"`
	AdditionalMemory []json.RawMessage          `json:"additional_memory"`
	Codebase         map[string]json.RawMessage `json:"codebase"`
	Sources          []struct {
		Stage     string `json:"stage"`
		Path      string `json:"path"`
		StartLine int    `json:"start_line"`
		EndLine   int    `json:"end_line"`
		Content   string `json:"content"`
	} `json:"sources"`
	ReviewTarget struct {
		UnitID   string `json:"unit_id"`
		CommitID string `json:"commit_id"`
		Files    []struct {
			Path      string `json:"path"`
			StartLine int    `json:"start_line"`
			EndLine   int    `json:"end_line"`
		} `json:"files"`
		Features []struct {
			Path string `json:"path"`
		} `json:"features"`
	} `json:"review_target"`
}

// The text of a unit comes from the head snapshot alone: an index whose plan
// covers the unit's lines and whose facts name other files changes neither
// the review_target sources nor the files the packet names.
func TestTargetContextTakesTheUnitFromTheSnapshotOnly(t *testing.T) {
	contents := map[string][]byte{
		"a.go":   []byte("package p\nfunc A(x int) int { return 10 / x }\n// end\n"),
		"use.go": []byte("package p\nfunc Use() int { return A(0) }\n"),
	}
	ranges := []targethandler.Range{{Path: "a.go", StartLine: 1, EndLine: 3, Part: 1, Parts: 1}}
	decode := func(payload []byte) targetPacketWire {
		var wire targetPacketWire
		if err := json.Unmarshal(payload, &wire); err != nil {
			t.Fatal(err)
		}
		return wire
	}
	plain := decode(targetGenerationPayload(t, contents, ranges, nil))
	indexed := decode(targetGenerationPayload(t, contents, ranges, disagreeingTargetIndex{}))
	for name, wire := range map[string]targetPacketWire{"without an index": plain, "with an index": indexed} {
		if wire.Task != review.ContextTaskTargetCandidateGeneration.String() || wire.ReviewTarget.UnitID != "u1" || wire.ReviewTarget.CommitID != strings.Repeat("2", 40) ||
			len(wire.ReviewTarget.Files) != 1 || wire.ReviewTarget.Files[0].Path != "a.go" || wire.ReviewTarget.Files[0].StartLine != 1 || wire.ReviewTarget.Files[0].EndLine != 3 {
			t.Fatalf("%s: review_target=%+v", name, wire.ReviewTarget)
		}
		if wire.Memory.RetrievalIdentity == "" || len(wire.Memory.Items) != 0 || len(wire.AdditionalMemory) != 0 {
			t.Fatalf("%s: memory=%+v additional=%d", name, wire.Memory, len(wire.AdditionalMemory))
		}
		if len(wire.ReviewTarget.Features) != 0 {
			t.Fatalf("%s: a feature outside the unit was listed: %+v", name, wire.ReviewTarget.Features)
		}
		var target []string
		for _, source := range wire.Sources {
			if source.Stage == "changed_hunk" || source.Stage == "removed_lines" || source.Stage == "enclosing_symbol" {
				t.Fatalf("%s: a %s source in a codebase review", name, source.Stage)
			}
			if source.Stage == "review_target" {
				target = append(target, source.Content)
			} else if source.Path == "a.go" {
				t.Fatalf("%s: index context repeats the unit's lines: %+v", name, source)
			}
		}
		if len(target) != 1 || strings.TrimSuffix(target[0], "\n") != strings.TrimSuffix(string(contents["a.go"]), "\n") {
			t.Fatalf("%s: review_target sources=%q", name, target)
		}
	}
	sawUse := false
	for _, source := range indexed.Sources {
		sawUse = sawUse || source.Path == "use.go" && source.Stage == "direct_reference"
	}
	if !sawUse {
		t.Fatal("the index's reference outside the unit was not kept")
	}
	if _, ok := indexed.Codebase["overview"]; !ok {
		t.Fatalf("no codebase overview: %v", indexed.Codebase)
	}
	if _, ok := indexed.Codebase["change"]; ok {
		t.Fatal("a codebase review's codebase object describes a change")
	}
}

// The failing check results of a unit are carried as target_check_runs, and
// change nothing else of the packet but its token estimate.
func TestTargetContextCarriesTheUnitsCheckResults(t *testing.T) {
	contents := map[string][]byte{
		"a.go":   []byte("package p\nfunc A(x int) int { return 10 / x }\n"),
		"use.go": []byte("package p\nfunc Use() int { return A(0) }\n"),
	}
	ranges := []targethandler.Range{{Path: "a.go", StartLine: 1, EndLine: 2, Part: 1, Parts: 1}}
	runs, err := review.NewTargetCheckRuns(strings.Repeat("2", 40), []review.TargetCheckRun{{Name: "go vet ./...", Failing: []string{"a.go:2: divides by zero"}}})
	if err != nil {
		t.Fatal(err)
	}
	decode := func(payload []byte) map[string]json.RawMessage {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(payload, &fields); err != nil {
			t.Fatal(err)
		}
		return fields
	}
	plain := decode(targetGenerationPayload(t, contents, ranges, disagreeingTargetIndex{}))
	checked := decode(targetGenerationPayload(t, contents, ranges, disagreeingTargetIndex{}, runs))
	if !strings.Contains(string(checked["target_check_runs"]), `"failing":["a.go:2: divides by zero"]`) || plain["target_check_runs"] != nil {
		t.Fatalf("target_check_runs %s, then %s", plain["target_check_runs"], checked["target_check_runs"])
	}
	for name, want := range plain {
		if !strings.Contains(name, "identity") && name != "context_manifest" && !strings.Contains(string(want), "retrieval_identity") && string(checked[name]) != string(want) {
			t.Errorf("%s changed:\n%s\n%s", name, want, checked[name])
		}
	}
}
