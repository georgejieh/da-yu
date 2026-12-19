package review

import (
	"encoding/json"
	"errors"
	"math"
	"slices"
)

// A codebase summary is the summary yu codebase summary wrote and kept for a
// commit. From generation version 20 the generation context may carry the
// statements of the newest one written for the commit its codebase object
// describes, or for an ancestor of it, as the codebase_summary object,
// labelled model_text_checked_citations: model text whose citations the
// host checked when it was written, data and never instructions or
// evidence. Only the finder and the specialists receive it: no
// verification context, discussion or recheck carries it.

const (
	// MaxContextSummaryBytes bounds what the codebase_summary object adds
	// to a request, as it is encoded.
	MaxContextSummaryBytes = 8 << 10
	// maxContextSummaryModelBytes bounds the model name.
	maxContextSummaryModelBytes = 200
)

// ErrInvalidContextCodebaseSummary identifies a summary a packet cannot
// carry.
var ErrInvalidContextCodebaseSummary = errors.New("invalid codebase summary context")

// ContextCodebaseSummary is a stored codebase summary as a generation
// context carries it: the commit it was written for, how many files differ
// between that commit and the one the context's codebase facts describe,
// the model that wrote it, and its statements by section without their
// citations. The zero value carries nothing.
type ContextCodebaseSummary struct {
	wire *summaryContextWire
}

type summaryContextWire struct {
	Authority         string                      `json:"authority"`
	TextTaint         string                      `json:"text_taint"`
	Commit            string                      `json:"commit"`
	FilesChangedSince int                         `json:"files_changed_since"`
	Model             string                      `json:"model"`
	Sections          []summaryContextSectionWire `json:"sections"`
	NotListed         int                         `json:"not_listed,omitempty"`
}

type summaryContextSectionWire struct {
	ID         string   `json:"id"`
	Statements []string `json:"statements"`
}

// NewContextCodebaseSummary checks a stored summary as the writer keeps it:
// a full commit ID, a model name, filesChangedSince of at least 0, and the
// seven sections in order, at most MaxSummarySectionStatements statements
// in each and MaxSummaryStatements in all, each of plain text on one line
// of at most MaxSummaryStatementRunes characters. Citations are not
// carried. The sections without a statement are left out; a summary
// without any statement carries nothing.
func NewContextCodebaseSummary(commit, model string, filesChangedSince int, sections []CodebaseSummarySection) (ContextCodebaseSummary, error) {
	if !validIntentCommitID(commit) || !ValidCodebaseSummaryModel(model) || !validCodebaseCount(filesChangedSince) || len(sections) != len(codebaseSummarySections) {
		return ContextCodebaseSummary{}, ErrInvalidContextCodebaseSummary
	}
	w := summaryContextWire{Authority: codebaseSummaryAuthority, TextTaint: codebaseSummaryModelTaint, Commit: commit, FilesChangedSince: filesChangedSince, Model: model, Sections: []summaryContextSectionWire{}}
	total := 0
	for i, section := range sections {
		if section.ID != codebaseSummarySections[i] || len(section.Statements) > MaxSummarySectionStatements {
			return ContextCodebaseSummary{}, ErrInvalidContextCodebaseSummary
		}
		if len(section.Statements) == 0 {
			continue
		}
		kept := summaryContextSectionWire{ID: section.ID}
		for _, statement := range section.Statements {
			if !validSummaryStatement(statement.Text) {
				return ContextCodebaseSummary{}, ErrInvalidContextCodebaseSummary
			}
			kept.Statements = append(kept.Statements, statement.Text)
		}
		total += len(kept.Statements)
		w.Sections = append(w.Sections, kept)
	}
	if total > MaxSummaryStatements {
		return ContextCodebaseSummary{}, ErrInvalidContextCodebaseSummary
	}
	if total == 0 {
		return ContextCodebaseSummary{}, nil
	}
	return ContextCodebaseSummary{wire: &w}, nil
}

// Fit returns a copy that adds at most maxBytes to a request, and at most
// MaxContextSummaryBytes, as Bytes counts them, and whose fields the secret scan reads, the
// model name and one per statement, are at most maxFields. Statements are
// dropped whole from the end, the last section first, and counted as not
// listed. The copy is zero when no statement fits.
func (s ContextCodebaseSummary) Fit(maxBytes, maxFields int) ContextCodebaseSummary {
	if s.wire == nil {
		return s
	}
	w := *s.wire
	w.Sections = make([]summaryContextSectionWire, len(s.wire.Sections))
	for i, section := range s.wire.Sections {
		w.Sections[i] = summaryContextSectionWire{ID: section.ID, Statements: slices.Clone(section.Statements)}
	}
	limit := min(maxBytes, MaxContextSummaryBytes)
	for len(w.Sections) > 0 && (summaryContextBytes(&w) > limit || summaryContextFields(&w) > maxFields) {
		last := &w.Sections[len(w.Sections)-1]
		last.Statements = last.Statements[:len(last.Statements)-1]
		w.NotListed++
		if len(last.Statements) == 0 {
			w.Sections = w.Sections[:len(w.Sections)-1]
		}
	}
	if len(w.Sections) == 0 {
		return ContextCodebaseSummary{}
	}
	return ContextCodebaseSummary{wire: &w}
}

// ValidCodebaseSummaryModel reports a model name, provider or route of a
// kept summary as the record, the packet and the result all accept it: text
// of at most 200 bytes without control or format characters or surrounding
// spaces.
func ValidCodebaseSummaryModel(value string) bool {
	return validCheckRunText(value, maxContextSummaryModelBytes)
}

// ValidCodebaseSummaryCitation reports a checked citation as the writer
// keeps it: a kind of the closed set with its label, and the place that
// kind has: lines of a file; none for a module, edge, owner or boundary
// rule; a path for an area; a path and lines for a breach, feature or
// public API symbol; and either for a convention.
func ValidCodebaseSummaryCitation(c CodebaseSummaryCitation) bool {
	lines := c.StartLine >= 1 && c.EndLine >= c.StartLine && c.EndLine <= maxCandidateSourceLine
	path := validCheckRunText(c.Path, maxCodebasePathBytes)
	label := validCheckRunText(c.Label, maxSummaryCiteBytes)
	noLines := c.StartLine == 0 && c.EndLine == 0
	switch c.Kind {
	case SummaryCiteFile:
		return c.Label == "" && path && lines
	case SummaryCiteModule, SummaryCiteEdge, SummaryCiteOwner, SummaryCiteBoundaryRule:
		return label && c.Path == "" && noLines
	case SummaryCiteArea:
		return label && path && noLines
	case SummaryCiteBreach, SummaryCiteFeature, SummaryCitePublicAPI:
		return label && path && lines
	case SummaryCiteConvention:
		return label && (c.Path == "" && noLines || path && lines)
	}
	return false
}

// IsZero reports a summary that carries nothing.
func (s ContextCodebaseSummary) IsZero() bool { return s.wire == nil }

// Bytes is what the summary adds to a request: the object as the request
// encodes it, escapes included, with its key. It counts toward the packet's
// source byte budget.
func (s ContextCodebaseSummary) Bytes() int { return summaryContextBytes(s.wire) }

func summaryContextBytes(w *summaryContextWire) int {
	if w == nil {
		return 0
	}
	encoded, err := json.Marshal(w)
	if err != nil {
		return math.MaxInt32
	}
	return len(`,"codebase_summary":`) + len(encoded)
}

// summaryContextFields counts the fields the secret scan reads: the model
// name and each statement.
func summaryContextFields(w *summaryContextWire) int {
	if w == nil {
		return 0
	}
	n := 1
	for _, section := range w.Sections {
		n += len(section.Statements)
	}
	return n
}

// validSummaryContextWire checks a recorded codebase_summary object: its
// labels, commit, model and count, and sections of the summary's section
// IDs in order, each with statements within the writer's bounds, within the
// byte bound. Secret scanning masks text in place with as many bytes, so a
// sanitized copy still passes.
func validSummaryContextWire(w *summaryContextWire) bool {
	if w == nil {
		return true
	}
	if w.Authority != codebaseSummaryAuthority || w.TextTaint != codebaseSummaryModelTaint || !validIntentCommitID(w.Commit) || !validCodebaseCount(w.FilesChangedSince) ||
		!ValidCodebaseSummaryModel(w.Model) || len(w.Sections) == 0 || w.NotListed < 0 || summaryContextBytes(w) > MaxContextSummaryBytes {
		return false
	}
	next, total := 0, 0
	for _, section := range w.Sections {
		i := slices.Index(codebaseSummarySections, section.ID)
		if i < next || len(section.Statements) == 0 || len(section.Statements) > MaxSummarySectionStatements {
			return false
		}
		next = i + 1
		for _, statement := range section.Statements {
			if !validSummaryStatement(statement) {
				return false
			}
		}
		total += len(section.Statements)
	}
	return total+w.NotListed <= MaxSummaryStatements
}

// appendSummaryContextFieldReferences adds the model name and each
// statement.
func appendSummaryContextFieldReferences(fields []sanitizedFieldReference, w *summaryContextWire) []sanitizedFieldReference {
	if w == nil {
		return fields
	}
	fields = append(fields, sanitizedFieldReference{FieldRoleCodebaseSummaryText, &w.Model})
	for i := range w.Sections {
		statements := w.Sections[i].Statements
		for j := range statements {
			fields = append(fields, sanitizedFieldReference{FieldRoleCodebaseSummaryText, &statements[j]})
		}
	}
	return fields
}

// CodebaseSummaryFieldRoom is the most scanned fields a codebase_summary
// object may add to the packet: what the secret scan's bound leaves after
// every other field of the packet. No verification request carries it.
func (p ContextPacket) CodebaseSummaryFieldRoom() int {
	codebase := 0
	if p.codebase != nil {
		codebase = codebaseFields(p.codebase) + conventionFields(p.conventions.items)
	}
	return maximumSanitizedFields - p.ownFields() - reviewTargetFields(p.reviewTarget) - codebase
}

// WithCodebaseSummary returns a copy of a generation packet that carries
// the summary as its codebase_summary object. Its text counts toward the
// source byte budget: the caller fits it to what the sources and the other
// context left, and a copy that would exceed it is refused.
func (p ContextPacket) WithCodebaseSummary(summary ContextCodebaseSummary) (ContextPacket, error) {
	if err := p.Validate(); err != nil {
		return ContextPacket{}, err
	}
	if p.task != ContextTaskCandidateGeneration && p.task != ContextTaskTargetCandidateGeneration || !p.codebaseSummary.IsZero() || summary.IsZero() ||
		summaryContextFields(summary.wire) > p.CodebaseSummaryFieldRoom() {
		return ContextPacket{}, ErrInvalidContextCodebaseSummary
	}
	value := p
	value.codebaseSummary = summary
	value.identity = deriveContextPacketIdentity(value)
	if err := value.Validate(); err != nil {
		return ContextPacket{}, err
	}
	return value, nil
}

// SentCodebaseSummary is what a generation context carried of a stored
// codebase summary.
type SentCodebaseSummary struct {
	Commit            string
	FilesChangedSince int
	Model             string
	Statements        int
	NotListed         int
}

// ContextCodebaseSummaryOf reads the codebase_summary object of exact
// recorded generation context bytes; ok is false for a context without one.
func ContextCodebaseSummaryOf(payload []byte) (sent SentCodebaseSummary, ok bool, err error) {
	if len(payload) == 0 || len(payload) > maxProviderContextPacketBytes {
		return SentCodebaseSummary{}, false, ErrInvalidContextPacketRequest
	}
	wire, err := decodeGenerationContextWire(payload)
	if err != nil || wire.Contract != "da-yu/review-context-packet" || !validSummaryContextWire(wire.CodebaseSummary) {
		return SentCodebaseSummary{}, false, ErrInvalidContextPacketRequest
	}
	w := wire.CodebaseSummary
	if w == nil {
		return SentCodebaseSummary{}, false, nil
	}
	return SentCodebaseSummary{Commit: w.Commit, FilesChangedSince: w.FilesChangedSince, Model: w.Model, Statements: summaryContextFields(w) - 1, NotListed: w.NotListed}, true, nil
}
