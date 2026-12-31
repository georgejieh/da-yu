# Web UI

`yu ui`, run inside the Git repository you want reviewed, opens Da
Yu in your browser. It shows the same things as the
[terminal app](terminal-app.md): the setup with anything that needs fixing,
the repository's recent reviews, a review with live progress, the findings
next to their code, and the doctor checks. It also
[answers questions about the codebase](#asking-about-the-codebase) and
[sets the repository up](#setup).

```sh
yu ui              # opens the browser
yu ui --no-open    # prints the address only
yu ui --port 8765  # listens on 127.0.0.1:8765 instead of a free port
```

The [desktop app](desktop-app.md) shows the same page in its own window.

`yu ui` keeps running until you press Ctrl-C. Closing the browser tab
does not stop it, and a review, an estimate, an answer on its way or a
setup carries on when you reload the page. Ctrl-C stops them, and waits, up to
about a minute and a half, until a request already sent is counted and a setup
being saved is finished. A second Ctrl-C ends it at once, and then that cost or
part of the setup may be missing.

## Screens

- **Home:** the current branch and the change a review would cover, with
  Review this branch next to it. Below are the recent reviews, each with its
  verdict, commits, time and cost, the setup rows, each with the command that
  fixes it, and a line with the result of the doctor checks. They run once for
  each `yu ui`, and again when you open Doctor or finish a setup. Spending
  shows what each API key of the setup spent of its limit, as [`yu
  usage`](spending-limits.md#seeing-the-state) works it out, with the command
  that sets the limit. It is read from the usage folder only, so it leaves out
  OpenRouter's own figures. A setup without an API key has no Spending. A
  repository without a setup opens on the [setup](#setup) instead.
- **Start a review:** choose what to review, turn the
  [repository checks](repository-checks.md) and the
  [model-written checks](repository-checks.md#model-written-checks) on or off
  for this review, see where the source is sent, and add a note for the
  reviewers. What to review offers the same
  [kinds of review](commands.md#yu-review) as `yu review`:
  Automatic, which is what `yu review` chooses without a flag, with the
  reason; Since my last review, HEAD against the head of your last finished
  review of the branch, listed only after such a review; This branch, against
  its merge base with the default branch; Last
  commit, HEAD against its first parent; My uncommitted changes, your staged,
  unstaged and untracked changes against HEAD, listed only when you have some;
  and Two commits, with a base and a head you type (the head is HEAD when left
  empty). A kind that cannot run now is disabled, with the reason. The other
  kinds leave uncommitted changes out. Whole codebase, the last choice, starts
  from an [estimate](#reviewing-the-whole-codebase).
- **Review in progress:** every step of the review from the start, with the
  time of each finished step and a bar of the steps done, each reviewer of a
  [specialist review](agent-profiles.md) with what it is doing, and the
  lines `yu review` prints, under Log. Stop asks before it stops the
  review. While a review runs, the sidebar shows it above the other places.
  A codebase review shows its units instead of its reviewers: how many are done,
  the one started last with its module and first file, and what was spent of the
  cost cap.
- **Reviews:** the reviewed branch (or the time of a review that kept none) and
  the verdict, such as Blocked: 2 confirmed problems, the
  [risk rating](local-model-review.md#risk-rating), then the findings by rank,
  with a severity filter. The selected finding shows its claim, its code from
  the reviewed commit with its lines highlighted, the suggested fix with a Copy
  button, and any model-written test that proves it, with its result on base and
  on head. The order to read the changed files in, the
  [change groups](local-model-review.md#change-groups), marked as grouped by
  the model and not checked, and the test regressions of
  the repository's own checks are listed too, with the
  [custom checks](config.md#checks) and their answers,
  and so are the changed files that the [review config](config.md#excluded-files)
  left out.
  Copy for coding agent copies the finding as a [brief](brief.md); Copy brief
  and Download .md, under the verdict, copy or save the whole review as one,
  named `da-yu-brief-<record id>.md`. J and K move between findings. An advisory
  finding and one withdrawn by its
  [discussion](#discussing-a-finding) are marked in the list. Ignore, under a
  finding with a key, asks for a one-line reason and
  [ignores the finding](review-state.md#ignoring-a-finding) in later reviews;
  Ignored (n) lists the findings you ignored, each with its reason and Reopen.
  A finding you ignored never blocks, and the verdict does not count it. A
  finding on removed lines says that it cannot be ignored, and one that
  resembles a finding you ignored names it. A codebase review shows
  [more](#the-result-of-a-codebase-review).
- **Codebase:** the conversations about the code, the one asked in last first,
  and a box to [ask a question](#asking-about-the-codebase). **Summary** shows
  the kept [codebase summary](#the-codebase-summary) and writes a new one.
- **Doctor:** the checks of [`yu doctor`](commands.md#yu-doctor),
  without the live network checks.
- **Settings:** the findings you ignore in this repository, newest first, each
  with where a review last reported it, when you ignored it, at what severity,
  your reason and Reopen. Below them, the repository's
  [learnings](learnings.md), each with its ID, whether it is on, where it
  applies and its text. A switch turns one on or off, and Remove deletes one
  after you confirm. `yu learn edit` changes the text.
- **Setup:** the setup rows, and the [setup](#setup) itself.

In a narrow window the places move to a tab bar at the bottom, and a
finding and its discussion each open on their own page with a way back. The page
follows the light or dark appearance of your system.

The text of a finding and of an answer is model output, and it may quote the
repository. The page shows it as plain text and never runs or applies it. Check
a fix against the source before you use it.

## Setup

A repository without a setup opens straight into its setup, on a page of its
own without the sidebar, because nothing else works before it. A reload goes on
with the same setup. Cancel ends it without saving anything, and **Set up this
repository** starts it again. When it cannot start, for example because another
setup is in progress, the page says why and offers Try again. A repository that
has a setup starts one only when you choose Change setup. The setup does what
[`yu init`](getting-started.md) does, with the same questions, checks and
saved files, in five steps:

1. **Where models run:** the provider, a model server found on this machine, and
   the API key. When the setup opens, the page looks for model servers on this
   machine, and This machine shows what it found, such as Found Ollama. It sends
   no request off this machine before you pick a provider. With the
   [ChatGPT plan](remote-model-review.md#chatgpt-plan), **Continue with
   ChatGPT** signs in as `yu init` does: `yu ui` opens OpenAI's
   sign-in page in your browser, and the page waits until you are signed in,
   with **Cancel sign-in** to stop. A sign-in that does not finish within ten
   minutes ends. The page then shows the account by its tag, never its email,
   with **Sign out**, which revokes the sign-in as
   `yu keys sign-out chatgpt` does. An account already signed in on this
   machine is used without a new sign-in; others are listed with **Use** or
   **Sign in again**. "Using ChatGPT plan" and **Manage usage** say where usage
   counts.
2. **Models:** the finder and the checker, from the provider's model list with
   the families, limits and prices it reports, and any limit or price it does
   not. The checker must be a different model; one from another family is
   recommended. With Ollama Cloud through the Ollama app on this machine,
   **Send the test message** checks the sign-in as `yu init` does. It
   sends one fixed message, "Reply with OK", to the finder model through Ollama
   on this machine. The message holds none of your code, but Ollama sends it to
   Ollama Cloud, and it counts toward the usage of your Ollama plan. Nothing is
   sent until you press the button. When you are not signed in, run
   `ollama signin` in a terminal and send it again.
3. **Spending limit:** a monthly [limit](spending-limits.md) for the key, or
   none.
4. **Repository checks:** whether reviews run the
   [repository's own tests](repository-checks.md).
5. **Review and save:** every setting and what you confirm by saving it. For
   OpenCode Go, setup asks here for the pages you read about its
   [privacy terms](remote-model-review.md#opencode-go). A page that
   `yu ui` fetched counts once you confirm the address it was read from,
   after any redirect, and its SHA-256.

Nothing is saved until the last step, except a ChatGPT sign-in, which is kept
in the chatgpt folder as `yu init` keeps it. No model request is sent,
except two test requests to a local server and the sign-in test message, each
if you ask for it. A finished setup returns to Home. When something needs a terminal,
such as `ollama signin`, the page shows the command and a Check again button.

**Change setup** replaces the key, the spending limit or the checks answer of a
saved setup at once. For a setup on the ChatGPT plan it shows the account, signs
it in again with **Continue with ChatGPT**, and signs it out. An empty amount
keeps the limit; Remove the limit removes it. Changing the provider or the
models creates a new setup in a new folder, as
[`yu init` does](getting-started.md#changing-the-setup). The names, another
key variable and another setup folder stay with `yu init`. Changing a
setup keeps the sidebar.

One setup is in progress at a time. It ends when you cancel it or stop `yu ui`;
a window that still shows it then changes nothing. While a review runs, a
codebase review is being estimated, a question is being answered or the checker
answers, `yu ui` refuses to start a setup, to save one, to change the key, the
limit or the checks answer of a saved one, and to sign out of ChatGPT; you can
still go through the steps of a setup that is open. While any of those is being
saved, it refuses to start or estimate a review, to send the checker a message
or to ask a question. A setup that `yu init` saved meanwhile is never
overwritten. When the commits changed since you looked at them, saving asks you
to look again, and it saves the commits you confirmed.

A key typed here is kept in the memory of `yu ui` until the last step, and
then saved in the [credential store](keys.md). It is not asked for when its
variable is set. When the key cannot be saved, the page says that it was not
saved, names the folder it would have gone to, and shows the
`yu keys set` command that saves it later. `yu ui` uses the key until
it stops.

## Search

The search field in the sidebar opens the search, and so do Ctrl-K (Cmd-K on a
Mac) and `/` outside a text box. In a narrow window it is the magnifying glass at
the top. It finds the commands, such as Review this branch or Doctor, the reviews
of the history by branch, commit, folder, time and result, and their findings by
title, path and lines. Every word you type has to match. The arrow keys move
through the results, Enter opens one and Esc closes the search. It lists the first
20 results of a kind and says how many there are. `yu ui` searches the findings of
every review in the history, and nothing leaves this machine.

## Reviewing the whole codebase

**Whole codebase** under Start a review reviews the code at `HEAD` as it is, as
[`yu review --codebase`](commands.md#reviewing-existing-code) does.

1. Choose the options: a folder or file from the top of the repository, empty for
   all of it; a cost cap in US dollars, empty to take it from the expected cost;
   the repository checks; and a note. Model-written checks are not available.
2. Press **Estimate the cost**. This sends nothing to a model. The estimate shows
   the commit, the files and units, the reviewers, where the source is sent, the
   requests, the expected cost, the most the review can cost, the cost cap and the
   files left out. When the cap is lower than the most, the most is marked as
   the cost without the cap: the review stops before its spending could pass the
   cap, even if units are left. When the price of some requests is not known, the
   estimate says so in place of the most, and each of them counts toward the cap
   at the setup's limit for one request. **Stop the estimate** ends it.
3. Press **Start the review**. Nothing else starts it: Enter in a field and
   Ctrl-Enter in the note only estimate again.

After you change an option, the estimate no longer holds, and you estimate again
before you can start. An estimate starts one review. When the code or the setup
changed since the estimate, the review does not start, nothing is sent, and **Get a
new estimate** opens the same options again.

When a review of the same commit with the same options stopped before its end, the
estimate says how many units it did and what it spent. **Continue the review** goes
on with it, and what it spent counts toward the cap. **Estimate starting over**
estimates the review from the beginning. A cap too low for the next run is
refused, with a button that estimates with the smallest cap that is enough.

### The result of a codebase review

The findings are listed by module, the module with the best-ranked finding
first. Findings that state the same defect at several places are one entry, and
**and 2 more places** below it lists the others. Ignore and the discussion work
for each place on its own.

A review that did not get to the end says Incomplete with the units it finished,
and never that nothing was found. One that got to the end but left something
undecided says Incomplete too. A finished one without findings whose repository
checks failed, or with a failed custom check in warning mode, says No model
finding and counts those failures. Below the verdict it says why it stopped. Under
the findings are the runs that did not finish, the results of the repository
checks, the custom checks, the units and files left out with the reason, the
findings that did not fit in the history, the runs that reused a stored result,
and the cost against the cap. **Up to** before the cost means that the exact
amount is not known.

**Estimate the rest** opens the settings of a review that stopped, with its
folder, repository checks, note and unit limit. The cost cap is empty, which
keeps the cap of the stopped review. It estimates only when you press the button.
The review goes on only while `HEAD` and the setup are the same.

## Discussing a finding

Beside a finding is its discussion with the checker, as
[`yu discuss`](local-model-review.md#discussing-a-finding) has it. In a
window narrower than 1200 pixels, **Discuss this finding** opens it. It works for
a finding of any review in the review history, codebase reviews included, and for
a review that just finished. A review that could not be saved has no discussion.

Write a message of at most 2 KiB. Enter starts a new line. Under the box the page
says what a message sends and where; nothing is sent until you press a button or
Ctrl-Enter (Cmd-Enter on a Mac).

- **Send** (or Ctrl-Enter) asks a question.
- **Send and re-check** asks the checker to check the finding again with the
  message in mind, as `yu discuss --recheck` does.
- **Stop the answer** stops it. A request already sent still counts toward
  spending.

Each answer ends with the checker's verdict and its cost. When the provider did
not report the usage, the cost is shown as unknown with the amount counted. A
finding whose latest verdict is withdrawn is marked so; the review's result stays
as it was.

A refused message shows what is wrong and the command that fixes it, and goes
back to the box. An answer that could not be kept in the review history is shown
and marked as not kept while `yu ui` runs. One message is answered at a time;
while one is, the sidebar shows it and opens its discussion. The answer keeps
coming when you leave the screen or reload the page.

Each of your messages has **Save as learning**; the checker's answers do not.
It opens a form with the message to edit and a choice of where the
[learning](learnings.md#save-one-from-a-discussion) applies: this file (the
default), a path pattern you type, or the whole repository. **Save** keeps it
and shows its ID and where it applies; **Cancel** closes the form. When it
cannot be saved, the form stays open and says why.

## Asking about the codebase

**Codebase** asks what [`yu ask`](codebase.md#questions) asks, about `HEAD`, and
shows the conversations of this checkout, also those of `yu ask`. Choose one to
read it and ask a follow-up question in it, or **New** to start another one.

Write a question of at most 2 KiB. Enter starts a new line. **Ask**, or
Ctrl-Enter (Cmd-Enter on a Mac), sends it once. Under the box the page says what
a question sends and where. There is no estimate: the cost shows with the answer.
A question is refused when an API key is at its
[spending limit](spending-limits.md).

Each statement of the answer lists the sources it cites, and one without a source
starts with "Not cited". A source with lines opens its code below the statement,
from the commit the answer describes, with the lines highlighted. Under the
answer are the lines `yu ask` prints: the commit, what was sent and left out,
what was dropped from the answer, and the cost.

A refused question shows what is wrong, with the command that fixes it when there
is one, and goes back to the box. A question that was stopped or not answered
shows how many requests were sent and what they cost. An answer that could not be
saved is shown and marked while `yu ui` keeps it, and a follow-up question does
not see it. One question is answered at a time, those of `yu ask` included. While
one is, the sidebar shows it, and it carries on when you leave the screen or
reload the page. **Stop the answer** stops it. A request already sent still counts
toward spending.

## The codebase summary

**Summary** in the **Codebase** place shows the summary that [`yu codebase
summary`](codebase.md#summary) kept for `HEAD` or an earlier commit ([which
one](codebase.md#the-kept-summary-in-reviews)), with its model, its commit, its
age and the sources of each statement. Above the text it says whether a codebase
review of `HEAD` gets the summary, or why not, for example because the modules
changed since. A review of a change selects the summary of its [base
commit](codebase.md#the-kept-summary-in-reviews) instead.

To write a new summary of `HEAD`, type a note for the model and a cost cap if you
want them, and press **Estimate the cost**. This sends nothing to a model. The
estimate shows where the facts are sent, the size and number of the requests, the
expected cost, the most it can cost and the cap. Only **Write the summary** starts
it, under the cap shown. An estimate starts one summary. When the note, the cap,
the commit or the setup changed since, you estimate again.

One summary of a setup is written at a time, those of `yu codebase summary` and
the [terminal app](terminal-app.md#the-codebase-summary) included. While one is
written here, the sidebar shows it, and it carries on when you leave the screen or
reload the page. **Stop the summary** stops it. The kept summary stays until a new
one is written, also when the new one fails or is stopped. The page then shows how
many requests were sent and what they cost, also after a reload until you have
seen it. Requests already sent still count toward spending. The setup cannot be
changed while a summary is estimated or written.

## How it is protected

- `yu ui` listens only on `127.0.0.1`, and it refuses a request for any
  other host name, so a website that points its own name at your machine
  cannot reach it.
- The address it opens ends in `#token=` and a random key for this session.
  The page removes the key from the address bar and its history, and sends it
  with every request. A request without it, or from another site, is refused.
  Do not share the address while `yu ui` runs.
- So that reloading the tab keeps working, the page keeps the key in the tab's
  session storage. The browser keeps that storage for this address and this
  tab only, and deletes it when you close the tab. A refused key is deleted
  from it too. When a browser blocks the storage, a reload asks you to open the
  printed address again.
- The page loads no outside resources, and its content security policy
  allows scripts and styles from `yu ui` only.
- A key is sent from the browser once, when you type it during setup, in a small
  request of its own. The key is never sent back: the page shows its length and,
  for a key of 12 characters or more, its last four characters, and the setup
  rows and Spending name its variable and where it is saved. The page
  clears the field when it sends the key and stores nothing.
- The ChatGPT sign-in runs in `yu ui`, which keeps its state, PKCE
  verifier, code and tokens to itself and receives OpenAI's answer on a
  callback address of its own on `127.0.0.1`. The page learns only how the
  sign-in stands, the account's tag, the plan's models and the one-time
  `127.0.0.1` address that leads to OpenAI's sign-in page, which it shows in
  case the browser did not open. It cannot choose where the sign-in goes.

A review that starts here runs exactly as `yu review` does, with the same
setup, secret scanning, sandbox and spending limits, and it is kept in the
[review history](environment-and-files.md). A message to the checker takes the
path of `yu discuss` in the same way.
