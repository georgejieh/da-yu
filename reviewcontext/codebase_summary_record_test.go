package reviewcontext

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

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

// testSummaryRecord is a kept summary of seven sections with one statement
// in the first.
func testSummaryRecord() SummaryRecord {
	digest := strings.Repeat("d", 64)
	r := SummaryRecord{Contract: SummaryRecordContract, SchemaVersion: SummaryRecordVersion, Commit: strings.Repeat("c", 40), FactsDigest: digest, ModulesDigest: digest, SteeringDigest: digest,
		Model: "gemma4:31b", Provider: "ollama-cloud", Route: "route", WrittenAt: time.Unix(100, 0).UTC(), RequestsSent: 1, Scope: SummaryRecordScope{Kind: SummaryScopeWhole}}
	for _, id := range review.CodebaseSummarySections() {
		r.Sections = append(r.Sections, SummaryRecordSection{ID: id, Statements: []SummaryRecordStatement{}})
	}
	r.Sections[0].Statements = append(r.Sections[0].Statements, SummaryRecordStatement{Text: "Package p divides.", Cites: []SummaryRecordCitation{{Kind: review.SummaryCiteFile, Path: "a.go", StartLine: 1, EndLine: 1}}})
	return r
}

// A kept summary is read strictly: one document of the contract and
// version, without unknown fields, full digests and sections a finder
// request can carry. As a request carries it, it keeps the commit, model
// and statements, without citations.
func TestDecodeSummaryRecord(t *testing.T) {
	encode := func(r any) []byte {
		encoded, err := json.MarshalIndent(r, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		return append(encoded, '\n')
	}
	record := testSummaryRecord()
	decoded, err := DecodeSummaryRecord(encode(record))
	if err != nil || decoded.Commit != record.Commit || len(decoded.Sections) != 7 {
		t.Fatalf("decoded %+v: %v", decoded, err)
	}
	summary, err := ContextSummary(decoded, 3)
	if err != nil || summary.IsZero() || summary.Bytes() != len("Package p divides.") {
		t.Fatalf("context summary: %v", err)
	}
	var withField map[string]any
	_ = json.Unmarshal(encode(record), &withField)
	withField["extra"] = 1
	for name, content := range map[string][]byte{
		"unknown field":  encode(withField),
		"two documents":  append(encode(record), encode(record)...),
		"not JSON":       []byte("{"),
		"other contract": encode(func() SummaryRecord { r := testSummaryRecord(); r.Contract = "da-yu/other"; return r }()),
		"other version":  encode(func() SummaryRecord { r := testSummaryRecord(); r.SchemaVersion = 2; return r }()),
		"short digest":   encode(func() SummaryRecord { r := testSummaryRecord(); r.ModulesDigest = "abc"; return r }()),
		"short commit":   encode(func() SummaryRecord { r := testSummaryRecord(); r.Commit = "abc"; return r }()),
		"six sections":   encode(func() SummaryRecord { r := testSummaryRecord(); r.Sections = r.Sections[:6]; return r }()),
		"two-line statement": encode(func() SummaryRecord {
			r := testSummaryRecord()
			r.Sections[0].Statements[0].Text = "one\ntwo"
			return r
		}()),
	} {
		if _, err := DecodeSummaryRecord(content); err == nil {
			t.Errorf("%s: read", name)
		}
	}
	empty := testSummaryRecord()
	empty.Sections[0].Statements = []SummaryRecordStatement{}
	if decoded, err := DecodeSummaryRecord(encode(empty)); err != nil {
		t.Fatalf("a summary without statements: %v", err)
	} else if summary, err := ContextSummary(decoded, 0); err != nil || !summary.IsZero() {
		t.Fatal("a summary without statements carries something")
	}
}
