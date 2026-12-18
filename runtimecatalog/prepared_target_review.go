package runtimecatalog

import (
	"context"
	"time"

	"github.com/georgejieh/da-yu/artifact"
	"github.com/georgejieh/da-yu/controlplane"
	sourcehandler "github.com/georgejieh/da-yu/handlers/source"
	targethandler "github.com/georgejieh/da-yu/handlers/target"
	"github.com/georgejieh/da-yu/internal/evidence"
)

// NewPreparedTargetReviewRequest prepares the run of one unit of a codebase
// review: the head commit alone, no base, and a five-task catalog whose
// build_change task is the target handler. The unit must name the head.
func NewPreparedTargetReviewRequest(o PreparedReviewRequestOptions, unit targethandler.Unit) (PreparedReviewRequest, error) {
	bindings := o.Catalog.Bindings()
	if o.Scope.Validate() != nil || o.Catalog.Validate() != nil || o.Catalog.Mode() != controlplane.ReviewRunLocal || len(bindings) != 5 || o.Classification.String() == "" ||
		o.Protection != artifact.ProtectionProcessPrivate || o.CreatedAt.UnixMilli() <= 0 || o.Retention < time.Minute || o.Retention > 24*time.Hour || o.BaseRevision != (evidence.RevisionIdentity{}) {
		return PreparedReviewRequest{}, ErrInvalidPreparedReview
	}
	for _, binding := range bindings {
		if binding.Kind == controlplane.TaskBuildChange && binding.HandlerIdentity != targethandler.HandlerIdentity() {
			return PreparedReviewRequest{}, ErrInvalidPreparedReview
		}
	}
	for _, id := range []string{o.HostRequestIdentity, o.SourceRootIdentity, o.ReviewPolicyIdentity, o.InventoryIdentity, o.RuntimePolicyIdentity} {
		if controlplane.ValidateHandlerIdentity(id) != nil {
			return PreparedReviewRequest{}, ErrInvalidPreparedReview
		}
	}
	head := o.HeadRevision
	if head.Kind() != evidence.RevisionKindGitCommit || (head.Algorithm() != evidence.RevisionAlgorithmSHA1 && head.Algorithm() != evidence.RevisionAlgorithmSHA256) || o.SourceAdapter.Kind() != evidence.SourceAdapterKindGit {
		return PreparedReviewRequest{}, ErrInvalidPreparedReview
	}
	if _, err := sourcehandler.NewInput(o.Repository, head, o.SourceAdapter); err != nil {
		return PreparedReviewRequest{}, ErrInvalidPreparedReview
	}
	checked, err := targethandler.NewUnit(unit.Head(), unit.ID(), unit.Ranges())
	if err != nil || checked.Head().Identity() != head.Identity() {
		return PreparedReviewRequest{}, ErrInvalidPreparedReview
	}
	if expires := o.CreatedAt.Add(o.Retention).UnixMilli(); expires <= o.CreatedAt.UnixMilli() || expires > 253402300799999 {
		return PreparedReviewRequest{}, ErrInvalidPreparedReview
	}
	o.CreatedAt = time.UnixMilli(o.CreatedAt.UnixMilli()).UTC()
	o.Retention = o.Retention.Truncate(time.Millisecond)
	identityFields := []any{"da-yu/prepared-target-review-request", 1, o.Scope.Identity(), o.HostRequestIdentity, o.Repository.Identity(), head.Identity(), o.SourceAdapter.Identity(),
		o.SourceRootIdentity, o.InventoryIdentity, o.RuntimePolicyIdentity, o.ReviewPolicyIdentity, o.Classification.String(), o.Protection.String(), o.CreatedAt.UnixMilli(),
		o.CreatedAt.Add(o.Retention).UnixMilli(), o.Catalog.Identity(), checked.Identity()}
	if o.RequireBoundSource {
		identityFields = append(identityFields, "bound-source-v1")
	}
	return PreparedReviewRequest{options: o, identity: preparedDigest(identityFields), unit: &checked}, nil
}

// buildPreparedTargetReview builds the five tasks of a target run: the head
// source, the target bound from the unit spec, the context and the two
// model tasks. Its inputs are the head source input and the unit spec.
func buildPreparedTargetReview(ctx context.Context, request PreparedReviewRequest) (PreparedReviewRun, error) {
	o := request.options
	if ctx.Err() != nil {
		return PreparedReviewRun{}, ctx.Err()
	}
	var input sourcehandler.Input
	var err error
	if o.RequireBoundSource {
		input, err = sourcehandler.NewBoundInput(o.Repository, o.HeadRevision, o.SourceAdapter, o.SourceRootIdentity)
	} else {
		input, err = sourcehandler.NewInput(o.Repository, o.HeadRevision, o.SourceAdapter)
	}
	if err != nil {
		return PreparedReviewRun{}, ErrInvalidPreparedReview
	}
	expires := o.CreatedAt.Add(o.Retention)
	headInput, err := sourcehandler.NewInputArtifact(o.Scope, input, o.Classification, o.Protection, []string{request.identity}, o.CreatedAt, expires)
	if err != nil {
		return PreparedReviewRun{}, ErrInvalidPreparedReview
	}
	unitInput, err := targethandler.NewUnitArtifact(o.Scope, *request.unit, o.Classification, o.Protection, []string{request.identity}, o.CreatedAt, expires)
	if err != nil {
		return PreparedReviewRun{}, ErrInvalidPreparedReview
	}
	bindings := map[controlplane.TaskKind]string{}
	for _, binding := range o.Catalog.Bindings() {
		bindings[binding.Kind] = binding.HandlerIdentity
	}
	specs := []struct {
		key          string
		kind         controlplane.TaskKind
		dependencies []string
		input        string
	}{
		{"source-head", controlplane.TaskAcquireSource, nil, headInput.Identity()},
		{"target", controlplane.TaskBuildChange, []string{"source-head"}, unitInput.Identity()},
		{"context", controlplane.TaskAssembleContext, []string{"target"}, ""},
		{"candidates", controlplane.TaskGenerateCandidates, []string{"context"}, ""},
		{"verification", controlplane.TaskVerifyCandidates, []string{"candidates"}, ""},
	}
	identities := map[string]string{}
	tasks := make([]controlplane.TaskDefinition, 0, len(specs))
	for _, spec := range specs {
		dependencies := []string{}
		for _, key := range spec.dependencies {
			dependencies = append(dependencies, identities[key])
		}
		taskInput := spec.input
		if taskInput == "" {
			taskInput = preparedTaskInputIdentity(request.identity, spec.kind, dependencies)
		}
		attempt, err := controlplane.DefaultTaskAttemptPolicy(spec.kind)
		if err != nil {
			return PreparedReviewRun{}, ErrInvalidPreparedReview
		}
		task, err := controlplane.NewTaskDefinition(spec.key, spec.kind, taskInput, bindings[spec.kind], spec.dependencies, attempt.MaximumAttempts(), attempt.RetryDelayMilliseconds(), attempt.LeaseDurationMilliseconds(), true)
		if err != nil {
			return PreparedReviewRun{}, ErrInvalidPreparedReview
		}
		tasks = append(tasks, task)
		identities[spec.key] = task.Identity()
	}
	plan, err := controlplane.NewReviewRunPlan(o.Scope, request.identity, o.ReviewPolicyIdentity, controlplane.ReviewRunLocal, tasks)
	if err != nil {
		return PreparedReviewRun{}, ErrInvalidPreparedReview
	}
	return PreparedReviewRun{request, plan, []artifact.Artifact{headInput, unitInput}}, nil
}

// Unit returns the unit of a codebase review run, and false for a change
// review.
func (p PreparedReviewRun) Unit() (targethandler.Unit, bool) {
	if p.request.unit == nil {
		return targethandler.Unit{}, false
	}
	return *p.request.unit, true
}
