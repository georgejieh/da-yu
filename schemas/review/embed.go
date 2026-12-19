// Package reviewschema embeds the canonical model output schemas.
package reviewschema

import _ "embed"

//go:embed model-candidate-batch-v3.schema.json
var candidateBatchV3 string

//go:embed model-verification-batch-v3.schema.json
var verificationBatchV3 string

//go:embed model-finding-discussion-v1.schema.json
var findingDiscussionV1 string

//go:embed model-check-authoring-v1.schema.json
var checkAuthoringV1 string

//go:embed model-custom-check-v1.schema.json
var customCheckV1 string

//go:embed model-codebase-summary-v1.schema.json
var codebaseSummaryV1 string

//go:embed model-codebase-answer-v1.schema.json
var codebaseAnswerV1 string

// CandidateBatch returns model-candidate-batch-v3, the output schema of
// generation contexts; VerificationBatch returns model-verification-batch-v3,
// that of verification contexts; FindingDiscussion returns
// model-finding-discussion-v1, that of a verification context that carries a
// discussion; CheckAuthoring returns model-check-authoring-v1, that of a
// verification context whose task is check_authoring; CustomCheck returns
// model-custom-check-v1, that of a verification context whose task is
// custom_checks; CodebaseSummary returns model-codebase-summary-v1, that of
// a generation context whose task is codebase_summary; CodebaseAnswer
// returns model-codebase-answer-v1, that of a generation context whose task
// is codebase_question.
func CandidateBatch() []byte    { return []byte(candidateBatchV3) }
func VerificationBatch() []byte { return []byte(verificationBatchV3) }
func FindingDiscussion() []byte { return []byte(findingDiscussionV1) }
func CheckAuthoring() []byte    { return []byte(checkAuthoringV1) }
func CustomCheck() []byte       { return []byte(customCheckV1) }
func CodebaseSummary() []byte   { return []byte(codebaseSummaryV1) }
func CodebaseAnswer() []byte    { return []byte(codebaseAnswerV1) }
