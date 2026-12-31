package runtimecatalog

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/georgejieh/da-yu/artifact"
	"github.com/georgejieh/da-yu/controlplane"
	sourcehandler "github.com/georgejieh/da-yu/handlers/source"
	targethandler "github.com/georgejieh/da-yu/handlers/target"
	"github.com/georgejieh/da-yu/internal/evidence"
)

// targetReviewOptions are preparedReviewOptions for one unit of a codebase
// review: no base, and the five handlers of a target run.
func targetReviewOptions(t *testing.T) (PreparedReviewRequestOptions, targethandler.Unit) {
	t.Helper()
	options := preparedReviewOptions(t)
	options.BaseRevision = evidence.RevisionIdentity{}
	handlers := []controlplane.TaskHandler{
		handler{controlplane.TaskAcquireSource, strings.Repeat("1", 64)},
		handler{controlplane.TaskBuildChange, targethandler.HandlerIdentity()},
		handler{controlplane.TaskAssembleContext, strings.Repeat("5", 64)},
		handler{controlplane.TaskGenerateCandidates, strings.Repeat("6", 64)},
		handler{controlplane.TaskVerifyCandidates, strings.Repeat("7", 64)},
	}
	var err error
	if options.Catalog, err = NewPipelineCatalog(controlplane.ReviewRunLocal, handlers); err != nil {
		t.Fatal(err)
	}
	unit, err := targethandler.NewUnit(options.HeadRevision, "u1", []targethandler.Range{{Path: "a.go", StartLine: 1, EndLine: 9, Part: 1, Parts: 1}})
	if err != nil {
		t.Fatal(err)
	}
	return options, unit
}

func TestPreparedTargetReviewHasFiveTasksAndTwoInputs(t *testing.T) {
	options, unit := targetReviewOptions(t)
	request, err := NewPreparedTargetReviewRequest(options, unit)
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := PrepareReviewRun(context.Background(), request)
	if err != nil || prepared.Validate() != nil {
		t.Fatalf("PrepareReviewRun()=(%v) validate=%v", err, prepared.Validate())
	}
	plan, inputs := prepared.Plan(), prepared.Inputs()
	if plan.Mode() != controlplane.ReviewRunLocal || plan.TaskCount() != 5 || len(inputs) != 2 {
		t.Fatalf("plan has %d tasks and %d inputs", plan.TaskCount(), len(inputs))
	}
	want := map[string][]string{"source-head": nil, "target": {"source-head"}, "context": {"target"}, "candidates": {"context"}, "verification": {"candidates"}}
	for key, dependencies := range want {
		task, found := plan.Task(key)
		if !found || !reflect.DeepEqual(task.Dependencies(), dependencies) {
			t.Fatalf("task %q=(%#v,%t), want dependencies %v", key, task, found, dependencies)
		}
	}
	for _, forbidden := range []string{"source-base", "change", "analysis", "memory", "readiness", "publication"} {
		if _, found := plan.Task(forbidden); found {
			t.Fatalf("target plan gained %q", forbidden)
		}
	}
	head, err := sourcehandler.ParseInput(inputs[0].Payload())
	if err != nil || head.Revision() != options.HeadRevision {
		t.Fatalf("head input=(%#v,%v)", head, err)
	}
	spec, err := targethandler.ParseUnit(inputs[1].Payload())
	if err != nil || spec.Identity() != unit.Identity() || inputs[1].Kind() != artifact.KindTaskInput || inputs[1].Origin() != artifact.OriginHost {
		t.Fatalf("unit input=(%#v,%v)", spec, err)
	}
	for i, key := range []string{"source-head", "target"} {
		task, _ := plan.Task(key)
		bound := false
		for _, parent := range inputs[i].Provenance() {
			bound = bound || parent == prepared.RequestIdentity()
		}
		if task.InputIdentity() != inputs[i].Identity() || !bound {
			t.Fatalf("task %s does not take the host input bound to the request", key)
		}
	}
	if got, ok := prepared.Unit(); !ok || got.Identity() != unit.Identity() {
		t.Fatal("the prepared run lost its unit")
	}
	if _, ok := (PreparedReviewRun{}).Unit(); ok {
		t.Fatal("a change review reported a unit")
	}
	// The unit is bound into the request identity.
	other, _ := targethandler.NewUnit(options.HeadRevision, "u2", unit.Ranges())
	if again, err := NewPreparedTargetReviewRequest(options, other); err != nil || again.identity == request.identity {
		t.Fatal("another unit kept the request identity")
	}
}

func TestPreparedTargetReviewRefusesAnotherShape(t *testing.T) {
	options, unit := targetReviewOptions(t)
	full := preparedReviewOptions(t)
	otherHead, _ := evidence.NewRevisionIdentity(evidence.RevisionKindGitCommit, evidence.RevisionAlgorithmSHA1, strings.Repeat("3", 40))
	otherUnit, _ := targethandler.NewUnit(otherHead, "u1", unit.Ranges())
	withBuild := func(identity string) PreparedReviewRequestOptions {
		changed := options
		catalog, err := NewPipelineCatalog(controlplane.ReviewRunLocal, []controlplane.TaskHandler{
			handler{controlplane.TaskAcquireSource, strings.Repeat("1", 64)},
			handler{controlplane.TaskBuildChange, identity},
			handler{controlplane.TaskAssembleContext, strings.Repeat("5", 64)},
			handler{controlplane.TaskGenerateCandidates, strings.Repeat("6", 64)},
			handler{controlplane.TaskVerifyCandidates, strings.Repeat("7", 64)},
		})
		if err != nil {
			t.Fatal(err)
		}
		changed.Catalog = catalog
		return changed
	}
	withBase := options
	withBase.BaseRevision = full.BaseRevision
	withFullCatalog := options
	withFullCatalog.Catalog = full.Catalog
	for name, test := range map[string]struct {
		options PreparedReviewRequestOptions
		unit    targethandler.Unit
	}{
		"a base":                 {withBase, unit},
		"eight tasks":            {withFullCatalog, unit},
		"a change handler":       {withBuild(strings.Repeat("2", 64)), unit},
		"a unit of another head": {options, otherUnit},
		"no unit":                {options, targethandler.Unit{}},
	} {
		if request, err := NewPreparedTargetReviewRequest(test.options, test.unit); err == nil || request.identity != "" {
			t.Fatalf("%s: accepted", name)
		}
	}
	// A five-task catalog without the verifier is no catalog, and a change
	// review refuses the five-task catalog.
	if _, err := NewPipelineCatalog(controlplane.ReviewRunLocal, []controlplane.TaskHandler{
		handler{controlplane.TaskAcquireSource, strings.Repeat("1", 64)},
		handler{controlplane.TaskBuildChange, targethandler.HandlerIdentity()},
		handler{controlplane.TaskAssembleContext, strings.Repeat("5", 64)},
		handler{controlplane.TaskGenerateCandidates, strings.Repeat("6", 64)},
		handler{controlplane.TaskEvaluatePublication, strings.Repeat("8", 64)},
	}); err == nil {
		t.Fatal("a catalog missing the verification task was accepted")
	}
	withHeadAndBase := options
	withHeadAndBase.BaseRevision = full.BaseRevision
	if _, err := NewPreparedReviewRequest(withHeadAndBase); err == nil {
		t.Fatal("a change review accepted the codebase catalog")
	}
	// A prepared run with an input more or less is not the prepared run.
	request, err := NewPreparedTargetReviewRequest(options, unit)
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := PrepareReviewRun(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	extra := prepared
	extra.inputs = append(prepared.Inputs(), prepared.Inputs()[0])
	fewer := prepared
	fewer.inputs = prepared.Inputs()[:1]
	swapped := prepared
	swapped.inputs = []artifact.Artifact{prepared.Inputs()[1], prepared.Inputs()[0]}
	for name, run := range map[string]PreparedReviewRun{"extra input": extra, "missing input": fewer, "swapped inputs": swapped} {
		if run.Validate() == nil {
			t.Fatalf("%s: accepted", name)
		}
	}
}
