package review

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"unicode/utf8"

	"github.com/georgejieh/da-yu/internal/provider"
	"github.com/georgejieh/da-yu/internal/secretscan"
)

// VerificationRequestSanitizer creates independent verifier egress authority.
// SanitizeVerification reads, from its SanitizationFiles, the files whose
// text the request sends, and refuses the request when one cannot be read.
type VerificationRequestSanitizer interface {
	Identity() string
	ExpectedBinaryDigests() ScannerBinaryDigests
	SanitizeVerification(context.Context, provider.Request, string, SanitizationFiles) (SanitizedModelRequest, SanitizedEgressReceipt, error)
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

func (value *FixedVerificationRequestSanitizer) SanitizeVerification(ctx context.Context, raw provider.Request, reviewScopeIdentity string, files SanitizationFiles) (SanitizedModelRequest, SanitizedEgressReceipt, error) {
	if value == nil || value.client == nil || value.identity != deriveVerificationRequestSanitizerIdentity(value.ExpectedBinaryDigests()) || ctx == nil || ctx.Err() != nil {
		return SanitizedModelRequest{}, SanitizedEgressReceipt{}, sanitizationError(secretscan.FailurePolicy)
	}
	document, err := parseSanitizableRequest(raw, reviewScopeIdentity)
	if err != nil || document.set() != 1 || document.generation != nil || document.summary != nil || document.question != nil {
		return SanitizedModelRequest{}, SanitizedEgressReceipt{}, sanitizationError(secretscan.FailurePolicy)
	}
	if !sanitizableFieldBounds(document) {
		return SanitizedModelRequest{}, SanitizedEgressReceipt{}, sanitizationError(secretscan.FailureResourceLimit)
	}
	sources, derived, failure := contextMaskedSources(ctx, value.client, document, files, value.ExpectedBinaryDigests())
	if failure != secretscan.FailureNone {
		return SanitizedModelRequest{}, SanitizedEgressReceipt{}, sanitizationError(failure)
	}
	defer clearSanitizerSources(sources)
	projection := value.client.Sanitize(ctx, sources)
	if !projection.Complete() {
		return SanitizedModelRequest{}, SanitizedEgressReceipt{}, sanitizationError(projection.Failure())
	}
	return closeSanitizedProjection(raw, reviewScopeIdentity, document, sources, derived, projection, value.ExpectedBinaryDigests())
}

// contextMaskedSources returns each field of document as the scan reads it,
// with the secrets found in its contexts that overlap it masked first, and
// those secrets. The contexts are the files around the sources, read from
// files, and a custom checks request's rebuilt bases; they are cleared once
// scanned.
func contextMaskedSources(ctx context.Context, client sanitizedScanClient, document sanitizedRequestDocument, files SanitizationFiles, expected ScannerBinaryDigests) ([][]byte, [][]secretscan.Match, secretscan.FailureClass) {
	read, failure := addFileContexts(ctx, &document, files)
	defer func() {
		for _, scanned := range document.contexts {
			clear(scanned.text)
		}
		clearSanitizerSources(read)
	}()
	if failure != secretscan.FailureNone {
		return nil, nil, failure
	}
	derived, failure := scanSanitizedContexts(ctx, client, document, expected)
	if failure != secretscan.FailureNone {
		return nil, nil, failure
	}
	sources := make([][]byte, len(document.fields))
	for index, field := range document.fields {
		sources[index] = []byte(*field.value)
		if len(derived[index]) > 0 {
			masked, _, ok := sanitizeReceiptField(sources[index], derived[index])
			if !ok {
				clearSanitizerSources(sources)
				return nil, nil, secretscan.FailurePolicy
			}
			clear(sources[index])
			sources[index] = masked
		}
	}
	return sources, derived, secretscan.FailureNone
}

// scanSanitizedContexts scans the contexts of document, in as many scans as
// the scan bounds need, and returns, for each field, the secrets found in its
// contexts that overlap it, as matches of the field. A scan of several
// contexts that finds more secrets than one scan may report is repeated for
// each of them alone.
func scanSanitizedContexts(ctx context.Context, client sanitizedScanClient, document sanitizedRequestDocument, expected ScannerBinaryDigests) ([][]secretscan.Match, secretscan.FailureClass) {
	derived := make([][]secretscan.Match, len(document.fields))
	for first := 0; first < len(document.contexts); {
		last, total := first, 0
		for last < len(document.contexts) && last-first < maximumSanitizedFields && total <= maximumSanitizedAggregateBytes-len(document.contexts[last].text) {
			total += len(document.contexts[last].text)
			last++
		}
		last = max(last, first+1)
		batch := document.contexts[first:last]
		failure := scanSanitizedContextBatch(ctx, client, batch, document.fields, expected, derived)
		if failure == secretscan.FailureResourceLimit && len(batch) > 1 {
			failure = secretscan.FailureNone
			for index := 0; index < len(batch) && failure == secretscan.FailureNone; index++ {
				failure = scanSanitizedContextBatch(ctx, client, batch[index:index+1], document.fields, expected, derived)
			}
		}
		if failure != secretscan.FailureNone {
			return nil, failure
		}
		first = last
	}
	for index := range derived {
		slices.SortFunc(derived[index], compareReceiptMatches)
	}
	return derived, secretscan.FailureNone
}

// scanSanitizedContextBatch scans contexts in one scan and adds each secret
// found that overlaps a part to derived, as a match of the part's field. A
// match that begins or ends inside a character of the field, which a window
// edge can split, covers the whole character.
func scanSanitizedContextBatch(ctx context.Context, client sanitizedScanClient, contexts []sanitizedContext, fields []sanitizedFieldReference, expected ScannerBinaryDigests, derived [][]secretscan.Match) secretscan.FailureClass {
	texts := make([][]byte, len(contexts))
	for index, scanned := range contexts {
		texts[index] = scanned.text
	}
	projection := client.Sanitize(ctx, texts)
	if !projection.Complete() {
		return projection.Failure()
	}
	if !validProjectionMetadata(projection.Initial(), expected, len(texts)) {
		return secretscan.FailurePolicy
	}
	for _, match := range projection.Matches() {
		if match.SourceOrdinal < 0 || match.SourceOrdinal >= len(texts) {
			return secretscan.FailurePolicy
		}
		for _, part := range contexts[match.SourceOrdinal].parts {
			field := *fields[part.field].value
			start, end := max(match.StartByte-part.start, 0), min(match.EndByteExclusive-part.start, len(field))
			if start >= end {
				continue
			}
			for start > 0 && !utf8.RuneStart(field[start]) {
				start--
			}
			for end < len(field) && !utf8.RuneStart(field[end]) {
				end++
			}
			found := secretscan.Match{SourceOrdinal: part.field, RuleID: match.RuleID, StartByte: start, EndByteExclusive: end}
			found.OccurrenceID = secretscan.OccurrenceID(found)
			derived[part.field] = append(derived[part.field], found)
		}
	}
	return secretscan.FailureNone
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
