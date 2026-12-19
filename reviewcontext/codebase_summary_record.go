package reviewcontext

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/georgejieh/da-yu/internal/review"
	"github.com/georgejieh/da-yu/repoarch"
)

// A summary record is a checked codebase summary as yu codebase summary
// keeps it in the setup folder, with the digests that say whether it still
// describes a commit: of the facts its requests were built from, of the
// module roots and of the steering files.

const (
	SummaryRecordContract = "da-yu/codebase-summary-record"
	SummaryRecordVersion  = 1
	// SummaryScopeWhole is a summary written by one request; SummaryScopeModules
	// one written from the module summaries of Modules, with LeftOut not
	// summarized.
	SummaryScopeWhole   = "whole"
	SummaryScopeModules = "modules"
)

// SummaryRecord is the document of a kept codebase summary. Model,
// Provider and Route name the route that wrote the summary, the merge
// request's for a summary of modules. CostMicroUSD is the cost of every
// request sent, known when UsageKnown is set and otherwise its upper bound.
type SummaryRecord struct {
	Contract          string                 `json:"contract"`
	SchemaVersion     int                    `json:"schema_version"`
	Commit            string                 `json:"commit"`
	FactsDigest       string                 `json:"facts_digest"`
	ModulesDigest     string                 `json:"modules_digest"`
	SteeringDigest    string                 `json:"steering_digest"`
	Model             string                 `json:"model"`
	Provider          string                 `json:"provider"`
	Route             string                 `json:"route"`
	WrittenAt         time.Time              `json:"written_at"`
	RequestsSent      int                    `json:"requests_sent"`
	CostMicroUSD      uint64                 `json:"cost_micro_usd"`
	UsageKnown        bool                   `json:"usage_known"`
	Scope             SummaryRecordScope     `json:"scope"`
	Cut               SummaryRecordCut       `json:"cut"`
	Sections          []SummaryRecordSection `json:"sections"`
	DroppedStatements int                    `json:"dropped_statements"`
	DroppedCitations  int                    `json:"dropped_citations"`
	SecretStatements  int                    `json:"secret_statements"`
}

// SummaryRecordScope is what a summary covers: the whole codebase, or the
// module roots summarized, those of them whose summary kept no statement
// and so were not merged, and those left out.
type SummaryRecordScope struct {
	Kind    string   `json:"kind"`
	Modules []string `json:"modules,omitempty"`
	Empty   []string `json:"empty,omitempty"`
	LeftOut []string `json:"left_out,omitempty"`
}

// SummaryRecordCut counts what the requests left out of their input:
// entries of each list, and the bytes of the steering file past its bound.
type SummaryRecordCut struct {
	review.CodebaseSummaryCounts
	SteeringBytes int `json:"steering_bytes,omitempty"`
}

// SummaryRecordSection is a section of a kept summary.
type SummaryRecordSection struct {
	ID         string                   `json:"id"`
	Statements []SummaryRecordStatement `json:"statements"`
}

// SummaryRecordStatement is a statement with its checked citations.
type SummaryRecordStatement struct {
	Text  string                  `json:"text"`
	Cites []SummaryRecordCitation `json:"cites"`
}

// SummaryRecordCitation is a checked citation: a fact's kind and label with
// its place when it has one, or the lines of a file.
type SummaryRecordCitation struct {
	Kind      string `json:"kind"`
	Label     string `json:"label,omitempty"`
	Path      string `json:"path,omitempty"`
	StartLine int    `json:"start_line,omitempty"`
	EndLine   int    `json:"end_line,omitempty"`
}

// SummaryRecordSections returns the sections of a checked summary as a
// record keeps them.
func SummaryRecordSections(s review.CodebaseSummary) []SummaryRecordSection {
	sections := make([]SummaryRecordSection, 0, len(s.Sections))
	for _, section := range s.Sections {
		kept := SummaryRecordSection{ID: section.ID, Statements: []SummaryRecordStatement{}}
		for _, statement := range section.Statements {
			cites := make([]SummaryRecordCitation, len(statement.Cites))
			for i, c := range statement.Cites {
				cites[i] = SummaryRecordCitation{Kind: c.Kind, Label: c.Label, Path: c.Path, StartLine: c.StartLine, EndLine: c.EndLine}
			}
			kept.Statements = append(kept.Statements, SummaryRecordStatement{Text: statement.Text, Cites: cites})
		}
		sections = append(sections, kept)
	}
	return sections
}

// FactsDigest is the SHA-256 of the canonical JSON of facts.
func FactsDigest(facts review.CodebaseSummaryFacts) (string, error) {
	return canonicalDigest(facts)
}

// ModulesDigest is the SHA-256 of the canonical JSON of the sorted module
// roots of facts.
func ModulesDigest(facts review.CodebaseSummaryFacts) (string, error) {
	roots := make([]string, len(facts.Modules))
	for i, m := range facts.Modules {
		roots[i] = m.Root
	}
	slices.Sort(roots)
	return canonicalDigest(roots)
}

// SteeringFile is a file that steers a summary: its path and the Git
// object ID of its blob at the commit, "" when the commit has none.
type SteeringFile struct {
	Path string
	Blob string
}

// SteeringDigest is the SHA-256 over files in order, each as its path, a
// NUL, its blob ID or nothing, and a NUL.
func SteeringDigest(files []SteeringFile) string {
	h := sha256.New()
	for _, f := range files {
		fmt.Fprintf(h, "%s\x00%s\x00", f.Path, f.Blob)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func canonicalDigest(value any) (string, error) {
	encoded, err := canonicalJSON(value)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:]), nil
}

// canonicalJSON encodes value as JSON with every object's keys sorted, no
// space between tokens, no HTML escaping and numbers as json.Marshal writes
// them: json.Marshal's encoding, decoded with numbers kept as written and
// encoded again.
func canonicalJSON(value any) ([]byte, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.UseNumber()
	var decoded any
	if err := decoder.Decode(&decoded); err != nil {
		return nil, err
	}
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(decoded); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(out.Bytes(), []byte("\n")), nil
}

// ErrInvalidSummaryRecord identifies a kept summary that cannot be read.
var ErrInvalidSummaryRecord = errors.New("invalid codebase summary record")

// DecodeSummaryRecord reads a kept summary strictly: one JSON document of
// this contract and version without unknown fields, with full digests, the
// commit, model and sections ContextSummary accepts, and every other field
// within the bounds the writer keeps: provider and route as the model, the
// scope's kind and size, counts that are not negative, and one to four
// citations a statement, each as review.ValidCodebaseSummaryCitation
// accepts it.
func DecodeSummaryRecord(content []byte) (SummaryRecord, error) {
	var r SummaryRecord
	decoder := json.NewDecoder(bytes.NewReader(content))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&r) != nil || decoder.Decode(&struct{}{}) != io.EOF || r.Contract != SummaryRecordContract || r.SchemaVersion != SummaryRecordVersion ||
		!summaryDigest(r.FactsDigest) || !summaryDigest(r.ModulesDigest) || !summaryDigest(r.SteeringDigest) || !validSummaryRecordFields(r) {
		return SummaryRecord{}, ErrInvalidSummaryRecord
	}
	if _, err := ContextSummary(r, 0); err != nil {
		return SummaryRecord{}, ErrInvalidSummaryRecord
	}
	return r, nil
}

// validSummaryRecordFields checks what ContextSummary does not: the
// provider, route and time, the scope's kind and size, the counts and the
// citations. Scope roots are module roots of the map as the writer found
// them, printed only as counts.
func validSummaryRecordFields(r SummaryRecord) bool {
	c := r.Cut.CodebaseSummaryCounts
	for _, n := range []int{c.Modules, c.Edges, c.Owners, c.Boundaries, c.Areas, c.Features, c.PublicAPI, c.Conventions, c.Signatures, c.Headings, c.Excerpts, c.EntryPoints, c.Statements,
		r.Cut.SteeringBytes, r.RequestsSent, r.DroppedStatements, r.DroppedCitations, r.SecretStatements} {
		if n < 0 {
			return false
		}
	}
	if !review.ValidCodebaseSummaryModel(r.Provider) || !review.ValidCodebaseSummaryModel(r.Route) || r.WrittenAt.IsZero() {
		return false
	}
	roots := slices.Concat(r.Scope.Modules, r.Scope.Empty, r.Scope.LeftOut)
	switch {
	case r.Scope.Kind == SummaryScopeWhole && len(roots) != 0, r.Scope.Kind != SummaryScopeWhole && r.Scope.Kind != SummaryScopeModules, len(roots) > 2*repoarch.DefaultLimits().MaxModules:
		return false
	}
	for _, section := range r.Sections {
		for _, statement := range section.Statements {
			if len(statement.Cites) == 0 || len(statement.Cites) > review.MaxSummaryCitations {
				return false
			}
			for _, c := range statement.Cites {
				if !review.ValidCodebaseSummaryCitation(review.CodebaseSummaryCitation{Kind: c.Kind, Label: c.Label, Path: c.Path, StartLine: c.StartLine, EndLine: c.EndLine}) {
					return false
				}
			}
		}
	}
	return true
}

// ContextSummary is the kept summary r as a finder request carries it,
// filesChangedSince files behind the reviewed commit, without citations.
// It is zero for a summary without a statement.
func ContextSummary(r SummaryRecord, filesChangedSince int) (review.ContextCodebaseSummary, error) {
	sections := make([]review.CodebaseSummarySection, len(r.Sections))
	for i, section := range r.Sections {
		sections[i].ID = section.ID
		for _, statement := range section.Statements {
			sections[i].Statements = append(sections[i].Statements, review.CodebaseSummaryStatement{Text: statement.Text})
		}
	}
	return review.NewContextCodebaseSummary(r.Commit, r.Model, filesChangedSince, sections)
}

func summaryDigest(value string) bool {
	return len(value) == 64 && strings.Trim(value, "0123456789abcdef") == ""
}
