package review

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
)

func TestCandidateV3SyntaxMatchesPublishedFixtures(t *testing.T) {
	encoded, err := os.ReadFile("../../schemas/review/fixtures/model-candidate-batch-v3.cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var manifest struct {
		Cases []struct {
			Name          string          `json:"name"`
			ExpectedValid bool            `json:"expected_valid"`
			Instance      json.RawMessage `json:"instance"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(encoded, &manifest); err != nil || len(manifest.Cases) == 0 {
		t.Fatal("v3 fixture manifest unreadable")
	}
	for _, test := range manifest.Cases {
		t.Run(test.Name, func(t *testing.T) {
			if err := ValidateCandidateDocumentV3Syntax(test.Instance); (err == nil) != test.ExpectedValid {
				t.Fatalf("ValidateCandidateDocumentV3Syntax() = %v, expected_valid=%t", err, test.ExpectedValid)
			}
			if test.ExpectedValid && ValidateCandidateDocumentV2Syntax(test.Instance) == nil {
				t.Fatal("v2 syntax accepted a v3 document")
			}
		})
	}
}

// sameCandidates reports one finding in each batch with the same title, claim
// and place.
func sameCandidates(a, b CandidateBatch) bool {
	if len(a.Findings()) != 1 || len(b.Findings()) != 1 {
		return false
	}
	x, y := a.Findings()[0], b.Findings()[0]
	return x.Title() == y.Title() && x.Claim() == y.Claim() && x.SourceRange() == y.SourceRange()
}

func TestContextCandidateAnswerKeepsTheChangeSummaryApart(t *testing.T) {
	packet, snapshot, payload := v7InstructionFixture(t)
	candidates := `{"schema_version":3,"candidates":[` + v7Candidate("source-1", `["source-1"]`, ``) + `]`
	parse := func(summary string) (CandidateBatch, ChangeSummary, error) {
		document := candidates + `}`
		if summary != "" {
			document = candidates + `,"change_summary":` + summary + `}`
		}
		return ParseContextCandidateAnswer(v7Response(t, document), payload, snapshot, packet.EvidenceItems())
	}
	plain, none, err := parse("")
	if err != nil || !none.IsZero() || len(plain.Findings()) != 1 {
		t.Fatalf("answer without a summary = (%v, %+v, %v)", plain.Findings(), none, err)
	}
	batch, summary, err := parse(`{"groups":[{"title":"Check the value","purpose":"Returns an error instead of a zero value.","files":["internal/example.go","not/changed.go"]}]}`)
	if err != nil || summary.Invalid || len(summary.Groups) != 1 || summary.Groups[0].Title != "Check the value" || len(summary.Groups[0].Files) != 2 {
		t.Fatalf("valid summary = (%+v, %v)", summary, err)
	}
	// The summary is not part of the batch: the same candidates. Batch and
	// finding identities bind the whole response, so they differ.
	if !sameCandidates(batch, plain) || batch.SchemaVersion() != 2 || !CandidateBatchMatchesContext(payload, batch) {
		t.Fatal("a change summary changed the candidate batch")
	}
	encoded, err := EncodeCandidateBatch(batch)
	if err != nil || strings.Contains(string(encoded), "change_summary") || strings.Contains(string(encoded), "Check the value") {
		t.Fatalf("the candidate batch carries the change summary: %s", encoded)
	}
	for name, invalid := range map[string]string{
		"null":           `null`,
		"no groups":      `{"groups":[]}`,
		"extra member":   `{"groups":[{"title":"T","purpose":"P","files":["a.go"]}],"risk":"low"}`,
		"nine groups":    `{"groups":[` + strings.TrimSuffix(strings.Repeat(`{"title":"T","purpose":"P","files":["a.go"]},`, 9), ",") + `]}`,
		"long title":     `{"groups":[{"title":"` + strings.Repeat("t", MaxChangeGroupTitleRunes+1) + `","purpose":"P","files":["a.go"]}]}`,
		"long purpose":   `{"groups":[{"title":"T","purpose":"` + strings.Repeat("p", MaxChangeGroupPurposeRunes+1) + `","files":["a.go"]}]}`,
		"two lines":      `{"groups":[{"title":"T\nU","purpose":"P","files":["a.go"]}]}`,
		"control title":  `{"groups":[{"title":"T\u001b[2J","purpose":"P","files":["a.go"]}]}`,
		"control path":   `{"groups":[{"title":"T","purpose":"P","files":["a\u0007.go"]}]}`,
		"too many files": `{"groups":[{"title":"T","purpose":"P","files":[` + strings.TrimSuffix(strings.Repeat(`"a.go",`, MaxChangeGroupFiles+1), ",") + `]}]}`,
		"number path":    `{"groups":[{"title":"T","purpose":"P","files":[1]}]}`,
		"missing files":  `{"groups":[{"title":"T","purpose":"P"}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			batch, summary, err := parse(invalid)
			if err != nil || !summary.Invalid || len(summary.Groups) != 0 || !sameCandidates(batch, plain) {
				t.Fatalf("invalid summary = (%+v, %v), want it dropped with the candidates kept", summary, err)
			}
		})
	}
	// A broken candidate still refuses the answer, summary or not.
	broken := `{"schema_version":3,"candidates":[{"title":"T"}],"change_summary":{"groups":[{"title":"T","purpose":"P","files":["a.go"]}]}}`
	if _, summary, err := ParseContextCandidateAnswer(v7Response(t, broken), payload, snapshot, packet.EvidenceItems()); err == nil || !summary.IsZero() {
		t.Fatal("a broken candidate was admitted beside its summary")
	}
	// A v2 answer no longer matches a generation context.
	v2 := `{"schema_version":2,"candidates":[` + v7Candidate("source-1", `["source-1"]`, ``) + `]}`
	if _, _, err := ParseContextCandidateAnswer(v7Response(t, v2), payload, snapshot, packet.EvidenceItems()); !errors.Is(err, ErrInvalidCandidateSchemaVersion) {
		t.Fatalf("v2 answer = %v", err)
	}
	if _, err := ParseCandidateBatch(v7Response(t, `{"schema_version":1,"candidates":[],"change_summary":{"groups":[{"title":"T","purpose":"P","files":["a.go"]}]}}`), snapshot, packet.EvidenceItems()); !errors.Is(err, ErrInvalidCandidateDocumentShape) {
		t.Fatalf("v1 document with a change summary = %v", err)
	}
}

func TestSpecialistAnswerHasNoChangeSummary(t *testing.T) {
	_, packet, snapshot := specialistPacketFixture(t, "bug_hunter")
	request, err := packet.ProviderRequest()
	if err != nil {
		t.Fatal(err)
	}
	document := `{"schema_version":3,"candidates":[],"change_summary":{"groups":[{"title":"T","purpose":"P","files":["internal/example.go"]}]}}`
	batch, summary, err := ParseContextCandidateAnswer(v7Response(t, document), request.Payload(), snapshot, packet.EvidenceItems())
	if err != nil || !summary.IsZero() || len(batch.Findings()) != 0 {
		t.Fatalf("specialist answer = (%+v, %v), want the candidates and no summary", summary, err)
	}
}

func TestChangeSummaryValidateAndClone(t *testing.T) {
	summary := ChangeSummary{Groups: []ChangeGroup{{Title: "T", Purpose: "P", Files: []string{"a.go"}}}}
	clone := summary.Clone()
	clone.Groups[0].Files[0] = "b.go"
	if summary.Groups[0].Files[0] != "a.go" || summary.Validate() != nil {
		t.Fatal("clone aliases the summary")
	}
	for name, invalid := range map[string]ChangeSummary{
		"invalid with groups": {Groups: summary.Groups, Invalid: true},
		"blank title":         {Groups: []ChangeGroup{{Title: " ", Purpose: "P", Files: []string{"a.go"}}}},
		"no files":            {Groups: []ChangeGroup{{Title: "T", Purpose: "P"}}},
		"empty path":          {Groups: []ChangeGroup{{Title: "T", Purpose: "P", Files: []string{""}}}},
	} {
		if !errors.Is(invalid.Validate(), ErrInvalidChangeSummary) {
			t.Fatalf("%s validated", name)
		}
	}
}

func TestOnlyTheGenerationContractAsksForAChangeSummary(t *testing.T) {
	if !strings.Contains(candidateOutputInstructions, changeSummaryGenerationSentence) || !strings.Contains(changeSummaryGenerationSentence, "no specialist object") {
		t.Fatal("the generation contract does not ask for a change summary")
	}
	for name, other := range map[string]string{"verification": verificationOutputInstructions, "discussion": discussionOutputInstructions, "investigation": investigationContract} {
		if strings.Contains(other, "change_summary") {
			t.Fatalf("the %s contract asks for a change summary", name)
		}
	}
}
