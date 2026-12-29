package review

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/georgejieh/da-yu/internal/provider"
	"github.com/georgejieh/da-yu/internal/secretscan"
)

// maxCodebasePayloadBytes bounds the payload of a codebase summary or
// question request.
const maxCodebasePayloadBytes = 2 << 20

// ErrInvalidCodebaseRequest identifies a codebase summary or question
// request that cannot be built or bound.
var ErrInvalidCodebaseRequest = errors.New("invalid codebase request")

// CodebaseSecretError is a codebase request in whose Kinds of input the
// secret scan found a secret; it is never sent.
type CodebaseSecretError struct{ Kinds []string }

func (e CodebaseSecretError) Error() string {
	return "a secret was found in the codebase request's " + strings.Join(e.Kinds, ", ") + "; nothing was sent"
}

// codebaseRequestWire is the wire of a codebase summary or question request.
type codebaseRequestWire interface {
	codebaseSummaryWire | codebaseQuestionWire
	// valid reports a wire of its task whose every value is within bounds
	// and which is bound to the review scope.
	valid(reviewScopeIdentity string) bool
	// inputKinds are the kinds of input of the fields the secret scan reads,
	// in its order.
	inputKinds() []string
}

// codebaseRequest is one codebase request with the wire W, bound to a
// review scope.
type codebaseRequest[W codebaseRequestWire] struct {
	identity, reviewScopeIdentity, payload string
}

// newCodebaseRequest binds wire to the scope it names, and fails when wire
// is not valid.
func newCodebaseRequest[W codebaseRequestWire](reviewScopeIdentity string, wire W) (codebaseRequest[W], error) {
	payload, err := json.Marshal(wire)
	if err != nil || len(payload) > maxCodebasePayloadBytes {
		return codebaseRequest[W]{}, ErrInvalidCodebaseRequest
	}
	digest := sha256.Sum256(payload)
	request := codebaseRequest[W]{identity: hex.EncodeToString(digest[:]), reviewScopeIdentity: reviewScopeIdentity, payload: string(payload)}
	if err := request.Validate(); err != nil {
		return codebaseRequest[W]{}, err
	}
	return request, nil
}

// Identity is the SHA-256 digest of the request payload.
func (r codebaseRequest[W]) Identity() string { return r.identity }

// ReviewScopeIdentity is the identity of the scope the request is bound to.
func (r codebaseRequest[W]) ReviewScopeIdentity() string { return r.reviewScopeIdentity }

func (r codebaseRequest[W]) Payload() []byte {
	if r.payload == "" {
		return nil
	}
	return []byte(r.payload)
}

// ProviderRequest returns the request as it is sanitized and sent.
func (r codebaseRequest[W]) ProviderRequest() (provider.Request, error) {
	if err := r.Validate(); err != nil {
		return provider.Request{}, err
	}
	request, err := provider.NewRequest(provider.CapabilityReviewV1, "application/json", []byte(r.payload))
	if err != nil || ValidateCandidateModelRequest(request, r.reviewScopeIdentity) != nil {
		return provider.Request{}, ErrInvalidCodebaseRequest
	}
	return request, nil
}

// Validate checks the payload's identity, contract and structure.
func (r codebaseRequest[W]) Validate() error {
	_, err := r.wire()
	return err
}

func (r codebaseRequest[W]) wire() (W, error) {
	var none W
	digest := sha256.Sum256([]byte(r.payload))
	if !validCandidateDigest(r.identity) || hex.EncodeToString(digest[:]) != r.identity {
		return none, ErrInvalidCodebaseRequest
	}
	wire, err := decodeCodebaseRequestWire[W]([]byte(r.payload))
	if err != nil || !wire.valid(r.reviewScopeIdentity) {
		return none, ErrInvalidCodebaseRequest
	}
	return wire, nil
}

// SecretFieldKinds names, in request order and once each, the kinds of
// input of the fields in which receipt, the receipt of this request's scan,
// records a secret. It is empty when the scan found none.
func (r codebaseRequest[W]) SecretFieldKinds(receipt SanitizedEgressReceipt) []string {
	wire, err := r.wire()
	if err != nil {
		return nil
	}
	kinds := wire.inputKinds()
	var found []string
	for _, field := range receipt.Fields() {
		if len(field.Matches) > 0 && field.Ordinal >= 0 && field.Ordinal < len(kinds) && !slices.Contains(found, kinds[field.Ordinal]) {
			found = append(found, kinds[field.Ordinal])
		}
	}
	return found
}

func (r codebaseRequest[W]) String() string   { return "codebase request" }
func (r codebaseRequest[W]) GoString() string { return "review.codebaseRequest{<redacted>}" }
func (r codebaseRequest[W]) Format(state fmt.State, verb rune) {
	writeRedactedReviewFormat(state, verb, r.String(), r.GoString())
}

// contextPacketTask is the task a generation context payload names, or ""
// for any other payload.
func contextPacketTask(payload []byte) string {
	var header struct {
		Contract string `json:"contract"`
		Task     string `json:"task"`
	}
	if json.Unmarshal(payload, &header) != nil || header.Contract != "da-yu/review-context-packet" {
		return ""
	}
	return header.Task
}

// decodeCodebaseRequestWire decodes one canonical document without unknown
// fields within the payload bound.
func decodeCodebaseRequestWire[W codebaseRequestWire](payload []byte) (W, error) {
	var wire, none W
	if len(payload) > maxCodebasePayloadBytes {
		return none, ErrInvalidCodebaseRequest
	}
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&wire); err != nil {
		return none, ErrInvalidCodebaseRequest
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return none, ErrInvalidCodebaseRequest
	}
	if canonical, err := json.Marshal(wire); err != nil || !bytes.Equal(canonical, payload) {
		return none, ErrInvalidCodebaseRequest
	}
	return wire, nil
}

// AnswerSecretScanner reports which of texts, model text about to be
// returned, hold a secret the secret scanner detects.
type AnswerSecretScanner interface {
	FindSecrets(ctx context.Context, texts []string) ([]bool, error)
}

type fixedAnswerSecretScanner struct{ client sanitizedScanClient }

// NewAnswerSecretScanner returns the answer scanner that scans through
// sanitizer. A nil sanitizer refuses every scan.
func NewAnswerSecretScanner(sanitizer secretscan.Sanitizer) AnswerSecretScanner {
	return fixedAnswerSecretScanner{client: newHelperScanClient(sanitizer)}
}

// AnswerSecretScanner returns the answer scanner that scans through the
// same scan helper as the sanitizer.
func (value *FixedGenerationRequestSanitizer) AnswerSecretScanner() AnswerSecretScanner {
	if value == nil {
		return fixedAnswerSecretScanner{}
	}
	return fixedAnswerSecretScanner{client: value.client}
}

func (s fixedAnswerSecretScanner) FindSecrets(ctx context.Context, texts []string) ([]bool, error) {
	if s.client == nil || ctx == nil || ctx.Err() != nil {
		return nil, sanitizationError(secretscan.FailurePolicy)
	}
	found := make([]bool, len(texts))
	if len(texts) == 0 {
		return found, nil
	}
	sources := make([][]byte, len(texts))
	for i, text := range texts {
		sources[i] = []byte(text)
	}
	projection := s.client.Sanitize(ctx, sources)
	if !projection.Complete() {
		return nil, sanitizationError(projection.Failure())
	}
	for _, match := range projection.Matches() {
		if match.SourceOrdinal < 0 || match.SourceOrdinal >= len(found) {
			return nil, sanitizationError(secretscan.FailurePolicy)
		}
		found[match.SourceOrdinal] = true
	}
	return found, nil
}

// findAnswerSecrets reports which of texts hold a secret. It fails when
// there is no scanner or the scan does not complete.
func findAnswerSecrets(ctx context.Context, scanner AnswerSecretScanner, texts []string) ([]bool, error) {
	if scanner == nil {
		return nil, sanitizationError(secretscan.FailurePolicy)
	}
	found, err := scanner.FindSecrets(ctx, texts)
	if err == nil && len(found) != len(texts) {
		err = sanitizationError(secretscan.FailurePolicy)
	}
	return found, err
}

// withoutSecrets returns the statements found does not mark.
func withoutSecrets[S any](statements []S, found []bool) []S {
	kept := []S{}
	for i, statement := range statements {
		if !found[i] {
			kept = append(kept, statement)
		}
	}
	return kept
}
