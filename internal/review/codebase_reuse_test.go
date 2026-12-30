package review

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/georgejieh/da-yu/audit"
	"github.com/georgejieh/da-yu/internal/evidence"
	"github.com/georgejieh/da-yu/internal/memory"
	"github.com/georgejieh/da-yu/internal/provider"
)

// reuseTestPayload is the target generation request of facts over sources
// in the run named run, whose memory query is made at at.
func reuseTestPayload(t *testing.T, run string, at int64, facts ReviewTargetFacts, sources []ContextSource) []byte {
	t.Helper()
	reviewScope, err := audit.NewReviewScope("tenant", "repository", run)
	if err != nil {
		t.Fatal(err)
	}
	memoryScope, err := memory.NewScope("tenant", "repository", "actor", memory.RefVisibilityExact, strings.Repeat("a", 64), []string{"."})
	if err != nil {
		t.Fatal(err)
	}
	ranges := []evidence.SourceRange{}
	for _, source := range sources {
		ranges = append(ranges, source.EvidenceItem().SourceRange())
	}
	snapshot, err := NewReviewSnapshot(run, strings.Repeat("b", 64), ranges)
	if err != nil {
		t.Fatal(err)
	}
	query, _ := memory.NewLexicalQuery(memoryScope, "app/main.go", nil, nil, time.UnixMilli(at), 1)
	retrieval, err := memory.NewLexicalIndex().Search(context.Background(), memoryScope, query)
	if err != nil {
		t.Fatal(err)
	}
	limits, _ := NewContextLimits(1<<20, 5)
	packet, err := NewContextPacketWithAccounting(reviewScope, memoryScope, snapshot, ContextTaskTargetCandidateGeneration, sources, []memory.LexicalRetrieval{retrieval}, nil, limits)
	if err != nil {
		t.Fatal(err)
	}
	target, err := NewContextReviewTarget(facts)
	if err != nil {
		t.Fatal(err)
	}
	if packet, err = packet.WithReviewTarget(target.Within(packet.TargetFieldRoom())); err != nil {
		t.Fatal(err)
	}
	if packet, err = packet.WithCodebase(NewTargetContextCodebase(codebaseFacts(), maxCodebaseBytes).Within(packet.CodebaseFieldRoom())); err != nil {
		t.Fatal(err)
	}
	request, err := packet.ProviderRequest()
	if err != nil {
		t.Fatal(err)
	}
	return request.Payload()
}

func reuseTestBinding(t *testing.T, model string) CodebaseReuseBinding {
	t.Helper()
	route, err := provider.NewRouteReference(provider.ProviderZoneLocal, "provider", "fake", "provider-connection", model, "v1")
	if err != nil {
		t.Fatal(err)
	}
	return CodebaseReuseBinding{GenerationRoute: route, VerificationRoutes: strings.Repeat("c", 64), RuntimePolicy: strings.Repeat("d", 64)}
}

// Two runs of one unit with the same sources, facts, routes and settings
// share a key, whatever their run IDs and query times; a change to any of
// them gives another key.
func TestCodebaseReuseKeyIgnoresOnlyTheRun(t *testing.T) {
	facts := targetFacts("u1", targetFiles())
	sources := targetSources(t, facts.Files)
	binding := reuseTestBinding(t, "model")
	first := reuseTestPayload(t, "run-one", 100, facts, sources)
	second := reuseTestPayload(t, "run-two", 900, facts, sources)
	if bytes.Equal(first, second) {
		t.Fatal("the two runs' requests do not differ")
	}
	key, err := CodebaseUnitReuseKey(first, binding)
	if err != nil || len(key) != 64 {
		t.Fatalf("key %q: %v", key, err)
	}
	if again, err := CodebaseUnitReuseKey(second, binding); err != nil || again != key {
		t.Fatalf("a second run of the same request has key %q, not %q: %v", again, key, err)
	}
	budget := bytes.Replace(first, []byte(`"max_source_bytes":1048576`), []byte(`"max_source_bytes":524288`), 1)
	if bytes.Equal(first, budget) {
		t.Fatal("the request has no source budget")
	}
	if again, err := CodebaseUnitReuseKey(budget, binding); err != nil || again != key {
		t.Fatalf("the same request under another budget has key %q, not %q: %v", again, key, err)
	}
	changedSources := targetSources(t, facts.Files)
	changedSources[len(changedSources)-1] = v7ContextSource(t, ContextStageReviewTarget, "t2", "app/util.go", 10, "// file 2 line 10\n// changed\n")
	changedFacts := targetFacts("u1", targetFiles())
	changedFacts.Package = "example.com/other"
	retried := binding
	retried.AnswerRetries = true
	otherChecker := binding
	otherChecker.VerificationRoutes = strings.Repeat("e", 64)
	otherPolicy := binding
	otherPolicy.RuntimePolicy = strings.Repeat("f", 64)
	for name, test := range map[string]struct {
		payload []byte
		binding CodebaseReuseBinding
	}{
		"source":        {reuseTestPayload(t, "run-one", 100, facts, changedSources), binding},
		"fact":          {reuseTestPayload(t, "run-one", 100, changedFacts, sources), binding},
		"finder route":  {first, reuseTestBinding(t, "other-model")},
		"checker route": {first, otherChecker},
		"policy":        {first, otherPolicy},
		"answer retry":  {first, retried},
	} {
		other, err := CodebaseUnitReuseKey(test.payload, test.binding)
		if err != nil || other == key {
			t.Errorf("%s: key %q unchanged (%v)", name, other, err)
		}
	}
}

// The key of a finder request with a specialist's guidance differs from
// the general review's: the trusted system message is bound.
func TestCodebaseReuseKeyBindsTheInstructions(t *testing.T) {
	packet, _, payload := targetPacket(t, targetFacts("u1", targetFiles()))
	specialist, err := NewContextSpecialist("bug_hunter")
	if err != nil {
		t.Fatal(err)
	}
	bound, err := packet.WithSpecialist(specialist)
	if err != nil {
		t.Fatal(err)
	}
	request, err := bound.ProviderRequest()
	if err != nil {
		t.Fatal(err)
	}
	binding := reuseTestBinding(t, "model")
	general, err := CodebaseUnitReuseKey(payload, binding)
	if err != nil {
		t.Fatal(err)
	}
	if key, err := CodebaseUnitReuseKey(request.Payload(), binding); err != nil || key == general {
		t.Fatalf("the specialist's key %q equals the general review's (%v)", key, err)
	}
}

// A change review's request has no reuse key, nor does a request without
// the routes it is bound to.
func TestCodebaseReuseKeyRefusesWhatItCannotBind(t *testing.T) {
	binding := reuseTestBinding(t, "model")
	_, change, _ := specialistPacketFixture(t, "bug_hunter")
	request, err := change.ProviderRequest()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := CodebaseUnitReuseKey(request.Payload(), binding); err == nil {
		t.Fatal("a change review's request has a reuse key")
	}
	facts := targetFacts("u1", targetFiles())
	sources := targetSources(t, facts.Files)
	payload := reuseTestPayload(t, "run-one", 100, facts, sources)
	if _, err := CodebaseUnitReuseKey(payload, CodebaseReuseBinding{}); err == nil {
		t.Fatal("a request without its routes has a reuse key")
	}
}

// A text that equals a run-bound identity of its own request stays in the
// key: only the identity's own field is dropped.
func TestCodebaseReuseKeyKeepsATextThatEqualsARunBoundIdentity(t *testing.T) {
	facts := targetFacts("u1", targetFiles())
	payload := reuseTestPayload(t, "run-one", 100, facts, targetSources(t, facts.Files))
	var fields struct {
		Scope string `json:"memory_scope_identity"`
	}
	const text = `"Prefer explicit errors.\n"`
	if err := json.Unmarshal(payload, &fields); err != nil || len(fields.Scope) != 64 || !bytes.Contains(payload, []byte(text)) {
		t.Fatalf("memory scope %q: %v", fields.Scope, err)
	}
	keys := map[string]bool{}
	for _, scope := range []string{fields.Scope, strings.Repeat("e", 64)} {
		changed := bytes.ReplaceAll(payload, []byte(fields.Scope), []byte(scope))
		changed = bytes.Replace(changed, []byte(text), []byte(`"`+scope+`"`), 1)
		key, err := CodebaseUnitReuseKey(changed, reuseTestBinding(t, "model"))
		if err != nil {
			t.Fatal(err)
		}
		keys[key] = true
	}
	if len(keys) != 2 {
		t.Fatal("two requests with different texts share a key")
	}
}
