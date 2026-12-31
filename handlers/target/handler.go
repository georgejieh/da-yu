package target

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"time"
	"unicode/utf8"

	"github.com/georgejieh/da-yu/artifact"
	"github.com/georgejieh/da-yu/controlplane"
	"github.com/georgejieh/da-yu/handlers/source"
	"github.com/georgejieh/da-yu/internal/evidence"
)

var ErrInvalidHandler = errors.New("invalid review target handler")

// Handler binds the unit of a codebase review against the acquired head
// snapshot. It is the build_change task of a target run: it depends only
// on source-head, and its input is the host-issued unit spec.
type Handler struct {
	identity string
	store    artifact.Store
	clock    artifact.Clock
}

func NewHandler(store artifact.Store, clock artifact.Clock) (*Handler, error) {
	if nilInterface(store) || nilInterface(clock) {
		return nil, ErrInvalidHandler
	}
	return &Handler{identity: HandlerIdentity(), store: store, clock: clock}, nil
}

// HandlerIdentity is the identity every target handler has.
func HandlerIdentity() string {
	encoded, _ := json.Marshal(struct {
		Contract      string `json:"contract"`
		SchemaVersion int    `json:"schema_version"`
		Output        string `json:"output_contract"`
	}{"da-yu/review-target-handler", 1, resultContract})
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:])
}

func (h *Handler) HandlerIdentity() string {
	if h == nil {
		return ""
	}
	return h.identity
}
func (h *Handler) Kind() controlplane.TaskKind {
	if h == nil {
		return 0
	}
	return controlplane.TaskBuildChange
}
func (h *Handler) Validate() error {
	if h == nil || nilInterface(h.store) || nilInterface(h.clock) || h.identity != HandlerIdentity() {
		return ErrInvalidHandler
	}
	return nil
}

func (h *Handler) Execute(ctx context.Context, request controlplane.TaskExecutionRequest) controlplane.TaskCompletion {
	if nilInterface(ctx) || h.Validate() != nil || request.Validate() != nil || request.Task().Kind() != controlplane.TaskBuildChange || request.Task().HandlerIdentity() != h.identity ||
		len(request.Task().Dependencies()) != 1 || request.Task().Dependencies()[0] != "source-head" {
		return failure(controlplane.RunFailureInvalidInput)
	}
	if ctx.Err() != nil {
		return failure(controlplane.RunFailureCanceled)
	}
	at := request.LeaseTime(h.clock.Now()).UTC()
	if at.UnixMilli() <= 0 || at.After(request.Lease().ExpiresAt()) {
		return failure(controlplane.RunFailureCanceled)
	}
	scope := request.Plan().Scope()
	unitArtifact, err := h.store.Get(ctx, scope, request.Task().InputIdentity(), at)
	if err != nil {
		return failure(readFailure(ctx, err))
	}
	unit, err := ParseUnit(unitArtifact.Payload())
	if err != nil || unitArtifact.Kind() != artifact.KindTaskInput || unitArtifact.Origin() != artifact.OriginHost {
		return failure(controlplane.RunFailureInvalidInput)
	}
	head, failureCode := h.loadHead(ctx, request, at)
	if failureCode != 0 {
		return failure(failureCode)
	}
	if head.input.Revision().Identity() != unit.Head().Identity() || unitArtifact.Classification() != head.artifact.Classification() || unitArtifact.Protection() != head.artifact.Protection() {
		return failure(controlplane.RunFailureInvalidInput)
	}
	result := Result{UnitArtifactIdentity: unitArtifact.Identity(), SnapshotArtifact: head.artifact.Identity(), SnapshotIdentity: head.snapshot.Identity(),
		ManifestIdentity: head.snapshot.ManifestIdentity(), Repository: head.input.Repository(), Head: unit.Head(), UnitID: unit.ID()}
	expires := minimumTime(unitArtifact.ExpiresAt(), head.artifact.ExpiresAt())
	references := make(map[string]source.FileReference, head.snapshot.FileCount())
	for _, reference := range head.snapshot.Files() {
		references[reference.Path()] = reference
	}
	// Every path is checked against the head manifest, and the size of the
	// files in one part against the unit's bound, before any file is read.
	// Each range is then checked against its file as the file is read, and
	// nothing is emitted unless every range passes.
	whole := 0
	for _, r := range unit.Ranges() {
		reference, ok := references[r.Path]
		if !ok || reference.SizeBytes() > maxFileBytes {
			return failure(controlplane.RunFailureInvalidInput)
		}
		if r.Parts == 1 {
			whole += reference.SizeBytes()
		}
	}
	if whole > MaxUnitBytes {
		return failure(controlplane.RunFailureResourceLimit)
	}
	total := 0
	for _, r := range unit.Ranges() {
		if ctx.Err() != nil {
			return failure(controlplane.RunFailureCanceled)
		}
		reference := references[r.Path]
		value, err := h.store.Get(ctx, scope, reference.ArtifactIdentity(), at)
		if err != nil {
			return failure(readFailure(ctx, err))
		}
		file, err := source.ParseFileArtifact(value, head.snapshot, reference)
		if err != nil {
			return failure(controlplane.RunFailureInvalidInput)
		}
		content := file.Content()
		binding, failureCode := bindRange(file.RepositoryFile(), content, r)
		clear(content)
		if failureCode != 0 {
			return failure(failureCode)
		}
		total += binding.SliceBytes()
		if total > MaxUnitBytes {
			return failure(controlplane.RunFailureResourceLimit)
		}
		expires = minimumTime(expires, value.ExpiresAt())
		result.Files = append(result.Files, File{Path: r.Path, FileIdentity: binding.RepositoryFileIdentity(), FileDigest: binding.RepositoryFileDigest(), StartLine: r.StartLine, EndLine: r.EndLine,
			Part: r.Part, Parts: r.Parts, BindingIdentity: binding.Identity(), Bytes: binding.SliceBytes()})
	}
	payload, err := encodeResult(result)
	if err != nil {
		return failure(controlplane.RunFailureInternal)
	}
	provenance := []string{unitArtifact.Identity(), head.artifact.Identity()}
	sort.Strings(provenance)
	output, err := artifact.New(scope, artifact.KindDeterministicEvidence, "application/json", head.artifact.Classification(), artifact.OriginDeterministicTool, head.artifact.Protection(), provenance, payload, at, expires)
	if err != nil {
		return failure(controlplane.RunFailureResourceLimit)
	}
	if _, err := h.store.Put(ctx, output, at); err != nil {
		return failure(writeFailure(ctx, err))
	}
	completion, err := controlplane.NewTaskSuccess(output.Identity())
	if err != nil {
		return failure(controlplane.RunFailureInternal)
	}
	return completion
}

// maxFileBytes bounds the head file a range is read from.
const maxFileBytes = 2 << 20

// bindRange binds one range of a text file: the file must be UTF-8 without
// NUL bytes and the range within its lines.
func bindRange(file evidence.RepositoryFile, content []byte, r Range) (evidence.SourceSliceBinding, controlplane.RunFailure) {
	if len(content) == 0 || !utf8.Valid(content) || bytes.IndexByte(content, 0) >= 0 {
		return evidence.SourceSliceBinding{}, controlplane.RunFailureInvalidInput
	}
	if r.EndLine > lineCount(content) {
		return evidence.SourceSliceBinding{}, controlplane.RunFailureInvalidInput
	}
	sourceRange, err := evidence.NewSourceRange(r.Path, r.StartLine, r.EndLine)
	if err != nil {
		return evidence.SourceSliceBinding{}, controlplane.RunFailureInvalidInput
	}
	binding, err := evidence.BindSourceRange(file, content, sourceRange)
	if err != nil {
		return evidence.SourceSliceBinding{}, controlplane.RunFailureInvalidInput
	}
	return binding, 0
}

type loadedHead struct {
	artifact artifact.Artifact
	snapshot source.Snapshot
	input    source.Input
}

// loadHead reads the head snapshot and its source input, which must name
// exactly the acquired revision.
func (h *Handler) loadHead(ctx context.Context, request controlplane.TaskExecutionRequest, at time.Time) (loadedHead, controlplane.RunFailure) {
	dependency, ok := request.DependencyOutput("source-head")
	if !ok || !dependency.Available() {
		return loadedHead{}, controlplane.RunFailureInvalidInput
	}
	task, ok := request.Plan().Task("source-head")
	if !ok || len(task.Dependencies()) != 0 {
		return loadedHead{}, controlplane.RunFailureInvalidInput
	}
	scope := request.Plan().Scope()
	snapshotArtifact, err := h.store.Get(ctx, scope, dependency.OutputIdentity(), at)
	if err != nil {
		return loadedHead{}, readFailure(ctx, err)
	}
	snapshot, err := source.ParseSnapshotArtifact(snapshotArtifact)
	if err != nil {
		return loadedHead{}, controlplane.RunFailureInvalidInput
	}
	if _, derived := snapshot.Derivation(); derived {
		return loadedHead{}, controlplane.RunFailureInvalidInput
	}
	inputArtifact, err := h.store.Get(ctx, scope, task.InputIdentity(), at)
	if err != nil {
		return loadedHead{}, readFailure(ctx, err)
	}
	input, err := source.ParseInput(inputArtifact.Payload())
	if err != nil || inputArtifact.Kind() != artifact.KindTaskInput || inputArtifact.Origin() != artifact.OriginHost || inputArtifact.Classification() != snapshotArtifact.Classification() ||
		inputArtifact.Protection() != snapshotArtifact.Protection() || input.Repository().Identity() != snapshot.RepositoryIdentity() || input.SourceAdapterIdentity() != snapshot.SourceAdapterIdentity() ||
		input.Revision().Identity() != snapshot.RevisionIdentity() {
		return loadedHead{}, controlplane.RunFailureInvalidInput
	}
	if _, fromMergeBase := input.MergeBaseHead(); fromMergeBase {
		return loadedHead{}, controlplane.RunFailureInvalidInput
	}
	return loadedHead{snapshotArtifact, snapshot, input}, 0
}

// lineCount counts the physical lines of content.
func lineCount(content []byte) int {
	n := bytes.Count(content, []byte{'\n'})
	if len(content) > 0 && content[len(content)-1] != '\n' {
		n++
	}
	return n
}

func minimumTime(first time.Time, rest ...time.Time) time.Time {
	for _, value := range rest {
		if value.Before(first) {
			first = value
		}
	}
	return first
}

func readFailure(ctx context.Context, err error) controlplane.RunFailure {
	if ctx.Err() != nil {
		return controlplane.RunFailureCanceled
	}
	if errors.Is(err, artifact.ErrArtifactNotFound) || errors.Is(err, artifact.ErrArtifactExpired) {
		return controlplane.RunFailureInvalidInput
	}
	if errors.Is(err, artifact.ErrStoreCapacity) {
		return controlplane.RunFailureResourceLimit
	}
	return controlplane.RunFailureInternal
}
func writeFailure(ctx context.Context, err error) controlplane.RunFailure {
	if ctx.Err() != nil {
		return controlplane.RunFailureCanceled
	}
	if errors.Is(err, artifact.ErrStoreCapacity) {
		return controlplane.RunFailureResourceLimit
	}
	return controlplane.RunFailureInternal
}
func failure(kind controlplane.RunFailure) controlplane.TaskCompletion {
	value, _ := controlplane.NewTaskFailure(kind)
	return value
}
func nilInterface(value any) bool {
	if value == nil {
		return true
	}
	ref := reflect.ValueOf(value)
	switch ref.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		return ref.IsNil()
	default:
		return false
	}
}
func (h *Handler) String() string   { return "review target task handler" }
func (h *Handler) GoString() string { return "target.Handler{<redacted>}" }
func (h *Handler) Format(state fmt.State, verb rune) {
	value := "review target task handler"
	if verb == 'q' {
		value = fmt.Sprintf("%q", value)
	} else if verb == 'v' && state.Flag('#') {
		value = "target.Handler{<redacted>}"
	}
	_, _ = state.Write([]byte(value))
}

var _ controlplane.TaskHandler = (*Handler)(nil)
