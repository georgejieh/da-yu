# Terminal app

Run `yu` on its own, in a terminal, inside the Git repository you want
reviewed. It opens a full-screen app with this repository's setup, its recent
reviews and a review you can start and watch, and it lets you read each
finding next to its code,
[ask about the codebase](#asking-about-the-codebase) and
[read or write its summary](#the-codebase-summary). Press `q` to quit, and `?`
on any screen without a text box for its keys.

The app needs a terminal of at least 60 columns and 20 rows. From 98 columns on,
the home, a review, the findings and a conversation show two columns; a narrower
terminal shows one. A conversation shows one column until a conversation is kept.

Without a terminal, or when `TERM=dumb` is set, `yu` prints the usage text
and exits `2` instead, so scripts are not affected. Every
screen is also a command: `yu review`, `yu status`, `yu doctor`,
`yu init`, `yu keys`, `yu usage`, `yu ask` and `yu codebase summary`.

## Home

The home screen shows the setup, with the models, where reviews run, the key
and any newer release. A row that needs action is marked `✗` or `!`, with the
command that fixes it beneath it. Below it is what each API key of the setup
spent of its limit, as [`yu usage`](spending-limits.md#seeing-the-state)
works it out, with the command that sets the limit when there is room for it. It
is read from the usage folder only, so it leaves out OpenRouter's own figures,
which `u` shows. A setup without an API key has no spending. With the setup are
the recent reviews of this repository, newest first, with their result and cost.
A review that did not run says why at the top.

| Key | Action |
| --- | --- |
| `r` | Review this branch (see [starting a review](#starting-a-review)). |
| `f` | Open the findings of the last review. |
| `↑` `↓`, `Enter` | Choose a recent review and open its findings. |
| `a` | [Ask about the codebase](#asking-about-the-codebase). While a question is answered, show it. |
| `S` | Show the [codebase summary](#the-codebase-summary), or write a new one. |
| `s` | Run `yu init` to set up or check this repository. |
| `k` | Run `yu keys`. |
| `u` | Run `yu usage`. |
| `d` | Run the [doctor](#doctor) checks. |
| `U` | Run `yu update`, when a newer release is available. |
| `/` | List every action of this screen with its key. Type to filter by name, `↑` `↓` choose, `Enter` runs the action as its key would, `Esc` closes the list. |
| `Esc` | Close the notice of a review that did not run. |
| `q` | Quit. While a review or an answer is on its way, the app asks first, then stops it and quits when it has ended. An estimate is stopped without asking. |

The commands that `s`, `k`, `u` and `U` run take over the terminal until they
finish. Press Enter afterwards to return to the app.

## Starting a review

Before a review starts, a screen shows what it will do. At the top you choose
what to review, the same
[kinds of review](commands.md#yu-review) as `yu review`:

- **Automatic** is what `yu review` chooses without a flag, with the
  reason under it.
- **Since review** is HEAD against the head of your last finished review of
  the branch, as `yu review --since-last` reviews it. It is listed only
  after such a review (see
  [review state](review-state.md#reviewing-the-commits-since-your-last-review)).
- **This branch** is the branch against its merge base with the default branch.
- **Last commit** is HEAD against its first parent.
- **Uncommitted** is your staged, unstaged and untracked changes against HEAD,
  as `yu review --uncommitted` reviews them. It is listed only when you
  have such changes.
- **Two commits** is a base and a head you type. The head is HEAD when you leave
  it empty.
- **Whole codebase** is the code at `HEAD` as it is, not a change. It is
  [estimated first](#reviewing-the-whole-codebase).

A kind that cannot run now is dimmed with the reason, such as a branch with no
commits since its merge base, and does not start. The other kinds leave
uncommitted changes out.

| Key | Action |
| --- | --- |
| `↑` `↓` | Choose what to review. |
| `b`, `h` | Type the base or the head of a review of two commits. `Tab` moves from the base to the head, and `Enter` or `Esc` ends typing. |
| `p`, `m` | Type the folder or the cost cap of a review of the whole codebase. `Tab` moves from the folder to the cap, and `Enter` or `Esc` ends typing. |
| `c` | Turn the [repository checks](repository-checks.md) on or off for this review. They start on when you have allowed them with `yu checks on`, and off otherwise. |
| `m` | Turn the [model-written checks](repository-checks.md#model-written-checks) on or off. They need the repository checks, and a review of the whole codebase has none. |
| `n` | Write a [note for the reviewers](local-model-review.md#the-reviewer-note): Enter starts a new line, the arrow keys move, Ctrl-U clears it and Esc ends it. Pasting works too. |
| `u` | Go back to the default unit limit, when the settings come from a review with its own. |
| `Enter` | Start the review. For two commits without a base, type the base first. For the whole codebase, estimate the cost. |
| `Esc` | Go back without starting. |

The screen also says where the source is sent. A choice made here applies to
this review only; `yu checks` saves one.

## Reviewing the whole codebase

**Whole codebase** reviews the code at `HEAD`, as
[`yu review --codebase`](commands.md#reviewing-existing-code) does.

1. Choose the options: a folder or file from the top of the repository, empty for
   all of it; a cost cap in US dollars, empty to take it from the expected cost;
   the repository checks; and a note.
2. Press `Enter`. The app estimates the review, which sends nothing to a model. The
   estimate shows the commit, the files and units, the requests, the expected cost,
   the most the review can cost, the cost cap, the reviewers, where the source is
   sent and the files left out. When the cap is lower than the most, the most is
   marked as the cost without the cap: the review stops before its spending could
   pass the cap, even if units are left. When the price of some requests is not
   known, the estimate says so in place of the most.
3. Press `y` to start the review. `Enter` does not start it, and neither does a `y`
   held down since before the estimate was there.

| Key on the estimate | Action |
| --- | --- |
| `y` | Start the review, or continue the one that stopped. |
| `m` | Change the cost cap. When the cap is too low for the next run, the smallest one that is enough is filled in. |
| `F` | Estimate starting over instead of continuing a review that stopped. `F` again undoes it. |
| `↑` `↓` `PgUp` `PgDn` | Scroll. |
| `Esc` | Go back to the options. While the estimate runs, stop it. |

After you change an option, estimate again before you start. An estimate starts
one review. When the code or the setup changed since the estimate, the review does
not start and nothing is sent. `r` on the home screen then opens the same options
again.

When a review of the same commit with the same options stopped before its end, the
estimate says how many units it did and what it spent, which counts toward the
cap.

### The result of a codebase review

The findings are listed by module, the module with the best-ranked finding
first. Findings that state the same defect at several places are one entry, marked
**and 2 more places**. `Enter` lists the other places below it, and hides them
again. Discuss, ignore and copy a brief work for each place on its own.

A review that did not get to the end is marked incomplete on the home screen and
in its result, with the units it finished. The result says why it stopped and
which runs did not finish. It also lists what the repository checks found, the custom
checks, the units and files left out, the findings that did not fit in the review
history, the runs that reused a stored result, and the cost against the cap. **Up
to** before the cost means that the exact amount is not known.

`C` opens the options of a review that stopped, with its folder, repository
checks, note and unit limit. The cost cap is empty, which keeps the cap of the
stopped review. `Enter` then estimates the rest. The review goes on only while
`HEAD` and the setup are the same.

## A review in progress

While a review runs, the app shows its stages as a row of segments, one for each,
and beneath it each stage by name with its state: `✓` and the time it took when
done, a spinner while running, `○ waiting`, `· skipped`, or `✗ stopped` when
the review ended during it. In the row a done stage is solid, the running one
shaded, a waiting one dashed, a skipped one dotted and a stopped one crossed.
Below are each reviewer of a [specialist review](agent-profiles.md) with what it
is doing, and the lines that `yu review` prints, such as a spending
warning. A review of the whole codebase also shows the unit that started last, how
many units are done, and what was spent of the cost cap.

| Key | Action |
| --- | --- |
| `h` | Go back to the home screen. The review keeps running. |
| `Esc` | Stop the review. The app asks first; `y` stops it. |

When the review ends, its findings open. If another screen shows, the app stays
there and the last line says that the review finished; `f` on the home screen
opens its findings.

## Findings

The top line names the reviewed branch, when the review kept it. The findings
are listed by rank, with their severity, title and place. The selected finding
shows its claim, where it comes from, the reviewers that found it, its code, the
suggested fix and any model-written test that proves it. What else the review
says follows: the [risk rating](local-model-review.md#risk-rating), the
order to read the changed files in, the [change groups](local-model-review.md#change-groups)
marked as grouped by the model and not checked, why it did not finish, reviewers that
stopped, the test regressions that the repository's own checks found, the
[custom checks](config.md#checks) with their answers, the changed files that the [review config](config.md#excluded-files) left out, and
your note. A review of the whole codebase [lists them by
module](#the-result-of-a-codebase-review). An advisory
finding and one withdrawn by its discussion are marked in the list.

A review without findings that stopped early or could not cover everything says
that it is incomplete, not that no problem was found. A finished one with a test
regression, a failed check or a failure in the repository checks of a codebase
review counts those instead.

The code comes from the reviewed commit in the repository's objects, not from
your working tree, with a bar beside the finding's lines. A finding on removed
lines shows the base commit's lines.

| Key | Action |
| --- | --- |
| `↑` `↓`, `j` `k` | Choose a finding. |
| `PgUp` `PgDn` | Scroll the finding. |
| `Enter` | List or hide the other places of the same defect, in a codebase review. |
| `C` | Open the options of a codebase review that stopped, to estimate the rest. |
| `a` | Open the [discussion](#discussing-a-finding) of the finding. |
| `o` | Open the file at the finding's line in your editor. |
| `c` | Copy the suggested fix to the clipboard. |
| `b` | Copy the finding as a [brief for a coding agent](brief.md) to the clipboard. |
| `B` | Copy the whole review as a brief. |
| `i` | [Ignore](review-state.md#ignoring-a-finding) the finding in later reviews, or reopen a finding you ignored. |
| `t` | Show or hide the model-written test. |
| `v` | Change which findings the list shows: standard, serious or all. |
| `/` | List every action of this screen; type to filter, and `Enter` runs one. |
| `Esc` | Go back to the home screen. |

`b` and `B` build the brief as `yu brief` does, from the saved review, and
copy it when it is ready. `B` lists the findings of the standard level, or the
level the review config set, without those a discussion withdrew.

The list starts at the level that `review.strictness` in the
[review config](config.md) set for the review, else at the standard level,
which shows the critical, high and medium findings, or the first 10 findings
when there are none of those. Serious shows
only the critical, high and medium findings, and all shows every finding.
Critical shows in reversed color, so it stands apart from high also without
color. A line beside
the findings counts those the level leaves out.

`o` uses `VISUAL`, then `EDITOR`, and otherwise the first of `nano`, `vi` and
`notepad` that is installed. It starts the editor directly, without a shell,
and opens only a file inside this repository. For `vi`, `vim`, `nvim`, `nano`,
`emacs`, `micro`, `hx`, `kak`, `code`, `codium`, `subl` and `zed` it opens the
finding's line. A finding on removed lines has nothing to open.

`i` asks for a one-line reason, of at most 500 bytes, kept on this computer
only. `Enter` ignores the finding and `Esc` cancels. A finding you ignored is
listed only at the all level, marked as ignored, with your reason, and never
blocks. A finding on removed lines, or without a key, cannot be ignored, and
the status line says why. A finding that resembles one you ignored, but not
closely enough for the ignore to hold, is reported with a line that names it.

`c` copies through the terminal (OSC 52). Some terminals do not allow it, or
ask first.

The text of a finding is model output, and it may quote the repository. The app
shows it as plain text and never runs or applies it. Check a fix against the
source before you use it.

## Discussing a finding

`a` on the findings screen opens a discussion of the selected finding with the
checker, as [`yu discuss`](local-model-review.md#discussing-a-finding)
does. It works for a finding of any review in the
[review history](#review-history), codebase reviews included, and for a review that just finished. A
review that could not be saved has no discussion.

The screen shows the finding, the earlier messages and answers, and a box for
your message of at most 2 KiB. Above the last line it says what a message sends
and where: your message, the earlier messages, the finding, its code and
related source of the review go to the checker's provider after the secret
scan. Nothing is sent until you press `Enter` or `Ctrl-R`, and a key held down
sends one message.

Each answer ends with the checker's verdict and its cost. When the provider did
not report the usage, the cost is shown as unknown with the amount counted. A
finding whose latest verdict is withdrawn is marked so in the list; the review's
result stays as it was.

A refused message shows what is wrong and the command that fixes it, and goes
back to the box. An answer that could not be kept in the review history is shown
and marked as not kept. One message is answered at a time.

| Key | Action |
| --- | --- |
| `Enter` | Send the message as a question. |
| `Ctrl-R` | Send the message and ask the checker to check the finding again with it in mind, as `yu discuss --recheck` does. |
| `Shift-Enter`, `Alt-Enter`, `Ctrl-J` | Start a new line. A terminal that does not tell `Shift-Enter` from `Enter` needs one of the other two. |
| Arrows, `Home`, `End`, `Backspace`, `Delete`, `Ctrl-W`, `Ctrl-U` | Edit the message; `Ctrl-W` deletes a word and `Ctrl-U` clears the box. Pasting works too. |
| `PgUp` `PgDn` | Scroll the discussion. |
| `Ctrl-L` | Save your last message as a [learning](learnings.md#save-one-from-a-discussion). |
| `Ctrl-C` | Stop the answer. A request already sent is still counted. |
| `Esc` | Go back to the findings. The checker keeps answering. |

`Ctrl-L` opens your last sent message in the box for editing; the checker's
answer is never saved. `Enter` moves on to where the learning applies: this
file (the default), a path pattern you type, or the whole repository; the
arrows choose. `Enter` then saves it and `Esc` cancels at either step. The
footer shows the saved ID and where it applies, such as
`Saved as L-1a2b3c4d for calc/calc.go`, or why it was not saved.

## Asking about the codebase

`a` on the home screen lists the conversations of this checkout, the one asked in
last first, also those of [`yu ask`](codebase.md#questions). `n` starts a new one
and `Enter` opens the selected one. Questions are about the code at `HEAD`.

Write a question of at most 2 KiB. Below the box the app says what a question
sends and where. Nothing is sent until you press `Enter`, and an `Enter` held down
sends one question. There is no estimate: the cost shows with the answer.

Each statement of the answer lists the sources it cites, and one without a source
starts with "Not cited". Under the answer are the lines `yu ask` prints: the
commit, what was sent and left out, what was dropped from the answer, and the
cost. `Tab` moves to the sources that name lines of a file, and `Enter` there
shows the lines from the commit the answer describes.

A refused question shows what is wrong, with the command that fixes it when there
is one, and goes back to the box. A question that was stopped or not answered
shows how many requests were sent and what they cost. An answer that could not be
saved is shown and marked while the app runs, and a follow-up question does not
see it. One question is answered at a time, those of `yu ask` included. A review
can run beside it.

| Key | Action |
| --- | --- |
| `Enter` | Send the question. |
| `Shift-Enter`, `Alt-Enter`, `Ctrl-J` | Start a new line. |
| `Tab` | Choose a source with `↑` `↓`; `Enter` shows or hides its code. `Tab` or `Esc` goes back to the question. |
| `PgUp` `PgDn` | Scroll the conversation. |
| `Ctrl-C` | Stop the answer. A request already sent is still counted. |
| `Esc` | Go back to the conversations. The answer keeps coming. |

The box is edited with the same keys as that of a
[discussion](#discussing-a-finding).

## The codebase summary

`S` on the home screen shows the summary that [`yu codebase
summary`](codebase.md#summary) kept for `HEAD` or an earlier commit ([which
one](codebase.md#the-kept-summary-in-reviews)), with its model, its commit, its
age and the sources of each statement. The first line says whether a codebase
review of `HEAD` gets the summary, or why not. A review of a change selects the
summary of its [base commit](codebase.md#the-kept-summary-in-reviews) instead.

To write a new summary of `HEAD`:

1. Type a note for the model with `n` and a cost cap with `m`, if you want them.
2. Press `Enter`. The estimate sends nothing to a model. It shows the requests, the
   expected cost, the most it can cost, the cap, where the facts are sent and what
   is left out.
3. Press `y` to write the summary under the cap shown. `Enter` does not start it,
   and a `y` held down starts one summary.

An estimate starts one summary. When the note, the cap, the commit or the setup
changed since, estimate again.

| Key | Action |
| --- | --- |
| `↑` `↓`, `PgUp` `PgDn` | Scroll. |
| `Tab` | Choose a source with `↑` `↓`; `Enter` shows or hides its code at the summary's commit. `Tab` or `Esc` goes back to the summary. |
| `n`, `m` | Type the note or the cost cap. `Esc` ends typing. |
| `Enter` | Estimate a new summary. |
| `Ctrl-C` | Stop the summary that is being written. |
| `Esc` | Go back to the home screen. A summary that is being written goes on. |

The kept summary stays until a new one is written, also when the new one fails or
is stopped. The screen then shows how many requests were sent and what they cost.
Requests already sent still count toward spending. One summary of a setup is
written at a time, those of `yu codebase summary` and the [web
UI](web-ui.md#the-codebase-summary) included. Quitting asks first, then stops the
summary and waits for its end.

## Doctor

`d` runs the checks of [`yu doctor`](commands.md#yu-doctor) without
the live network checks, and lists each problem with the command that fixes
it.

| Key | Action |
| --- | --- |
| `↑` `↓`, `PgUp` `PgDn` | Scroll. |
| `r` | Run the checks again. |
| `s` | Run `yu init`. |
| `Esc` | Go back to the home screen. |

## Review history

Every review that `yu review` or the app runs is kept in the setup
folder's `reviews` folder, the 50 newest of them. Each record holds the review
as you read it, never source, prompts, model replies or keys. The
[discussions](local-model-review.md#discussing-a-finding) of its findings are
kept beside it. See [environment and files](environment-and-files.md).

## Colors

The app asks the terminal for its background color and uses a dark or a light
palette to match, the same as the [web UI](web-ui.md): ink, with cyan for keys,
actions and the selected row, and magenta for work in progress, such as a
running review. Text keeps the terminal's own color. A terminal with 16 colors
gets its own cyan and magenta. `NO_COLOR`, set to anything, turns color off. No
meaning depends on color alone: severities, results and states are words or
marks, and the selected row has a bar at its start.

While the home screen has no review to list, it shows the Da Yu mark in
the space below: a span in cyan on two piers, the left one in the text color and
the right one magenta.
