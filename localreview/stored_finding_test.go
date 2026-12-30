package localreview

import (
	"reflect"
	"strings"
	"testing"

	"github.com/georgejieh/da-yu/diagnostics"
)

// A stored finding reads back as it was, and one with a field outside the
// bounds of a report's is refused.
func TestStoredFindingsKeepToTheBoundsOfAReport(t *testing.T) {
	finding := ReportFinding{Identity: strings.Repeat("a", 64), SourceIdentity: strings.Repeat("b", 64), Fingerprint: strings.Repeat("c", 64), Title: "Title", Claim: "Claim.",
		Severity: diagnostics.SeverityWarning, ReviewSeverity: diagnostics.ReviewSeverityMedium, Path: "app/main.go", StartLine: 3, EndLine: 4, EvidenceIDs: []string{"t1"},
		Category: "correctness", Fix: "Check it.", ProposedSeverity: "high", SeverityReason: "It divides by zero.", Side: diagnostics.LineSideHead, Origin: FindingOriginExisting, Rank: 1}
	stored := StoreFindings([]ReportFinding{finding})[0]
	if read, ok := stored.Report(); !ok || !reflect.DeepEqual(read, finding) {
		t.Fatalf("read %+v, %v", read, ok)
	}
	for name, change := range map[string]func(*StoredFinding){
		"identity":        func(f *StoredFinding) { f.Identity = "a" },
		"title length":    func(f *StoredFinding) { f.Title = strings.Repeat("t", 257) },
		"title control":   func(f *StoredFinding) { f.Title = "a\x1b[2J" },
		"claim length":    func(f *StoredFinding) { f.Claim = strings.Repeat("c", 4097) },
		"path":            func(f *StoredFinding) { f.Path = "../main.go" },
		"lines":           func(f *StoredFinding) { f.EndLine = 2 },
		"line bound":      func(f *StoredFinding) { f.EndLine = 10_000_001 },
		"head line":       func(f *StoredFinding) { f.HeadLine = 1 },
		"evidence":        func(f *StoredFinding) { f.EvidenceIDs = nil },
		"severity":        func(f *StoredFinding) { f.Severity = "other" },
		"category":        func(f *StoredFinding) { f.Category = "other" },
		"fix length":      func(f *StoredFinding) { f.Fix = strings.Repeat("f", 1025) },
		"proposed level":  func(f *StoredFinding) { f.ProposedSeverity = "other" },
		"severity reason": func(f *StoredFinding) { f.SeverityReason = strings.Repeat("r", 513) },
		"severity note":   func(f *StoredFinding) { f.SeverityNote = &SeverityNote{From: "high", To: "low", Reason: "other"} },
		"origin":          func(f *StoredFinding) { f.Origin = "other" },
		"rank":            func(f *StoredFinding) { f.Rank = -1 },
	} {
		changed := stored
		change(&changed)
		if _, ok := changed.Report(); ok {
			t.Errorf("%s: accepted", name)
		}
	}
}
