package target

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/georgejieh/da-yu/artifact"
	"github.com/georgejieh/da-yu/audit"
	"github.com/georgejieh/da-yu/controlplane"
	sourcehandler "github.com/georgejieh/da-yu/handlers/source"
	"github.com/georgejieh/da-yu/internal/evidence"
	"github.com/georgejieh/da-yu/internal/scm"
)

type fixedClock struct{ at time.Time }

func (c fixedClock) Now() time.Time { return c.at }

type headAdapter struct {
	identity evidence.SourceAdapterIdentity
	result   scm.SourceAdapterResult
}

func (a *headAdapter) Identity() evidence.SourceAdapterIdentity { return a.identity }
func (a *headAdapter) Acquire(context.Context, evidence.RepositoryAcquisitionRequest) scm.SourceAdapterResult {
	return a.result
}

func headResult(t *testing.T, contents map[string][]byte) scm.SourceAdapterResult {
	t.Helper()
	files := make([]evidence.RepositoryFile, 0, len(contents))
	for path, content := range contents {
		file, err := evidence.NewRepositoryFile(path, content)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, file)
	}
	manifest, err := evidence.NewRepositoryManifest(files)
	if err != nil {
		t.Fatal(err)
	}
	return scm.SourceAdapterResult{Outcome: evidence.AcquisitionOutcomeAcquired, Reason: evidence.AcquisitionReasonNone, Manifest: manifest, Contents: contents}
}

// targetRun is a target task run against an acquired head.
type targetRun struct {
	completion controlplane.TaskCompletion
	store      artifact.Store
	scope      audit.ReviewScope
	unit       artifact.Artifact
	snapshot   artifact.Artifact
}

// runTarget acquires a head holding contents and runs the target task with
// the unit spec spec, or the spec of ranges when spec is nil.
func runTarget(t *testing.T, contents map[string][]byte, ranges []Range, spec []byte) targetRun {
	t.Helper()
	return runTargetAfter(t, "source-head", contents, ranges, spec)
}

// runTargetAfter is runTarget with the source task, which the target task
// depends on, named headKey.
func runTargetAfter(t *testing.T, headKey string, contents map[string][]byte, ranges []Range, spec []byte) targetRun {
	t.Helper()
	repository, _ := evidence.NewRepositoryIdentity("github.com", []string{"owner"}, "repo")
	head := testHead(t)
	adapterIdentity, _ := evidence.NewSourceAdapterIdentity(evidence.SourceAdapterKindGit, "test-source", "1.0.0", []evidence.SourceAdapterCapability{evidence.SourceCapabilityReadManifest, evidence.SourceCapabilityReadContent})
	store, _ := artifact.NewMemoryStore(artifact.ProtectionProcessPrivate, 100)
	scope, _ := audit.NewReviewScope("tenant", "repository", "run")
	headInput, _ := sourcehandler.NewInput(repository, head, adapterIdentity)
	headArtifact, err := sourcehandler.NewInputArtifact(scope, headInput, artifact.ClassificationConfidential, artifact.ProtectionProcessPrivate, []string{strings.Repeat("b", 64)}, time.UnixMilli(50), time.UnixMilli(10000))
	if err != nil {
		t.Fatal(err)
	}
	if spec == nil {
		unit, err := NewUnit(head, "u1", ranges)
		if err != nil {
			t.Fatal(err)
		}
		if spec, err = EncodeUnit(unit); err != nil {
			t.Fatal(err)
		}
	}
	unitArtifact, err := artifact.New(scope, artifact.KindTaskInput, "application/json", artifact.ClassificationConfidential, artifact.OriginHost, artifact.ProtectionProcessPrivate, []string{strings.Repeat("c", 64)}, spec, time.UnixMilli(50), time.UnixMilli(10000))
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []artifact.Artifact{headArtifact, unitArtifact} {
		if _, err := store.Put(context.Background(), value, time.UnixMilli(50)); err != nil {
			t.Fatal(err)
		}
	}
	sourceHandler, _ := sourcehandler.NewHandler(store, &headAdapter{identity: adapterIdentity, result: headResult(t, contents)}, fixedClock{time.UnixMilli(200)})
	handler, err := NewHandler(store, fixedClock{time.UnixMilli(210)})
	if err != nil {
		t.Fatal(err)
	}
	headTask, _ := controlplane.NewTaskDefinition(headKey, controlplane.TaskAcquireSource, headArtifact.Identity(), sourceHandler.HandlerIdentity(), nil, 1, 1000, 30000, true)
	targetTask, _ := controlplane.NewTaskDefinition("target", controlplane.TaskBuildChange, unitArtifact.Identity(), handler.HandlerIdentity(), []string{headKey}, 1, 1000, 30000, true)
	plan, err := controlplane.NewReviewRunPlan(scope, strings.Repeat("d", 64), strings.Repeat("e", 64), controlplane.ReviewRunAdvisory, []controlplane.TaskDefinition{headTask, targetTask})
	if err != nil {
		t.Fatal(err)
	}
	coordinator, _ := controlplane.NewCoordinator(controlplane.NewMemoryRunJournal())
	if _, err := coordinator.Open(context.Background(), plan, time.UnixMilli(100)); err != nil {
		t.Fatal(err)
	}
	lease, acquired, err := coordinator.ClaimTask(context.Background(), plan, headKey, sourceHandler.HandlerIdentity(), "worker", time.UnixMilli(101))
	if err != nil || !acquired {
		t.Fatalf("claim source-head=(%v,%v)", acquired, err)
	}
	request, _ := controlplane.NewTaskExecutionRequest(plan, headTask, lease)
	acquiredHead := sourceHandler.Execute(context.Background(), request)
	if acquiredHead.Status() != controlplane.TaskCompletionSucceeded {
		t.Fatalf("source=%#v", acquiredHead)
	}
	if _, err := coordinator.CompleteTask(context.Background(), plan, lease, acquiredHead, time.UnixMilli(102)); err != nil {
		t.Fatal(err)
	}
	state, err := coordinator.Advance(context.Background(), plan, time.UnixMilli(105))
	if err != nil {
		t.Fatal(err)
	}
	lease, acquired, err = coordinator.ClaimTask(context.Background(), plan, "target", handler.HandlerIdentity(), "worker", time.UnixMilli(106))
	if err != nil || !acquired {
		t.Fatalf("claim target=(%v,%v)", acquired, err)
	}
	dependencies, err := controlplane.TaskDependencyOutputsFromState(state, targetTask)
	if err != nil {
		t.Fatal(err)
	}
	request, err = controlplane.NewTaskExecutionRequestWithDependencies(plan, targetTask, lease, dependencies)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := store.Get(context.Background(), scope, acquiredHead.OutputIdentity(), time.UnixMilli(106))
	if err != nil {
		t.Fatal(err)
	}
	return targetRun{completion: handler.Execute(context.Background(), request), store: store, scope: scope, unit: unitArtifact, snapshot: snapshot}
}

func TestHandlerBindsTheUnitAgainstTheHeadSnapshot(t *testing.T) {
	if HandlerIdentity() == "" || len(HandlerIdentity()) != 64 {
		t.Fatalf("handler identity=%q", HandlerIdentity())
	}
	a := []byte("package p\n\nfunc A() int { return 1 }\n")
	b := []byte("package p\nfunc B() int { return 2 }")
	run := runTarget(t, map[string][]byte{"a.go": a, "b.go": b, "c.go": []byte("package p\n")}, []Range{{Path: "a.go", StartLine: 1, EndLine: 3, Part: 1, Parts: 1}, {Path: "b.go", StartLine: 1, EndLine: 2, Part: 1, Parts: 1}}, nil)
	if run.completion.Status() != controlplane.TaskCompletionSucceeded {
		t.Fatalf("completion=%#v", run.completion)
	}
	output, err := run.store.Get(context.Background(), run.scope, run.completion.OutputIdentity(), time.UnixMilli(212))
	if err != nil {
		t.Fatal(err)
	}
	result, err := ParseResultArtifact(output)
	if err != nil {
		t.Fatal(err)
	}
	if result.UnitArtifactIdentity != run.unit.Identity() || result.SnapshotArtifact != run.snapshot.Identity() || result.UnitID != "u1" || result.Head != testHead(t) || len(result.Files) != 2 || result.Bytes() != len(a)+len(b) {
		t.Fatalf("result=%+v", result)
	}
	// Each binding is that of the snapshot's own bytes for the range.
	for _, file := range result.Files {
		content := map[string][]byte{"a.go": a, "b.go": b}[file.Path]
		repositoryFile, _ := evidence.NewRepositoryFile(file.Path, content)
		sourceRange, _ := evidence.NewSourceRange(file.Path, file.StartLine, file.EndLine)
		binding, err := evidence.BindSourceRange(repositoryFile, content, sourceRange)
		if err != nil || binding.Identity() != file.BindingIdentity || binding.SliceBytes() != file.Bytes || file.FileDigest != repositoryFile.Digest() {
			t.Fatalf("file %s=%+v err=%v", file.Path, file, err)
		}
	}
	if output.Kind() != artifact.KindDeterministicEvidence || output.Origin() != artifact.OriginDeterministicTool || len(output.Provenance()) != 2 {
		t.Fatalf("output kind=%s origin=%s provenance=%v", output.Kind(), output.Origin(), output.Provenance())
	}
}

func TestHandlerRefusesAUnitTheHeadDoesNotHold(t *testing.T) {
	text := []byte("package p\nfunc A() {}\n")
	large := []byte(strings.Repeat("// a line of forty bytes in this file..\n", 1000))
	for name, test := range map[string]struct {
		contents map[string][]byte
		ranges   []Range
		want     controlplane.RunFailure
	}{
		"missing path":    {map[string][]byte{"a.go": text}, []Range{{Path: "missing.go", StartLine: 1, EndLine: 1, Part: 1, Parts: 1}}, controlplane.RunFailureInvalidInput},
		"range past file": {map[string][]byte{"a.go": text}, []Range{{Path: "a.go", StartLine: 1, EndLine: 3, Part: 1, Parts: 1}}, controlplane.RunFailureInvalidInput},
		"binary file":     {map[string][]byte{"a.bin": []byte("x\x00y\n")}, []Range{{Path: "a.bin", StartLine: 1, EndLine: 1, Part: 1, Parts: 1}}, controlplane.RunFailureInvalidInput},
		"not UTF-8":       {map[string][]byte{"a.go": []byte("package p\n\xff\n")}, []Range{{Path: "a.go", StartLine: 1, EndLine: 2, Part: 1, Parts: 1}}, controlplane.RunFailureInvalidInput},
		"over the unit":   {map[string][]byte{"a.go": large, "b.go": large}, []Range{{Path: "a.go", StartLine: 1, EndLine: 1000, Part: 1, Parts: 1}, {Path: "b.go", StartLine: 1, EndLine: 1000, Part: 1, Parts: 1}}, controlplane.RunFailureResourceLimit},
		"parts over unit": {map[string][]byte{"a.go": large, "b.go": large}, []Range{{Path: "a.go", StartLine: 1, EndLine: 1000, Part: 1, Parts: 2}, {Path: "b.go", StartLine: 1, EndLine: 1000, Part: 2, Parts: 2}}, controlplane.RunFailureResourceLimit},
		"over file bound": {map[string][]byte{"a.go": []byte(strings.Repeat("x\n", maxFileBytes/2+1))}, []Range{{Path: "a.go", StartLine: 1, EndLine: 1, Part: 1, Parts: 2}}, controlplane.RunFailureInvalidInput},
	} {
		run := runTarget(t, test.contents, test.ranges, nil)
		if run.completion.Status() != controlplane.TaskCompletionFailed || run.completion.Failure() != test.want {
			t.Fatalf("%s: completion=%#v", name, run.completion)
		}
	}
}

// A spec that carries text is refused before the head is read: the text of
// a unit comes from the snapshot alone.
func TestHandlerRefusesASpecCarryingText(t *testing.T) {
	unit, err := NewUnit(testHead(t), "u1", []Range{{Path: "a.go", StartLine: 1, EndLine: 1, Part: 1, Parts: 1}})
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ := EncodeUnit(unit)
	spec := []byte(strings.Replace(string(encoded), `"parts":1}`, `"parts":1,"text":"package q"}`, 1))
	run := runTarget(t, map[string][]byte{"a.go": []byte("package p\n")}, nil, spec)
	if run.completion.Status() != controlplane.TaskCompletionFailed || run.completion.Failure() != controlplane.RunFailureInvalidInput {
		t.Fatalf("completion=%#v", run.completion)
	}
}

// The target task takes only the head source task, and a unit of the head
// that source acquired.
func TestHandlerRefusesAnotherSourceOrHead(t *testing.T) {
	contents := map[string][]byte{"a.go": []byte("package p\n")}
	ranges := []Range{{Path: "a.go", StartLine: 1, EndLine: 1, Part: 1, Parts: 1}}
	if run := runTargetAfter(t, "source-base", contents, ranges, nil); run.completion.Status() != controlplane.TaskCompletionFailed || run.completion.Failure() != controlplane.RunFailureInvalidInput {
		t.Fatalf("another source task: completion=%#v", run.completion)
	}
	other, _ := evidence.NewRevisionIdentity(evidence.RevisionKindGitCommit, evidence.RevisionAlgorithmSHA1, strings.Repeat("3", 40))
	unit, err := NewUnit(other, "u1", ranges)
	if err != nil {
		t.Fatal(err)
	}
	spec, err := EncodeUnit(unit)
	if err != nil {
		t.Fatal(err)
	}
	if run := runTarget(t, contents, nil, spec); run.completion.Status() != controlplane.TaskCompletionFailed || run.completion.Failure() != controlplane.RunFailureInvalidInput {
		t.Fatalf("a unit of another head: completion=%#v", run.completion)
	}
}
