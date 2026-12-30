package localreview

import (
	"slices"

	"github.com/georgejieh/da-yu/diagnostics"
	"github.com/georgejieh/da-yu/internal/review"
)

// StoredFinding is a verified finding of one codebase review run as the
// codebase review's reuse store keeps it: what the review history keeps of a
// finding (its title, claim, fix, location and levels) and the fields the
// merge of a unit's runs reads. It holds no source.
type StoredFinding struct {
	Identity         string        `json:"identity"`
	SourceIdentity   string        `json:"source_identity"`
	Fingerprint      string        `json:"fingerprint"`
	Title            string        `json:"title"`
	Claim            string        `json:"claim"`
	Severity         string        `json:"severity"`
	ReviewSeverity   string        `json:"review_severity,omitempty"`
	Path             string        `json:"path"`
	StartLine        uint32        `json:"start_line"`
	EndLine          uint32        `json:"end_line"`
	EvidenceIDs      []string      `json:"evidence_ids"`
	Category         string        `json:"category,omitempty"`
	Fix              string        `json:"fix,omitempty"`
	ProposedSeverity string        `json:"proposed_severity,omitempty"`
	SeverityReason   string        `json:"severity_reason,omitempty"`
	SeverityNote     *SeverityNote `json:"severity_note,omitempty"`
	NoImpactPath     bool          `json:"no_impact_path,omitempty"`
	Side             string        `json:"side"`
	HeadLine         uint32        `json:"head_line,omitempty"`
	PreExisting      bool          `json:"pre_existing,omitempty"`
	UnprovenOrigin   bool          `json:"unproven_origin,omitempty"`
	Origin           string        `json:"origin,omitempty"`
	AnchorStartLine  uint32        `json:"anchor_start_line,omitempty"`
	AnchorEndLine    uint32        `json:"anchor_end_line,omitempty"`
	Rank             int           `json:"rank"`
	DuplicateOf      string        `json:"duplicate_of,omitempty"`
}

// StoreFindings returns findings as the reuse store keeps them.
func StoreFindings(findings []ReportFinding) []StoredFinding {
	stored := make([]StoredFinding, 0, len(findings))
	for _, f := range findings {
		stored = append(stored, StoredFinding{
			Identity: f.Identity, SourceIdentity: f.SourceIdentity, Fingerprint: f.Fingerprint, Title: f.Title, Claim: f.Claim,
			Severity: f.Severity.String(), ReviewSeverity: string(f.ReviewSeverity), Path: f.Path, StartLine: f.StartLine, EndLine: f.EndLine,
			EvidenceIDs: slices.Clone(f.EvidenceIDs), Category: f.Category, Fix: f.Fix, ProposedSeverity: f.ProposedSeverity, SeverityReason: f.SeverityReason,
			SeverityNote: f.SeverityNote, NoImpactPath: f.noImpactPath, Side: f.Side.String(), HeadLine: f.HeadLine, PreExisting: f.PreExisting,
			UnprovenOrigin: f.UnprovenOrigin, Origin: f.Origin, AnchorStartLine: f.Anchor.StartLine, AnchorEndLine: f.Anchor.EndLine, Rank: f.Rank, DuplicateOf: f.DuplicateOf,
		})
	}
	return stored
}

// Report returns the finding StoreFindings stored, and false when a field
// is not one a report holds: its levels and side, and the bounds of its
// identities, texts, path and lines.
func (f StoredFinding) Report() (ReportFinding, bool) {
	severity := diagnostics.Severity(0)
	for _, value := range []diagnostics.Severity{diagnostics.SeverityError, diagnostics.SeverityWarning, diagnostics.SeverityInformation, diagnostics.SeverityHint} {
		if value.String() == f.Severity {
			severity = value
		}
	}
	side := diagnostics.LineSideHead
	var err error
	switch f.Side {
	case diagnostics.LineSideHead.String():
		_, err = diagnostics.NewFinding(f.SourceIdentity, f.Fingerprint, f.Title, f.Claim, severity, f.Path, f.StartLine, f.EndLine, f.EvidenceIDs)
	case diagnostics.LineSideBase.String():
		side = diagnostics.LineSideBase
		_, err = diagnostics.NewBaseSideFinding(f.SourceIdentity, f.Fingerprint, f.Title, f.Claim, severity, f.Path, f.StartLine, f.EndLine, f.HeadLine, f.EvidenceIDs)
	default:
		return ReportFinding{}, false
	}
	level := diagnostics.ReviewSeverity(f.ReviewSeverity)
	if err != nil || f.ReviewSeverity != "" && !level.Allows(severity) || !f.validDetails() {
		return ReportFinding{}, false
	}
	return ReportFinding{
		Identity: f.Identity, SourceIdentity: f.SourceIdentity, Fingerprint: f.Fingerprint, Title: f.Title, Claim: f.Claim,
		Severity: severity, ReviewSeverity: level, Path: f.Path, StartLine: f.StartLine, EndLine: f.EndLine,
		EvidenceIDs: slices.Clone(f.EvidenceIDs), Category: f.Category, Fix: f.Fix, ProposedSeverity: f.ProposedSeverity, SeverityReason: f.SeverityReason,
		SeverityNote: f.SeverityNote, noImpactPath: f.NoImpactPath, Side: side, HeadLine: f.HeadLine, PreExisting: f.PreExisting,
		UnprovenOrigin: f.UnprovenOrigin, Origin: f.Origin, Anchor: FindingAnchor{StartLine: f.AnchorStartLine, EndLine: f.AnchorEndLine}, Rank: f.Rank, DuplicateOf: f.DuplicateOf,
	}, true
}

// validDetails checks the fields that a diagnostic finding does not hold.
func (f StoredFinding) validDetails() bool {
	validNote := f.SeverityNote == nil
	if note := f.SeverityNote; note != nil {
		ceiling := diagnostics.SeverityBound(note.Reason).Ceiling()
		validNote = knownLevel(note.From) && ceiling != "" && note.To == string(ceiling)
	}
	return validNote && importDigest(f.Identity) && (f.DuplicateOf == "" || importDigest(f.DuplicateOf)) &&
		(f.Category == "" || review.CandidateCategory(f.Category).Validate() == nil) && (f.Fix == "" || validImportedFix(f.Fix)) &&
		(f.ProposedSeverity == "" || knownLevel(f.ProposedSeverity)) && (f.SeverityReason == "" || review.ValidSeverityReason(f.SeverityReason)) &&
		(f.Origin == "" || f.Origin == FindingOriginExisting) && (f.HeadLine == 0 || f.Side == diagnostics.LineSideBase.String()) &&
		f.AnchorStartLine <= f.AnchorEndLine && f.Rank >= 0
}
