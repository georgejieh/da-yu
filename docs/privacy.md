# Privacy

This page says what leaves your machine, when it leaves, and where it goes. It
covers the commands that a person runs: `yu init`, `yu review`,
`yu discuss`, `yu doctor`, `yu checks`, `yu usage`, `yu update` and `yu keys`, and
the same actions in the terminal app and the web UI. A deployed daemon and its GitHub webhook
ingress make further requests, which [operations](operations.md) and the GitHub
pages linked from the [docs index](README.md#operate) describe.

## The short version

- Your source goes to a model only when you run a review or discuss one of its
  findings, and only to the provider your setup names. `yu init` asks
  before it runs the first review.
- With a model server on your machine, a review sends your source only to that
  server.
- Da Yu scans every model request for secrets twice in the secret scan
  helper before sending it, to a local server or a remote provider, and masks
  any secret it finds. If the scan cannot complete, the request is refused and
  nothing is sent. The exceptions are investigation requests, which stay on
  your machine, and setup's fixed test messages, which hold none of your
  source.
- Da Yu has no telemetry and no analytics.
- The update check makes one unauthenticated request, at most once a day, and
  sends nothing about you or your repository.
- API keys go to their provider as a bearer credential and nowhere else. The
  tokens of a ChatGPT sign-in go to OpenAI and nowhere else.

## What a review sends

A review sends the model four things: the review instructions, the changed code
of the two commits you compare, context from the repository around the change
(including instruction files and the
[instructions](config.md#instructions) of the review config), and the commit messages of the compared range as
the stated intent. When the review ran the repository's own
[checks](repository-checks.md), it also sends their outcomes: check names,
reasons and the names of failing tests. When the review config lists
[checks](config.md#checks) that apply to the change, their names and texts and
the changed text files they match, whole and with the removed lines, go to the
provider of the checker model after a secret scan. With
`--model-checks`, the checker also gets, for up to 3 findings, a request to write
a [test](repository-checks.md#model-written-checks), with the finding, the source
it cites and one test file as an example when there is one. When you give a
[note](local-model-review.md#the-reviewer-note) with `--note` or
`--note-file`, it is sent to the providers of both models, after the same
secret scan as the rest of the request. The [learnings](learnings.md) that
match a changed file are sent to the provider of the finding model only, after
the same scan; the secret scanner also masks each one before `yu learn`
keeps it. The title and body of each [linked issue](local-model-review.md#linked-issues)
the review read are sent to the providers of both models, after the same scan,
and can be cut to fit the request.
A review sends no API key and no environment variable value. Da Yu reads commits from the repository's
stored objects and reads uncommitted changes only for
[`yu review --uncommitted` or `--staged`](commands.md#uncommitted-changes).

Where the source goes depends on the route that your setup saved:

| Route | Where the source goes |
| --- | --- |
| A model server on this machine (`local`) | Numeric loopback addresses only (`127.0.0.1` or `[::1]`). Proxies are disabled and the connection is confined to the numeric loopback address. |
| OpenRouter with zero data retention (the default when both models have such endpoints) | OpenRouter, with zero data retention required on every request. |
| OpenRouter without it (`--without-zdr`) | OpenRouter, with zero data retention not required by Da Yu. The text output says so on every review: your OpenRouter account settings decide. |
| Ollama Cloud, OpenCode Go | The provider's endpoint, over HTTPS. |
| Your ChatGPT plan (`chatgpt-plan`) | OpenAI (`api.openai.com`), over HTTPS, under your ChatGPT account and with `store` set to `false`. Da Yu treats this route as not zero data retention. See [ChatGPT plan](remote-model-review.md#chatgpt-plan). |
| Ollama Cloud through the Ollama app on this machine (`ollama-signin`) | Your local Ollama relays the request to Ollama Cloud. It is a remote provider. |

What a provider keeps is set by its terms and your account, beyond the
zero-data-retention requirement that Da Yu puts in an OpenRouter
request. Read your provider's terms.

The result, the setup folder and the usage ledger stay on your machine. The
ledger holds amounts, not a key, source, prompt or reply.

## What a discussion turn sends

[`yu discuss`](local-model-review.md#discussing-a-finding) sends a request
to the provider of the checker model only. The same request can be sent to it
again, once when the answer was not usable and after a rate limit. It holds the
checker's instructions and the finding you ask about, and from the two reviewed
commits:

- the changed and removed lines of the finding's own file, and the code in any
  file that the finding's verdict cites, with the changed lines beside a cited
  deletion;
- the code around them in the head commit: enclosing definitions, and the direct
  references and related tests that use them, which can be in other files;
- the instruction files, the review config's instructions and intent
  documents, the commit messages, the review's note and the linked issues it
  recorded, as in the review. GitHub is not asked again.

It holds nothing else of the change. It also holds your message and the earlier
messages and answers of that finding's discussion, at most 8 of them. The finder
model receives nothing. The whole request passes the same secret scan as a
review's requests, so a secret in your message or in an earlier turn is masked,
or the request is refused and nothing is sent. Your messages and the checker's
answers are kept in the setup folder beside the review, on your machine.

## Secret scanning

Every model request, to a model server on this machine or to a remote provider,
passes two Betterleaks scans in the secret scan helper before it is sent. The
only exceptions are investigation requests and setup's fixed test messages.
The first scan checks the request fields and masks any finding, and the masked
request must then scan clean. A binary that pins no helper, or a missing or
changed helper, refuses the review and sends nothing. The scanner matches
patterns, so it is not complete: on the reviewed corpus it found 11 of 14
expected occurrences, and it misses bearer credentials, AWS secret keys and AWS
session tokens. Do not rely on it to make a secret safe to send. Details are in
the
[operations guide](operations.md#secret-scanner-runtime-boundary) and the
[OpenAI provider boundary](openai-provider.md).

## Zero data retention

When both OpenRouter models have zero data retention (ZDR) endpoints, setup
turns it on unless you decline. Da Yu then sends the requirement on every
request and pins the endpoints that qualify. If you continue without it
(`--without-zdr`), the result carries the limitation
`openrouter_zero_data_retention_not_required`, and the text output prints a
line saying so. See
[the OpenRouter profile](openrouter-zdr-profile.md).

## Other network requests

| When | Request | What it sends |
| --- | --- | --- |
| `yu init`, OpenRouter | One GET of OpenRouter's public model list and one of its zero-data-retention endpoint list | Nothing about you or the repository; no key. |
| `yu init` and `yu keys set`, OpenRouter | One GET `/api/v1/key` to check a new key | The key as a bearer credential. No source. It costs nothing. |
| `yu init`, Ollama Cloud and OpenCode Go | One GET of the provider's model list, on `ollama.com` or `opencode.ai` | Nothing about you or the repository; no key. |
| `yu init`, ChatGPT plan | The sign-in at `auth.openai.com` in your browser, answered on `127.0.0.1`; from Da Yu, the requests that register and complete it, and a GET of `https://api.openai.com/v1/models` | The app name Da Yu, a random identifier of this machine, and the sign-in's codes and tokens. No source. |
| Any command that uses or ends a ChatGPT sign-in | A GET of the sign-in service's public settings at `auth.openai.com`, a GET of its public keys when you sign in, and a renewal of the access token when it is due | The settings and keys requests carry nothing about you. The renewal carries the client ID and the refresh token. |
| `yu keys sign-out chatgpt` | A request to `auth.openai.com` that revokes the sign-in, repeated a few times if it fails | The client ID and the token. |
| `yu doctor --live` | A GET of the model list of the provider, or of each local server, and, for OpenRouter, one GET `/api/v1/key` | The key or access token as a bearer credential where the provider takes one. No source. |
| `yu usage`, for each OpenRouter key it shows, with or without a limit | One GET `/api/v1/key` to show OpenRouter's own figures | The key as a bearer credential. |
| `yu config models refresh` | One GET of each model list your sources file names, remote ones only with `--allow-remote` | The key as a bearer credential when the source names one. No source. See [model catalog](model-catalog.md). |
| `yu checks advisories update`, after you confirm | One GET of `https://osv-vulnerabilities.storage.googleapis.com/ECOSYSTEM/all.zip` for each package ecosystem of your lock files | The ecosystem's name, such as `npm`. No package name and no credential. |
| `yu init`, if you give an evidence page | One HTTPS GET of the public page you name, after you confirm. It follows up to two redirects, goes only to public addresses, and is limited to 8 MiB and 20 seconds. | No key, cookie, repository content or query string. Only its SHA-256 is kept. |
| `yu init`, a model server on this machine | GETs of the model lists of the known local servers and of Ollama's `/api/tags`; with your agreement, two test requests with fixed sample code | Loopback only. |
| `yu init`, Ollama signed in to Ollama Cloud | One GET `/api/tags` to your local Ollama; with your agreement, a fixed test message, "Reply with OK", to the finder model | Your local Ollama passes the test message on to Ollama Cloud. No source. |
| The terminal app and `yu review`, packaged install | One GET `https://api.github.com/repos/georgejieh/da-yu/releases?per_page=20`, at most once a day, cached in the state folder | No credential or identifier, and a fixed `User-Agent: da-yu-update`. GitHub sees your address. Turn it off with `DA_YU_UPDATE_CHECK=off`. |
| `yu update` | The same release list, then the build you choose from GitHub's asset hosts | Nothing about you. |
| `yu review`, for each [linked issue](local-model-review.md#linked-issues) it asks for, at most 3 | One fetch of `https://api.github.com/repos/OWNER/REPO/issues/NUMBER`, limited to 1 MiB and 10 seconds. It can follow a redirect within api.github.com, which GitHub sends for a transferred issue, and never one to another host. A local-only setup sends it only for an issue you name with `--issue`. Turn it off with `--no-issues` or `intent.linked_issues: off`. | The owner, repository and issue number, and the token of `GITHUB_TOKEN` or `GH_TOKEN` as a bearer credential when one is set; `User-Agent: da-yu` with the version. GitHub sees your address and, with a token, your account. Without a token, GitHub allows 60 requests an hour for each IP address. |

On a development install, the update check reads only a local folder and makes
no request, and it says nothing when it cannot tell. See [updates](updates.md).

The setup of the [web UI](web-ui.md#setup) sends the requests of `yu init`
above, and the test message through Ollama only when you press Send the test
message. When it opens, it looks for model servers on this machine (loopback
only).

## What is not done

- A review runs the repository's tests only after you consent, inside a sandbox
  with no network and no access to your home folder or keys. See
  [repository checks](repository-checks.md). Building the repository index makes
  no network request either.
- Da Yu treats repository text, including files that look like
  instructions, as data. See the
  [prompt-injection boundary](prompt-injection-boundary.md).
- Da Yu does not show or log a key, or put one in a command line, a
  request body, a result or a setup file. See [API keys](keys.md#what-never-happens).
