package target

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"

	"github.com/georgejieh/da-yu/artifact"
	"github.com/georgejieh/da-yu/internal/evidence"
)

const (
	resultContract = "da-yu/review-target-result"
	maxResultBytes = 64 << 10
)

var ErrInvalidResult = errors.New("invalid review target result")

// File is one bound range of a unit: its path, the identity and digest of
// the head file, the range and part, and the identity and size of the
// slice binding. It holds no text.
type File struct {
	Path               string
	FileIdentity       string
	FileDigest         string
	StartLine, EndLine int
	Part, Parts        int
	BindingIdentity    string
	Bytes              int
}

// Result is what a target task bound: the repository, the head commit and
// its snapshot, the unit and every range of it.
type Result struct {
	UnitArtifactIdentity string
	SnapshotArtifact     string
	SnapshotIdentity     string
	ManifestIdentity     string
	Repository           evidence.RepositoryIdentity
	Head                 evidence.RevisionIdentity
	UnitID               string
	Files                []File
}

type resultWire struct {
	Contract            string                     `json:"contract"`
	SchemaVersion       int                        `json:"schema_version"`
	UnitArtifact        string                     `json:"unit_artifact_identity"`
	SnapshotArtifact    string                     `json:"head_snapshot_artifact_identity"`
	SnapshotIdentity    string                     `json:"head_snapshot_identity"`
	ManifestIdentity    string                     `json:"head_manifest_identity"`
	RepositoryAuthority string                     `json:"repository_authority"`
	RepositoryNamespace []string                   `json:"repository_namespace"`
	RepositoryName      string                     `json:"repository_name"`
	HeadAlgorithm       evidence.RevisionAlgorithm `json:"head_revision_algorithm"`
	HeadDigest          string                     `json:"head_revision_digest"`
	UnitID              string                     `json:"unit_id"`
	Files               []fileWire                 `json:"files"`
}

type fileWire struct {
	Path            string `json:"path"`
	FileIdentity    string `json:"file_identity"`
	FileDigest      string `json:"file_digest"`
	StartLine       int    `json:"start_line"`
	EndLine         int    `json:"end_line"`
	Part            int    `json:"part"`
	Parts           int    `json:"parts"`
	BindingIdentity string `json:"binding_identity"`
	Bytes           int    `json:"bytes"`
}

// ranges returns the unit ranges of the result.
func (r Result) ranges() []Range {
	out := make([]Range, 0, len(r.Files))
	for _, file := range r.Files {
		out = append(out, Range{Path: file.Path, StartLine: file.StartLine, EndLine: file.EndLine, Part: file.Part, Parts: file.Parts})
	}
	return out
}

// Bytes is the total size of the bound ranges.
func (r Result) Bytes() int {
	total := 0
	for _, file := range r.Files {
		total += file.Bytes
	}
	return total
}

func (r Result) valid() bool {
	if !validDigest(r.UnitArtifactIdentity) || !validDigest(r.SnapshotArtifact) || !validDigest(r.SnapshotIdentity) || !validDigest(r.ManifestIdentity) || r.Repository.Identity() == "" {
		return false
	}
	if _, err := NewUnit(r.Head, r.UnitID, r.ranges()); err != nil {
		return false
	}
	total := 0
	for _, file := range r.Files {
		if !validDigest(file.FileIdentity) || !validDigest(file.FileDigest) || !validDigest(file.BindingIdentity) || file.Bytes <= 0 {
			return false
		}
		total += file.Bytes
	}
	return total <= MaxUnitBytes
}

func encodeResult(r Result) ([]byte, error) {
	if !r.valid() {
		return nil, ErrInvalidResult
	}
	wire := resultWire{Contract: resultContract, SchemaVersion: 1, UnitArtifact: r.UnitArtifactIdentity, SnapshotArtifact: r.SnapshotArtifact, SnapshotIdentity: r.SnapshotIdentity,
		ManifestIdentity: r.ManifestIdentity, RepositoryAuthority: r.Repository.Authority(), RepositoryNamespace: r.Repository.Namespace(), RepositoryName: r.Repository.Name(),
		HeadAlgorithm: r.Head.Algorithm(), HeadDigest: r.Head.Digest(), UnitID: r.UnitID, Files: []fileWire{}}
	for _, file := range r.Files {
		wire.Files = append(wire.Files, fileWire(file))
	}
	encoded, err := json.Marshal(wire)
	if err != nil || len(encoded) > maxResultBytes {
		return nil, ErrInvalidResult
	}
	return encoded, nil
}

// ParseResultArtifact reads the output of a target task: a deterministic
// evidence artifact in the canonical encoding of da-yu/review-target-result
// version 1, whose provenance names its unit spec and head snapshot.
func ParseResultArtifact(value artifact.Artifact) (Result, error) {
	if value.Validate() != nil || value.Kind() != artifact.KindDeterministicEvidence || value.Origin() != artifact.OriginDeterministicTool || len(value.Payload()) > maxResultBytes {
		return Result{}, ErrInvalidResult
	}
	decoder := json.NewDecoder(bytes.NewReader(value.Payload()))
	decoder.DisallowUnknownFields()
	var wire resultWire
	if err := decoder.Decode(&wire); err != nil || wire.Contract != resultContract || wire.SchemaVersion != 1 {
		return Result{}, ErrInvalidResult
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return Result{}, ErrInvalidResult
	}
	repository, err := evidence.NewRepositoryIdentity(wire.RepositoryAuthority, wire.RepositoryNamespace, wire.RepositoryName)
	if err != nil {
		return Result{}, ErrInvalidResult
	}
	head, err := evidence.NewRevisionIdentity(evidence.RevisionKindGitCommit, wire.HeadAlgorithm, wire.HeadDigest)
	if err != nil {
		return Result{}, ErrInvalidResult
	}
	result := Result{UnitArtifactIdentity: wire.UnitArtifact, SnapshotArtifact: wire.SnapshotArtifact, SnapshotIdentity: wire.SnapshotIdentity, ManifestIdentity: wire.ManifestIdentity,
		Repository: repository, Head: head, UnitID: wire.UnitID}
	for _, file := range wire.Files {
		result.Files = append(result.Files, File(file))
	}
	encoded, err := encodeResult(result)
	if err != nil || !bytes.Equal(encoded, value.Payload()) || !provenanceHas(value.Provenance(), result.UnitArtifactIdentity) || !provenanceHas(value.Provenance(), result.SnapshotArtifact) {
		return Result{}, ErrInvalidResult
	}
	return result, nil
}

func provenanceHas(provenance []string, identity string) bool {
	for _, value := range provenance {
		if value == identity {
			return true
		}
	}
	return false
}

func validDigest(value string) bool {
	if len(value) != 64 {
		return false
	}
	for _, c := range value {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}
