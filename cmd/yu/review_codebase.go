package main

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	contexthandler "github.com/georgejieh/da-yu/handlers/context"
	targethandler "github.com/georgejieh/da-yu/handlers/target"
	"github.com/georgejieh/da-yu/internal/evidence"
	"github.com/georgejieh/da-yu/internal/repoconfig"
	"github.com/georgejieh/da-yu/internal/review"
	"github.com/georgejieh/da-yu/internal/wallclock"
	"github.com/georgejieh/da-yu/localreview"
	"github.com/georgejieh/da-yu/repoindex"
	"github.com/georgejieh/da-yu/runtimeconfig"
)

// maxCodebaseReadBytes bounds the file bytes a codebase review reads to pick
// the files of its unit, generated files included.
const maxCodebaseReadBytes = 64 << 20

// checkCodebaseReviewFlags refuses --path without --codebase, --codebase
// without --path, and --codebase with a flag a codebase review cannot honor.
func checkCodebaseReviewFlags(options latestReviewOptions, seen map[string]bool, stderr io.Writer) (int, bool) {
	if !options.codebase {
		if seen["path"] {
			fmt.Fprintln(stderr, "yu review: --path names the folder of a codebase review; give it with --codebase.")
			return 2, true
		}
		return 0, false
	}
	if options.path == "" {
		fmt.Fprintln(stderr, "yu review: --codebase needs --path DIR: for now it reviews one folder that fits one unit.")
		return 2, true
	}
	for _, name := range []string{"branch", "since-last", "last-commit", "base", "head", "uncommitted", "staged"} {
		if seen[name] {
			fmt.Fprintf(stderr, "yu review: --codebase reviews the code at HEAD, not a change, so it cannot be combined with --%s.\n", name)
			return 2, true
		}
	}
	for _, name := range []string{"checks", "model-checks"} {
		if seen[name] {
			fmt.Fprintf(stderr, "yu review: --codebase runs no checks, so it cannot be combined with --%s.\n", name)
			return 2, true
		}
	}
	if len(options.issues) > 0 {
		fmt.Fprintln(stderr, "yu review: --codebase reads no linked issue, so it cannot be combined with --issue.")
		return 2, true
	}
	for _, name := range []string{"specialists", "max-specialists"} {
		if seen[name] {
			fmt.Fprintf(stderr, "yu review: --codebase runs one reviewer, so it cannot be combined with --%s; --profile picks a specialist.\n", name)
			return 2, true
		}
	}
	if options.format == "sarif" || options.format == "brief" {
		fmt.Fprintf(stderr, "yu review: --codebase writes text, json or markdown; --format %s cannot show its findings yet.\n", options.format)
		return 2, true
	}
	return 0, false
}

// runCodebaseReview is `yu review --codebase --path DIR`: the code at HEAD
// under DIR, reviewed as existing code in one unit. A folder whose files do
// not fit one unit is refused before anything is sent. The review is not
// kept in the review history.
func runCodebaseReview(ctx context.Context, w *initWizard, repo repositorySetup, options latestReviewOptions, stdout, stderr io.Writer) int {
	w.say("%s", w.style.paint(initToneHeading, "Da Yu · review the codebase"))
	refuse := func(code int, text string) int {
		w.say("  %s %s", w.bad, text)
		return code
	}
	dir, ok := codebaseReviewDirectory(w.checkout, options.path)
	if !ok {
		return refuse(2, fmt.Sprintf("--path %s is not inside this repository. Nothing was sent.", terminalText(options.path, 200)))
	}
	source, err := resolveLocalCheckoutHead(ctx, w.checkout)
	if err != nil {
		return refuse(2, "HEAD names no commit to review in this checkout. Nothing was sent.")
	}
	head, err := evidence.NewRevisionIdentity(evidence.RevisionKindGitCommit, evidence.RevisionAlgorithm(source.algorithm), source.head)
	if err != nil {
		return refuse(2, "HEAD names no commit to review in this checkout. Nothing was sent.")
	}
	config, code := loadReviewConfig(ctx, w, source.head, source.head, options.ignoreConfig)
	if code != 0 {
		return code
	}
	if len(config.checks) > 0 {
		return refuse(2, fmt.Sprintf("%s lists custom checks, which a codebase review cannot answer yet. Nothing was sent. Run it with --ignore-config, or without the checks.", localreview.ReviewConfigPath))
	}
	if !options.strictnessSet {
		options.strictness = config.strictness
	}
	ctx = withReviewConfig(ctx, config)
	if sayMissingReviewKeys(w, repo.setup) {
		return 3
	}
	command := latestReviewCommand(repo.template, "HEAD", "HEAD", options)
	parsed, repository, _, _, err := parseLocalModelReview(command[3:])
	if err != nil {
		var unknown errUnknownModelReviewProfile
		if errors.As(err, &unknown) {
			return refuse(2, unknown.Error())
		}
		return refuse(2, "These flags cannot be combined with this setup's review (for example a --timeout over 15m). Nothing was sent.")
	}
	if parsed.investigation != "" || parsed.retainedMemory != "" {
		return refuse(2, "This setup's review runs as an investigation or with retained memory, which a codebase review does not support. Nothing was sent.")
	}
	if parsed.format == "sarif" {
		return refuse(2, "This setup's review writes SARIF, which cannot show a codebase review's findings yet. Nothing was sent. Pass --format text, json or markdown.")
	}
	if parsed.specialists.active() {
		w.say("  %s A codebase review runs the general review; this setup's specialists are not run.", w.wait)
		parsed.specialists = specialistRequest{}
	}
	parsed.codebase = true
	inventory, policy, err := runtimeconfig.LoadProtectedConfiguration(ctx, parsed.inventory, parsed.policy)
	if err != nil {
		return refuse(4, "The setup's routes or policy cannot be read. Nothing was sent. Run yu doctor.")
	}
	unitBytes := localreview.TargetUnitBytes(inventory, policy, loadTokenRatios(tokenRatiosPath(parsed.inventory)))
	index := openReviewIndexSession(ctx, parsed, head)
	if index == nil {
		return refuse(1, "The repository's Git objects cannot be read. Nothing was sent.")
	}
	unit, total, problem := codebaseUnit(ctx, index, head, dir, config.exclude, unitBytes)
	index.close()
	if problem != "" {
		return refuse(2, problem+" Nothing was sent.")
	}
	files := len(unit.Ranges())
	w.say("  Reviewing %s at %s as existing code: %d file%s, %d bytes.", terminalText(dir, 200), initShort(source.head), files, initPlural(files), total)
	w.say("  A review sends the selected source to %s.", repo.setup.destination())
	if allowed, _ := readChecksConsent(repo.directory, checksRepository(ctx, w.checkout)); allowed {
		w.say("  %s Repository checks are on, but a codebase review runs no checks.", w.wait)
	}
	learnings, unreadable := enabledLearnings(repository, w.checkout)
	if unreadable != "" {
		w.say("  %s %s", w.wait, unreadable)
	} else {
		ctx = withReviewLearnings(ctx, learnings)
	}
	w.say("  Running the review. This can take several minutes; press Ctrl-C to stop.")
	return runCodebaseUnit(ctx, w.bad, parsed, repository, unit, stdout, stderr)
}

// codebaseReviewDirectory is --path as a slash-separated path from the top
// of the checkout, "." for the top itself. It follows no link below the top:
// the folder is named by the path as given, from the shallowest of its
// ancestors that is the checkout's top folder. The path need not exist in
// the working tree; HEAD decides what is under it.
func codebaseReviewDirectory(checkout, value string) (string, bool) {
	absolute, err := filepath.Abs(value)
	if err != nil {
		return "", false
	}
	top, err := os.Stat(checkout)
	if err != nil {
		return "", false
	}
	found := ""
	for candidate := absolute; ; candidate = filepath.Dir(candidate) {
		if info, err := os.Stat(candidate); err == nil && os.SameFile(info, top) {
			found = candidate
		}
		if filepath.Dir(candidate) == candidate {
			break
		}
	}
	if found == "" {
		return "", false
	}
	relative, err := filepath.Rel(found, absolute)
	if err != nil {
		return "", false
	}
	return filepath.ToSlash(relative), true
}

// codebaseUnit lists the files under dir at head that a codebase review
// reviews: source and configuration files that are text, not empty, not
// generated, not left out by exclude or by the context's own exclusions,
// tests and vendored files never. Each file is one range. problem says why
// they do not fit one unit, or names a file the review cannot take yet;
// total is their size in bytes.
func codebaseUnit(ctx context.Context, session *indexSession, head evidence.RevisionIdentity, dir string, exclude []string, unitBytes int) (unit targethandler.Unit, total int, problem string) {
	shown := terminalText(dir, 200)
	tree, err := repoindex.NewGitTree(session.store, head)
	if err != nil {
		return unit, 0, "The files of HEAD could not be listed."
	}
	var paths, objects []string
	walk, err := tree.Walk(ctx, repoindex.DefaultBuildLimits().MaxEntries, func(e repoindex.TreeEntry) error {
		if e.Kind != repoindex.EntryFile || dir != "." && e.Path != dir && !strings.HasPrefix(e.Path, dir+"/") {
			return nil
		}
		if role := repoindex.ClassifyPath(e.Path); role != repoindex.RoleSource && role != repoindex.RoleConfig || !contexthandler.TargetablePath(e.Path) {
			return nil
		}
		if _, excluded := repoconfig.ExcludedBy(exclude, e.Path); excluded {
			return nil
		}
		if !review.ValidReviewTargetPath(e.Path) {
			problem = fmt.Sprintf("The path %s cannot be named in a review, so a codebase review cannot review it yet; leave it out with paths.exclude in %s.", terminalText(e.Path, 200), localreview.ReviewConfigPath)
			return errors.New(problem)
		}
		paths, objects = append(paths, e.Path), append(objects, e.Object)
		return nil
	})
	if problem != "" {
		return unit, 0, problem
	}
	if err != nil || walk.Truncated {
		return unit, 0, "The files of HEAD could not be listed."
	}
	var ranges []targethandler.Range
	next, read := 0, 0
	err = tree.ReadBlobs(ctx, func() (string, bool) {
		if next == len(objects) {
			return "", false
		}
		next++
		return objects[next-1], true
	}, func(content []byte, err error) error {
		if err != nil {
			problem = fmt.Sprintf("%s could not be read.", terminalText(paths[next-1], 200))
			return err
		}
		if read += len(content); read > maxCodebaseReadBytes {
			problem = fmt.Sprintf("The files under %s are over %d bytes to read; give a smaller folder with --path.", shown, maxCodebaseReadBytes)
			return errors.New(problem)
		}
		filePath := paths[next-1]
		if len(content) == 0 || !utf8.Valid(content) || bytes.IndexByte(content, 0) >= 0 || repoindex.ClassifyFile(filePath, content) == repoindex.RoleGenerated {
			return nil
		}
		if len(content) > unitBytes {
			problem = fmt.Sprintf("%s is %d bytes, over the %d bytes one unit of a codebase review holds with this setup's models; a codebase review cannot review a file that large yet.", terminalText(filePath, 200), len(content), unitBytes)
			return errors.New(problem)
		}
		if total += len(content); total > unitBytes {
			problem = fmt.Sprintf("The source files under %s are over %d bytes, the most one unit of a codebase review holds with this setup's models; give a smaller folder with --path.", shown, unitBytes)
			return errors.New(problem)
		}
		if len(ranges) == review.MaxReviewTargetFiles {
			problem = fmt.Sprintf("%s holds more than %d source files, the most one unit of a codebase review holds for now; give a smaller folder with --path.", shown, review.MaxReviewTargetFiles)
			return errors.New(problem)
		}
		parts, err := targethandler.SplitRanges(filePath, content, unitBytes)
		if err != nil {
			problem = fmt.Sprintf("%s could not be made into a range.", terminalText(filePath, 200))
			return err
		}
		ranges = append(ranges, parts...)
		return nil
	})
	if problem != "" {
		return unit, total, problem
	}
	if err != nil {
		return unit, total, "The files of HEAD could not be read."
	}
	if len(ranges) == 0 {
		return unit, 0, fmt.Sprintf("%s holds no source file to review at HEAD; tests and generated, vendored and excluded files are left out.", shown)
	}
	slices.SortFunc(ranges, func(a, b targethandler.Range) int {
		return cmp.Or(strings.Compare(a.Path, b.Path), cmp.Compare(a.StartLine, b.StartLine))
	})
	if unit, err = targethandler.NewUnit(head, "u1", ranges); err != nil {
		return unit, total, "The files could not be made into one unit."
	}
	return unit, total, ""
}

// runCodebaseUnit runs the review of one unit and writes its result, as a
// direct review of a change runs its one member. bad marks a refusal.
func runCodebaseUnit(ctx context.Context, bad string, options localModelReviewOptions, repository evidence.RepositoryIdentity, unit targethandler.Unit, stdout, stderr io.Writer) int {
	unstarted := func(status string) int {
		result, err := localreview.NewUnstartedSpecialistResult(status, options.objectStoreProfile, options.specialist)
		if err != nil {
			return 1
		}
		result = localreview.WithReviewTarget(localreview.WithReviewConfig(result, reviewConfigOf(ctx)), unit)
		return writeLocalModelResultWithOptions(options.format, options.exitPolicy, options.renderOptions(), result, stdout, stderr)
	}
	if progress := startReviewProgress(stderr); progress != nil {
		defer progress.stop()
		ctx = withReviewProgress(ctx, progress)
		stdout, stderr = stopWriter{progress, stdout}, progressWriter{progress, stderr}
	}
	execution, cancel := wallclock.WithTimeout(ctx, options.timeout)
	defer cancel()
	inputs, status := prepareLocalModelReview(execution, &options, repository, evidence.RevisionIdentity{}, evidence.RevisionIdentity{}, stderr)
	defer inputs.index.close()
	defer saveTokenRatios(ctx, inputs.tokensPath, inputs.tokens)
	if status == "" && inputs.head != unit.Head() {
		fmt.Fprintf(stderr, "  %s HEAD moved while the files to review were listed. Nothing was sent; run the review again.\n", bad)
		status = "refused"
	}
	if status != "" {
		return unstarted(status)
	}
	inputs.unit = &unit
	inputs.spending = newReviewSpending(inputs, options, stderr)
	inputs.chatGPT = newPlanReview(inputs, stderr)
	member, ok := runLocalModelReviewMember(ctx, execution, options, inputs, options.specialist, false)
	if !ok {
		return 1
	}
	if member.open != nil {
		closeMember(inputs, &member)
		inputs.chatGPT.finish(execution)
	}
	result := localreview.WithReviewConfig(member.result, reviewConfigOf(ctx))
	reviewProgressOf(ctx).finish()
	if member.partialCheckout {
		fmt.Fprintln(stderr, partialCheckoutHint)
	}
	inputs.spending.finish()
	return writeLocalModelResultWithOptions(options.format, options.exitPolicy, options.renderOptions(), result, stdout, stderr)
}
