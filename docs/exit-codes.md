# Exit codes

This page lists the exit codes of each `yu` command for scripts and CI
steps. The codes stay the same for a given command. Most commands use `0` for
success, `1` for a failure and `2` for wrong usage. Reviews and setup bootstrap
commands add `3` for work that is not finished and `4` for a refusal. A code
alone does not say which refusal or failure occurred, so read the output as
well. For a failed review, see [failure details](failure-details.md).

## Reviews

### `yu review` and `yu local-git model-review`

`yu review` runs the same review as `yu local-git model-review` with
the saved setup, and returns its code.

| Code | Meaning |
| --- | --- |
| `0` | Never by default, even when the review finds nothing, because a completed review is not a clearance. Only an [exit-code policy](#exit-code-policy) returns `0`. |
| `4` | The result is blocked: a confirmed medium, high or critical finding, a test regression the [repository checks](repository-checks.md) proved (also when the model review failed), a failed `error` [check](config.md#checks) of the review config, or a policy or resource refusal (a provider refused the request, a limit was reached, or a spending limit stopped the review). |
| `3` | The result is inconclusive: only low-severity or pre-existing findings, or findings you [ignored](review-state.md#ignoring-a-finding) (advisory), no candidates, incomplete coverage, an unsupported source, or a canceled review. For `yu review` alone, also when nothing was sent because there is no setup (run `yu init`), no earlier commit to compare with, no commits since your last review of the branch, a `--since-last` review that cannot run, or no API key (run `yu keys set NAME`). |
| `2` | Invalid usage, for example an unknown `--format` or a `--base` that is not a commit. For `yu review`, also an invalid [review config](config.md); nothing is sent. |
| `1` | The run failed (for example, a model reply could not be accepted or a provider failed temporarily), or the result could not be written. |

A review set (`--specialists`) merges the results of its members. Its exit code
is `4` when a member did not finish and the merged set has an introduced
finding of high or critical severity, when every member finished and the set
has an introduced finding of medium severity or higher, when a member was
refused, or when the repository checks proved a test regression. See
[the set table](local-model-review.md#specialist-review-set-opt-in).

A codebase review (`--codebase`) is judged the same way, with each run of
each unit as a member. A review that stopped at the cost cap, at a spending
limit or because spend could not be recorded exits `4`, and one that was
canceled `3` unless a high or critical finding blocks it; a run that failed
earlier changes neither once a run finished. A review whose session did not
shut down, that stopped on a repeating failure, or in which a run failed and
none finished exits `1`, or `4` with a high or critical finding. Otherwise a
failed run leaves the review incomplete, and it exits `4` or `3` by its
findings. A failed `error` [check](config.md#checks-in-a-codebase-review)
exits `4`, whatever else ended the review. A finding you ignored does not block. An incomplete review never
exits `0` under `findings` or `strict`, and `always-zero` exits `0` once a
run finished. See [codebase review
output](local-model-review.md#codebase-review-output).

### Exit-code policy

`--exit-code-policy` changes only the process exit status. The result, its
`status`, its `ci_disposition` and `comprehensive_clearance: false` are the same
under every policy, so exit `0` is only a decision about the CI step.

| Policy | Exit `0` when | Otherwise |
| --- | --- | --- |
| `default` (when the flag is absent) | never | `4`, `3`, `2` or `1` as above |
| `findings` | the run succeeded, no merged finding that is not pre-existing or ignored has high or critical severity, there is no check regression, and no `error` [check](config.md#checks) failed or could not be evaluated | the default code |
| `strict` | the run succeeded with status `no_candidates` (nothing proposed, or every proposal rejected), or with findings you all ignored, no check regression, and no `error` check failed or could not be evaluated | the default code, so any other verified finding, check regression or failed `error` check fails the step |
| `always-zero` | a valid result was written, including a refused or failed run (for a review set, the general review must have succeeded) | `1` if the result could not be written, `2` for invalid usage |

For a `yu review` of the commits since your last review of the branch,
each policy counts the findings it [carried](review-state.md#reviewing-the-commits-since-your-last-review)
as still open or not rechecked as if the review had found them; carried
findings you ignored and ones the checker no longer found count for nothing.
A pre-existing carried finding never blocks CI but is counted, as a
pre-existing finding of the review is: when nothing else blocks, under
`default` and `strict` the review exits `3`, and under `findings` it exits `0`.

Under `findings`, a run with no candidates, with only medium or low findings, or
with coverage gaps also exits with `0`. An `error` check that could not be
evaluated does not: it keeps the default code, so a check is never skipped
silently. Under `always-zero`, a passing step says
nothing about whether the review ran, so read the SARIF or the JSON `status`.

### `yu discuss`

| Code | Meaning |
| --- | --- |
| `0` | The checker answered. The verdict, whatever it is, never changes the review's own exit code. |
| `3` | The turn was refused: there is no setup or no saved review, a key is missing or at its spending limit, the setup's review is an investigation, another turn is running, the discussion has no room for another turn, the record does not say which model proposed the finding or, for a codebase review, which code was reviewed with it, the checkout does not hold a commit of the review, the finding's lines or a source its verdict cites cannot be rebuilt, or the policy or the provider refused the checker's request. A provider refusal and a reported cost over the review's cost limit come after a request was sent. |
| `2` | Invalid usage: no `--finding` or no message, a `--format` other than `text` or `json`, an unknown review or finding, or a message that is over 2 KiB or not text. |
| `1` | The request failed or was stopped, for example when the checker's reply could not be accepted, or the checker answered but the turn could not be kept. The answer is then printed all the same. |

### `yu ask`

| Code | Meaning |
| --- | --- |
| `0` | The question was answered and the turn kept. |
| `4` | The setup cannot be used. |
| `3` | The question was refused or not answered: there is no setup, a key is missing or at its spending limit, the ChatGPT plan is at its limit, a retry of an unusable answer was not sent because it could reach a spending limit, another question is running, the question and earlier turns do not fit the finder route, the conversation is full, the secret scan found a secret in the facts, summary or sources, the policy refused the request, or the provider did not answer it. |
| `2` | Invalid usage: no question, a question over 2 KiB or not text, a `--format` other than `text` or `json`, `--continue` with `--conversation`, an unknown or unreadable conversation or one of another checkout, nothing to continue, a `--commit` that names no commit, an ignore file that cannot be applied in full, a setup of another checkout, or a setup whose review settings cannot be used for a question or that runs as an investigation or with retained memory. |
| `1` | The index or the map could not be read, the setup has no finder route, the question was stopped, the answer was not usable (after one retry when a retry applies) or could not be scanned, or the model answered but the turn could not be saved. The answer is then printed all the same, without the follow-up line. |

### `yu brief`

| Code | Meaning |
| --- | --- |
| `0` | The brief was printed. |
| `4` | The setup cannot be used. |
| `3` | There is no setup or no saved review yet. |
| `2` | Invalid usage: an unknown review or key, more than one review, an unknown flag or `--strictness` level, or a folder outside a Git checkout. |
| `1` | The brief could not be written. |

`yu review --format brief` returns the code of `yu review`.

## `yu init`

| Code | Meaning |
| --- | --- |
| `0` | Setup is ready and the review was declined, the first review finished with `findings` or `no_candidates`, or `HEAD` is the only commit, so there was no change to review yet. |
| `3` | Something must be fixed before a review can run, such as an invalid [review config](config.md), or the review was incomplete or canceled. |
| `4` | A declaration was declined, setup or a setup check refused (for example, the scanner check of a build that pins no secret scan helper, which keeps the setup), or the review was refused. |
| `2` | A missing or invalid answer, `--base` or `--head` (setup takes no commits), a repository with no commits yet, end of input, or three unusable answers in a row. With `--no-input`, every missing flag is listed. |
| `1` | An internal error, or the first review failed. |

The first review inside `yu init` uses these codes, not the table for
`yu review`.

## `yu update`

| Code | `yu update` | `yu update --check` |
| --- | --- | --- |
| `0` | Updated, already up to date, or you answered no. | Nothing newer was found where it looked. |
| `10` | Not used. | A newer version is available; for a release, its signature verified. |
| `1` | Not a Linux amd64 system, not installed as a package, a check failed, GitHub could not be read, or the upgrade failed. | Not a Linux amd64 system, not installed as a package, a check failed, or GitHub could not be read. |
| `2` | A usage error, or no terminal to confirm and no `--yes`. | A usage error. |

## Keys, usage and the terminal app

| Command | Codes |
| --- | --- |
| `yu keys`, `list` | `0`; `1` when the credential folder cannot be found. |
| `yu keys set` | `0` saved; `4` OpenRouter refused the key, nothing saved; `2` no usable key was given or the name is not an `DA_YU_PROVIDER_` variable; `1` hidden input is unavailable, or the key could not be saved. |
| `yu agent install`, `remove` | `0` written, printed, removed or nothing to change, also when you answered no or a changed file was left; `2` a usage error, no Git checkout where one is needed, or no terminal to confirm and no `--yes`; `1` a file cannot be read, written or removed. |
| `yu keys remove` | `0`; `2` for a bad name; `1` when the key could not be removed. |
| `yu usage`, `set`, `clear` | `0`; `2` for a bad flag or value; `1` when the usage folder cannot be found or used. |
| `yu doctor` | `0` when nothing needs fixing (rows marked `…` or `–` do not count); `1` when a row is marked `✗`; `2` for a bad flag. |
| `yu status` | `0` with a usable setup, also when a row needs action; `1` outside a Git checkout or without a usable setup; `2` for a bad flag. |
| `yu state` | `0`; `1` when `findings.json` or `codebase-findings.json` cannot be read or the state folder cannot be found; `2` outside a Git checkout or for an argument; `3` without a setup; `4` with a setup that cannot be used. |
| `yu findings` | `0`; `1` when `findings.json` or `codebase-findings.json` cannot be read or written, or the secret scanner is not installed; `2` for a usage error, outside a Git checkout, a key no tracked finding has, a key of both kinds without `--kind`, a finding on removed lines, a finding whose last review did not record its lines, or reopening a finding that is not ignored; `3` without a setup; `4` with a setup that cannot be used. |
| `yu learn` | `0`; `1` when `learnings.json` cannot be read or written, the review state folder cannot be found, or text is to be stored and the secret scanner is not installed; `2` for a usage error, outside a Git checkout, with a setup for a different checkout, an ID no learning has, a 201st learning, a file `import` cannot read, or `import` with something new to add and neither a terminal nor `--yes`; `3` without a setup; `4` with a setup that cannot be loaded or whose review command does not parse. |
| `yu` | In a terminal, `0` after you quit the terminal app, and `1` when it cannot run. Without a terminal, `2`, with the usage on standard error. |
| `--help`, `-h`, `help` | `0`, usage on standard output. |
| `yu COMMAND --help` | `0`, that command's usage on standard output. |
| `--version`, `version` | `0`, one line on standard output. |
| An unknown command | `2`, a three-line error on standard error with the nearest command when one is close. |
| A known command with wrong arguments | `2`, usage on standard error. |

## Checks, index and profile

| Command | Codes |
| --- | --- |
| `yu config check` | `0` for a valid config or none; `2` for an invalid config, one that lists `checks`, or a bad usage; `1` when the file cannot be read. See [the review config](config.md#yu-config-check). |
| `yu checks on`, `off`, `status` | `0`; `2` for a bad usage or when the folder is not inside a Git checkout; `3` when the repository has no setup yet; `4` when the answer could not be saved. |
| `yu checks advisories update` | `0` when every database was downloaded, nothing needed downloading, or you answered no; `1` when a download failed or the checkout's files or the database folder could not be read; `2` for a bad usage, when the folder is not inside a Git checkout, or when it needs your confirmation and has no terminal and no `--yes`. |
| `yu index build`, `status`, `query` | `0`; `1` for a failure; `2` for a bad usage or a `--commit` that does not resolve. |
| `yu profile`, `yu codebase` | The same as `yu index`. |
| `yu codebase summary` | `0` when the summary was kept; `1` for a failure, such as an answer that stayed invalid or a record that could not be written; `2` for a bad usage, a cap below the first request, another summary of the setup in progress, no terminal and no `--max-cost` on a paid route, or `no` or Ctrl-C at the question; `3` when nothing or not all was sent: no setup, a missing key, a key at its limit, a secret in the request, a refusal by the policy or the provider, spend that could not be recorded, or a stop partway; `4` for a setup that cannot be used. See [codebase](codebase.md#exit-codes). |
| `yu build-info` | `0`; `1` when the build identity cannot be written; `2` for a bad usage. |

## Setup

| Command | Codes |
| --- | --- |
| `yu setup bootstrap init`, `check`, `inspect`, `prepare-review` | `0` ready; `3` checks pending; `4` refused; `1` failure; `2` usage. |
| Other `setup`, `config`, `admin`, `runs` and static `local-git` commands | `0` success; `1` failure; `2` usage. `local-git retained-memory-input` also returns `3` when canceled and `4` when it refuses protected input. |

## Fixtures and evaluation

| Command | Codes |
| --- | --- |
| `yu review PATH` | `0` findings or no findings; `3` inconclusive; `4` blocked; `1` an error. |
| `yu ci --format=json PATH`, `--format=sarif PATH` | `0`; `3` when inconclusive; `4` when blocked; or `1`. |
| `yu validate-fixture PATH` | `0` valid; `1` invalid. |
| `yu evaluate static-debug` | `0` the built-in cases passed; `3` they did not; `2` invalid usage; `1` failure. |
| `yu evaluate adjudication` | `4` scored, and the original result matched; `3` scored, and the original result had a mismatch; `2` invalid usage; `1` failure. |
| `yu evaluate deterministic-corpus-candidate` | `3` mismatch; `4` matched; `1` failure. |
| `yu evaluate model-contract-candidate` | `4` after printing the report; `1` failure. |

The observers (`mcp`, `lsp`) run until their input closes.
