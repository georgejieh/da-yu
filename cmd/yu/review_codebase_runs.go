package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sync"
	"time"

	"github.com/georgejieh/da-yu/internal/fileauthority"
	"github.com/georgejieh/da-yu/internal/review"
	"github.com/georgejieh/da-yu/spending"
)

// The run folder of a codebase review, codebase-runs/<head12>-<config8>/ in
// the setup folder: run.json says what the review is and what it may
// spend, spend.json what its runs reserved and spent, and check-results.json
// what the repository's checks found when they ran. A review that
// stopped leaves it, and the next review of the same commit with the same
// configuration continues from it. The setup's codebase-runs.lock is held
// while these files are read or changed.
const (
	codebaseRunsFolder    = "codebase-runs"
	codebaseRunContract   = "da-yu/codebase-review-run"
	codebaseRunVersion    = 1
	codebaseSpendContract = "da-yu/codebase-review-spend"
	codebaseSpendVersion  = 1
	codebaseRunsLockName  = "codebase-runs.lock"
	// codebaseRunsKept is how long after its last change an unfinished run
	// folder is kept and can be continued.
	codebaseRunsKept = 7 * 24 * time.Hour
)

// How a run of spend.json ended.
const (
	codebaseRunSucceeded   = "succeeded"
	codebaseRunFailed      = "failed"
	codebaseRunReused      = "reused"
	codebaseRunInterrupted = "interrupted"
)

var (
	codebaseRunFolderName  = regexp.MustCompile(`^[0-9a-f]{12}-[0-9a-f]{8}$`)
	errNoCodebaseRun       = errors.New("no unfinished codebase review")
	errCodebaseRunUnusable = errors.New("the run folder of the codebase review cannot be read")
)

// codebaseRunRecord is run.json. Cap and CapGiven are the cost cap accepted
// last, and whether --max-cost set it.
type codebaseRunRecord struct {
	Contract string `json:"contract"`
	Version  int    `json:"schema_version"`
	Head     string `json:"head_revision_digest"`
	Config   string `json:"config_digest"`
	Cap      uint64 `json:"cap_micro_usd"`
	CapGiven bool   `json:"cap_given"`
	// Plan is the digest of the review's plan, and TokenRatios the ratios
	// its units were sized with, so that a continued review plans the same
	// units.
	Plan        string            `json:"plan_digest"`
	TokenRatios []tokenRatioRoute `json:"token_ratios"`
}

// codebaseSpendRecord is spend.json: the reservation of each run that
// started and has not ended, and how each run that ended did and spent.
type codebaseSpendRecord struct {
	Contract     string                    `json:"contract"`
	Version      int                       `json:"schema_version"`
	Reservations []codebaseReservationWire `json:"reservations"`
	Finished     []codebaseFinishedWire    `json:"finished"`
}

type codebaseReservationWire struct {
	RunID            string `json:"review_run_id"`
	Unit             string `json:"unit_id"`
	Member           string `json:"member"`
	ReservedMicroUSD uint64 `json:"reserved_micro_usd"`
}

type codebaseFinishedWire struct {
	RunID         string `json:"review_run_id"`
	Unit          string `json:"unit_id"`
	Member        string `json:"member"`
	Kind          string `json:"kind"`
	SpentMicroUSD uint64 `json:"spent_micro_usd"`
	UsageKnown    bool   `json:"usage_known"`
	// Stored reports a run whose result is in the store.
	Stored bool `json:"stored"`
}

// codebaseRunConfigDigest names what makes two codebase reviews of one
// commit the same review: the route inventory and runtime policy, the
// report, stored result and reuse key contracts, the members, the folder
// under review, the review config, the reviewer note, --max-units, the
// learnings in force, the kept codebase summary sent and, when checks is
// set, that the repository's checks run.
func codebaseRunConfigDigest(inputs localModelReviewInputs, members []string, dir, config, note string, maxUnits int, checks bool) string {
	parts := []any{"da-yu/codebase-review-config/v1", inputs.inventory.Identity(), inputs.policy.Identity(),
		codebaseReviewContract, codebaseReviewVersion, codebaseUnitResultContract, codebaseUnitResultVersion, review.CodebaseUnitReuseContract, review.CodebaseUnitReuseVersion,
		members, dir, config, note, maxUnits, inputs.learnings, inputs.index.summaryIdentity()}
	if checks {
		parts = append(parts, "repository-checks")
	}
	encoded, _ := json.Marshal(parts)
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:])
}

// codebaseRunFolder is the open run folder of one review. Its methods are
// safe for concurrent use.
type codebaseRunFolder struct {
	path  string
	mu    sync.Mutex
	run   codebaseRunRecord
	spend codebaseSpendRecord
}

// codebaseRunFolderPath is the run folder of head and config in the setup
// folder dir.
func codebaseRunFolderPath(dir, head, config string) string {
	return filepath.Join(dir, codebaseRunsFolder, shortCommit(head)+"-"+config[:8])
}

// codebaseRunExpired reports a run folder last changed more than
// codebaseRunsKept ago.
func codebaseRunExpired(info os.FileInfo) bool {
	return spendingNow().Sub(info.ModTime()) > codebaseRunsKept
}

// pruneCodebaseRuns removes the expired run folders of dir.
func pruneCodebaseRuns(dir string) {
	folder := filepath.Join(dir, codebaseRunsFolder)
	entries, err := os.ReadDir(folder)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if !entry.IsDir() || !codebaseRunFolderName.MatchString(entry.Name()) {
			continue
		}
		if info, err := entry.Info(); err == nil && codebaseRunExpired(info) {
			_ = os.RemoveAll(filepath.Join(folder, entry.Name()))
		}
	}
}

// readCodebaseRecord reads the private JSON file at path into value
// strictly.
func readCodebaseRecord(path string, value any) error {
	content, err := readProtectedFile(path, fileauthority.MaxProtectedWriteBytes)
	if err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(content))
	decoder.DisallowUnknownFields()
	if decoder.Decode(value) != nil || decoder.Decode(&struct{}{}) != io.EOF {
		return errors.New("invalid codebase review record")
	}
	return nil
}

// writeCodebaseRecord replaces the file at path with the JSON of value, and
// removes what a killed write of it left.
func writeCodebaseRecord(ctx context.Context, path string, value any) error {
	encoded, err := json.Marshal(value)
	if err != nil {
		return err
	}
	_ = fileauthority.RemoveReplaceLeftovers(path)
	return fileauthority.ReplaceProtectedFile(context.WithoutCancel(ctx), path, append(encoded, '\n'), fileauthority.MaxProtectedWriteBytes, nil)
}

// readCodebaseRunFolder reads the run folder at path of the review of head
// with config. It returns errNoCodebaseRun when no run started in it or it
// expired, and errCodebaseRunUnusable when it cannot be continued because a
// file of it cannot be read or is another review's; the spend is then nil
// when spend.json is the one.
func readCodebaseRunFolder(path, head, config string) (codebaseRunRecord, *codebaseSpendRecord, error) {
	var run codebaseRunRecord
	info, err := fileauthority.Lstat(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return run, nil, errNoCodebaseRun
	case err != nil || !fileauthority.PrivateDirectory(path, info):
		return run, nil, errCodebaseRunUnusable
	case codebaseRunExpired(info):
		return run, nil, errNoCodebaseRun
	}
	var spend codebaseSpendRecord
	runErr := readCodebaseRecord(filepath.Join(path, "run.json"), &run)
	spendErr := readCodebaseRecord(filepath.Join(path, "spend.json"), &spend)
	kinds := []string{codebaseRunSucceeded, codebaseRunFailed, codebaseRunReused, codebaseRunInterrupted}
	switch {
	case errors.Is(runErr, os.ErrNotExist) && errors.Is(spendErr, os.ErrNotExist):
		return run, nil, errNoCodebaseRun
	case spendErr != nil || spend.Contract != codebaseSpendContract || spend.Version != codebaseSpendVersion ||
		slices.ContainsFunc(spend.Finished, func(f codebaseFinishedWire) bool { return !slices.Contains(kinds, f.Kind) }):
		return run, nil, errCodebaseRunUnusable
	case len(spend.Finished) == 0 && len(spend.Reservations) == 0:
		return run, nil, errNoCodebaseRun
	case runErr != nil || run.Contract != codebaseRunContract || run.Version != codebaseRunVersion || run.Head != head || run.Config != config:
		return run, &spend, errCodebaseRunUnusable
	}
	return run, &spend, nil
}

// openCodebaseRunFolder makes the run folder at path, or opens the one
// there, and writes spend as spend.json and then run as run.json.
func openCodebaseRunFolder(ctx context.Context, path string, run codebaseRunRecord, spend codebaseSpendRecord) (*codebaseRunFolder, error) {
	for _, folder := range []string{filepath.Dir(path), path} {
		if err := ensurePrivateFolder(folder); err != nil {
			return nil, err
		}
	}
	run.Contract, run.Version = codebaseRunContract, codebaseRunVersion
	spend.Contract, spend.Version = codebaseSpendContract, codebaseSpendVersion
	f := &codebaseRunFolder{path: path, run: run, spend: spend}
	if err := f.writeSpend(ctx); err != nil {
		return nil, err
	}
	if err := writeCodebaseRecord(ctx, filepath.Join(path, "run.json"), f.run); err != nil {
		return nil, err
	}
	return f, nil
}

func (f *codebaseRunFolder) writeSpend(ctx context.Context) error {
	return writeCodebaseRecord(ctx, filepath.Join(f.path, "spend.json"), f.spend)
}

// reserve writes the reservation of a run about to start.
func (f *codebaseRunFolder) reserve(ctx context.Context, runID, unit, member string, amount uint64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.spend.Reservations = append(f.spend.Reservations, codebaseReservationWire{RunID: runID, Unit: unit, Member: member, ReservedMicroUSD: amount})
	err := f.writeSpend(ctx)
	if err != nil {
		f.spend.Reservations = f.spend.Reservations[:len(f.spend.Reservations)-1]
	}
	return err
}

// addRetry adds what an answer retry of the run runID reserves to its
// reservation.
func (f *codebaseRunFolder) addRetry(ctx context.Context, runID string, amount uint64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	index := slices.IndexFunc(f.spend.Reservations, func(r codebaseReservationWire) bool { return r.RunID == runID })
	if index < 0 {
		return errors.New("no reservation of the run")
	}
	before := f.spend.Reservations[index].ReservedMicroUSD
	f.spend.Reservations[index].ReservedMicroUSD = spending.Sum(before, amount)
	err := f.writeSpend(ctx)
	if err != nil {
		f.spend.Reservations[index].ReservedMicroUSD = before
	}
	return err
}

// finish replaces the reservation of the run ended.RunID with how it ended.
// A reused run adds nothing when a stored run of its unit and member is
// recorded. The reservation stays when spend.json cannot be written.
func (f *codebaseRunFolder) finish(ctx context.Context, ended codebaseFinishedWire) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	before := f.spend
	index := slices.IndexFunc(before.Reservations, func(r codebaseReservationWire) bool { return r.RunID == ended.RunID })
	if index < 0 {
		return errors.New("no reservation of the run")
	}
	ended.Unit, ended.Member = before.Reservations[index].Unit, before.Reservations[index].Member
	f.spend.Reservations = slices.Delete(slices.Clone(before.Reservations), index, index+1)
	if ended.Kind != codebaseRunReused || !slices.ContainsFunc(before.Finished, func(f codebaseFinishedWire) bool {
		return f.Stored && f.Unit == ended.Unit && f.Member == ended.Member
	}) {
		f.spend.Finished = append(before.Finished, ended)
	}
	err := f.writeSpend(ctx)
	if err != nil {
		f.spend = before
	}
	return err
}

// recorded reports whether any run reserved in the folder.
func (f *codebaseRunFolder) recorded() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.spend.Reservations) > 0 || len(f.spend.Finished) > 0
}

// resolveInterrupted turns each reservation of spend, a run that started
// and never ended, into an interrupted run that spent what the usage
// ledger recorded for its run ID, or else all it reserved. It returns spend
// with them resolved, what every run spent, and whether that is known. The
// ledger is read from a day before the oldest run folder kept.
func resolveInterrupted(spend codebaseSpendRecord, store *spending.Store) (codebaseSpendRecord, uint64, bool) {
	var entries []spending.Entry
	if store != nil && len(spend.Reservations) > 0 {
		now := spendingNow()
		entries, _ = store.Entries(now.Add(-codebaseRunsKept-24*time.Hour), now.Add(time.Second))
	}
	for _, reservation := range spend.Reservations {
		spent, found := uint64(0), false
		known := true
		for _, entry := range entries {
			if entry.ReviewRunID == reservation.RunID && !entry.Plan {
				spent, found, known = spending.Sum(spent, entry.CostMicroUSD), true, known && entry.UsageKnown
			}
		}
		if !found {
			spent, known = reservation.ReservedMicroUSD, false
		}
		spend.Finished = append(spend.Finished, codebaseFinishedWire{RunID: reservation.RunID, Unit: reservation.Unit, Member: reservation.Member, Kind: codebaseRunInterrupted, SpentMicroUSD: spent, UsageKnown: known})
	}
	spend.Reservations = []codebaseReservationWire{}
	total, known := uint64(0), true
	for _, finished := range spend.Finished {
		total, known = spending.Sum(total, finished.SpentMicroUSD), known && finished.UsageKnown
	}
	return spend, total, known
}

// codebaseUnitsDone counts the units of plan whose every member's run is
// stored, as spend records them.
func codebaseUnitsDone(spend codebaseSpendRecord, units, members []string) int {
	stored := map[[2]string]bool{}
	for _, finished := range spend.Finished {
		stored[[2]string{finished.Unit, finished.Member}] = stored[[2]string{finished.Unit, finished.Member}] || finished.Stored
	}
	done := 0
	for _, unit := range units {
		if !slices.ContainsFunc(members, func(member string) bool { return !stored[[2]string{unit, member}] }) {
			done++
		}
	}
	return done
}

// codebaseSpentText words what the runs of a stopped review spent.
func codebaseSpentText(spent uint64, known bool) string {
	if !known {
		return "up to " + spending.FormatUSD(spent) + " spent"
	}
	return spending.FormatUSD(spent) + " spent"
}

// resumeConsent asks whether to continue the unfinished review line
// describes, defaulting to yes; no sends nothing.
func resumeConsent(ctx context.Context, w *initWizard, in io.Reader, line string) bool {
	prompter := newInitPrompter(ctx, in, w.out, w.style, func(line string) { w.say("%s", line) })
	defer prompter.close()
	yes, err := prompter.confirm(line, true)
	if err != nil || !yes {
		w.say("  Nothing was sent. To start the review over, add --fresh.")
		return false
	}
	return true
}

// codebaseLedger is the usage ledger, or nil when its folder cannot be
// found.
func codebaseLedger() *spending.Store {
	dir, err := spending.DefaultDirectory(os.Getenv)
	if err != nil {
		return nil
	}
	store, err := spending.NewStore(dir)
	if err != nil {
		return nil
	}
	return store
}
