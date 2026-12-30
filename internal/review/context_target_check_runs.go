package review

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
)

// Target check runs are an optional object of the generation context of a
// codebase review: the results of the repository's own tests and linters
// that failed when the host ran them in an isolated sandbox on the reviewed
// commit, and that name a file or package of the unit. Run names and entries
// come from the repository and are data, never instructions. The
// verification context never carries them.

// maxTargetCheckRunEntries bounds the failing entries of one unit, all runs
// together.
const maxTargetCheckRunEntries = 32

// ErrInvalidTargetCheckRuns identifies malformed target check runs.
var ErrInvalidTargetCheckRuns = errors.New("invalid target check runs")

// TargetCheckRun is one check's entries for a unit. FailingOmitted counts
// the entries not listed.
type TargetCheckRun struct {
	Name           string
	Failing        []string
	FailingOmitted int
}

// TargetCheckRuns are the failing entries of the checks run on one commit
// that name a file or package of a unit.
type TargetCheckRuns struct {
	commit  string
	runs    []TargetCheckRun
	omitted int
}

type targetCheckRunsWire struct {
	Source      string               `json:"source"`
	Authority   string               `json:"authority"`
	CommitID    string               `json:"commit_id"`
	Runs        []targetCheckRunWire `json:"runs"`
	RunsOmitted int                  `json:"runs_omitted,omitempty"`
}

type targetCheckRunWire struct {
	Name           string   `json:"name"`
	Failing        []string `json:"failing"`
	FailingOmitted int      `json:"failing_omitted,omitempty"`
}

// NewTargetCheckRuns bounds the failing entries of the checks run on commit:
// 16 runs, 32 entries over all runs, and 200 bytes for each name and entry,
// cleaned as NewCheckRuns cleans them. The rest are counted, a run without a
// listed entry as an omitted run. Without a run that has entries it returns
// the zero value.
func NewTargetCheckRuns(commit string, runs []TargetCheckRun) (TargetCheckRuns, error) {
	if !validIntentCommitID(commit) {
		return TargetCheckRuns{}, ErrInvalidTargetCheckRuns
	}
	value := TargetCheckRuns{commit: commit}
	listed := 0
	for _, run := range runs {
		if len(run.Failing) == 0 && run.FailingOmitted == 0 {
			continue
		}
		bounded := TargetCheckRun{Name: checkRunText(run.Name, maxCheckRunNameBytes), FailingOmitted: run.FailingOmitted}
		for _, entry := range run.Failing {
			entry = checkRunText(entry, maxCheckRunTestIDBytes)
			if entry == "" || listed == maxTargetCheckRunEntries || len(value.runs) == maxCheckRuns {
				bounded.FailingOmitted++
				continue
			}
			bounded.Failing = append(bounded.Failing, entry)
			listed++
		}
		if len(bounded.Failing) == 0 || bounded.Name == "" {
			listed -= len(bounded.Failing)
			value.omitted++
			continue
		}
		value.runs = append(value.runs, bounded)
	}
	if len(value.runs) == 0 {
		return TargetCheckRuns{}, nil
	}
	if !validTargetCheckRunsWire(value.wire()) {
		return TargetCheckRuns{}, ErrInvalidTargetCheckRuns
	}
	return value, nil
}

// IsZero reports a value without entries.
func (c TargetCheckRuns) IsZero() bool { return len(c.runs) == 0 }

// Commit is the full ID of the commit the checks ran on.
func (c TargetCheckRuns) Commit() string { return c.commit }

// Identity is the SHA-256 digest of the object, or "" without entries.
func (c TargetCheckRuns) Identity() string {
	if c.IsZero() {
		return ""
	}
	digest := sha256.Sum256(c.encoded())
	return hex.EncodeToString(digest[:])
}

// Bytes is the size of the encoded object, 0 without entries.
func (c TargetCheckRuns) Bytes() int { return len(c.encoded()) }

func (c TargetCheckRuns) encoded() []byte {
	if c.IsZero() {
		return nil
	}
	encoded, _ := json.Marshal(c.wire())
	return encoded
}

// Fit leaves out entries, the last first, until the object is within
// maxBytes and adds at most maxFields scanned fields.
func (c TargetCheckRuns) Fit(maxBytes, maxFields int) TargetCheckRuns {
	c.runs = slices.Clone(c.runs)
	for !c.IsZero() && (c.Bytes() > maxBytes || c.fields() > maxFields) {
		last := &c.runs[len(c.runs)-1]
		if len(last.Failing) > 1 {
			last.Failing, last.FailingOmitted = last.Failing[:len(last.Failing)-1], last.FailingOmitted+1
			continue
		}
		c.runs, c.omitted = c.runs[:len(c.runs)-1], c.omitted+1
	}
	if c.IsZero() {
		return TargetCheckRuns{}
	}
	return c
}

func (c TargetCheckRuns) fields() int {
	return len(appendTargetCheckRunsFieldReferences(nil, c.wire()))
}

func (c TargetCheckRuns) wire() *targetCheckRunsWire {
	if c.IsZero() {
		return nil
	}
	wire := &targetCheckRunsWire{Source: checkRunsSource, Authority: checkRunsAuthority, CommitID: c.commit, Runs: make([]targetCheckRunWire, len(c.runs)), RunsOmitted: c.omitted}
	for index, run := range c.runs {
		wire.Runs[index] = targetCheckRunWire{Name: run.Name, Failing: slices.Clone(run.Failing), FailingOmitted: run.FailingOmitted}
	}
	return wire
}

// validTargetCheckRunsWire checks a recorded target_check_runs object: its
// constants, commit ID, bounds and text. An empty object is refused; it is
// left out instead.
func validTargetCheckRunsWire(wire *targetCheckRunsWire) bool {
	if wire == nil {
		return true
	}
	if wire.Source != checkRunsSource || wire.Authority != checkRunsAuthority || !validIntentCommitID(wire.CommitID) ||
		len(wire.Runs) == 0 || len(wire.Runs) > maxCheckRuns || !validCheckRunCount(wire.RunsOmitted) {
		return false
	}
	listed := 0
	for _, run := range wire.Runs {
		if !validCheckRunText(run.Name, maxCheckRunNameBytes) || len(run.Failing) == 0 || !validCheckRunCount(run.FailingOmitted) ||
			slices.ContainsFunc(run.Failing, func(entry string) bool { return !validCheckRunText(entry, maxCheckRunTestIDBytes) }) {
			return false
		}
		listed += len(run.Failing)
	}
	return listed <= maxTargetCheckRunEntries
}

// targetCheckRunsBytes is the object's share of the source byte budget.
func targetCheckRunsBytes(wire *targetCheckRunsWire) int {
	if wire == nil {
		return 0
	}
	encoded, _ := json.Marshal(wire)
	return len(encoded)
}

// WithTargetCheckRuns returns a copy that carries the unit's failing check
// entries as the target_check_runs object. The object counts toward the
// source byte budget: the caller fits it to what the sources and the other
// parts left, and a copy that would exceed the budget is refused.
func (p ContextPacket) WithTargetCheckRuns(runs TargetCheckRuns) (ContextPacket, error) {
	if err := p.Validate(); err != nil {
		return ContextPacket{}, err
	}
	if !p.targetCheckRuns.IsZero() || runs.IsZero() {
		return ContextPacket{}, ErrInvalidTargetCheckRuns
	}
	value := p
	value.targetCheckRuns = runs
	value.identity = deriveContextPacketIdentity(value)
	if err := value.Validate(); err != nil {
		return ContextPacket{}, err
	}
	return value, nil
}

// appendTargetCheckRunsFieldReferences adds, for each run in order, its name
// and then its entries.
func appendTargetCheckRunsFieldReferences(fields []sanitizedFieldReference, runs *targetCheckRunsWire) []sanitizedFieldReference {
	if runs == nil {
		return fields
	}
	for index := range runs.Runs {
		run := &runs.Runs[index]
		fields = append(fields, sanitizedFieldReference{FieldRoleCheckRunText, &run.Name})
		for entry := range run.Failing {
			fields = append(fields, sanitizedFieldReference{FieldRoleCheckRunText, &run.Failing[entry]})
		}
	}
	return fields
}
