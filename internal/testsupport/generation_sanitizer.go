package testsupport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"

	"github.com/georgejieh/da-yu/internal/provider"
	"github.com/georgejieh/da-yu/internal/review"
	"github.com/georgejieh/da-yu/internal/secretscan"
)

type CleanGenerationSanitizer struct{}
type CleanVerificationSanitizer struct{}

func NewCleanGenerationSanitizer() CleanGenerationSanitizer     { return CleanGenerationSanitizer{} }
func NewCleanVerificationSanitizer() CleanVerificationSanitizer { return CleanVerificationSanitizer{} }
func (CleanVerificationSanitizer) Identity() string             { return strings.Repeat("9", 64) }
func (CleanVerificationSanitizer) ExpectedBinaryDigests() review.ScannerBinaryDigests {
	return review.ScannerBinaryDigests{HelperSHA256: strings.Repeat("b", 64)}
}
func (value CleanVerificationSanitizer) SanitizeVerification(_ context.Context, raw provider.Request, scopeIdentity string, _ review.SanitizationFiles) (review.SanitizedModelRequest, review.SanitizedEgressReceipt, error) {
	return cleanSanitizedRequest(raw, scopeIdentity, value.ExpectedBinaryDigests())
}
func (CleanGenerationSanitizer) PublicationContentScanner() review.PublicationContentScanner {
	return NewCleanPublicationScanner()
}

// AnswerSecretScanner returns the answer scanner that finds no secret.
func (CleanGenerationSanitizer) AnswerSecretScanner() review.AnswerSecretScanner {
	return CleanAnswerScanner{}
}
func (CleanGenerationSanitizer) Identity() string { return strings.Repeat("8", 64) }
func (CleanGenerationSanitizer) ExpectedBinaryDigests() review.ScannerBinaryDigests {
	return review.ScannerBinaryDigests{HelperSHA256: strings.Repeat("b", 64)}
}
func (value CleanGenerationSanitizer) SanitizeGeneration(_ context.Context, raw provider.Request, scopeIdentity string, _ review.SanitizationFiles) (review.SanitizedModelRequest, review.SanitizedEgressReceipt, error) {
	return cleanSanitizedRequest(raw, scopeIdentity, value.ExpectedBinaryDigests())
}

// CleanAnswerScanner is the answer scanner that finds no secret.
type CleanAnswerScanner struct{}

func (CleanAnswerScanner) FindSecrets(_ context.Context, texts []string) ([]bool, error) {
	return make([]bool, len(texts)), nil
}

// FileCheckingGenerationSanitizer and FileCheckingVerificationSanitizer are
// the clean sanitizers that first refuse a request unless its files hold
// each source it sends at the source's lines, as a request sanitizer needs.
type FileCheckingGenerationSanitizer struct{ CleanGenerationSanitizer }
type FileCheckingVerificationSanitizer struct{ CleanVerificationSanitizer }

func (value FileCheckingGenerationSanitizer) SanitizeGeneration(ctx context.Context, raw provider.Request, scopeIdentity string, files review.SanitizationFiles) (review.SanitizedModelRequest, review.SanitizedEgressReceipt, error) {
	if err := checkSentFiles(ctx, raw, files); err != nil {
		return review.SanitizedModelRequest{}, review.SanitizedEgressReceipt{}, err
	}
	return value.CleanGenerationSanitizer.SanitizeGeneration(ctx, raw, scopeIdentity, files)
}

func (value FileCheckingVerificationSanitizer) SanitizeVerification(ctx context.Context, raw provider.Request, scopeIdentity string, files review.SanitizationFiles) (review.SanitizedModelRequest, review.SanitizedEgressReceipt, error) {
	if err := checkSentFiles(ctx, raw, files); err != nil {
		return review.SanitizedModelRequest{}, review.SanitizedEgressReceipt{}, err
	}
	return value.CleanVerificationSanitizer.SanitizeVerification(ctx, raw, scopeIdentity, files)
}

// checkSentFiles fails unless files holds the text of each source raw sends
// at its lines: the base file for removed_lines, the head file for any other.
// A codebase summary request's signatures, headings, excerpts and entry
// points are held in their head files, the headings and the steering file
// (in review.SummarySteeringPath) after leading space. The custom checks
// request of a change reads no file.
func checkSentFiles(ctx context.Context, raw provider.Request, files review.SanitizationFiles) error {
	type sent struct {
		Stage     string `json:"stage"`
		Path      string `json:"path"`
		Line      int    `json:"line"`
		StartLine int    `json:"start_line"`
		Content   string `json:"content"`
		Text      string `json:"text"`
	}
	type documents struct {
		Headings []sent `json:"headings"`
		Excerpts []sent `json:"excerpts"`
	}
	type steering struct {
		File *sent `json:"file"`
	}
	var wire struct {
		Task        string    `json:"task"`
		Sources     []sent    `json:"sources"`
		Signatures  []sent    `json:"signatures"`
		Documents   documents `json:"documents"`
		EntryPoints []sent    `json:"entry_points"`
		Steering    *steering `json:"steering"`
	}
	if err := json.Unmarshal(raw.Payload(), &wire); err != nil || wire.Task == "custom_checks" {
		return err
	}
	type held struct {
		sent
		side     review.LineSide
		indented bool
	}
	var texts []held
	for _, source := range wire.Sources {
		if wire.Task == "codebase_question" {
			source.Content = source.Text
		}
		side := review.LineSideHead
		if source.Stage == review.ContextStageRemovedLines.String() {
			side = review.LineSideBase
		}
		texts = append(texts, held{source, side, false})
	}
	for _, line := range wire.Signatures {
		texts = append(texts, held{sent{Path: line.Path, StartLine: line.Line, Content: line.Text}, review.LineSideHead, false})
	}
	for _, line := range wire.Documents.Headings {
		texts = append(texts, held{sent{Path: line.Path, StartLine: line.Line, Content: line.Text}, review.LineSideHead, true})
	}
	for _, excerpt := range slices.Concat(wire.Documents.Excerpts, wire.EntryPoints) {
		texts = append(texts, held{sent{Path: excerpt.Path, StartLine: excerpt.StartLine, Content: excerpt.Text}, review.LineSideHead, false})
	}
	if wire.Steering != nil && wire.Steering.File != nil {
		texts = append(texts, held{sent{Path: review.SummarySteeringPath, StartLine: 1, Content: wire.Steering.File.Text}, review.LineSideHead, true})
	}
	for _, text := range texts {
		if files == nil {
			return errors.New("no files to scan the sent sources with")
		}
		content, err := files.File(ctx, text.side, text.Path)
		if err != nil {
			return err
		}
		lines := strings.SplitAfter(string(content), "\n")
		from := ""
		if text.StartLine >= 1 && text.StartLine <= len(lines) {
			from = strings.Join(lines[text.StartLine-1:], "")
		}
		if text.indented {
			from = strings.TrimLeftFunc(from, unicode.IsSpace)
		}
		if text.StartLine < 1 || text.StartLine > len(lines) || !strings.HasPrefix(from, text.Content) {
			return fmt.Errorf("%s does not hold the sent text at line %d", text.Path, text.StartLine)
		}
	}
	return nil
}

func cleanSanitizedRequest(raw provider.Request, scopeIdentity string, expected review.ScannerBinaryDigests) (review.SanitizedModelRequest, review.SanitizedEgressReceipt, error) {
	type item struct {
		Path    string   `json:"path"`
		Symbols []string `json:"symbols"`
		Text    string   `json:"text"`
	}
	type memoryWire struct {
		Items []item `json:"items"`
	}
	type pathText struct {
		Path string `json:"path"`
		Text string `json:"text"`
	}
	var wire struct {
		Task         string `json:"task"`
		Conversation struct {
			EarlierTurns []struct {
				Question string `json:"question"`
				Answer   string `json:"answer"`
			} `json:"earlier_turns"`
			Question string `json:"question"`
		} `json:"conversation"`
		Sources []struct {
			Path         string `json:"path"`
			Content      string `json:"content"`
			RemovedLines []struct {
				Text string `json:"text"`
			} `json:"removed_lines"`
		} `json:"sources"`
		SourceOmissions []struct {
			Path string `json:"path"`
		} `json:"source_omissions"`
		Memory           memoryWire   `json:"memory"`
		AdditionalMemory []memoryWire `json:"additional_memory"`
		StatedIntent     *struct {
			Commits []struct {
				Text string `json:"text"`
			} `json:"commits"`
			ReviewerNote *struct {
				Text string `json:"text"`
			} `json:"reviewer_note"`
			LinkedIssues []struct {
				Title string `json:"title"`
				Text  string `json:"text"`
			} `json:"linked_issues"`
		} `json:"stated_intent"`
		PathInstructions []struct {
			Paths []string `json:"paths"`
			Text  string   `json:"text"`
		} `json:"path_instructions"`
		Learnings *struct {
			Items []struct {
				Text string `json:"text"`
			} `json:"items"`
		} `json:"learnings"`
		CheckRuns *struct {
			Runs []struct {
				Name           string   `json:"name"`
				Reason         string   `json:"reason"`
				Regressions    []string `json:"regressions"`
				NewFailures    []string `json:"new_failures"`
				StoppedRunning []string `json:"stopped_running"`
			} `json:"runs"`
		} `json:"check_runs"`
		TargetCheckRuns *struct {
			Runs []struct {
				Name    string   `json:"name"`
				Failing []string `json:"failing"`
			} `json:"runs"`
		} `json:"target_check_runs"`
		Codebase *struct {
			Overview struct {
				Modules []struct {
					Root string `json:"root"`
				} `json:"modules"`
				Owners []struct {
					Name string `json:"name"`
				} `json:"owners"`
			} `json:"overview"`
			Change struct {
				Files []struct {
					Path string `json:"path"`
				} `json:"files"`
				NewModules []struct {
					Root string `json:"root"`
				} `json:"new_modules"`
				Boundaries []struct {
					Path   string `json:"path"`
					Import string `json:"import"`
				} `json:"boundaries"`
				Features []struct {
					Path string `json:"path"`
					Name string `json:"name"`
				} `json:"features"`
			} `json:"change"`
			Conventions []struct {
				Value string `json:"value"`
				Path  string `json:"path"`
			} `json:"conventions"`
		} `json:"codebase"`
		CodebaseSummary *struct {
			Model    string `json:"model"`
			Sections []struct {
				Statements []string `json:"statements"`
			} `json:"sections"`
		} `json:"codebase_summary"`
		ReviewTarget *struct {
			Module *struct {
				Root   string   `json:"root"`
				Owners []string `json:"owners"`
			} `json:"module"`
			Package string `json:"package"`
			Files   []struct {
				Path string `json:"path"`
			} `json:"files"`
			Features []struct {
				Path string `json:"path"`
				Name string `json:"name"`
			} `json:"features"`
			Breaches []struct {
				Path   string `json:"path"`
				Import string `json:"import"`
			} `json:"breaches"`
		} `json:"review_target"`
		Candidates []struct {
			Title string `json:"title"`
			Claim string `json:"claim"`
			Path  string `json:"path"`
		} `json:"candidates"`
		Discussion *struct {
			Message      string `json:"message"`
			EarlierTurns []struct {
				Message string `json:"message"`
				Answer  string `json:"answer"`
			} `json:"earlier_turns"`
		} `json:"discussion"`
		Finding *struct {
			Title string `json:"title"`
			Claim string `json:"claim"`
			Path  string `json:"path"`
		} `json:"finding"`
		Checks []struct {
			Name string `json:"name"`
			Text string `json:"text"`
		} `json:"checks"`
		Facts *struct {
			Modules []struct {
				Root string `json:"root"`
			} `json:"modules"`
			Owners []struct {
				Name string `json:"name"`
			} `json:"owners"`
			Boundaries []struct {
				Path   string `json:"path"`
				Import string `json:"import"`
			} `json:"boundaries"`
			Areas []struct {
				Path string `json:"path"`
			} `json:"areas"`
			Features []struct {
				Path string `json:"path"`
				Name string `json:"name"`
			} `json:"features"`
			PublicAPI []struct {
				Name string `json:"name"`
				Path string `json:"path"`
			} `json:"public_api"`
			Conventions []struct {
				Value string `json:"value"`
				Path  string `json:"path"`
			} `json:"conventions"`
		} `json:"facts"`
		Signatures []pathText `json:"signatures"`
		Documents  struct {
			Headings []pathText `json:"headings"`
			Excerpts []pathText `json:"excerpts"`
		} `json:"documents"`
		EntryPoints []pathText `json:"entry_points"`
		Summaries   []struct {
			Sections []struct {
				Statements []struct {
					Text  string `json:"text"`
					Cites []struct {
						Path string `json:"path"`
					} `json:"cites"`
				} `json:"statements"`
			} `json:"sections"`
		} `json:"summaries"`
		Steering *struct {
			File *struct {
				Text string `json:"text"`
			} `json:"file"`
			Note *struct {
				Text string `json:"text"`
			} `json:"note"`
		} `json:"steering"`
	}
	if err := json.Unmarshal(raw.Payload(), &wire); err != nil {
		return review.SanitizedModelRequest{}, review.SanitizedEgressReceipt{}, err
	}
	fields := make([]review.SanitizedField, 0)
	appendField := func(role review.FieldRole, text string) {
		fields = append(fields, review.SanitizedField{Role: role, Ordinal: len(fields), ScannedByteCount: len(text), Matches: []secretscan.Match{}})
	}
	appendMemory := func(memoryValue memoryWire) {
		for _, item := range memoryValue.Items {
			appendField(review.FieldRoleMemoryPath, item.Path)
			for _, symbol := range item.Symbols {
				appendField(review.FieldRoleMemorySymbol, symbol)
			}
			appendField(review.FieldRoleMemoryText, item.Text)
		}
	}
	// A codebase question sends its conversation first and its sources,
	// whose text is in text, last.
	var questionSources []pathText
	if wire.Task == "codebase_question" {
		var question struct {
			Sources []pathText `json:"sources"`
		}
		if err := json.Unmarshal(raw.Payload(), &question); err != nil {
			return review.SanitizedModelRequest{}, review.SanitizedEgressReceipt{}, err
		}
		questionSources, wire.Sources = question.Sources, nil
		for _, turn := range wire.Conversation.EarlierTurns {
			appendField(review.FieldRoleDiscussionText, turn.Question)
			appendField(review.FieldRoleDiscussionText, turn.Answer)
		}
		appendField(review.FieldRoleDiscussionText, wire.Conversation.Question)
	}
	for _, source := range wire.Sources {
		appendField(review.FieldRoleSourcePath, source.Path)
		appendField(review.FieldRoleSourceContent, source.Content)
		for _, block := range source.RemovedLines {
			appendField(review.FieldRoleSourceContent, block.Text)
		}
	}
	for _, omission := range wire.SourceOmissions {
		appendField(review.FieldRoleSourceOmissionPath, omission.Path)
	}
	appendMemory(wire.Memory)
	for _, memoryValue := range wire.AdditionalMemory {
		appendMemory(memoryValue)
	}
	if wire.StatedIntent != nil {
		for _, commit := range wire.StatedIntent.Commits {
			if commit.Text != "" {
				appendField(review.FieldRoleStatedIntentText, commit.Text)
			}
		}
		if note := wire.StatedIntent.ReviewerNote; note != nil && note.Text != "" {
			appendField(review.FieldRoleStatedIntentText, note.Text)
		}
		for _, issue := range wire.StatedIntent.LinkedIssues {
			if issue.Title != "" {
				appendField(review.FieldRoleStatedIntentText, issue.Title)
			}
			if issue.Text != "" {
				appendField(review.FieldRoleStatedIntentText, issue.Text)
			}
		}
	}
	for _, instruction := range wire.PathInstructions {
		for _, glob := range instruction.Paths {
			appendField(review.FieldRolePathInstructionText, glob)
		}
		appendField(review.FieldRolePathInstructionText, instruction.Text)
	}
	if wire.Learnings != nil {
		for _, item := range wire.Learnings.Items {
			appendField(review.FieldRoleLearningText, item.Text)
		}
	}
	if wire.CheckRuns != nil {
		for _, run := range wire.CheckRuns.Runs {
			appendField(review.FieldRoleCheckRunText, run.Name)
			if run.Reason != "" {
				appendField(review.FieldRoleCheckRunText, run.Reason)
			}
			for _, id := range slices.Concat(run.Regressions, run.NewFailures, run.StoppedRunning) {
				appendField(review.FieldRoleCheckRunText, id)
			}
		}
	}
	if wire.TargetCheckRuns != nil {
		for _, run := range wire.TargetCheckRuns.Runs {
			for _, text := range append([]string{run.Name}, run.Failing...) {
				appendField(review.FieldRoleCheckRunText, text)
			}
		}
	}
	if codebase := wire.Codebase; codebase != nil {
		for _, module := range codebase.Overview.Modules {
			appendField(review.FieldRoleCodebaseText, module.Root)
		}
		for _, owner := range codebase.Overview.Owners {
			appendField(review.FieldRoleCodebaseText, owner.Name)
		}
		for _, file := range codebase.Change.Files {
			appendField(review.FieldRoleCodebaseText, file.Path)
		}
		for _, module := range codebase.Change.NewModules {
			appendField(review.FieldRoleCodebaseText, module.Root)
		}
		for _, boundary := range codebase.Change.Boundaries {
			appendField(review.FieldRoleCodebaseText, boundary.Path)
			appendField(review.FieldRoleCodebaseText, boundary.Import)
		}
		for _, feature := range codebase.Change.Features {
			appendField(review.FieldRoleCodebaseText, feature.Path)
			if feature.Name != "" {
				appendField(review.FieldRoleCodebaseText, feature.Name)
			}
		}
		for _, convention := range codebase.Conventions {
			appendField(review.FieldRoleCodebaseText, convention.Value)
			if convention.Path != "" {
				appendField(review.FieldRoleCodebaseText, convention.Path)
			}
		}
	}
	if target := wire.ReviewTarget; target != nil {
		if target.Module != nil {
			appendField(review.FieldRoleCodebaseText, target.Module.Root)
			for _, owner := range target.Module.Owners {
				appendField(review.FieldRoleCodebaseText, owner)
			}
		}
		if target.Package != "" {
			appendField(review.FieldRoleCodebaseText, target.Package)
		}
		for _, file := range target.Files {
			appendField(review.FieldRoleCodebaseText, file.Path)
		}
		for _, feature := range target.Features {
			appendField(review.FieldRoleCodebaseText, feature.Path)
			if feature.Name != "" {
				appendField(review.FieldRoleCodebaseText, feature.Name)
			}
		}
		for _, breach := range target.Breaches {
			appendField(review.FieldRoleCodebaseText, breach.Path)
			appendField(review.FieldRoleCodebaseText, breach.Import)
		}
	}
	if summary := wire.CodebaseSummary; summary != nil {
		appendField(review.FieldRoleCodebaseSummaryText, summary.Model)
		for _, section := range summary.Sections {
			for _, statement := range section.Statements {
				appendField(review.FieldRoleCodebaseSummaryText, statement)
			}
		}
	}
	for _, candidate := range wire.Candidates {
		appendField(review.FieldRoleCandidateTitle, candidate.Title)
		appendField(review.FieldRoleCandidateClaim, candidate.Claim)
		appendField(review.FieldRoleCandidatePath, candidate.Path)
	}
	if wire.Discussion != nil {
		appendField(review.FieldRoleDiscussionText, wire.Discussion.Message)
		for _, turn := range wire.Discussion.EarlierTurns {
			appendField(review.FieldRoleDiscussionText, turn.Message)
			appendField(review.FieldRoleDiscussionText, turn.Answer)
		}
	}
	if wire.Finding != nil {
		appendField(review.FieldRoleCandidateTitle, wire.Finding.Title)
		appendField(review.FieldRoleCandidateClaim, wire.Finding.Claim)
		appendField(review.FieldRoleCandidatePath, wire.Finding.Path)
	}
	for _, check := range wire.Checks {
		appendField(review.FieldRoleCustomCheckText, check.Name)
		appendField(review.FieldRoleCustomCheckText, check.Text)
	}
	if facts := wire.Facts; facts != nil {
		for _, module := range facts.Modules {
			appendField(review.FieldRoleCodebaseText, module.Root)
		}
		for _, owner := range facts.Owners {
			appendField(review.FieldRoleCodebaseText, owner.Name)
		}
		for _, boundary := range facts.Boundaries {
			if boundary.Path != "" {
				appendField(review.FieldRoleCodebaseText, boundary.Path)
				appendField(review.FieldRoleCodebaseText, boundary.Import)
			}
		}
		for _, area := range facts.Areas {
			appendField(review.FieldRoleCodebaseText, area.Path)
		}
		for _, feature := range facts.Features {
			appendField(review.FieldRoleCodebaseText, feature.Path)
			if feature.Name != "" {
				appendField(review.FieldRoleCodebaseText, feature.Name)
			}
		}
		for _, symbol := range facts.PublicAPI {
			appendField(review.FieldRoleCodebaseText, symbol.Name)
			appendField(review.FieldRoleCodebaseText, symbol.Path)
		}
		for _, convention := range facts.Conventions {
			appendField(review.FieldRoleCodebaseText, convention.Value)
			if convention.Path != "" {
				appendField(review.FieldRoleCodebaseText, convention.Path)
			}
		}
	}
	for _, line := range slices.Concat(wire.Signatures, wire.Documents.Headings, wire.Documents.Excerpts, wire.EntryPoints) {
		appendField(review.FieldRoleSourcePath, line.Path)
		appendField(review.FieldRoleSourceContent, line.Text)
	}
	for _, summary := range wire.Summaries {
		for _, section := range summary.Sections {
			for _, statement := range section.Statements {
				appendField(review.FieldRoleCodebaseSummaryText, statement.Text)
				for _, cite := range statement.Cites {
					if cite.Path != "" {
						appendField(review.FieldRoleSourcePath, cite.Path)
					}
				}
			}
		}
	}
	if steering := wire.Steering; steering != nil {
		if steering.File != nil {
			appendField(review.FieldRoleSourceContent, steering.File.Text)
		}
		if steering.Note != nil {
			appendField(review.FieldRoleStatedIntentText, steering.Note.Text)
		}
	}
	for _, source := range questionSources {
		appendField(review.FieldRoleSourcePath, source.Path)
		appendField(review.FieldRoleSourceContent, source.Text)
	}
	inner, err := provider.NewRequest(raw.Capability(), raw.MediaType(), raw.Payload())
	if err != nil {
		return review.SanitizedModelRequest{}, review.SanitizedEgressReceipt{}, err
	}
	request, err := review.NewSanitizedModelRequest(scopeIdentity, raw, inner)
	if err != nil {
		return review.SanitizedModelRequest{}, review.SanitizedEgressReceipt{}, err
	}
	total := 0
	for _, field := range fields {
		total += field.ScannedByteCount
	}
	receipt, err := review.NewSanitizedEgressReceipt(review.SanitizedEgressReceiptInput{
		ReviewScopeIdentity: scopeIdentity, RawRequestIdentity: raw.Identity(), SanitizedRequestIdentity: request.SanitizedRequestIdentity(),
		Scanner: review.ScannerProfile{WorkerProtocol: 1, Scanner: secretscan.ScannerName, ScannerVersion: secretscan.ScannerVersion, ScannerCommit: secretscan.ScannerCommit, RulesetIdentity: secretscan.RulesetIdentity, RulesetRuleCount: secretscan.RulesetRuleCount, BuildProfile: secretscan.BuildProfile, HelperSHA256: expected.HelperSHA256},
		Initial: review.ScanCompletion{Complete: true, FieldCount: len(fields), ScannedByteCount: total}, Residual: review.ScanCompletion{Complete: true, FieldCount: len(fields), ScannedByteCount: total}, Fields: fields,
	})
	return request, receipt, err
}
