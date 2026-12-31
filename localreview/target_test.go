package localreview

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/georgejieh/da-yu/audit"
	targethandler "github.com/georgejieh/da-yu/handlers/target"
	"github.com/georgejieh/da-yu/internal/review"
)

// A codebase review that stops before or after its run is prepared still
// says it is one, in JSON, text and Markdown.
func TestUnstartedCodebaseResultsAreMarked(t *testing.T) {
	f := newRmModelFixture(t, rmModelFixtureOptions{})
	o := rmOptions(t, f, rmNewClock())
	o.IndexContext = nil
	s, err := NewTargetSession(o, review.ContextSpecialist{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rmClose(t, s) })
	_, head := rmRevisions(t, f)
	unit, err := targethandler.NewUnit(head, "u1", []targethandler.Range{{Path: "a.go", StartLine: 1, EndLine: 1, Part: 1, Parts: 1}})
	if err != nil {
		t.Fatal(err)
	}
	scope, err := audit.NewReviewScope(o.TenantID, o.RepositoryID, "codebase-unstarted")
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := s.PrepareTarget(context.Background(), scope, rmHash([]byte("codebase-unstarted")), unit)
	if err != nil {
		t.Fatal(err)
	}
	before, err := NewUnstartedResult("refused")
	if err != nil {
		t.Fatal(err)
	}
	for name, result := range map[string]Result{"prepared": s.unstarted(prepared, "refused"), "not prepared": WithReviewTarget(before, unit)} {
		encoded, err := EncodeResult(result)
		if err != nil {
			t.Fatal(err)
		}
		var text, markdown bytes.Buffer
		if err := RenderResult(&text, result); err != nil {
			t.Fatal(err)
		}
		if err := RenderResultMarkdown(&markdown, result, RenderOptions{}); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(encoded), `"review_target":{"unit_id":"u1","finding_origin":"existing"`) || !strings.Contains(string(encoded), `"head_revision_identity":"`+head.Identity()+`"`) ||
			!strings.Contains(text.String(), "codebase review: 1 file range reviewed as existing code") || !strings.Contains(markdown.String(), "Codebase review: 1 file range reviewed as existing code") {
			t.Fatalf("%s:\n%s\n%s\n%s", name, encoded, text.String(), markdown.String())
		}
	}
}

type runningClock struct{}

func (runningClock) Now() time.Time { return time.Now().UTC() }

// targetTurn runs one discussion turn about finding in the unit of ranges at
// the fixture's head.
func targetTurn(t *testing.T, f *rmModelFixture, finding review.RecordedFinding, ranges ...targethandler.Range) DiscussionResult {
	t.Helper()
	o := rmOptions(t, f, rmNewClock())
	// A target task over a limit is tried again after a delay.
	o.Clock = runningClock{}
	o.IndexContext = nil
	discussion, err := review.NewDiscussion("Callers never pass zero.", true, nil)
	if err != nil {
		t.Fatal(err)
	}
	s, err := NewTargetDiscussionSession(o, finding, rmFinders(t, o, "adapter-a"), discussion)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rmClose(t, s) })
	base, head := rmRevisions(t, f)
	unit, err := targethandler.NewUnit(head, "u2", ranges)
	if err != nil {
		t.Fatal(err)
	}
	scope, err := audit.NewReviewScope(o.TenantID, o.RepositoryID, "target-turn")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Prepare(context.Background(), scope, rmHash([]byte("change")), base, head); err == nil {
		t.Fatal("the session prepared the review of a change")
	}
	prepared, err := s.PrepareTarget(context.Background(), scope, rmHash([]byte("target-turn")), unit)
	if err != nil {
		t.Fatal(err)
	}
	turn, err := s.Discuss(context.Background(), prepared)
	if err != nil {
		t.Fatal(err)
	}
	return turn
}

// A turn about a codebase finding sends the checker one request with the
// whole unit as the review target and the finding as its one candidate.
func TestTargetDiscussionSendsTheWholeUnit(t *testing.T) {
	f := newRmModelFixture(t, rmModelFixtureOptions{verificationMode: "rejected"})
	turn := targetTurn(t, f, rmSavedFinding(), targethandler.Range{Path: "a.go", StartLine: 1, EndLine: 3, Part: 1, Parts: 1}, targethandler.Range{Path: "caller.go", StartLine: 1, EndLine: 2, Part: 1, Parts: 1})
	if turn.Status != DiscussionAnswered || turn.Outcome != review.VerificationRejected || turn.Answer != rmDiscussionAnswer {
		t.Fatalf("turn = %+v", turn)
	}
	generations, _ := f.generation.snapshot()
	verifications, captures := f.verification.snapshot()
	if generations != 0 || verifications != 1 || len(captures) != 1 {
		t.Fatalf("%d finder and %d checker requests", generations, verifications)
	}
	packet := captures[0].Packet
	var paths []string
	for _, source := range packet.Sources {
		if source.Stage == "review_target" {
			paths = append(paths, source.Path)
		}
	}
	slices.Sort(paths)
	if packet.Task != "target_finding_discussion" || len(packet.Candidates) != 1 || !slices.Equal(paths, []string{"a.go", "caller.go"}) || !json.Valid(packet.Discussion) {
		t.Fatalf("checker request: task %s, targets %q, discussion %s", packet.Task, paths, packet.Discussion)
	}
}

// A unit the commit does not hold, a finding outside it and a unit over the
// budget send nothing.
func TestTargetDiscussionOfAUnitThatCannotBeRebuilt(t *testing.T) {
	f := newRmModelFixture(t, rmModelFixtureOptions{})
	o := rmOptions(t, f, rmNewClock())
	line := "// " + strings.Repeat("x", 60) + "\n"
	lines := TargetUnitBytes(o.Inventory, o.Policy, nil)/len(line) + 1
	f = newRmModelFixture(t, rmModelFixtureOptions{extraHead: map[string][]byte{"long.go": []byte("package p\n" + strings.Repeat(line, lines)), "huge.go": []byte("package p\n" + strings.Repeat(line, targethandler.MaxUnitBytes/len(line)+1))}})
	long, huge := rmSavedFinding(), rmSavedFinding()
	long.Path, huge.Path = "long.go", "huge.go"
	outside := rmSavedFinding()
	outside.Path = "caller.go"
	whole := func(path string, end int) targethandler.Range {
		return targethandler.Range{Path: path, StartLine: 1, EndLine: end, Part: 1, Parts: 1}
	}
	for name, test := range map[string]struct {
		finding review.RecordedFinding
		lines   targethandler.Range
	}{
		"unknown path":        {rmSavedFinding(), whole("gone.go", 3)},
		"range past the file": {rmSavedFinding(), whole("a.go", 40)},
		"finding outside":     {outside, whole("a.go", 3)},
		"over the budget":     {long, whole("long.go", lines+1)},
		"over any budget":     {huge, whole("huge.go", 3)},
	} {
		if turn := targetTurn(t, f, test.finding, test.lines); turn.Status != DiscussionUnavailable {
			t.Errorf("%s: turn = %+v", name, turn)
		}
	}
	rmNoCalls(t, f)
}

// A target discussion refuses an empty turn, a finding without finders and
// what only a finder uses or a change review has.
func TestTargetDiscussionSessionBounds(t *testing.T) {
	f := newRmModelFixture(t, rmModelFixtureOptions{})
	discussion, _ := review.NewDiscussion("Why?", false, nil)
	for name, test := range map[string]struct {
		change     func(o *SessionOptions)
		discussion review.Discussion
		finders    bool
	}{
		"empty turn":  {func(*SessionOptions) {}, review.Discussion{}, true},
		"no finders":  {func(*SessionOptions) {}, discussion, false},
		"reuse check": {func(o *SessionOptions) { o.ReuseCheck = func(string) bool { return false } }, discussion, true},
		"policy tree": {func(o *SessionOptions) { _, o.PolicyTree = rmRevisions(t, f) }, discussion, true},
	} {
		o := rmOptions(t, f, rmNewClock())
		o.IndexContext = nil
		finders := rmFinders(t, o, "adapter-a")
		if !test.finders {
			finders = nil
		}
		test.change(&o)
		if _, err := NewTargetDiscussionSession(o, rmSavedFinding(), finders, test.discussion); err == nil {
			t.Errorf("%s: the session was made", name)
		}
	}
}
