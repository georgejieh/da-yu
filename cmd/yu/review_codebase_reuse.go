package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/georgejieh/da-yu/internal/fileauthority"
	"github.com/georgejieh/da-yu/localreview"
)

// The stored result of one run of a codebase review, kept in the setup
// folder under codebase/units/<key>.json, where key is the run's reuse key
// (review.CodebaseUnitReuseKey). A later run with the same key sends nothing
// and reports this result.
const (
	codebaseUnitResultContract = "da-yu/codebase-unit-result"
	codebaseUnitResultVersion  = 1
	codebaseUnitsFolder        = "units"
	// maxCodebaseUnitResults and maxCodebaseUnitResultsBytes bound the
	// store (see prune).
	maxCodebaseUnitResults      = 8192
	maxCodebaseUnitResultsBytes = 256 << 20
	// maxCodebaseUnitFindings bounds the findings of one stored result.
	maxCodebaseUnitFindings = 1000
)

var (
	codebaseUnitResultName = regexp.MustCompile(`^[0-9a-f]{64}\.json$`)
	// codebaseUnitLeftover is what a killed write of a result leaves.
	codebaseUnitLeftover = regexp.MustCompile(`^\.([0-9a-f]{64}\.json)\.[0-9a-f]{16}\.tmp$`)
	codebaseHeadDigest   = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)
)

// codebaseUnitResult is one stored run: its reuse key, the commit, unit and
// member it reviewed, how it finished, its verified findings as the review
// history keeps a finding, its counts, what it did with the kept codebase
// summary, its answers to the custom checks that cover the unit and what it
// cost.
type codebaseUnitResult struct {
	Contract             string                       `json:"contract"`
	Version              int                          `json:"schema_version"`
	Key                  string                       `json:"key"`
	Head                 string                       `json:"head_revision_digest"`
	Unit                 string                       `json:"unit_id"`
	Member               string                       `json:"member"`
	Status               string                       `json:"status"`
	Independence         string                       `json:"independence"`
	Findings             []localreview.StoredFinding  `json:"findings"`
	VerifiedFindings     int                          `json:"verified_findings"`
	OutsideTargetOmitted int                          `json:"outside_target_candidates_omitted"`
	CodebaseSummary      *localreview.CodebaseSummary `json:"codebase_summary,omitempty"`
	CustomChecks         []localreview.CustomCheck    `json:"custom_checks,omitempty"`
	SpentMicroUSD        uint64                       `json:"spent_micro_usd"`
	UsageKnown           bool                         `json:"usage_known"`
	CreatedAt            string                       `json:"created_at"`
}

// findings are the stored findings as a report holds them.
func (r codebaseUnitResult) findings() []localreview.ReportFinding {
	out := make([]localreview.ReportFinding, 0, len(r.Findings))
	for _, stored := range r.Findings {
		finding, _ := stored.Report()
		out = append(out, finding)
	}
	return out
}

// codebaseUnitStore is the stored run results of one codebase review's
// setup folder, which the review reads and changes under the setup's
// codebase-runs.lock. Lookups and writes are safe for concurrent use.
type codebaseUnitStore struct {
	folder string
	// read is false under --no-reuse: no result is read, and complete ones
	// are still kept.
	read bool
	mu   sync.Mutex
	// used are the keys this review wrote or reused, which its prune removes
	// last; unreadable counts the stored results a lookup refused.
	used       map[string]bool
	unreadable int
}

func newCodebaseUnitStore(dir string, read bool) *codebaseUnitStore {
	return &codebaseUnitStore{folder: filepath.Join(dir, summaryFolder, codebaseUnitsFolder), read: read, used: map[string]bool{}}
}

// lookup returns the result stored under key, and false when none is or
// --no-reuse is given. A stored result that cannot be read is a miss and
// is counted. A hit marks the result as used now.
func (s *codebaseUnitStore) lookup(key string) (codebaseUnitResult, bool) {
	if !s.read || !codebaseUnitResultName.MatchString(key+".json") {
		return codebaseUnitResult{}, false
	}
	if info, err := fileauthority.Lstat(s.folder); err != nil || !fileauthority.PrivateDirectory(s.folder, info) {
		return codebaseUnitResult{}, false
	}
	path := filepath.Join(s.folder, key+".json")
	content, err := readProtectedFile(path, fileauthority.MaxProtectedWriteBytes)
	s.mu.Lock()
	defer s.mu.Unlock()
	if errors.Is(err, os.ErrNotExist) {
		return codebaseUnitResult{}, false
	}
	result, ok := decodeCodebaseUnitResult(content, key)
	if err != nil || !ok {
		s.unreadable++
		return codebaseUnitResult{}, false
	}
	now := time.Now()
	_ = os.Chtimes(path, now, now)
	s.used[key] = true
	return result, true
}

// decodeCodebaseUnitResult reads a stored result strictly: no unknown
// field, the key its file is named by, and counts and findings within their
// bounds. It cannot tell a changed result that keeps to these: whoever can
// write the private setup folder can also change its routes and policy.
func decodeCodebaseUnitResult(content []byte, key string) (codebaseUnitResult, bool) {
	var r codebaseUnitResult
	decoder := json.NewDecoder(bytes.NewReader(content))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&r) != nil || decoder.Decode(&struct{}{}) != io.EOF {
		return r, false
	}
	if _, err := time.Parse(time.RFC3339, r.CreatedAt); err != nil {
		return r, false
	}
	if r.Contract != codebaseUnitResultContract || r.Version != codebaseUnitResultVersion || r.Key != key || !codebaseHeadDigest.MatchString(r.Head) ||
		r.Unit == "" || len(r.Unit) > 128 || r.Member == "" || len(r.Member) > 128 || len(r.Independence) > 128 ||
		len(r.Findings) > maxCodebaseUnitFindings || r.VerifiedFindings != len(r.Findings) || r.OutsideTargetOmitted < 0 || !r.CodebaseSummary.Valid() || !localreview.ValidCustomChecks(r.CustomChecks) ||
		r.Status != map[bool]string{true: "findings", false: "no_candidates"}[len(r.Findings) > 0] {
		return r, false
	}
	for _, finding := range r.Findings {
		if _, ok := finding.Report(); !ok {
			return r, false
		}
	}
	return r, true
}

// keep stores r under its key.
func (s *codebaseUnitStore) keep(ctx context.Context, r codebaseUnitResult) error {
	r.Contract, r.Version = codebaseUnitResultContract, codebaseUnitResultVersion
	encoded, err := json.Marshal(r)
	if err != nil {
		return err
	}
	if _, ok := decodeCodebaseUnitResult(encoded, r.Key); !ok || !codebaseUnitResultName.MatchString(r.Key+".json") {
		return errors.New("the run result is not one the store keeps")
	}
	for _, folder := range []string{filepath.Dir(s.folder), s.folder} {
		if err := ensurePrivateFolder(folder); err != nil {
			return err
		}
	}
	s.mu.Lock()
	s.used[r.Key] = true
	s.mu.Unlock()
	return fileauthority.ReplaceProtectedFile(context.WithoutCancel(ctx), filepath.Join(s.folder, r.Key+".json"), append(encoded, '\n'), fileauthority.MaxProtectedWriteBytes, nil)
}

// counts returns how many stored results lookups refused.
func (s *codebaseUnitStore) counts() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.unreadable
}

// prune removes stored results until at most maxCodebaseUnitResults are
// kept in at most maxCodebaseUnitResultsBytes: first those this review did
// not write or reuse, then those it did, the least recently used first by
// modification time. It also removes what killed writes left.
func (s *codebaseUnitStore) prune() error {
	return s.pruneTo(maxCodebaseUnitResults, maxCodebaseUnitResultsBytes)
}

func (s *codebaseUnitStore) pruneTo(maxEntries int, maxBytes int64) error {
	if info, err := fileauthority.Lstat(s.folder); err != nil || !fileauthority.PrivateDirectory(s.folder, info) {
		return nil
	}
	entries, err := os.ReadDir(s.folder)
	if err != nil {
		return err
	}
	type stored struct {
		name string
		used bool
		at   time.Time
		size int64
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var all []stored
	var size int64
	var failed error
	for _, entry := range entries {
		if match := codebaseUnitLeftover.FindStringSubmatch(entry.Name()); match != nil {
			failed = errors.Join(failed, fileauthority.RemoveReplaceLeftovers(filepath.Join(s.folder, match[1])))
		}
		if !entry.Type().IsRegular() || !codebaseUnitResultName.MatchString(entry.Name()) {
			continue
		}
		if info, err := entry.Info(); err == nil {
			all = append(all, stored{entry.Name(), s.used[strings.TrimSuffix(entry.Name(), ".json")], info.ModTime(), info.Size()})
			size += info.Size()
		}
	}
	slices.SortFunc(all, func(a, b stored) int {
		if a.used != b.used {
			return map[bool]int{false: -1, true: 1}[a.used]
		}
		return cmp.Or(a.at.Compare(b.at), strings.Compare(a.name, b.name))
	})
	count := len(all)
	for _, entry := range all {
		if count <= maxEntries && size <= maxBytes {
			break
		}
		if err := os.Remove(filepath.Join(s.folder, entry.name)); err != nil {
			failed = errors.Join(failed, err)
			continue
		}
		count--
		size -= entry.size
	}
	return failed
}
