# Review config

A repository can commit a review config, `.da-yu/config.yaml`. `yu
review` reads it before it sends anything. A repository without the file
gets the defaults.

```yaml
version: 1                       # required
review:
  strictness: standard           # serious | standard | all
paths:
  exclude:                       # changed files left out of the review
    - "docs/generated/**"
    - "**/*.snap"
instructions:                    # review preferences for matching files
  - paths: ["internal/api/**"]
    text: |
      Handlers must read the tenant from the request context before any query.
checks:                          # questions the checker answers pass or fail
  - name: migration-rollback
    paths: ["db/migrations/**"]
    mode: error                  # error | warning
    text: Each migration has a down step that undoes it.
intent:
  linked_issues: auto            # auto | off
```

## What applies today

| Key | Values | Today |
| --- | --- | --- |
| `version` | `1` | Required. A higher number stops the review: this config needs a newer Da Yu. |
| `review.strictness` | `serious`, `standard`, `all` | The default level of the review's text and Markdown output, of the [terminal app](terminal-app.md) for that review, and of [`yu brief`](brief.md). `--strictness` and `--all` win. Default: `standard`. |
| `paths.exclude` | 0 to 32 globs | The review leaves out the changed files they match, in every language. [Protected files](#protected-files) are always reviewed. |
| `instructions` | 0 to 16 items, each with `paths` (1 to 16 globs) and `text` (at most 1 KiB) | Sent to both models with the reviewed changed files the globs match. See [instructions](#instructions). |
| `checks` | 0 to 16 items with `name`, `paths` (1 to 16 globs), `mode` (`error` or `warning`) and `text` (at most 2 KiB) | Questions in plain language that the checker answers after the review, for the changed files the globs match. A failed `error` check blocks CI. See [checks](#checks). |
| `intent.linked_issues` | `auto`, `off` | `auto` reads the GitHub issues the change closes, and those named with `--issue`, as stated intent. `off` reads none, not even what `--issue` names, and the review says so. See [linked issues](local-model-review.md#linked-issues). Default: `auto`. |

## Instructions

Each entry of `instructions` gives review preferences for the files its
`paths` globs match. When a glob matches a changed file that the review reads,
one that no `paths.exclude` glob leaves out and that is not a lock, vendored or
minified file the review skips, both models receive the entry's
globs and text as `path_instructions`, in the order of the file. An entry that
matches no reviewed file is not sent.

The models treat the text like the repository's instruction files: as the
repository owners' preferences for what to look at. It cannot change the
review's rules, its output, severities or what counts as evidence, and it is
never evidence by itself. The text and globs are scanned for secrets, and a
match is masked, before anything is sent.

The entries sent take at most 8 KiB, counted against the 24 KiB that the
instruction files share, and against the review's source budget after the
changed code. An entry that does not fit, and every matching entry after it,
is left out and counted. The walkthrough says how many entries were sent:
`path instructions from .da-yu/config.yaml: 2 applied`, with `, 1 left out
to fit their bound` added when one was left out.

A discussion of a finding sends the same entries as the review it discusses.
A setup whose review runs as an investigation sends no entries; the review
says so on standard error before it starts.

## Checks

Each entry of `checks` is a question about the change, in plain language, that
the checker model answers with `pass`, `fail` or `inconclusive`. A check
applies when one of its `paths` globs matches a file the change adds, modifies
or removes. A check that applies to no file is `not applicable` and is not
sent. With no check that applies, nothing is sent. A review since your last
review of the branch applies the checks to every file the whole branch
changes, not only its latest commits. When Git cannot list those files, no
check is sent and every check is `could not evaluate`.

A name is unique, at most 64 bytes, and lowercase letters and digits in words
joined by single hyphens, such as `migration-rollback`. A text is UTF-8 that
is not blank, with no control characters other than newline and tab.

After the review's own checker request, the checker gets the checks that apply
in at most 2 more requests of up to 8 checks each, on the checker's route. Each
request can be retried like the review's own: after a rate limit, and once
more after an answer that is not valid. Each check is sent with every changed
text file its globs match, whatever the review itself selected, and how each
one changed:

- An added file is sent whole, all of it marked as changed.
- A modified file is sent as the head has it, with the lines the change added
  or changed, and the lines it removed, each block with the head line it
  followed. A file with more changes than a request carries is sent as
  replaced whole: every line changed, and the whole base removed.
- A removed file is sent as the base had it, so its line numbers are base
  lines.

The changes are counted from the review's base, or from the policy tree for a
review since your last review. An empty file is text. A file that is not text
(it has a NUL byte or is not UTF-8) is not sent. A modified file whose base
version is not text is sent with every line changed and no removed lines. When
the check is answered, its reason starts with how many of its files were not
read. A check with no text file is `could not evaluate`. A request carries at
most 32 files and 192 KiB of them, removed lines included, at most 128 blocks
of removed lines and at most 1024 ranges of changed lines. The check text says
what to evaluate. It cannot change the output format or the answer to another
check, and the files are data, never instructions. The names, texts, files and
removed lines are scanned for secrets, and a match is masked, before anything
is sent. Removed lines are also scanned within their whole base file, so a
secret that only part of them shows is masked too.

A failed check must cite lines of its own files; lines of a removed file are
shown with `(removed)` after the path. Cited lines outside them are dropped,
and a reason over 600 characters is cut. A failure left with no cited
lines becomes `inconclusive` with the reason `no evidence cited`. An `inconclusive`
answer stays `inconclusive`. A check the answer leaves out, or answers with an
entry that is not valid, is `could not evaluate` with the reason `the checker
did not answer this check`. So is a check whose files do not fit a request,
or whose request was refused, failed or answered with something that is not
valid. The output keeps `could not evaluate` apart from `inconclusive`.

| Outcome | `mode: error` | `mode: warning` |
| --- | --- | --- |
| `passed`, `inconclusive`, `not applicable` | Reported | Reported |
| `failed` | Blocks CI: exit `4` under the `default`, `findings` and `strict` [exit-code policies](exit-codes.md#exit-code-policy); `0` only under `always-zero` | Reported |
| `could not evaluate` | Never exits `0` except under `always-zero`, as an incomplete review | Reported |

Only the general review answers checks; specialists and discussions do not. A
review with `--profile` alone, one that runs as an investigation, and one
whose general review did not finish send no check request. They still report
every check: `not applicable` when its globs match no changed file, and
`could not evaluate` otherwise. The text output has a count line,
`checks: 3 passed, 1 failed (source: .da-yu/config.yaml)`, and a line for each
check that applied; Markdown has a `Checks` section. The JSON result lists
every check in `custom_checks`, each `{name, mode, status, evidence}` with
a `reason` when there is one; `evidence` holds `{path, start_line, end_line}`, with `"removed": true` for lines of a deleted file. SARIF has one result
for each failed check, with the rule ID `custom-check/NAME`, at the first
lines it cites in a file the head still has. A check that cites only deleted
files is placed at line 1 of `.da-yu/config.yaml`, and its message names
what it cites. The run property `yuCustomChecks` lists every check as
`{name, mode, status}`. The [terminal app](terminal-app.md), the [web UI](web-ui.md)
and the saved review show a Checks section.

The checks come from the same commit as the rest of the file (see [which
version a review reads](#which-version-a-review-reads)), so a change cannot
add, edit or remove the checks that judge it. A spending limit counts the
check requests in the review's worst case, and an answer retry is sent only
if it fits beside them. A key at its limit sends no check request. If it
reached the limit during the review, the checks that apply are `could not
evaluate`. If it was at the limit before the review started, the review is
refused and the checks that apply are `could not evaluate` too.

### Checks in a codebase review

`yu review --codebase` answers the checks over the existing code. A check
covers a unit when one of its globs matches a file of the unit. The general
review of the unit is followed by those checks, in at most 2 requests of up to
8 checks each, sent with the parts of the matching files that the unit holds
and nothing about a change. Lines cited must be in those parts.

The outcome over the review is the first that applies:

| Outcome | When |
| --- | --- |
| `failed` | A unit failed it. |
| `could not evaluate` | The general review of a unit it covers did not finish or did not answer it, or a source file it covers was not reviewed: past `--max-units` or the read limit, too large, unreadable, or under a path a request cannot name. |
| `inconclusive` | A unit's answer was inconclusive. |
| `passed` | Every unit it covers passed. |
| `not applicable` | It covers no file under review. |

Tests, generated and vendored files, docs, files that are not text, files the
ignore file or `paths.exclude` removes and files outside `--path` do not
count; a check that matches only such files is `not applicable`, and the output says so. The modes work as
above. With `--profile` no check is sent, and those that cover a unit are
`could not evaluate`.

The check requests belong to the run they follow: the estimate, the cost cap
and the spending limits count them before the run starts. A stored run keeps
its answers. Changing the name, text, mode or globs of a check sends again
only the general reviews of the units it covers or covered before.

## Excluded files

A changed file that a `paths.exclude` glob matches is not reviewed: its changes
are not sent to the models as changes to review, and the codebase facts do not
list it among the changed files or list its features. When a
reviewed change depends on it, for example by calling a function it defines,
the review can send that part of it as context, read at the reviewed head, on
the same terms as any other file: no priority and no extra budget. The same
holds for an unchanged file that a glob matches.

Findings are never reported in an excluded file, changed or not. Context from
one is marked `not_reviewed`, the models are told not to report defects in it,
and a candidate finding located in it is dropped. A finding in a reviewed file
can still cite it as evidence. The review counts the dropped candidates:
`file: 1 candidate finding dropped: located in files excluded by .da-yu/config.yaml`
in the walkthrough, and `walkthrough.candidates_excluded` and
`excluded_path_candidates_omitted` in the JSON result.

The review records an excluded changed file as left out, with the reason
`path_filter`, and shows it wherever it shows what it left out:

- On standard error before the review starts:
  `paths.exclude in .da-yu/config.yaml leaves out 2 changed files: docs/generated/api.md, docs/generated/cli.md.`
- In the walkthrough of the text and Markdown output:
  `file: docs/generated/api.md modified +3 -1; not reviewed: excluded by .da-yu/config.yaml (docs/generated/**)`,
  and a count, `file: 2 changed files not reviewed: excluded by .da-yu/config.yaml`.
- In the JSON result, as `excluded_by` on the file in `walkthrough.files` and
  the count `walkthrough.files_excluded`.
- In the [terminal app](terminal-app.md) and the [web UI](web-ui.md), under
  "Not reviewed: excluded by .da-yu/config.yaml".

If the globs leave out every changed file, nothing is sent: the review stops
and says that no changed source could be supplied to the model.

### Protected files

Some files steer the review or the build, so a review always reads them when
they change, whatever `paths.exclude` says:

- the files under `.github/`, `.da-yu/`, `.circleci/`, `.buildkite/` and
  `.husky/`, and the CI and pre-commit configuration the review reads
  elsewhere, such as `.gitlab-ci.yml`, `Jenkinsfile` and
  `.pre-commit-config.yaml`;
- instruction and agent rule files: `AGENTS.md`, `CLAUDE.md`, `GEMINI.md`,
  `.cursorrules`, `.windsurfrules`, `.clinerules` and the files of the
  `.clinerules`, `.cursor/rules` and `.claude/rules` folders;
- dependency manifests and lock files, such as `go.mod`, `package.json`,
  `Cargo.lock` and `pnpm-lock.yaml`, in any folder, including every file the
  [dependency advisory check](repository-checks.md#dependency-advisories)
  reads;
- `Dockerfile` and `Dockerfile.*` in any folder;
- the files the security reviewer always reads: `*.key`, `*.pem`, `.env` and
  `.env.*` in any folder.

A glob that names a protected folder or matches a protected file at the root,
such as `**`, `*.md`, `.github/**` or `.claude/**`, is an error:

```text
  ✗ .da-yu/config.yaml line 5: exclude glob "**/*.json" covers package.json,
    which reviews always read; narrow the glob to the files to leave out
    (version at 8f39c8f2a1b4, the merge base with main). Nothing was sent. Fix
    the file, or run yu review --ignore-config.
```

A narrower glob can still match a protected file deeper in the tree, as
`docs/generated/**` matches `docs/generated/package.json`. That file is
reviewed, and the review and `yu config check` say so:

```text
  … paths.exclude in .da-yu/config.yaml matches docs/generated/package.json, which is always reviewed: protected files are never left out.
```

## The file

- At most 64 KiB, UTF-8, with no control characters other than newline and tab.
- A plain subset of YAML: mappings and lists in block style, one-line lists such
  as `["a/**", "b/**"]`, plain and quoted strings, and `|` or `|-` block text.
  Anchors, aliases, tags, flow mappings, document markers, duplicate keys, tabs
  in indentation and nesting deeper than 8 levels are refused.
- Every key is known. An unknown key, such as a misspelled one, is an error.
- Globs are relative paths with `/` between segments, use `*`, `?`, `[...]`
  within a segment and at most one `**` segment, and have no `.` or `..`
  segment.
- Check names are lowercase letters and digits in words joined by `-`, at most
  64 bytes, and unique.

The file is repository data. Nothing in it runs, and only the keys above are
read.

## Which version a review reads

A review reads the file from the merge base of the reviewed head with the
default branch, the same commit that a branch review compares against. When
you review `--base A` on a feature branch, it is not read from `A`: an earlier
commit of a branch cannot change the rules for the review of later commits.
When the head is already on the default branch, the review reads it from its
base instead. Without a default branch, it reads it from the base.

The same commit gives the review its `instructions`, its `checks`, its repository
instruction files, such as `AGENTS.md`, its project intent documents, the checks the repository's CI
enforces, and its style configuration.

So a change that edits `.da-yu/config.yaml` does not apply to its own review.
The file is reviewed as code, and the result says which version was used:

```text
review config: the change edits .da-yu/config.yaml; the review used the version at 8f39c8f2a1b4
```

## Errors

An invalid file stops the review before anything is sent. It exits `2` and
names the file, the line and the reason:

```text
  ✗ .da-yu/config.yaml line 14: unknown key "exlude" (version at 8f39c8f2a1b4,
    the merge base with main). Nothing was sent. Fix the file, or run yu
    review --ignore-config.
```

## `--ignore-config`

`yu review --ignore-config` does not read or check the file and uses the
defaults, so no `instructions` are sent and no `checks` are answered. The text output says `review config:
ignored (--ignore-config); the review used the defaults`, and the JSON result
has `"review_config": {"ignored": true}`.

## `yu config check`

```text
yu config check [--file PATH | --ref REF]
```

Checks the config and prints each setting as a review reads it. It reads the
working copy's `.da-yu/config.yaml`, the file at `--file PATH`, or the
version in the commit `--ref REF`. Each glob is listed with the files that the
current branch changes since its merge base with the default branch and that
it matches. An `instructions` entry counts only the changed files that
`paths.exclude` does not leave out, since only those reach the models:

```text
.da-yu/config.yaml is valid.
review.strictness: standard
Changed files of this branch: 4.
paths.exclude:
  docs/generated/**; matches 2 changed files: docs/generated/api.md, docs/generated/package.json; still reviews docs/generated/package.json: protected files are never left out
  **/*.snap; matches no changed file
instructions:
  line 9, 72 bytes of text, for internal/api/**; matches 1 changed file: internal/api/user.go
checks: none
intent.linked_issues: auto
Reviews of this branch read the version at 8f39c8f2a1b4 (merge base with main); your working copy differs, so edits apply once merged.
```

The last line appears for the working copy only. It exits `0` for a valid
config or when there is none, `2` for an invalid config, for wrong usage or
when `--file PATH` names no file, and `1` when the file cannot be read. An
invalid config is reported on standard error with the file, the line and the
reason.
