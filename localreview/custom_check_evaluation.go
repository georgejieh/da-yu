package localreview

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/georgejieh/da-yu/artifact"
	"github.com/georgejieh/da-yu/audit"
	"github.com/georgejieh/da-yu/controlplane"
	modelhandler "github.com/georgejieh/da-yu/handlers/model"
	sourcehandler "github.com/georgejieh/da-yu/handlers/source"
	"github.com/georgejieh/da-yu/internal/evidence"
	"github.com/georgejieh/da-yu/internal/pathglob"
	"github.com/georgejieh/da-yu/internal/review"
	"github.com/georgejieh/da-yu/internal/wallclock"
	"github.com/georgejieh/da-yu/runtimecatalog"
)

// ErrCustomChecksUnavailable is why EvaluateCustomChecks sent nothing: the
// session was not made with CustomChecks, or its run did not succeed.
var ErrCustomChecksUnavailable = errors.New("custom checks unavailable")

// validCustomCheckConfigs checks the checks a session is given, as the
// review config allows them.
func validCustomCheckConfigs(checks []CustomCheckConfig) bool {
	if len(checks) == 0 || len(checks) > review.MaxCustomChecks {
		return false
	}
	names := map[string]bool{}
	for _, check := range checks {
		if !customCheckNamePattern.MatchString(check.Name) || names[check.Name] || check.Mode != CustomCheckModeError && check.Mode != CustomCheckModeWarning || check.Text == "" || len(check.Paths) == 0 {
			return false
		}
		names[check.Name] = true
		for _, glob := range check.Paths {
			if pathglob.Valid(glob) != nil {
				return false
			}
		}
	}
	return true
}

// EvaluateCustomChecks asks the checker of the session's finished run about
// the custom checks of its options. A check applies when one of its globs
// matches a changed file: one the run's change adds, modifies or removes or,
// when changed is not nil, one of changed, the change from the policy tree,
// or from the run's base without one, to the head, such as the files a whole
// branch changes for a review of only its latest commits. Its sources are
// those files and how they changed, read back from the run's snapshots and,
// for changed, the policy tree, never the review's own context. A check that
// does not apply is not_applicable and is never sent.
//
// In a codebase session a check applies when one of its globs matches a file
// of the run's unit, its sources are the unit's ranges of those files, as
// the verification request holds them, and changed is not used.
//
// When refusal is set nothing is sent, and every check that applies could
// not be evaluated, with refusal as the reason. It returns the run's result
// read again, so its token usage and cost count the requests, and the checks
// in config order; the zero Result when the result cannot be read again. A
// request that fails never changes the review. It fails, before anything is
// sent, with ErrCustomChecksUnavailable, ErrSessionClosed or ErrSessionBusy.
func (s *Session) EvaluateCustomChecks(ctx context.Context, prepared runtimecatalog.PreparedReviewRun, refusal string, changed []ChangedFile) (Result, []CustomCheck, error) {
	if s == nil || ctx == nil || prepared.Validate() != nil || s.customChecks == nil {
		return Result{}, nil, ErrCustomChecksUnavailable
	}
	scope := prepared.Plan().Scope()
	s.mu.Lock()
	if s.closed || s.closing {
		s.mu.Unlock()
		return Result{}, nil, ErrSessionClosed
	}
	if s.active || s.blocked || !s.admitted[scope.Identity()] {
		s.mu.Unlock()
		return Result{}, nil, ErrSessionBusy
	}
	execution, cancel := wallclock.WithTimeout(ctx, s.options.Timeout)
	done := make(chan struct{})
	s.cancel, s.done, s.active = cancel, done, true
	s.mu.Unlock()
	defer func() { cancel(); s.mu.Lock(); s.active = false; close(done); s.mu.Unlock() }()
	plan, state, err := s.coordinator.Resume(execution, scope)
	if err != nil || plan.Identity() != prepared.Plan().Identity() || state.Status() != controlplane.ReviewRunSucceeded {
		return Result{}, nil, ErrCustomChecksUnavailable
	}
	now := s.artifactTime(scope)
	output := func(key string) (artifact.Artifact, error) {
		task, ok := state.Task(key)
		if !ok || task.Status() != controlplane.TaskRuntimeSucceeded {
			return artifact.Artifact{}, ErrCustomChecksUnavailable
		}
		return s.store.Get(execution, scope, task.OutputIdentity(), now)
	}
	inputArtifact, inputErr := output("context")
	generationArtifact, generationErr := output("candidates")
	verificationArtifact, verificationErr := output("verification")
	if inputErr != nil || generationErr != nil || verificationErr != nil {
		return Result{}, nil, ErrCustomChecksUnavailable
	}
	input, err := modelhandler.ParseGenerationInput(inputArtifact.Payload())
	if err != nil {
		return Result{}, nil, ErrCustomChecksUnavailable
	}
	contextArtifact, err := s.store.Get(execution, scope, input.ContextArtifactIdentity(), now)
	if err != nil {
		return Result{}, nil, ErrCustomChecksUnavailable
	}
	var checks []CustomCheck
	var inputs []review.CustomCheckInput
	var notText map[string]int
	if s.codebase {
		checks, inputs = s.targetCustomChecks(prepared)
	} else {
		changeArtifact, err := output("change")
		if err != nil {
			return Result{}, nil, ErrCustomChecksUnavailable
		}
		recorded, err := s.readRecordedChange(execution, scope, changeArtifact.Identity(), now)
		if err != nil {
			return Result{}, nil, ErrCustomChecksUnavailable
		}
		if checks, inputs, notText, err = s.customCheckSources(execution, scope, recorded, changed, now); err != nil {
			return Result{}, nil, ErrCustomChecksUnavailable
		}
	}
	var outcomes []review.CustomCheckOutcome
	switch {
	case len(inputs) == 0:
	case refusal != "":
		outcomes = unevaluatedCustomChecks(inputs, refusal)
	default:
		// The requests retry a rate limit as the verification task does.
		retryDelay := uint32(0)
		for _, definition := range prepared.Plan().Tasks() {
			if definition.Key() == "verification" {
				retryDelay = definition.RetryDelayMilliseconds()
			}
		}
		outcomes, err = s.customChecks.Evaluate(execution, s.coordinator.RunClock(scope), scope, retryDelay, verificationArtifact, generationArtifact, inputArtifact, contextArtifact, inputs)
		if err != nil {
			outcomes = unevaluatedCustomChecks(inputs, review.CustomCheckRefused)
		}
	}
	// A check without an outcome keeps could_not_evaluate.
	for _, outcome := range outcomes {
		index := slices.IndexFunc(checks, func(check CustomCheck) bool { return check.Name == outcome.Name })
		if index < 0 {
			continue
		}
		// An answer over part of the files says so.
		if count := notText[outcome.Name]; count > 0 && outcome.Status != review.CustomCheckCouldNotEvaluate {
			outcome.Reason = strings.TrimSpace(customCheckNotText(count) + " " + outcome.Reason)
		}
		checks[index] = newCustomCheck(s.customCheckConfig(outcome.Name), outcome)
	}
	// Detached context is readback only, as after a run.
	cleanup, stop := context.WithTimeout(context.Background(), localReadbackTimeout(s.options.Timeout))
	defer stop()
	result, err := s.readResult(cleanup, prepared, state)
	if err != nil {
		return Result{}, checks, nil
	}
	result.reuseKey = s.reuse.get()
	return result, checks, nil
}

// targetCustomChecks returns every check of the options in config order and
// the inputs of those that cover a file of the run's unit.
func (s *Session) targetCustomChecks(prepared runtimecatalog.PreparedReviewRun) ([]CustomCheck, []review.CustomCheckInput) {
	unit, _ := prepared.Unit()
	var paths []string
	for _, r := range unit.Ranges() {
		if !slices.Contains(paths, r.Path) {
			paths = append(paths, r.Path)
		}
	}
	checks := make([]CustomCheck, 0, len(s.options.CustomChecks))
	var inputs []review.CustomCheckInput
	for _, config := range s.options.CustomChecks {
		input := review.CustomCheckInput{Name: config.Name, Text: config.Text}
		for _, path := range paths {
			if config.Matches(path) {
				input.Paths = append(input.Paths, path)
			}
		}
		outcome := review.CustomCheckOutcome{Name: config.Name, Status: CustomCheckNotApplicable}
		if len(input.Paths) > 0 {
			inputs = append(inputs, input)
			outcome.Status, outcome.Reason = review.CustomCheckCouldNotEvaluate, review.CustomCheckNotAnswered
		}
		checks = append(checks, newCustomCheck(config, outcome))
	}
	return checks, inputs
}

func (s *Session) customCheckConfig(name string) CustomCheckConfig {
	index := slices.IndexFunc(s.options.CustomChecks, func(check CustomCheckConfig) bool { return check.Name == name })
	if index < 0 {
		return CustomCheckConfig{}
	}
	return s.options.CustomChecks[index]
}

// unevaluatedCustomChecks is the outcome of checks that were not sent.
func unevaluatedCustomChecks(inputs []review.CustomCheckInput, reason string) []review.CustomCheckOutcome {
	outcomes := make([]review.CustomCheckOutcome, 0, len(inputs))
	for _, input := range inputs {
		outcomes = append(outcomes, review.CustomCheckOutcome{Name: input.Name, Status: review.CustomCheckCouldNotEvaluate, Reason: reason})
	}
	return outcomes
}

// customCheckNotText says how many of the files a check covers were left
// out because they are not text.
func customCheckNotText(count int) string {
	if count == 1 {
		return "1 file it covers is not text and was not read."
	}
	return fmt.Sprintf("%d files it covers are not text and were not read.", count)
}

// customCheckBaseBytes bounds a policy tree file read as the base of a
// changed file: the most a diff takes, so text past it cannot be sent, as in
// the run's own change. customCheckJudgedBytes bounds the second read of a
// file past it, which tells whether it is text.
const (
	customCheckBaseBytes   = 1 << 20
	customCheckJudgedBytes = 16 << 20
)

// customCheckSources returns every check of the options in config order,
// the inputs of the checks that apply, with the changed files their globs
// match in path order, and for each input how many of those files are not
// text and were left out. changed, when not nil, is the change from the
// policy tree, or from the run's base without one, in place of the run's
// change. Each file is read back once, however many checks match it. A check
// that applies could not be evaluated until it is answered; one without a
// text file, with more text than a request can carry or with a file that
// cannot be read back is not sent.
func (s *Session) customCheckSources(ctx context.Context, scope audit.ReviewScope, recorded recordedChange, changed []ChangedFile, at time.Time) ([]CustomCheck, []review.CustomCheckInput, map[string]int, error) {
	base, err := sourcehandler.ParseSnapshotArtifact(recorded.base)
	if err != nil {
		return nil, nil, nil, err
	}
	head, err := sourcehandler.ParseSnapshotArtifact(recorded.head)
	if err != nil {
		return nil, nil, nil, err
	}
	files := customCheckFiles{session: s, scope: scope, at: at, base: base, head: head, baseFiles: map[string]sourcehandler.FileReference{}, headFiles: map[string]sourcehandler.FileReference{}, read: map[string]customCheckRead{}}
	for _, reference := range base.Files() {
		files.baseFiles[reference.Path()] = reference
	}
	for _, reference := range head.Files() {
		files.headFiles[reference.Path()] = reference
	}
	policyTree := changed != nil && s.options.PolicyTree != (evidence.RevisionIdentity{})
	if changed == nil {
		for _, entry := range recorded.change.Entries() {
			changed = append(changed, ChangedFile{Path: entry.Path(), Change: entry.Kind()})
		}
	}
	changed = slices.SortedFunc(slices.Values(changed), func(a, b ChangedFile) int { return strings.Compare(a.Path, b.Path) })
	if policyTree {
		files.readPolicyBases(ctx, changed)
	}
	checks := make([]CustomCheck, 0, len(s.options.CustomChecks))
	var inputs []review.CustomCheckInput
	notText := map[string]int{}
	for _, config := range s.options.CustomChecks {
		matched := slices.DeleteFunc(slices.Clone(changed), func(file ChangedFile) bool { return !config.Matches(file.Path) })
		if len(matched) == 0 {
			checks = append(checks, CustomCheck{Name: config.Name, Mode: config.Mode, Status: CustomCheckNotApplicable, Evidence: []CustomCheckEvidence{}})
			continue
		}
		input, skipped, reason, err := files.input(ctx, config, matched)
		if err != nil {
			return nil, nil, nil, err
		}
		if reason == "" {
			inputs = append(inputs, input)
			notText[config.Name] = skipped
			reason = review.CustomCheckNotAnswered
		}
		checks = append(checks, newCustomCheck(config, review.CustomCheckOutcome{Name: config.Name, Status: review.CustomCheckCouldNotEvaluate, Reason: reason}))
	}
	return checks, inputs, notText, nil
}

// customCheckFiles reads back changed files: head files from the run's head
// snapshot, and base files from its base snapshot or, when policy is set,
// from the policy tree in the session's Git object store.
type customCheckFiles struct {
	session              *Session
	scope                audit.ReviewScope
	at                   time.Time
	base, head           sourcehandler.Snapshot
	baseFiles, headFiles map[string]sourcehandler.FileReference
	// policy holds the policy tree bases readPolicyBases read.
	policy map[string]customCheckBase
	// read holds each file read back, by path.
	read map[string]customCheckRead
}

// customCheckBase is a file read back as a base: whether it was found, and
// its text, or that it is not text, or that it is text past
// customCheckBaseBytes.
type customCheckBase struct {
	found, notText, overBound bool
	text                      []byte
}

// customCheckRead is a changed file read back as a check sends it, whether it
// is not text, and why it cannot be sent, if so.
type customCheckRead struct {
	source  review.CustomCheckSource
	notText bool
	reason  string
}

// input reads the files a check matches, in order, and counts the files that
// are not text, which it leaves out. It returns why the check cannot be sent
// instead: a file that cannot be read back, no text file, or more text files
// or bytes than one request carries, which stops the reading.
func (f customCheckFiles) input(ctx context.Context, config CustomCheckConfig, matched []ChangedFile) (review.CustomCheckInput, int, string, error) {
	input := review.CustomCheckInput{Name: config.Name, Text: config.Text}
	notText, size := 0, 0
	for _, file := range matched {
		read, err := f.source(ctx, file)
		if err != nil || read.reason != "" {
			return input, 0, read.reason, err
		}
		if read.notText {
			notText++
			continue
		}
		size += len(read.source.Content)
		input.Sources = append(input.Sources, read.source)
		if len(input.Sources) > review.MaxCustomCheckSources || size > review.MaxCustomCheckSourceBytes {
			return input, 0, review.CustomCheckOverBound, nil
		}
	}
	if len(input.Sources) == 0 {
		return input, 0, review.CustomCheckNoText, nil
	}
	return input, notText, "", nil
}

// source reads a changed file back, once: the head content of a file the
// change adds or modifies, and the base content of one it modifies or
// removes, which is a removed file's content. A file whose content is not
// text is not text; a modified file whose base is not text is sent with an
// empty base.
func (f customCheckFiles) source(ctx context.Context, file ChangedFile) (customCheckRead, error) {
	if read, ok := f.read[file.Path]; ok {
		return read, nil
	}
	read := customCheckRead{source: review.CustomCheckSource{Path: file.Path, Change: file.Change}}
	if file.Change != review.CustomCheckRemoved {
		content, ok, err := f.snapshotFile(ctx, f.head, f.headFiles, file.Path)
		if err != nil {
			return read, err
		}
		switch {
		case !ok:
			read.reason = customCheckUnread
		case !review.CustomCheckText(content):
			read.notText = true
		default:
			read.source.Content = string(content)
		}
	}
	if file.Change != review.CustomCheckAdded && read.reason == "" && !read.notText {
		base, err := f.baseOf(ctx, file.Path)
		if err != nil {
			return read, err
		}
		switch {
		case !base.found:
			read.reason = customCheckUnread
		case base.overBound:
			read.reason = review.CustomCheckOverBound
		case base.notText:
			read.notText = file.Change == review.CustomCheckRemoved
		case file.Change == review.CustomCheckRemoved:
			read.source.Content = string(base.text)
		default:
			read.source.Base = string(base.text)
		}
	}
	f.read[file.Path] = read
	return read, nil
}

// baseOf returns a file's base: from the policy tree when it was read, or
// else from the run's base snapshot.
func (f customCheckFiles) baseOf(ctx context.Context, filePath string) (customCheckBase, error) {
	if f.policy != nil {
		return f.policy[filePath], nil
	}
	content, ok, err := f.snapshotFile(ctx, f.base, f.baseFiles, filePath)
	if err != nil || !ok {
		return customCheckBase{}, err
	}
	return customCheckTextBase(content), nil
}

// customCheckTextBase is a base read whole.
func customCheckTextBase(content []byte) customCheckBase {
	if !review.CustomCheckText(content) {
		return customCheckBase{found: true, notText: true}
	}
	return customCheckBase{found: true, text: content}
}

// snapshotFile returns a file of a snapshot, false when the snapshot lacks
// it.
func (f customCheckFiles) snapshotFile(ctx context.Context, snapshot sourcehandler.Snapshot, references map[string]sourcehandler.FileReference, filePath string) ([]byte, bool, error) {
	reference, ok := references[filePath]
	if !ok {
		return nil, false, nil
	}
	value, err := f.session.store.Get(ctx, f.scope, reference.ArtifactIdentity(), f.at)
	if err != nil {
		return nil, false, err
	}
	file, err := sourcehandler.ParseFileArtifact(value, snapshot, reference)
	if err != nil {
		return nil, false, err
	}
	return file.Content(), true, nil
}

// readPolicyBases reads, in one read for every check, the policy tree
// content of the changed files a check matches and the change modifies or
// removes. A file past customCheckBaseBytes is read again whole, up to
// customCheckJudgedBytes, only to tell whether it is text; text past the
// bound, or a file too large to tell, cannot be sent. A file the tree lacks,
// or that cannot be read, is left out.
func (f *customCheckFiles) readPolicyBases(ctx context.Context, changed []ChangedFile) {
	f.policy = map[string]customCheckBase{}
	wanted, dirs := map[string]bool{}, map[string]bool{}
	for _, file := range changed {
		if file.Change != review.CustomCheckAdded && slices.ContainsFunc(f.session.options.CustomChecks, func(config CustomCheckConfig) bool { return config.Matches(file.Path) }) {
			wanted[file.Path], dirs[customCheckDir(file.Path)] = true, true
		}
	}
	if len(wanted) == 0 {
		return
	}
	store, tree := f.session.objectStore, f.session.options.PolicyTree
	if store == nil {
		return
	}
	contents, oversized, err := store.ReadTreeFiles(ctx, tree, slices.Sorted(maps.Keys(dirs)), func(filePath string) bool { return wanted[filePath] }, customCheckBaseBytes)
	if err != nil {
		return
	}
	for filePath, content := range contents {
		f.policy[filePath] = customCheckTextBase(content)
	}
	for _, filePath := range oversized {
		whole, _, err := store.ReadTreeFiles(ctx, tree, []string{customCheckDir(filePath)}, func(candidate string) bool { return candidate == filePath }, customCheckJudgedBytes)
		if err != nil {
			continue
		}
		content, read := whole[filePath]
		text := !read || review.CustomCheckText(content)
		f.policy[filePath] = customCheckBase{found: true, notText: !text, overBound: text}
	}
}

// customCheckDir is the folder of a path as ReadTreeFiles names it, "" for
// the top folder.
func customCheckDir(filePath string) string {
	if dir := path.Dir(filePath); dir != "." {
		return dir
	}
	return ""
}
