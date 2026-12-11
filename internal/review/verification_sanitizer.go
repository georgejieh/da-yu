package review

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"

	"github.com/georgejieh/da-yu/internal/provider"
	"github.com/georgejieh/da-yu/internal/secretscan"
)

// VerificationRequestSanitizer creates independent verifier egress authority.
type VerificationRequestSanitizer interface {
	Identity() string
	ExpectedBinaryDigests() ScannerBinaryDigests
	SanitizeVerification(context.Context, provider.Request, string) (SanitizedModelRequest, SanitizedEgressReceipt, error)
}

type FixedVerificationRequestSanitizer struct {
	client   sanitizedScanClient
	identity string
}

// NewFixedVerificationRequestSanitizer returns the verification sanitizer
// that scans through sanitizer. A nil sanitizer refuses every request.
func NewFixedVerificationRequestSanitizer(sanitizer secretscan.Sanitizer) *FixedVerificationRequestSanitizer {
	return newFixedVerificationRequestSanitizer(newHelperScanClient(sanitizer))
}

func newFixedVerificationRequestSanitizer(client sanitizedScanClient) *FixedVerificationRequestSanitizer {
	value := &FixedVerificationRequestSanitizer{client: client}
	value.identity = deriveVerificationRequestSanitizerIdentity(value.ExpectedBinaryDigests())
	return value
}

func (value *FixedVerificationRequestSanitizer) Identity() string {
	if value == nil {
		return ""
	}
	return value.identity
}

func (value *FixedVerificationRequestSanitizer) ExpectedBinaryDigests() ScannerBinaryDigests {
	if value == nil || value.client == nil {
		return ScannerBinaryDigests{}
	}
	return ScannerBinaryDigests{HelperSHA256: value.client.HelperSHA256()}
}

func (value *FixedVerificationRequestSanitizer) SanitizeVerification(ctx context.Context, raw provider.Request, reviewScopeIdentity string) (SanitizedModelRequest, SanitizedEgressReceipt, error) {
	if value == nil || value.client == nil || value.identity != deriveVerificationRequestSanitizerIdentity(value.ExpectedBinaryDigests()) || ctx == nil || ctx.Err() != nil {
		return SanitizedModelRequest{}, SanitizedEgressReceipt{}, sanitizationError(secretscan.FailurePolicy)
	}
	document, err := parseSanitizableRequest(raw, reviewScopeIdentity)
	if err != nil || document.set() != 1 || document.generation != nil {
		return SanitizedModelRequest{}, SanitizedEgressReceipt{}, sanitizationError(secretscan.FailurePolicy)
	}
	if !sanitizableFieldBounds(document) {
		return SanitizedModelRequest{}, SanitizedEgressReceipt{}, sanitizationError(secretscan.FailureResourceLimit)
	}
	derived, failure := scanSanitizedContexts(ctx, value.client, document, value.ExpectedBinaryDigests())
	if failure != secretscan.FailureNone {
		return SanitizedModelRequest{}, SanitizedEgressReceipt{}, sanitizationError(failure)
	}
	sources := make([][]byte, len(document.fields))
	defer clearSanitizerSources(sources)
	for index, field := range document.fields {
		sources[index] = []byte(*field.value)
		if len(derived[index]) > 0 {
			masked, _, ok := sanitizeReceiptField(sources[index], derived[index])
			if !ok {
				return SanitizedModelRequest{}, SanitizedEgressReceipt{}, sanitizationError(secretscan.FailurePolicy)
			}
			clear(sources[index])
			sources[index] = masked
		}
	}
	projection := value.client.Sanitize(ctx, sources)
	if !projection.Complete() {
		return SanitizedModelRequest{}, SanitizedEgressReceipt{}, sanitizationError(projection.Failure())
	}
	return closeSanitizedProjection(raw, reviewScopeIdentity, document, sources, derived, projection, value.ExpectedBinaryDigests())
}

// scanSanitizedContexts scans the contexts of document and returns, for each
// field, the secrets found in its context that overlap it, as matches of the
// field.
func scanSanitizedContexts(ctx context.Context, client sanitizedScanClient, document sanitizedRequestDocument, expected ScannerBinaryDigests) ([][]secretscan.Match, secretscan.FailureClass) {
	derived := make([][]secretscan.Match, len(document.fields))
	if len(document.contexts) == 0 {
		return derived, secretscan.FailureNone
	}
	texts := make([][]byte, len(document.contexts))
	defer clearSanitizerSources(texts)
	for index, scanned := range document.contexts {
		texts[index] = []byte(scanned.text)
	}
	projection := client.Sanitize(ctx, texts)
	if !projection.Complete() {
		return nil, projection.Failure()
	}
	if !validProjectionMetadata(projection.Initial(), expected, len(texts)) {
		return nil, secretscan.FailurePolicy
	}
	for _, match := range projection.Matches() {
		if match.SourceOrdinal < 0 || match.SourceOrdinal >= len(texts) {
			return nil, secretscan.FailurePolicy
		}
		for _, part := range document.contexts[match.SourceOrdinal].parts {
			start := max(match.StartByte, part.start)
			end := min(match.EndByteExclusive, part.start+len(*document.fields[part.field].value))
			if start >= end {
				continue
			}
			found := secretscan.Match{SourceOrdinal: part.field, RuleID: match.RuleID, StartByte: start - part.start, EndByteExclusive: end - part.start}
			found.OccurrenceID = secretscan.OccurrenceID(found)
			derived[part.field] = append(derived[part.field], found)
		}
	}
	for index := range derived {
		slices.SortFunc(derived[index], compareReceiptMatches)
	}
	return derived, secretscan.FailureNone
}

func deriveVerificationRequestSanitizerIdentity(expected ScannerBinaryDigests) string {
	encoded, _ := json.Marshal(struct {
		Contract string `json:"contract"`
		Version  int    `json:"version"`
		Policy   string `json:"policy"`
		Scanner  string `json:"scanner"`
		Profile  string `json:"profile"`
		Helper   string `json:"helper"`
	}{"da-yu/verification-request-sanitizer", 1, SanitizationPolicyIdentity, secretscan.ScannerName, secretscan.BuildProfile, expected.HelperSHA256})
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:])
}
