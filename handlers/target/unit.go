// Package target binds the unit of a codebase review: the host-issued
// ranges of one head commit that one generation request reviews as
// existing code. The unit spec names paths and lines only; every byte of
// text a model sees is read from the acquired head snapshot.
package target

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"time"

	"github.com/georgejieh/da-yu/artifact"
	"github.com/georgejieh/da-yu/audit"
	"github.com/georgejieh/da-yu/internal/evidence"
	"github.com/georgejieh/da-yu/internal/review"
)

// MaxUnitBytes bounds the text of one unit, whatever the routes' budget.
const MaxUnitBytes = 64 << 10

const maxUnitSpecBytes = 64 << 10

var (
	ErrInvalidUnit = errors.New("invalid review target unit")
	// ErrLineTooLong is returned by SplitRanges for a line longer than one
	// part may be.
	ErrLineTooLong = errors.New("a line is longer than one part of a review target may be")
)

// Range is one reviewed range of a file: the Part-th of the Parts the file
// is split into.
type Range struct {
	Path               string
	StartLine, EndLine int
	Part, Parts        int
}

// Unit is the spec of one unit: the head commit, the unit's ID and its
// ranges in order of path and line.
type Unit struct {
	head   evidence.RevisionIdentity
	id     string
	ranges []Range
}

// NewUnit checks a unit: a git commit head, an ID of u and a number without
// a leading zero, and 1 to review.MaxReviewTargetFiles ranges in order of
// path and line without overlaps. Parts of one file share their Parts and
// are numbered in line order; the unit need not hold them all.
func NewUnit(head evidence.RevisionIdentity, id string, ranges []Range) (Unit, error) {
	if _, err := evidence.NewRevisionIdentity(head.Kind(), head.Algorithm(), head.Digest()); err != nil || head.Kind() != evidence.RevisionKindGitCommit || !validUnitID(id) ||
		len(ranges) == 0 || len(ranges) > review.MaxReviewTargetFiles {
		return Unit{}, ErrInvalidUnit
	}
	for i, r := range ranges {
		if _, err := evidence.NewSourceRange(r.Path, r.StartLine, r.EndLine); err != nil || r.Part < 1 || r.Parts < r.Part {
			return Unit{}, ErrInvalidUnit
		}
		if i > 0 {
			if previous := ranges[i-1]; previous.Path > r.Path || previous.Path == r.Path && (previous.EndLine >= r.StartLine || previous.Parts != r.Parts || previous.Part >= r.Part) {
				return Unit{}, ErrInvalidUnit
			}
		}
	}
	return Unit{head: head, id: id, ranges: append([]Range(nil), ranges...)}, nil
}

func validUnitID(value string) bool {
	if len(value) < 2 || len(value) > 10 || value[0] != 'u' || value[1] == '0' {
		return false
	}
	n, err := strconv.Atoi(value[1:])
	return err == nil && n > 0 && "u"+strconv.Itoa(n) == value
}

func (u Unit) Head() evidence.RevisionIdentity { return u.head }
func (u Unit) ID() string                      { return u.id }
func (u Unit) Ranges() []Range                 { return append([]Range(nil), u.ranges...) }

// Identity is the digest of the encoded unit.
func (u Unit) Identity() string {
	encoded, err := EncodeUnit(u)
	if err != nil {
		return ""
	}
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:])
}

type unitWire struct {
	Contract      string                     `json:"contract"`
	SchemaVersion int                        `json:"schema_version"`
	HeadAlgorithm evidence.RevisionAlgorithm `json:"head_revision_algorithm"`
	HeadDigest    string                     `json:"head_revision_digest"`
	UnitID        string                     `json:"unit_id"`
	Ranges        []rangeWire                `json:"ranges"`
}

type rangeWire struct {
	Path      string `json:"path"`
	StartLine int    `json:"start_line"`
	EndLine   int    `json:"end_line"`
	Part      int    `json:"part"`
	Parts     int    `json:"parts"`
}

const unitContract = "da-yu/review-target-unit"

func EncodeUnit(u Unit) ([]byte, error) {
	checked, err := NewUnit(u.head, u.id, u.ranges)
	if err != nil {
		return nil, err
	}
	wire := unitWire{Contract: unitContract, SchemaVersion: 1, HeadAlgorithm: checked.head.Algorithm(), HeadDigest: checked.head.Digest(), UnitID: checked.id, Ranges: []rangeWire{}}
	for _, r := range checked.ranges {
		wire.Ranges = append(wire.Ranges, rangeWire(r))
	}
	encoded, err := json.Marshal(wire)
	if err != nil || len(encoded) > maxUnitSpecBytes {
		return nil, ErrInvalidUnit
	}
	return encoded, nil
}

// ParseUnit reads a unit spec in its canonical encoding only.
func ParseUnit(encoded []byte) (Unit, error) {
	if len(encoded) == 0 || len(encoded) > maxUnitSpecBytes {
		return Unit{}, ErrInvalidUnit
	}
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.DisallowUnknownFields()
	var wire unitWire
	if err := decoder.Decode(&wire); err != nil || wire.Contract != unitContract || wire.SchemaVersion != 1 {
		return Unit{}, ErrInvalidUnit
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return Unit{}, ErrInvalidUnit
	}
	head, err := evidence.NewRevisionIdentity(evidence.RevisionKindGitCommit, wire.HeadAlgorithm, wire.HeadDigest)
	if err != nil {
		return Unit{}, ErrInvalidUnit
	}
	ranges := make([]Range, 0, len(wire.Ranges))
	for _, r := range wire.Ranges {
		ranges = append(ranges, Range(r))
	}
	unit, err := NewUnit(head, wire.UnitID, ranges)
	if err != nil {
		return Unit{}, err
	}
	if canonical, err := EncodeUnit(unit); err != nil || !bytes.Equal(canonical, encoded) {
		return Unit{}, ErrInvalidUnit
	}
	return unit, nil
}

// NewUnitArtifact wraps a unit spec as the host-issued input of a target
// task.
func NewUnitArtifact(scope audit.ReviewScope, unit Unit, classification artifact.Classification, protection artifact.Protection, provenance []string, createdAt, expiresAt time.Time) (artifact.Artifact, error) {
	encoded, err := EncodeUnit(unit)
	if err != nil {
		return artifact.Artifact{}, err
	}
	return artifact.New(scope, artifact.KindTaskInput, "application/json", classification, artifact.OriginHost, protection, provenance, encoded, createdAt, expiresAt)
}

// SplitRanges returns the ranges of one text file, each at most maxBytes
// long, that cover every line once in order: the whole file when it fits,
// otherwise parts. ends are the last lines of the file's top-level
// definitions, in any order: a part ends at the last of them within the
// bound, so that the lines between two definitions join the following
// part. Without one in reach, as in a file without definitions or inside a
// definition longer than the bound, a part ends at the last blank line
// within the bound, or else at the last line that fits. A line longer than
// maxBytes is ErrLineTooLong.
func SplitRanges(path string, content []byte, maxBytes int, ends []int) ([]Range, error) {
	if len(content) == 0 || maxBytes <= 0 {
		return nil, ErrInvalidUnit
	}
	var lineEnds []int
	for i, b := range content {
		if b == '\n' {
			lineEnds = append(lineEnds, i+1)
		}
	}
	if content[len(content)-1] != '\n' {
		lineEnds = append(lineEnds, len(content))
	}
	defined := make([]bool, len(lineEnds))
	for _, end := range ends {
		if end >= 1 && end <= len(lineEnds) {
			defined[end-1] = true
		}
	}
	var ranges []Range
	for start, offset := 0, 0; start < len(lineEnds); {
		last, definition, blank := -1, -1, -1
		for i := start; i < len(lineEnds) && lineEnds[i]-offset <= maxBytes; i++ {
			last = i
			if defined[i] {
				definition = i
			}
			if i > start && len(bytes.TrimSpace(content[lineEnds[i-1]:lineEnds[i]])) == 0 {
				blank = i
			}
		}
		if last < 0 {
			return nil, ErrLineTooLong
		}
		end := last
		switch {
		case last == len(lineEnds)-1:
		case definition >= 0:
			end = definition
		case blank >= 0:
			end = blank
		}
		ranges = append(ranges, Range{Path: path, StartLine: start + 1, EndLine: end + 1})
		start, offset = end+1, lineEnds[end]
	}
	for i := range ranges {
		ranges[i].Part, ranges[i].Parts = i+1, len(ranges)
	}
	return ranges, nil
}
