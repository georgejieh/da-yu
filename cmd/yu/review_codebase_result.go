package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"

	"github.com/georgejieh/da-yu/codebaseplan"
	"github.com/georgejieh/da-yu/internal/evidence"
	"github.com/georgejieh/da-yu/internal/findingtrack"
	"github.com/georgejieh/da-yu/internal/review"
	"github.com/georgejieh/da-yu/internal/reviewapp"
	"github.com/georgejieh/da-yu/localreview"
	"github.com/georgejieh/da-yu/spending"
)

// The report of a codebase review: the state and runs of every unit, and the
// findings of every run merged within a unit as a review set's members
// merge, then ranked together. JSON writes it as one document; text and
// Markdown write a summary and the findings by module.
const (
	codebaseReviewContract = "da-yu/codebase-review-result"
	codebaseReviewVersion  = 1
)

// Unit states: a unit is reviewed once a run of it was opened, and left out
// when the review stopped before any was.
const (
	codebaseUnitReviewed = "reviewed"
	codebaseUnitLeftOut  = "left_out"
)

// Why a codebase review stopped before its last run; a unit it left out has
// the same reason.
const (
	codebaseStopCap      = "cost_cap"
	codebaseStopLimit    = "spending_limit"
	codebaseStopCanceled = "canceled"
	codebaseStopFailure  = "repeating_failure"
	// codebaseStopUnrecorded: a run's spend could not be recorded in the
	// usage ledger.
	codebaseStopUnrecorded = "spend_not_recorded"
	// codebaseStopUndrained: a run's session did not close.
	codebaseStopUndrained = "session_not_closed"
)

// codebaseNotRun is the status of a member whose run the stop left out.
const codebaseNotRun = "not_run"

// codebaseStopWords words each stop reason in a summary.
var codebaseStopWords = map[string]string{
	codebaseStopCap:        "stopped at the cost cap",
	codebaseStopLimit:      "stopped at a spending limit",
	codebaseStopCanceled:   "the review was canceled",
	codebaseStopFailure:    "stopped after a failure later runs would meet",
	codebaseStopUnrecorded: "stopped when spend could not be recorded",
	codebaseStopUndrained:  "stopped when a session did not shut down",
}

type codebaseReview struct {
	Contract string `json:"contract"`
	Version  int    `json:"schema_version"`
	// Status, CI and Complete are judged as a review set's (see judge).
	Status   string `json:"status"`
	CI       string `json:"ci_disposition"`
	Complete bool   `json:"complete"`
	// The head commit, the folder under review and the digest of the plan.
	HeadAlgorithm evidence.RevisionAlgorithm `json:"head_revision_algorithm"`
	HeadDigest    string                     `json:"head_revision_digest"`
	Path          string                     `json:"path"`
	PlanDigest    string                     `json:"plan_digest"`
	// Members review each unit, in this order.
	Members  []string             `json:"members"`
	Units    []codebaseUnitWire   `json:"units"`
	Coverage codebaseCoverageWire `json:"coverage"`
	// LeftOut counts the files of HEAD the plan left out, by reason, and
	// Incomplete names what left its ranking or facts incomplete.
	LeftOut         []codebaseLeftOutWire `json:"left_out"`
	Incomplete      []string              `json:"incomplete"`
	RankingComplete bool                  `json:"ranking_complete"`
	FactsComplete   bool                  `json:"facts_complete"`
	// Estimate is what the review was estimated at before it started.
	// SpentMicroUSD is what its runs cost, an upper bound unless SpentExact.
	// CapMicroUSD is the cost cap, absent when none applied; CapGiven says
	// --max-cost set it.
	Estimate      codebaseEstimateWire `json:"estimate"`
	SpentMicroUSD uint64               `json:"spent_micro_usd"`
	SpentExact    bool                 `json:"spent_exact"`
	CapMicroUSD   *uint64              `json:"cap_micro_usd,omitempty"`
	CapGiven      bool                 `json:"cap_given"`
	// RunsSent counts the runs that sent a request, RunsReused those whose
	// stored result stood in for them, StoredUnreadable the stored results
	// that could not be read and were not used, NotStored the results that
	// could not be stored, and WithoutIndex the runs without context from the
	// repository index, whose results are not stored.
	RunsSent         int `json:"runs_sent"`
	RunsReused       int `json:"runs_reused"`
	StoredUnreadable int `json:"stored_results_unreadable"`
	NotStored        int `json:"results_not_stored"`
	WithoutIndex     int `json:"runs_without_index_context"`
	// Stop is set when the review stopped before its last run.
	Stop *codebaseStopWire `json:"stop,omitempty"`
	// CodebaseSummary says what the review did with the kept codebase
	// summary: sent when a run's finder context carried it.
	CodebaseSummary *localreview.CodebaseSummary `json:"codebase_summary,omitempty"`
	// RepositoryChecks are the results of the repository's own checks at
	// HEAD, absent when they did not run. They change neither Status nor CI.
	RepositoryChecks []codebaseCheckWire `json:"repository_checks,omitzero"`
	// CustomChecks are the outcomes of the review config's checks, which the
	// general review of each unit answers, absent when it has none. A failed
	// error-mode check blocks CI.
	CustomChecks []codebaseCustomCheckWire `json:"custom_checks,omitempty"`
	// OutsideTargetOmitted counts the candidates the runs dropped as located
	// outside their unit. Ignored lists the findings that match findings you
	// ignored, when any does. Findings are in rank order.
	OutsideTargetOmitted   int                          `json:"outside_target_candidates_omitted"`
	Ignored                *localreview.IgnoredFindings `json:"ignored_findings,omitempty"`
	Findings               []codebaseFindingWire        `json:"findings"`
	ComprehensiveClearance bool                         `json:"comprehensive_clearance"`
	// TrackedDropped counts the tracked codebase findings, closed ones
	// first, that keeping this review's pushed out of the store's bound.
	TrackedDropped int `json:"tracked_findings_dropped"`
	// partialCheckout is set when a run could not read the whole source of
	// a partial clone.
	partialCheckout bool
	// summaries are what each run's result says of the kept codebase
	// summary, and reached reports a run with a finder context.
	summaries []*localreview.CodebaseSummary
	reached   bool
	// maxUnits, checksRun, tokenRatios and routes are for the record: the
	// unit limit and the checks asked for, what the units were sized with,
	// and the setup's routes.
	maxUnits    int
	checksRun   bool
	tokenRatios []tokenRatioRoute
	routes      []reviewapp.Route
}

// codebaseUnitWire is one unit of the plan: what it holds, its state and
// its members' runs.
type codebaseUnitWire struct {
	ID     string `json:"unit_id"`
	Config bool   `json:"config"`
	Module string `json:"module"`
	Score  int64  `json:"score"`
	Bytes  int    `json:"bytes"`
	// Ranges are in order of path and line.
	Ranges []codebaseRangeWire `json:"ranges"`
	// State is reviewed or left_out; Reason is the stop reason of a unit
	// left out.
	State  string `json:"state"`
	Reason string `json:"reason,omitempty"`
	// Members are the unit's runs, in member order.
	Members []codebaseMemberWire `json:"members"`
	// labels, independence and findings are the members and verified
	// findings of the runs that succeeded, aligned.
	labels, independence []string
	findings             [][]localreview.ReportFinding
	// customChecks are the general review's answers.
	customChecks []localreview.CustomCheck
}

type codebaseRangeWire struct {
	Path      string `json:"path"`
	StartLine int    `json:"start_line"`
	EndLine   int    `json:"end_line"`
	Part      int    `json:"part"`
	Parts     int    `json:"parts"`
}

// codebaseMemberWire is one member's run of a unit.
type codebaseMemberWire struct {
	// Member is general or a specialist's profile ID.
	Member string `json:"member"`
	// Status is the run's result status, or not_run for a run the stop left
	// out; the others are the run's result's.
	Status        string `json:"status"`
	RunStatus     string `json:"run_status,omitempty"`
	Failure       string `json:"failure,omitempty"`
	FailureTask   string `json:"failure_task,omitempty"`
	FailureDetail string `json:"failure_detail,omitempty"`
	ReviewRunID   string `json:"review_run_id,omitempty"`
	// VerifiedFindings counts the run's verified findings, and
	// OutsideTargetOmitted the candidates it dropped as located outside the
	// unit.
	VerifiedFindings     int `json:"verified_findings"`
	OutsideTargetOmitted int `json:"outside_target_candidates_omitted"`
	// ReservedMicroUSD is what the run held against the cost cap, and
	// SpentMicroUSD what it cost: the settled cost when UsageKnown,
	// otherwise its upper bound.
	ReservedMicroUSD uint64 `json:"reserved_micro_usd"`
	SpentMicroUSD    uint64 `json:"spent_micro_usd"`
	UsageKnown       bool   `json:"usage_known"`
	// Reused marks a run that sent nothing because a stored result of a run
	// with its reuse key stood in for it; its status and counts are the
	// stored run's.
	Reused bool `json:"reused,omitempty"`
	// failureHint explains a run that did not finish, and generationRoute
	// is the record of its finder's route.
	failureHint, generationRoute string
}

// codebaseFindingWire is one finding of a codebase review: a merged finding
// of the members of one unit, with the unit and its module.
type codebaseFindingWire struct {
	Unit   string `json:"unit_id"`
	Module string `json:"module"`
	// Origin is existing: found in the code at HEAD.
	Origin string `json:"origin"`
	// Key is the tracked key, which later codebase reviews keep for the same
	// defect, and baseline its SARIF baseline state.
	Key      string `json:"key"`
	baseline string
	// The fields of a review set's finding.
	setFindingWire
	// config marks a finding of a unit of repository configuration.
	config bool
}

// codebaseCoverageWire counts the files and bytes of the units whose every
// run finished, and those of every unit of the plan.
type codebaseCoverageWire struct {
	Files        int `json:"files"`
	Bytes        int `json:"bytes"`
	PlannedFiles int `json:"planned_files"`
	PlannedBytes int `json:"planned_bytes"`
}

type codebaseLeftOutWire struct {
	Reason string   `json:"reason"`
	Files  int      `json:"files"`
	Paths  []string `json:"paths"`
}

// codebaseEstimateWire is the estimate shown before the review started.
type codebaseEstimateWire struct {
	Requests         int    `json:"requests"`
	Retries          int    `json:"retries"`
	ExpectedMicroUSD uint64 `json:"expected_micro_usd"`
	MostMicroUSD     uint64 `json:"most_micro_usd"`
	PriceUnknown     int    `json:"price_unknown_requests"`
	Costless         int    `json:"costless_requests"`
}

func codebaseEstimateOf(e spending.Estimate) codebaseEstimateWire {
	return codebaseEstimateWire{Requests: e.Requests, Retries: e.Retries, ExpectedMicroUSD: e.ExpectedMicroUSD, MostMicroUSD: e.MostMicroUSD, PriceUnknown: e.PriceUnknown, Costless: e.Costless}
}

// codebaseStopWire says why the review stopped before its last run, after
// how many units whose every run finished, and in a line for people.
type codebaseStopWire struct {
	Reason    string `json:"reason"`
	UnitsDone int    `json:"units_done"`
	Message   string `json:"message"`
}

// newCodebaseReview starts the report of a review of plan by members.
func newCodebaseReview(plan codebaseplan.Plan, members []review.ContextSpecialist) *codebaseReview {
	r := &codebaseReview{Contract: codebaseReviewContract, Version: codebaseReviewVersion, HeadAlgorithm: plan.Head.Algorithm(), HeadDigest: plan.Head.Digest(), Path: plan.Path, PlanDigest: plan.Digest,
		Members: []string{}, Units: make([]codebaseUnitWire, 0, len(plan.Units)), LeftOut: []codebaseLeftOutWire{}, Incomplete: append([]string{}, plan.Incomplete...),
		RankingComplete: plan.RankingComplete(), FactsComplete: plan.FactsComplete(), Findings: []codebaseFindingWire{}}
	for _, specialist := range members {
		r.Members = append(r.Members, memberLabel(specialist))
	}
	for _, unit := range plan.Units {
		wire := codebaseUnitWire{ID: unit.ID, Config: unit.Config, Module: unit.Module, Score: unit.Score, Bytes: unit.Bytes, Ranges: []codebaseRangeWire{}, Members: []codebaseMemberWire{}}
		for _, value := range unit.Ranges {
			wire.Ranges = append(wire.Ranges, codebaseRangeWire{Path: value.Path, StartLine: value.StartLine, EndLine: value.EndLine, Part: value.Part, Parts: value.Parts})
		}
		r.Units = append(r.Units, wire)
	}
	for _, left := range plan.LeftOut {
		r.LeftOut = append(r.LeftOut, codebaseLeftOutWire{Reason: left.Reason, Files: left.Files, Paths: append([]string{}, left.Paths...)})
	}
	r.Coverage.PlannedFiles, r.Coverage.PlannedBytes = codebasePlanSize(plan.Units)
	return r
}

// codebaseMemberOf is the run of specialist as a report holds it.
func codebaseMemberOf(specialist review.ContextSpecialist, outcome codebaseRunOutcome) codebaseMemberWire {
	wire := codebaseMemberWire{Member: memberLabel(specialist), ReservedMicroUSD: outcome.reserved, SpentMicroUSD: outcome.spent, UsageKnown: outcome.known}
	report, err := outcome.result.Report()
	wire.generationRoute = report.GenerationRoute
	stored := outcome.reused
	switch {
	case stored != nil:
		wire.Status, wire.RunStatus, wire.Reused, wire.ReviewRunID = stored.Status, "succeeded", true, report.ReviewRunID
		wire.VerifiedFindings, wire.OutsideTargetOmitted = stored.VerifiedFindings, stored.OutsideTargetOmitted
	case err != nil:
		wire.Status, wire.RunStatus = "failed", "unknown"
	default:
		wire.Status, wire.RunStatus, wire.Failure, wire.FailureTask, wire.FailureDetail = report.Status, report.RunStatus, report.Failure, report.FailureTask, report.FailureDetail
		wire.ReviewRunID, wire.failureHint = report.ReviewRunID, report.FailureHint
		wire.VerifiedFindings, wire.OutsideTargetOmitted = len(report.Findings), report.OutsideTargetOmitted
	}
	return wire
}

// addRun records the run of specialist on the unit at index, and returns
// it as recorded.
func (r *codebaseReview) addRun(index int, specialist review.ContextSpecialist, outcome codebaseRunOutcome) codebaseMemberWire {
	unit := &r.Units[index]
	wire := codebaseMemberOf(specialist, outcome)
	unit.Members = append(unit.Members, wire)
	r.OutsideTargetOmitted += wire.OutsideTargetOmitted
	r.partialCheckout = r.partialCheckout || outcome.partialCheckout
	if stored := outcome.reused; stored != nil {
		r.RunsReused++
		r.summaries, r.reached = append(r.summaries, stored.CodebaseSummary), true
		unit.customChecks = append(unit.customChecks, stored.CustomChecks...)
		unit.add(wire.Member, stored.Independence, stored.findings())
		return wire
	}
	unit.customChecks = append(unit.customChecks, outcome.customChecks...)
	if outcome.sent {
		r.RunsSent++
	}
	if outcome.notStored {
		r.NotStored++
	}
	if outcome.indexMissing {
		r.WithoutIndex++
	}
	if report, err := outcome.result.Report(); err == nil {
		r.summaries, r.reached = append(r.summaries, report.CodebaseSummary), r.reached || report.ContextIdentity != ""
		if report.RunStatus == "succeeded" {
			unit.add(wire.Member, report.Independence, report.Findings)
		}
	}
	return wire
}

// add keeps the verified findings of a run that succeeded for the merge.
func (u *codebaseUnitWire) add(label, independence string, findings []localreview.ReportFinding) {
	u.labels, u.independence, u.findings = append(u.labels, label), append(u.independence, independence), append(u.findings, findings)
}

// finish completes the report once the runs are done: the estimate, what
// the runs spent against costCap, which given says --max-cost set, the
// coverage, the merged findings and the judgement.
func (r *codebaseReview) finish(estimate spending.Estimate, costCap *spending.Cap, given bool) {
	r.Estimate = codebaseEstimateOf(estimate)
	r.SpentMicroUSD, r.SpentExact = costCap.Spent()
	// A run whose session did not close still holds its reservation.
	if held := costCap.Held(); held > 0 {
		r.SpentMicroUSD, r.SpentExact = spending.Sum(r.SpentMicroUSD, held), false
	}
	if limit, limited := costCap.Limit(); limited {
		r.CapMicroUSD = &limit
	}
	r.CapGiven = given
	paths := map[string]bool{}
	for _, unit := range r.Units {
		if !unit.finished() {
			continue
		}
		r.Coverage.Bytes += unit.Bytes
		for _, value := range unit.Ranges {
			paths[value.Path] = true
		}
	}
	r.Coverage.Files = len(paths)
	r.merge()
	r.judge()
}

// withSummary records what the runs did with the kept codebase summary
// selection describes; nil for a review without an index.
func (r *codebaseReview) withSummary(selection *localreview.CodebaseSummary) {
	if selection != nil {
		r.CodebaseSummary = localreview.CombineCodebaseSummary(selection, r.summaries, r.reached)
	}
}

// merge merges the findings of each unit's members with the rule a review
// set uses (mergeVerifiedFindingsWithIndependence), then ranks the findings
// of every unit together (localreview.RankFindings). Findings of two units
// never merge: each anchors in its own unit.
func (r *codebaseReview) merge() {
	var all []codebaseFindingWire
	for _, unit := range r.Units {
		if len(unit.findings) == 0 {
			continue
		}
		merged, _ := mergeVerifiedFindingsWithIndependence(unit.labels, unit.independence, unit.findings)
		for _, finding := range merged {
			all = append(all, codebaseFindingWire{Unit: unit.ID, Module: unit.Module, Origin: finding.report.Origin, setFindingWire: finding, config: unit.Config})
		}
	}
	groups := make([]localreview.MergedFinding, len(all))
	for i, finding := range all {
		groups[i] = finding.merged
	}
	ranks := map[string]int{}
	for _, group := range localreview.RankFindings(groups) {
		ranks[group.Finding.Identity] = group.Rank
	}
	for i := range all {
		all[i].Rank = ranks[all[i].FindingIdentity]
		all[i].merged.Rank = all[i].Rank
	}
	slices.SortStableFunc(all, func(a, b codebaseFindingWire) int { return cmp.Compare(a.Rank, b.Rank) })
	r.Findings = append(r.Findings[:0], all...)
}

// judge sets the status and the CI disposition as a review set's: a review
// that stopped early or has a run that did not finish is incomplete, takes
// the status of its worst run or of its stop, and is blocked by a refusal or
// a high or critical finding; a complete review with findings is blocked by
// a medium or higher one. As a failed specialist does not fail a set whose
// general review finished, runs that failed do not fail a review that ran
// to its end and finished another run: it is judged by its findings and
// stays incomplete. Nor do they change the status of a stop once a run
// finished. A failed error-mode custom check blocks any review.
func (r *codebaseReview) judge() {
	complete, worst, stopped, clean, finished := r.Stop == nil, "", "", true, false
	if r.Stop != nil {
		stopped = map[string]string{codebaseStopCap: "refused", codebaseStopLimit: "refused", codebaseStopCanceled: "canceled", codebaseStopUnrecorded: "refused", codebaseStopUndrained: "failed"}[r.Stop.Reason]
	}
	for _, unit := range r.Units {
		for _, member := range unit.Members {
			clean = clean && member.Status == "no_candidates"
			if member.RunStatus == "succeeded" {
				finished = true
				continue
			}
			complete = false
			if setStatusRank(member.Status) > setStatusRank(worst) {
				worst = member.Status
			}
		}
	}
	if stopped != "" && (setStatusRank(stopped) > setStatusRank(worst) || worst == "failed" && finished) {
		worst = stopped
	}
	r.Complete = complete
	failedRuns := !complete && r.Stop == nil && worst == "failed" && finished
	switch {
	case !complete && !failedRuns:
		r.Status = cmp.Or(worst, "incomplete")
		r.CI = r.statusCI()
	case len(r.Findings) > 0:
		r.Status, r.CI = "findings", "inconclusive"
		if slices.ContainsFunc(r.Findings, func(finding codebaseFindingWire) bool { return finding.merged.Blocking() }) {
			r.CI = "blocked"
		}
	default:
		r.Status, r.CI = "incomplete", "inconclusive"
		if clean {
			r.Status = "no_candidates"
		}
	}
	if localreview.CustomChecksFailed(r.customChecks()) {
		r.CI = "blocked"
	}
}

// statusCI is the CI disposition of a review that its status judges, not
// its findings: blocked by a high or critical finding you do not ignore, a
// failed error-mode custom check or a refusal, an error after a failure, and
// inconclusive otherwise.
func (r codebaseReview) statusCI() string {
	if hasErrorSeverityFinding(r.setFindings()) || localreview.CustomChecksFailed(r.customChecks()) {
		return "blocked"
	}
	return cmp.Or(map[string]string{"failed": "error", "refused": "blocked"}[r.Status], "inconclusive")
}

func (r codebaseReview) setFindings() []setFindingWire {
	findings := make([]setFindingWire, 0, len(r.Findings))
	for _, finding := range r.Findings {
		findings = append(findings, finding.setFindingWire)
	}
	return findings
}

// exitCode applies the exit policy as a review set's exitCode does: 4
// blocked, 3 inconclusive, 1 error; findings and strict exit 0 only for a
// complete review whose error-mode custom checks were all answered and none
// failed, and always-zero once a run finished, as a set's once its
// general review did.
func (r codebaseReview) exitCode(policy localreview.ExitPolicy) int {
	code := 1
	switch r.CI {
	case "blocked":
		code = 4
	case "inconclusive":
		code = 3
	}
	switch policy {
	case localreview.ExitPolicyAlwaysZero:
		if slices.ContainsFunc(r.Units, func(unit codebaseUnitWire) bool {
			return slices.ContainsFunc(unit.Members, func(m codebaseMemberWire) bool { return m.RunStatus == "succeeded" })
		}) {
			return 0
		}
	case localreview.ExitPolicyFindings:
		if r.Complete && !hasErrorSeverityFinding(r.setFindings()) && !localreview.CustomChecksBlock(r.customChecks()) {
			return 0
		}
	case localreview.ExitPolicyStrict:
		if r.Complete && (r.Status == "no_candidates" || r.onlyIgnored()) && !localreview.CustomChecksBlock(r.customChecks()) {
			return 0
		}
	}
	return code
}

// onlyIgnored reports a review with findings that all match findings you
// ignored.
func (r codebaseReview) onlyIgnored() bool {
	return r.Status == "findings" && len(r.Findings) > 0 && !r.reported()
}

// ignore marks the findings that match findings you ignored, and each other
// finding with the key of an ignored finding it resembles, as a review set's
// are marked: reasons maps a finding identity to your reason, keys to its
// tracked key and resembles to the key it resembles. When no finding that
// is not ignored blocks and no error-mode custom check failed, a blocked
// review with findings becomes inconclusive, and a review its status judges
// is no longer blocked by its findings.
func (r *codebaseReview) ignore(keys, reasons, resembles map[string]string) {
	refs := make([]*setFindingWire, len(r.Findings))
	for index := range r.Findings {
		refs[index] = &r.Findings[index].setFindingWire
	}
	list, reported := ignoreFindings(refs, keys, reasons)
	resembleFindings(refs, resembles)
	if list == nil {
		return
	}
	r.Ignored = list
	switch {
	case r.Status != "findings":
		r.CI = r.statusCI()
	case r.CI == "blocked" && !localreview.CustomChecksFailed(r.customChecks()) && !slices.ContainsFunc(reported, localreview.MergedFinding.Blocking):
		r.CI = "inconclusive"
	}
}

// ignoredReasons maps the identity of each ignored finding to your reason.
func (r codebaseReview) ignoredReasons() map[string]string {
	reasons := map[string]string{}
	for _, finding := range r.Findings {
		if finding.Ignored {
			reasons[finding.FindingIdentity] = finding.IgnoreReason
		}
	}
	return reasons
}

// rankedGroups are the merged findings, in rank order, each on its own.
func (r codebaseReview) rankedGroups() []localreview.MergedFinding {
	groups := make([]localreview.MergedFinding, 0, len(r.Findings))
	for _, finding := range r.Findings {
		groups = append(groups, finding.merged)
	}
	return groups
}

// reported reports a review with a finding that is not ignored.
func (r codebaseReview) reported() bool {
	return slices.ContainsFunc(r.Findings, func(finding codebaseFindingWire) bool { return !finding.Ignored })
}

// writeCodebaseReview writes the report in format, json, sarif, text or
// markdown, with options for text and Markdown, and returns its exit code
// under policy.
func writeCodebaseReview(format string, policy localreview.ExitPolicy, options localreview.RenderOptions, r *codebaseReview, stdout, stderr io.Writer) int {
	var encoded []byte
	var err error
	switch format {
	case "text":
		encoded = renderCodebaseReviewText(*r, options)
	case "markdown":
		encoded = renderCodebaseReviewMarkdown(*r, options)
	case "sarif":
		encoded, err = encodeCodebaseReviewSARIF(*r)
	default:
		encoded, err = json.Marshal(r)
		encoded = append(encoded, '\n')
	}
	if err == nil {
		var n int
		n, err = stdout.Write(encoded)
		if err == nil && n != len(encoded) {
			err = io.ErrShortWrite
		}
	}
	if err != nil {
		fmt.Fprintln(stderr, "write result: failed")
		return 1
	}
	return r.exitCode(policy)
}

// encodeCodebaseReviewSARIF writes the report as one SARIF run, as a review
// set's is written: each finding a result with its tracked key as a partial
// fingerprint, its baseline state and its origin. A review that did not
// finish says so in an error notification. A log over maxDiagnosticSARIFBytes
// keeps the top-ranked results that fit and counts the rest in a warning
// notification.
func encodeCodebaseReviewSARIF(r codebaseReview) ([]byte, error) {
	kept := mostThatFit(len(r.Findings), func(count int) bool {
		encoded, err := encodeCodebaseReviewSARIFOf(r, count)
		return err == nil && len(encoded)+1 <= maxDiagnosticSARIFBytes
	})
	encoded, err := encodeCodebaseReviewSARIFOf(r, kept)
	if err != nil {
		return nil, err
	}
	if len(encoded)+1 > maxDiagnosticSARIFBytes {
		return nil, fmt.Errorf("codebase review SARIF exceeds %d-byte limit", maxDiagnosticSARIFBytes)
	}
	return append(encoded, '\n'), nil
}

// encodeCodebaseReviewSARIFOf encodes the SARIF log of r with its count
// top-ranked findings as results.
func encodeCodebaseReviewSARIFOf(r codebaseReview, count int) ([]byte, error) {
	runStatus := "succeeded"
	if !r.Complete {
		runStatus = codebaseNotRun
		for _, unit := range r.Units {
			if index := slices.IndexFunc(unit.Members, func(m codebaseMemberWire) bool { return m.RunStatus != "" && m.RunStatus != "succeeded" }); index >= 0 {
				runStatus = unit.Members[index].RunStatus
				break
			}
		}
	}
	report := localreview.Report{Status: r.Status, CIDisposition: r.CI, RunStatus: runStatus, Limitations: append([]string{}, r.Incomplete...), HeadRevision: r.HeadDigest,
		Findings: []localreview.ReportFinding{}, Omissions: []localreview.ReportOmission{}, CustomChecks: r.customChecks()}
	if r.Stop != nil {
		report.Failure = r.Stop.Reason
	}
	if r.Ignored != nil {
		report.Ignored = append([]localreview.IgnoredFinding{}, r.Ignored.Findings...)
	}
	contributors, keys, findings := map[string][]string{}, map[string]string{}, map[string]codebaseFindingWire{}
	for _, finding := range r.Findings[:count] {
		value := finding.report
		value.Rank, value.DuplicateOf, value.PreExisting, value.UnprovenOrigin = finding.Rank, "", finding.PreExisting, finding.UnprovenOrigin
		report.Findings = append(report.Findings, value)
		if len(r.Members) > 1 {
			contributors[finding.FindingIdentity] = finding.contributorLabels()
		}
		keys[finding.FindingIdentity], findings[finding.FindingIdentity] = finding.Key, finding
	}
	log, err := buildModelReviewSARIFWithContributors(report, contributors, keys)
	if err != nil {
		return nil, err
	}
	results := log.Runs[0].Results
	for index := range results {
		finding := findings[results[index].Fingerprints["daYuVerifiedFindingId/v1"]]
		results[index].BaselineState, results[index].Properties.Origin = finding.baseline, finding.Origin
	}
	invocation := &log.Runs[0].Invocations[0]
	if !r.Complete {
		invocation.ToolExecutionNotifications = []sarifNotification{{Level: "error", Message: sarifMessage{Text: "Not every unit of the codebase review was reviewed to the end (status=" + r.Status + "); the results list only verified findings of the runs that finished. This is not a clean result."}}}
		_, _, unevaluated := customCheckSARIFResults(report.CustomChecks)
		invocation.ToolExecutionNotifications = append(invocation.ToolExecutionNotifications, unevaluated...)
	}
	if left := len(r.Findings) - count; left > 0 {
		invocation.ToolExecutionNotifications = append(invocation.ToolExecutionNotifications, sarifNotification{Level: "warning", Message: sarifMessage{Text: fmt.Sprintf("The log keeps the %d top-ranked of the review's %d findings; the %d lowest-ranked do not fit its %d-byte bound. The JSON report lists every finding.", count, len(r.Findings), left, maxDiagnosticSARIFBytes)}})
	}
	encoded, err := json.Marshal(log)
	if err != nil {
		return nil, fmt.Errorf("encode codebase review SARIF: %w", err)
	}
	return encoded, nil
}

// mostThatFit is the largest count, at most n, of leading items for which
// fits holds; fits must hold for every count below one it holds for. It is
// zero when none fits.
func mostThatFit(n int, fits func(count int) bool) int {
	if fits(n) {
		return n
	}
	return sort.Search(n, func(count int) bool { return !fits(count + 1) })
}

// codebaseSummaryItem is one line of a report's summary.
type codebaseSummaryItem struct {
	label, value string
}

// summary is what text and Markdown say before the findings: what was
// reviewed and left out, the cost, why the review stopped, the candidates
// dropped outside their unit and what left the plan incomplete.
func (r codebaseReview) summary() []codebaseSummaryItem {
	where := "the whole codebase"
	if r.Path != "." {
		where = r.Path
	}
	reviewed, leftOut := 0, 0
	for _, unit := range r.Units {
		if unit.State == codebaseUnitLeftOut {
			leftOut++
		} else {
			reviewed++
		}
	}
	items := []codebaseSummaryItem{
		{"reviewed", fmt.Sprintf("%s at %s: %d of %d units; %d of %d files and %d of %d bytes in units whose every run finished", where, initShort(r.HeadDigest), reviewed, len(r.Units), r.Coverage.Files, r.Coverage.PlannedFiles, r.Coverage.Bytes, r.Coverage.PlannedBytes)},
		{"reviewers", strings.Join(r.Members, ", ")},
	}
	if leftOut > 0 && r.Stop != nil {
		items = append(items, codebaseSummaryItem{"units left out", fmt.Sprintf("%d (%s)", leftOut, codebaseStopWords[r.Stop.Reason])})
	}
	if text := r.leftOutText(); text != "" {
		items = append(items, codebaseSummaryItem{"files left out", text})
	}
	items = append(items, codebaseSummaryItem{"cost", r.costText()})
	if r.RunsReused > 0 || r.StoredUnreadable > 0 {
		text := fmt.Sprintf("%d run%s sent nothing: a stored result of the same request stood in", r.RunsReused, initPlural(r.RunsReused))
		if r.StoredUnreadable > 0 {
			text += fmt.Sprintf("; %d stored result%s could not be read and %s not used", r.StoredUnreadable, initPlural(r.StoredUnreadable), map[bool]string{true: "was", false: "were"}[r.StoredUnreadable == 1])
		}
		items = append(items, codebaseSummaryItem{"reused", text})
	}
	if r.NotStored > 0 {
		items = append(items, codebaseSummaryItem{"not stored", r.notStoredText()})
	}
	if r.WithoutIndex > 0 {
		items = append(items, codebaseSummaryItem{"without index context", fmt.Sprintf("%d run%s got no context from the repository index; a later review sends %s again", r.WithoutIndex, initPlural(r.WithoutIndex), map[bool]string{true: "it", false: "them"}[r.WithoutIndex == 1])})
	}
	if r.Stop != nil {
		items = append(items, codebaseSummaryItem{"stopped", r.Stop.Message})
	}
	if r.RepositoryChecks != nil {
		items = append(items, codebaseSummaryItem{"repository checks", codebaseChecksText(r.RepositoryChecks)})
	}
	if r.OutsideTargetOmitted > 0 {
		items = append(items, codebaseSummaryItem{"candidates omitted", fmt.Sprintf("%d located outside the reviewed files", r.OutsideTargetOmitted)})
	}
	if r.TrackedDropped > 0 {
		items = append(items, codebaseSummaryItem{"tracking", fmt.Sprintf("%d older tracked finding%s, closed ones first, no longer kept: at most %d are tracked", r.TrackedDropped, initPlural(r.TrackedDropped), findingtrack.MaxFindings)})
	}
	if !r.RankingComplete {
		text := strings.Join(r.Incomplete, ", ")
		if !r.FactsComplete {
			text += "; the facts of each unit are incomplete too"
		}
		items = append(items, codebaseSummaryItem{"ranking incomplete", text})
	}
	return items
}

// leftOutText words the files left out by reason.
func (r codebaseReview) leftOutText() string {
	files := make([]codebaseplan.LeftOut, 0, len(r.LeftOut))
	for _, left := range r.LeftOut {
		files = append(files, codebaseplan.LeftOut{Reason: left.Reason, Files: left.Files})
	}
	return codebaseplan.LeftOutText(files)
}

// notStoredText says how many run results could not be stored.
func (r codebaseReview) notStoredText() string {
	return fmt.Sprintf("%d run result%s could not be stored, so a later review sends %s again", r.NotStored, initPlural(r.NotStored), map[bool]string{true: "that run", false: "those runs"}[r.NotStored == 1])
}

// costText says what the review was expected to cost, what it spent and
// its cap.
func (r codebaseReview) costText() string {
	expected := "expected nothing"
	if r.Estimate.Costless != r.Estimate.Requests {
		expected = fmt.Sprintf("expected about %s, at most %s", spending.FormatUSD(r.Estimate.ExpectedMicroUSD), spending.FormatUSD(r.Estimate.MostMicroUSD))
	}
	spent := "spent " + spending.FormatUSD(r.SpentMicroUSD)
	if !r.SpentExact {
		spent = "spent up to " + spending.FormatUSD(r.SpentMicroUSD)
	}
	limit := "no cap"
	switch {
	case r.CapMicroUSD != nil && r.CapGiven:
		limit = "cap " + spending.FormatUSD(*r.CapMicroUSD) + " (--max-cost)"
	case r.CapMicroUSD != nil:
		limit = "cap " + spending.FormatUSD(*r.CapMicroUSD)
	}
	return expected + "; " + spent + "; " + limit
}

// unfinished lists the runs that did not finish, by unit and member, with
// what ended each and its hint.
func (r codebaseReview) unfinished() [][3]string {
	var runs [][3]string
	for _, unit := range r.Units {
		for _, member := range unit.Members {
			if member.Status == codebaseNotRun || member.RunStatus == "succeeded" {
				continue
			}
			runs = append(runs, [3]string{unit.ID + " " + member.Member, codebaseMemberProblem(member), member.failureHint})
		}
	}
	return runs
}

// codebaseMemberProblem says how a run that did not finish ended: its status
// and its failure.
func codebaseMemberProblem(member codebaseMemberWire) string {
	if member.Failure == "" {
		return member.Status
	}
	return member.Status + ": " + localreview.FailureLine(member.Failure, member.FailureTask, member.FailureDetail)
}

// codebaseModule is one module's findings for text and Markdown.
type codebaseModule struct {
	name   string
	groups []localreview.MergedFinding
}

// modules returns the findings you did not ignore by module, the modules in
// the order of their best-ranked finding, near-identical findings at several
// places shown once (codebaseGroups).
func (r codebaseReview) modules() []codebaseModule {
	var sections []codebaseModule
	index := map[string]int{}
	reported := slices.DeleteFunc(slices.Clone(r.Findings), func(finding codebaseFindingWire) bool { return finding.Ignored })
	for _, finding := range codebaseGroups(reported) {
		name := codebaseModuleText(finding.Module, finding.config)
		i, ok := index[name]
		if !ok {
			i = len(sections)
			index[name] = i
			sections = append(sections, codebaseModule{name: name})
		}
		sections[i].groups = append(sections[i].groups, finding.merged)
	}
	return sections
}

// codebaseGroups returns findings, in rank order, with each finding whose
// defect statement is near-identical to a better-ranked one's
// (localreview.NearIdentical), at the same level and of a compatible
// category, shown as one more place of that one
// (localreview.MergedFinding.Elsewhere).
func codebaseGroups(findings []codebaseFindingWire) []codebaseFindingWire {
	var groups []codebaseFindingWire
	var statements []localreview.DefectStatement
	for _, finding := range findings {
		statement := localreview.DefectStatementTokens(finding.Title, finding.Claim)
		joined := false
		for i := range groups {
			kept := groups[i].merged.Finding
			if kept.Level() == finding.merged.Finding.Level() && localreview.CompatibleCategories(kept.Category, finding.Category) && localreview.NearIdentical(statements[i], statement) {
				groups[i].merged.Elsewhere = append(groups[i].merged.Elsewhere, finding.merged.Finding)
				joined = true
				break
			}
		}
		if !joined {
			groups = append(groups, finding)
			statements = append(statements, statement)
		}
	}
	return groups
}

// codebaseModuleText names a module in a report: the root of its files, or
// repository configuration for a unit of configuration files.
func codebaseModuleText(module string, config bool) string {
	if config {
		return "repository configuration"
	}
	return cmp.Or(module, ".")
}

// contributors returns the review set's contributor labels when several
// members review each unit, and nil otherwise.
func (r codebaseReview) contributors() func(localreview.MergedFinding) []string {
	if len(r.Members) > 1 {
		return setContributors
	}
	return nil
}

// renderCodebaseReviewText writes the report for people: the status, the
// summary, the runs that did not finish, then the findings by module in rank
// order. options.Verbose adds a line for each unit.
func renderCodebaseReviewText(r codebaseReview, options localreview.RenderOptions) []byte {
	var buffer bytes.Buffer
	fmt.Fprintf(&buffer, "status: %s\nci: %s\n", r.Status, r.CI)
	for _, item := range r.summary() {
		fmt.Fprintf(&buffer, "%s: %s\n", item.label, item.value)
	}
	buffer.WriteString(localreview.CodebaseSummaryText(r.CodebaseSummary))
	if options.Verbose {
		for _, unit := range r.Units {
			fmt.Fprintf(&buffer, "unit: %s module=%s state=%s ranges=%d bytes=%d\n", unit.ID, codebaseModuleText(unit.Module, unit.Config), cmp.Or(unit.Reason, unit.State), len(unit.Ranges), unit.Bytes)
		}
	}
	for _, run := range r.unfinished() {
		fmt.Fprintf(&buffer, "not finished: %s (%s)\n", run[0], run[1])
		if run[2] != "" {
			fmt.Fprintf(&buffer, "hint: %s: %s\n", run[0], run[2])
		}
	}
	for _, entry := range codebaseChecksEntries(r.RepositoryChecks) {
		fmt.Fprintf(&buffer, "check at HEAD: %s: %s\n", entry[0], entry[1])
	}
	buffer.WriteString(r.customChecksText())
	if !r.reported() {
		buffer.WriteString("confirmed findings (ranked): 0\n")
	}
	options.Ignored = r.ignoredReasons()
	for _, module := range r.modules() {
		fmt.Fprintf(&buffer, "module: %s\n", module.name)
		buffer.WriteString(localreview.FindingsText(module.groups, options, r.contributors()))
	}
	buffer.WriteString(localreview.IgnoredText(r.rankedGroups(), options, r.contributors()))
	if !r.Complete {
		buffer.WriteString("incomplete: not every unit was reviewed to the end; the findings come only from the runs that finished, so this is not a clean result\n")
	}
	buffer.WriteString("comprehensive clearance: false\n")
	return buffer.Bytes()
}

// renderCodebaseReviewMarkdown renders the report as a summary comment: the
// status, the summary, the runs that did not finish, then the findings by
// module in rank order.
func renderCodebaseReviewMarkdown(r codebaseReview, options localreview.RenderOptions) []byte {
	var buffer bytes.Buffer
	buffer.WriteString("## Da Yu codebase review\n\n")
	fmt.Fprintf(&buffer, "**Status:** %s · **CI:** %s · **Complete:** %t\n\n", localreview.MarkdownText(r.Status), localreview.MarkdownText(r.CI), r.Complete)
	for _, item := range r.summary() {
		fmt.Fprintf(&buffer, "- %s: %s.\n", strings.ToUpper(item.label[:1])+item.label[1:], localreview.MarkdownText(strings.TrimSuffix(item.value, ".")))
	}
	if sentence := localreview.CodebaseSummarySentence(r.CodebaseSummary); sentence != "" {
		fmt.Fprintf(&buffer, "- %s\n", localreview.MarkdownText(sentence))
	}
	for _, run := range r.unfinished() {
		fmt.Fprintf(&buffer, "- %s did not finish: %s.\n", localreview.MarkdownCode(run[0]), localreview.MarkdownText(run[1]))
	}
	buffer.WriteString(codebaseChecksMarkdown(r.RepositoryChecks))
	buffer.WriteString(r.customChecksMarkdown())
	if !r.reported() {
		buffer.WriteString("\n### Confirmed findings\n\nNone listed.\n")
	}
	options.Ignored = r.ignoredReasons()
	for _, module := range r.modules() {
		fmt.Fprintf(&buffer, "\n### Module %s\n", localreview.MarkdownCode(module.name))
		buffer.WriteString(localreview.FindingsMarkdown(module.groups, options, r.contributors()))
	}
	buffer.WriteString(localreview.IgnoredMarkdown(r.rankedGroups(), options, r.contributors()))
	if !r.Complete {
		buffer.WriteString("\nNot every unit was reviewed to the end; the findings come only from the runs that finished. This is not a clean result.\n")
	}
	buffer.WriteString(localreview.MarkdownFooter)
	return buffer.Bytes()
}
