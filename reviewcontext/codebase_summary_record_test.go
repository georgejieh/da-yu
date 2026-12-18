package reviewcontext

import (
	"testing"

	"github.com/georgejieh/da-yu/internal/review"
)

// The canonical JSON sorts every object's keys, writes no space and does
// not escape HTML; the digests follow it and the module roots' order does
// not change the modules digest.
func TestSummaryRecordDigests(t *testing.T) {
	encoded, err := canonicalJSON(map[string]any{"b": []any{1, "<x>"}, "a": map[string]any{"d": 2.5, "c": nil}})
	if err != nil || string(encoded) != `{"a":{"c":null,"d":2.5},"b":[1,"<x>"]}` {
		t.Fatalf("%s: %v", encoded, err)
	}
	facts := review.CodebaseSummaryFacts{Commit: "abc", Modules: []review.CodebaseModule{{Root: "b"}, {Root: "a"}}}
	swapped := review.CodebaseSummaryFacts{Commit: "abc", Modules: []review.CodebaseModule{{Root: "a"}, {Root: "b"}}}
	first, err := ModulesDigest(facts)
	if err != nil {
		t.Fatal(err)
	}
	second, _ := ModulesDigest(swapped)
	factsDigest, _ := FactsDigest(facts)
	swappedDigest, _ := FactsDigest(swapped)
	if first != second || len(first) != 64 || factsDigest == swappedDigest {
		t.Fatalf("modules %s %s, facts %s %s", first, second, factsDigest, swappedDigest)
	}
	const emptyBlob = "e69de29bb2d1d6434b8b29ae775ad8c2e48c5391"
	absent := SteeringDigest([]SteeringFile{{Path: ".da-yu/codebase.md"}, {Path: ".da-yu/ignore"}})
	empty := SteeringDigest([]SteeringFile{{Path: ".da-yu/codebase.md", Blob: emptyBlob}, {Path: ".da-yu/ignore"}})
	ignore := SteeringDigest([]SteeringFile{{Path: ".da-yu/codebase.md"}, {Path: ".da-yu/ignore", Blob: emptyBlob}})
	if absent == empty || absent == ignore || empty == ignore || absent != SteeringDigest([]SteeringFile{{Path: ".da-yu/codebase.md"}, {Path: ".da-yu/ignore"}}) {
		t.Fatal("an empty steering file has the digest of none")
	}
}
