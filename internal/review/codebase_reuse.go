package review

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"

	"github.com/georgejieh/da-yu/internal/provider"
)

// The reuse key of one run of a codebase review is the SHA-256 of the
// canonical JSON of this contract over what the run would send.
const (
	CodebaseUnitReuseContract = "da-yu/codebase-unit-reuse"
	CodebaseUnitReuseVersion  = 1
)

// ErrNoCodebaseReuseKey identifies a request no reuse key is derived for.
var ErrNoCodebaseReuseKey = errors.New("no codebase reuse key")

// CodebaseReuseBinding is what a reuse key binds besides the finder's
// request: the route the request was authorized for, the identity of the
// routes the checker is chosen from, the runtime policy, which chooses it
// and bounds both requests, whether an unusable answer may be asked for
// again, and the custom checks the checker answers about the unit.
type CodebaseReuseBinding struct {
	GenerationRoute    provider.RouteReference
	VerificationRoutes string
	RuntimePolicy      string
	AnswerRetries      bool
	CustomChecks       []CustomCheckDefinition
}

// codebaseRunBoundFields are the fields of a target generation context that
// differ between two runs of one unit at one commit with the same content:
// the review scope and the snapshot carry the run's ID, the memory scope its
// tenant and repository IDs, and the memory query its time. Every other
// identity of the context (source IDs, evidence digests, the unit and commit)
// is derived from content, except the source selection's (dropBudget).
var codebaseRunBoundFields = []string{"review_scope_identity", "memory_scope_identity", "snapshot_identity"}

// codebaseRunBoundMemoryFields are the run-bound fields of the memory object
// and of each additional_memory object.
var codebaseRunBoundMemoryFields = []string{"retrieval_identity", "query_identity"}

// dropRunBound removes the run-bound fields.
func dropRunBound(document map[string]any) {
	for _, name := range codebaseRunBoundFields {
		delete(document, name)
	}
	additional, _ := document["additional_memory"].([]any)
	for _, value := range append([]any{document["memory"]}, additional...) {
		if memory, ok := value.(map[string]any); ok {
			for _, name := range codebaseRunBoundMemoryFields {
				delete(memory, name)
			}
		}
	}
}

// dropBudget removes the numbers a request's size budget sets, which follow
// the measured token ratio of the route and so change from review to review,
// and the source selection identity, a digest over that budget. The sources
// sent and the counts of those left out stay in the key.
func dropBudget(document map[string]any) {
	delete(document, "source_selection_identity")
	if limits, ok := document["limits"].(map[string]any); ok {
		delete(limits, "max_source_bytes")
	}
	if manifest, ok := document["context_manifest"].(map[string]any); ok {
		if budget, ok := manifest["budget"].(map[string]any); ok {
			delete(budget, "estimated_tokens")
		}
	}
}

// CodebaseUnitReuseKey returns the reuse key of a sanitized target
// candidate generation payload sent under binding. Two payloads share a key
// only when they are equal outside the run-bound fields (dropRunBound) and
// the budget (dropBudget).
func CodebaseUnitReuseKey(payload []byte, binding CodebaseReuseBinding) (string, error) {
	instructions, err := TrustedModelRequestInstructions(payload)
	if err != nil || binding.GenerationRoute.Validate() != nil || binding.VerificationRoutes == "" || binding.RuntimePolicy == "" {
		return "", ErrNoCodebaseReuseKey
	}
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.UseNumber()
	var document map[string]any
	if decoder.Decode(&document) != nil || decoder.Decode(&struct{}{}) != io.EOF || document["task"] != ContextTaskTargetCandidateGeneration.String() {
		return "", ErrNoCodebaseReuseKey
	}
	dropRunBound(document)
	dropBudget(document)
	encoded, err := json.Marshal(document)
	if err != nil {
		return "", ErrNoCodebaseReuseKey
	}
	verification, _, _, err := modelTaskContract(targetVerificationTask)
	if err != nil {
		return "", ErrNoCodebaseReuseKey
	}
	customChecks := ""
	if len(binding.CustomChecks) > 0 {
		if customChecks, err = targetCustomChecksIdentity(binding.CustomChecks); err != nil {
			return "", ErrNoCodebaseReuseKey
		}
	}
	route := binding.GenerationRoute
	preimage, err := json.Marshal(struct {
		Contract                   string   `json:"contract"`
		Version                    int      `json:"version"`
		Instructions               string   `json:"instructions_digest"`
		Request                    string   `json:"request_digest"`
		GenerationRoute            []string `json:"generation_route"`
		VerificationRoutes         string   `json:"verification_routes"`
		VerificationContextVersion int      `json:"verification_context_version"`
		VerificationInstructions   string   `json:"verification_instructions_identity"`
		RuntimePolicy              string   `json:"runtime_policy_identity"`
		AnswerRetries              bool     `json:"answer_retries"`
		CustomChecks               string   `json:"custom_checks_identity,omitempty"`
	}{
		CodebaseUnitReuseContract, CodebaseUnitReuseVersion, digestText(instructions), digestText(string(encoded)),
		[]string{route.Zone().String(), route.ProviderID(), route.AdapterID(), route.ConnectionID(), route.ModelID(), route.ModelVersion()},
		binding.VerificationRoutes, modelVerificationContextVersion, modelInstructionsIdentity(verification), binding.RuntimePolicy, binding.AnswerRetries, customChecks,
	})
	if err != nil {
		return "", ErrNoCodebaseReuseKey
	}
	return digestText(string(preimage)), nil
}

func digestText(value string) string {
	digest := sha256.Sum256([]byte(value))
	return hex.EncodeToString(digest[:])
}
