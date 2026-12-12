# approval-message.sh

- `approval-message.sh`

  while a person's approval of a root's spec stands, the root architect's model requests carry the approval message, captured from real sessions of the pinned Oh My Pi, each the root architect of an issue with this checkout's two plugins packed as the release packs them, in the sandbox launch's order, and a recorder of every request body loaded last, on the pod's own `models.yml` and operator overlay, so every turn is a real model call through the pod's gateway, against a stand-in daemon whose approval route answers none until a case's entry is sent and then the approval, in the daemon's own words:
  the pod's `models.yml` and overlays set no remote compaction and no Bedrock route;
  on the overlay's `default` model, the entry of each of the six paths, to an idle session and to one in a turn after a tool result, the carried root's among them, is followed by a request whose last entry is the message as `system`, and by later requests that hold it with the same bytes right before its answer;
  two cards in one window, a people's-answers message, the reverse plugin order, two compactions, a fresh session, three relaunches around a changes request and a later approval, the date reminder, a task subagent, a side turn and the handoff prompt each hold the message where the check says, and R1's words sent as a card go as a user message;
  then on each model of the architect's fallback chain, which the run reads from the pod's two overlays when it starts, the message is the last entry as `system` where the pinned build's catalogue says the model takes a system message inside the conversation, and on any other it ends the top-level system prompt and is nowhere else, with pi-legion's mark in the session;
  and a session that falls back from claude-opus-5-5 to gemini-4-neon on a rate limit and returns once the rate limit's cooldown has ended holds the text at the end of gemini-4-neon's system prompt alone, then the earlier placement at its place.
  `APPROVAL_MESSAGE_PLUGINS_REF=origin/main` packs main's plugins instead, the negative control, which passes exactly when its requests hold no approval message; `APPROVAL_MESSAGE_PLUGINS_REF=e516478c APPROVAL_MESSAGE_ENTRIES=chain-flag-off` is the flag-off negative control on the models of that chain that take no system message inside the conversation.
  `APPROVAL_MESSAGE_ENTRIES=top-level-capture` runs none of the cases: it writes the wire bodies Oh My Pi itself sends to claude-sonnet-5 and to each model of that chain that takes no system message inside the conversation (a Responses model in both of its forms), from sessions that load the recorder alone, under `packages/pi-legion/test/fixtures/approval-context/top-level/`.
  Legion pod only

```sh
bash scripts/e2e/approval-message.sh     # → "approval message capture: PASS", exit 0
APPROVAL_MESSAGE_ONLY=chain: bash scripts/e2e/approval-message.sh     # the route's settings, then the chain cases and the fallback case alone → "approval message capture: PASS", exit 0
APPROVAL_MESSAGE_PLUGINS_REF=origin/main bash scripts/e2e/approval-message.sh     # the negative control → "approval message capture: negative control PASS", exit 0 when no request holds an approval message, else exit 1
APPROVAL_MESSAGE_PLUGINS_REF=e516478c APPROVAL_MESSAGE_ENTRIES=chain-flag-off bash scripts/e2e/approval-message.sh     # the flag-off negative control → "approval message capture: flag-off negative control PASS", exit 0
APPROVAL_MESSAGE_ENTRIES=top-level-capture bash scripts/e2e/approval-message.sh     # no case: the top-level capture → "approval message capture: top-level capture PASS: <n> bodies under …", exit 0
```

While a person's approval of a root's spec stands, the root architect's model requests carry the approval message that `POST /legion/v1/claims/approval` answers, and Oh My Pi sends it as `system` to a model that takes a system message inside the conversation.
It runs in a Legion pod, on the pod's own model route, and each session reads the pod's operator overlay through `PI_CONFIG_FILES` as the pod's own sessions do.
The cases on the default model run `--model @default`, the model the overlay puts on `default`, and reach the pod's model gateway through a recording proxy, so every turn is a real model call.
That model must take a system message inside the conversation: each case on it reads the placement as `system`, and a model that takes none fails those cases.
The proxy is the session's stand-in server:
the run's `models.yml` is the pod's `anthropic` provider with its `baseUrl` at the proxy and, where the pod's file holds a literal key, a placeholder key, and the proxy records each request body, forwards the request to the pod's own `baseUrl` with the headers Oh My Pi sent, the placeholder replaced by the real key, and streams the answer back.
Each chain case's session links the pod's own `models.yml` into its profile as it is, so it reaches each provider as that file names it;
the fallback case's session reads a copy of the pod's whole file, mode 0600 in the run's work directory and removed with the session, whose `anthropic` `baseUrl` is the stand-in, which forwards as the proxy does until the case has it answer a rate limit.
The driver reads the real base URLs and keys from the pod's `models.yml` in its own process alone; nothing the run prints or keeps holds either, or any header value.
It needs `bash`, `bun` (after `bun install` at the checkout's root), `go`, `curl`, `tar`, `jq` and `flock` (for [`lib/pack-plugin.sh`](./lib/pack-plugin.md#libpack-pluginsh)), and `git` with `APPROVAL_MESSAGE_PLUGINS_REF`, and no PostgreSQL, Docker, kube context or tmux; the top-level capture needs `bash`, `bun`, `curl` and `tar` alone.

| input | default | what it is |
| :--- | :--- | :--- |
| `APPROVAL_MESSAGE_MODELS` | `$PI_CODING_AGENT_DIR/models.yml` | the pod's `models.yml`, whose `anthropic` provider must offer the overlay's `default` model, since the run's own `models.yml` for the cases on that model holds that provider alone, and on which the pinned build must offer each model of the architect's fallback chain |
| `APPROVAL_MESSAGE_OVERLAY` | the `overlay.yml` that `PI_CONFIG_FILES` names | the pod's operator overlay, whose `modelRoles.default` every case but the chain cases runs |
| `APPROVAL_MESSAGE_ROLE_OVERLAY` | `role-architect.yml` beside the operator overlay | the overlay of the pod's architect role, which the driver reads after the operator overlay, as a pod's architect session reads the two through `PI_CONFIG_FILES`, for the `retry.fallbackChains` of claude-opus-5-5 that the chain cases, the flag-off negative control and the top-level capture run |
| `APPROVAL_MESSAGE_ENTRIES` | `each-path` | which entry files the entry cases send: the first of each of the six paths, or `every` file; or `chain-flag-off`, the flag-off negative control alone (below); or `top-level-capture`, which runs no case but the top-level capture (below) |
| `APPROVAL_MESSAGE_ONLY` | unset: every case | a prefix of case names: only the cases whose names start with it run, after the route's settings; `chain:` runs the chain cases and the fallback case |
| `APPROVAL_MESSAGE_PLUGINS_REF` | unset: this checkout | a git revision whose two plugins the run packs and loads in place of this checkout's, and checks that no request holds an approval message, or, with `chain-flag-off`, runs the flag-off cases on them |
| `APPROVAL_MESSAGE_OMP_ROOT` | `$TMPDIR/omp-pin` | where the pinned build is installed; a build already there at `.omp-pin`'s version is used again |
| `APPROVAL_MESSAGE_EVIDENCE_DIR` | a fresh directory under `TMPDIR` | kept and printed: the transcript, `logs/` (the NATS server, each pack, a revision's `bun install`) and `records/`, every session's recorded events, one file per case |

| check | what it holds |
| :--- | :--- |
| `prerequisites` | the tools, the driver and `node_modules`, a readable `models.yml`, a readable overlay and a readable architect role overlay |
| `omp` | the build `.omp-pin` names, installed as [`.github/actions/install-omp`](../../../.github/actions/install-omp/action.yml) installs it: mise's GitHub backend fetches that build's release asset for the platform and unpacks it, and a pod has no mise, so the script fetches and unpacks the same asset, and `omp --version` must print the pin's release |
| `nats` | the NATS server the run builds (`packages/envoy/internal/testnats/cmd/natsd`) and starts on a port the kernel picks, since a session whose Envoy plugin reaches none is given no consumer and its claim boot ends it; `go install` puts it in `$TMPDIR/legion-e2e-natsd`, where it stays for the next run, and links it again only when what it is built from changed |
| `plugins` | `@sjawhar/pi-envoy` and `@sjawhar/pi-legion` packed by [`lib/pack-plugin.sh`](./lib/pack-plugin.md#libpack-pluginsh), from this checkout or from a `git archive` of `APPROVAL_MESSAGE_PLUGINS_REF` after `bun install` there, and unpacked; a session loads each unpacked package's directory, as the sandbox launch loads the image's |

Then the driver, `packages/pi-legion/test/approval-message-capture.ts`, run with `bun`, checks the route first: the `anthropic` provider of the pod's `models.yml` offers the model the overlay puts on `default`, and the pinned build offers each model of the architect's fallback chain on that file.
The run reads that chain when it starts; the driver names no model of it.
It is the `retry.fallbackChains` entry of `anthropic/claude-opus-5-5` in the files a pod's architect session reads through `PI_CONFIG_FILES`, the operator overlay and then the role overlay, the later file's entry winning, as Oh My Pi reads them.
Each model of it is judged by what the pinned build's catalogue gives it on the pod's `models.yml`: one `omp --mode rpc` that loads no extension, on a scratch profile with that file linked in and the operator overlay, answers the RPC `get_available_models` and sends no model request, and the driver reads each model's wire API and `compat.supportsMidConversationSystem` from that answer and prints nothing else of it.
The driver prints the chain it read, with each model's API and whether it takes a system message inside the conversation.
It prints `== <case>`, what it observed and `ok <case>` or `FAIL <case>: <why>` for each case, and ends the run.
A failed case does not stop the run, since each case is a session of its own, and the last line is `approval message capture: PASS` or names the first case that failed; a failure before the first case, the route's check among them, ends the run with `approval message capture: FAIL: <why>`.
Each case is one root architect's session, run by `runLegionPane` (`packages/pi-shared/test/omp-harness.ts`) with the two plugins and then the recorder (`packages/pi-legion/test/approval-context-recorder.ts`), whose `before_provider_request` handler writes every request body Oh My Pi sends with each message's per-call mark.
The run never sets `LEGION_CAPTURE_PLACEMENT`, so the recorder's own stand-in placement stays off and every approval message is pi-legion's.
The daemon is a stand-in: its claim routes, the Envoy listener, Dispatch's people's-answers route, and the approval route, which answers `{approval: null}` until the case sends its entry and the approval from then on.
The approval's words are the daemon's own, which `go run ./internal/prompts/cmd/approval-message` in `packages/daemon` prints from `prompts.ApprovalMessage`, and so are the entries: each is a file of `packages/daemon/internal/workflow/testdata/approval-entries`, which the daemon's approval-path test checks against the emitted entry.
A notice and a role message reach the session as an Envoy card on its role lane, built as the listener builds the envelope of the daemon's publish;
a task reaches it as the shim's RPC prompt, which a session in a turn refuses, and which the shim sends again when that turn ends.
Each session's appended system prompt (`CONTRACT` in the driver) says which tool calls each message asks for, so the model makes the requests the case reads and acts on no task or card.
It identifies Oh My Pi's handoff prompt as a request for its document and no tool call, because the host sends that prompt with `tool_choice: none`.

The cases, and what each holds:

- the route's settings, the first case of every run: the pod's `models.yml`, its operator overlay and its architect role overlay set no `remoteCompaction`, no `compaction.remoteEndpoint` and no Bedrock route (a provider of the `models.yml` that is named so or whose `api` or host names Bedrock, or a model role or a fallback chain of an overlay that names such a provider), one line per file saying only whether each is set; and a file of the two overlays chains claude-opus-5-5 to models, the chain the chain cases run, which the case notes, and which it fails on only where neither file does;

- the entry of each of the six paths, to a session idle after a turn of its own and to one in a turn after a tool result, the carried root's notice among them with the carried message that names the other root's spec:
  no request before the entry holds the message, the first request of the conversation after it holds the message as its last entry with role `system`, and each later request holds it with the same bytes and role right before the assistant message that answered that first request;

- two cards in the same window, a people's-answers message in the same request, and the two plugins in the reverse order with that answers message:
  one placement only, still the last entry;

- a compaction by the route's own method order that summarizes the message's answer, after which it is the last entry again, and one that keeps that answer, before which it stays;
  the compaction's own requests, which reach no `before_provider_request` handler and which the proxy records, make no new placement:
  a remote compaction's request holds the copy at its place, and a summary request holds no approval message;
  on a route whose compaction makes no remote request, the case says that a remote compaction's own request was not exercised there;

- a fresh session, whose route answers the approval from its start: its first request holds the message last;

- a relaunch into the same session (`--resume`), then a changes request, a relaunch, a later approval and a relaunch:
  after each relaunch the copy stays at its place with the same bytes, the changes request makes no new placement, and the later approval's message is placed last while the earlier copy stays;

- the date-reminder case, a card to a session resumed with a journaled date-cwd-reminder entry that names the day before, with a new people's-answers message:
  Oh My Pi's reminder is a user message right after the last message that is not per-call, the message is the last entry and `system`, and that request's messages equal the next request's before the answer, byte for byte, with `cache_control` set aside;

- a task subagent, whose requests hold no approval message, and a side turn and the handoff prompt, which make no new placement and hold the copy right before its answer;

- R1's words sent as a card that wakes an idle session, with no approval standing, which Oh My Pi sends as a user message;

- the chain cases, a session on each model of the chain the run read, at its selector's thinking level, each with the design-approved entry and two requests after it, whose bodies the recorder writes on every provider's route, and each request's model holding the flag the catalogue gave it:
  no request before the entry holds the message;
  on a model that takes a system message inside the conversation, the first request after the entry holds it as its last entry with role `system`, and the next holds it at its place with the same bytes and role;
  on any other, each request after the entry ends its top-level system prompt with the message in its API's form, no other part of those requests holds it, and the session holds one `legion-approval-top-level` mark for that version and model: on `openai-completions` the last leading `system` or `developer` message ends with a blank line and the message, on `openai-responses` `instructions` or the last leading `developer` item does, and on `anthropic-messages` a last block of `system` of its own holds it;
  a model on any other wire API, which pi-legion does not place the message on, fails its case, which names the model and the API;

- the fallback case, a session on `anthropic/claude-opus-5-5:xhigh` whose case overlay sets `retry.fallbackChains` to `anthropic/claude-opus-5-5: [model-gateway/gemini-4-neon:high]` and `retry.rateLimitWalksChain: true`, as the pod's role overlay does, on the copy of the pod's `models.yml` whose `anthropic` `baseUrl` is the stand-in; left at its default, a rate limit whose stated wait is below `retry.maxDelayMs` would hold the session on claude-opus-5-5 and retry it after that wait:
  after the entry and the request that holds its placement's answer, the stand-in answers each request to claude-opus-5-5 with 429 `rate_limit_error`, `x-should-retry: false` and a `retry-after` of 30 seconds, the cooldown Oh My Pi gives that model, so one prompt's first request fails with no retry and Oh My Pi falls back to gemini-4-neon at once for that prompt's two requests (a request the gateway refuses and Oh My Pi sends again counts once);
  then it forwards again, the driver waits until that cooldown has ended, and one more prompt makes one request, which Oh My Pi sends to claude-opus-5-5 again by itself;
  the stand-in answered one request with the rate limit, which held the copy at its place, the two gemini-4-neon requests hold the text only at the end of their top-level system prompt, and the first request after the return holds the earlier placement at its place with the same bytes and role `system`.

[`approval-message-omp.test.ts`](../../../packages/pi-legion/test/approval-message-omp.test.ts) runs the cases on the default model in CI, on a stand-in model (provider `anthropic`, claude-opus-5-5 and claude-sonnet-5, no compat line): the list in both plugin orders, and the list once more on claude-sonnet-5, a model that takes no system message inside the conversation, where each case reads the message as a new last block of the request's `system` that no other part of the request holds, a changes request takes it out, and a later approval's text takes the earlier one's place.
With `APPROVAL_MESSAGE_PLUGINS_REF`, the run then checks that no request of any case holds an approval message, which is the negative control's own check, and the only one its exit status reads: its placing cases fail at their first placement.
It ends with `approval message capture: negative control PASS` and exit 0 when the run's sessions sent requests and none of them holds an approval message, and otherwise with `approval message capture: negative control FAIL: <why>` and exit 1.
With `APPROVAL_MESSAGE_ENTRIES=chain-flag-off` the run is the flag-off negative control: after the route's settings, the chain session on each model of the chain the run read that takes no system message inside the conversation alone, with the plugins `APPROVAL_MESSAGE_PLUGINS_REF` names, which for `e516478c` are pi-legion's from before it put the message at the end of the top-level system prompt.
Each case must show the message as a user message of the conversation of the first request after the entry, and no top-level system prompt of the session holding it; the run ends with `approval message capture: flag-off negative control PASS` and exit 0, or names the first case that failed and exits 1.
With this checkout's plugins those cases fail.
Each session's scratch root is under `TMPDIR`, removed with the session; the run's work directory (the NATS server's store, the packed plugins, a revision's tree and the fallback case's copy of `models.yml`) is removed at the end with the NATS server, however the run ended, and the evidence directory, the installed build and natsd stay.

## The top-level capture

`APPROVAL_MESSAGE_ENTRIES=top-level-capture` runs none of the cases.
It captures the wire bodies Oh My Pi itself sends to the models whose `compat.supportsMidConversationSystem` is off, which pi-legion's unit tests of the approval message's place at the end of the top-level system prompt read.
After the `prerequisites` check, which in this mode refuses `APPROVAL_MESSAGE_PLUGINS_REF` and `APPROVAL_MESSAGE_ONLY`, and the `omp` check, it starts no NATS server and packs no plugin; the driver reads the architect's chain and the pinned build's catalogue as the run above does, then runs short sessions of the pinned build, one after another, each on the pod's own operator overlay through `PI_CONFIG_FILES`, with the recorder alone loaded, neither plugin, so no approval handler touches a request, and `CONTRACT` appended to its system prompt.
Each session's `models.yml` is the pod's own, linked into the session's profile, so every request is a real model call through the pod's gateway, two per session: a first prompt, its answer, and a second prompt, none of which asks for a tool call.
The sessions run `anthropic/claude-sonnet-5:xhigh` (`anthropic-messages`), which the chain does not name, and each model of the chain that takes no system message inside the conversation, at its selector, on the API the catalogue gives it.
Each model on `openai-responses` runs once more from a copy of the pod's `models.yml`, mode 0600 in the run's work directory and removed once that session ends, whose entry for it sets `compat.supportsDeveloperRole` to the value that gives the other Responses form than its first body showed: Oh My Pi sends a reasoning model's system prompt as leading `developer` items when that flag is on, and as `instructions` otherwise.
A model of the chain on another wire API is a failed session, which names the model and the API.
Before the first session the driver checks that the pod's `models.yml` offers each of those models on that API.

From each session it writes the `before_provider_request` body of the second prompt, which holds the system prompt, the first prompt, its answer and the second prompt, to `packages/pi-legion/test/fixtures/approval-context/top-level/<model>.json` (`<model>-instructions.json` and `<model>-developer.json` for the two Responses forms), and prints where.
pi-legion's unit tests (`src/approval-message.test.ts`) read `claude-sonnet-5`, `gemini-4-neon`, `kimi-k3.1-pro`, `gpt-6.2-sol-instructions` and `gpt-6.2-sol-developer` by name, as the body of each API; a capture leaves an existing fixture unchanged when the selected chain does not include that model.
Each file starts with `captured`: the command, what `omp --version` prints, the build `.omp-pin` names and the date (UTC, to the second); then `shape`, `how`, `placeholders`, `model` (the provider, id, API, thinking level, the flag as the request's model held it, and which `models.yml`), `systemPrompt` (the form and the JSON paths of the parts that hold the top-level system prompt), and `payload`, the body as Oh My Pi built it.
Every local path is written over with a placeholder, and the driver refuses a body that still holds a local path, a private host, a deployment key, a Dispatch link, a credential's field or a key the pod's `models.yml` resolves to, which it reads in its own process alone and never prints.
A session fails when its request went to another model, when that model takes a system message inside the conversation, when its last answer ended in an error, or when its body holds the system prompt in none of the forms of its API, or the second body of a Responses model in the same form as its first.
It prints `== <session>`, the file it wrote and `ok <session>` or `FAIL <session>: <why>` for each session, and ends with `approval message capture: top-level capture PASS: <n> bodies under …` and exit 0, or with `approval message capture: top-level capture FAIL: <the first session that failed>` and exit 1.
Each session's record goes to `records/top-level-<session>.jsonl` in the evidence directory.
