# Owner proxy config

The command reads `${XDG_CONFIG_HOME:-$HOME/.config}/legion/owner-proxy.yaml` unless you pass `--config <path>`. A parse error stops the proxy and is reported. Start the proxy again after correcting the file.

```yaml
owner:
  email: <owner-email>
  github: <owner-login>
ledger: dispatch://<PROJECT>
model: <model-id>
kinds:
  approvals: shadow
  questions: shadow
  code_owner_reviews: shadow
  deployments: off
```

| Key | Value |
| --- | --- |
| `owner.email`, `owner.github` | Required Dispatch email and GitHub login. |
| `ledger` | A Dispatch project reference `dispatch://<PROJECT>`, a Dispatch document reference, or a file path relative to this config file or absolute. A project's ledger uses one document per day. A document or file uses dated sections. Entries are append-only. |
| `model` | Required model identifier for judging. |
| `kinds` | Set each of `approvals`, `questions`, `code_owner_reviews` and `deployments` to `off`, `shadow` or `decide`. These four keys have no default. |
| `instructions` | Optional prose for the judge to apply to the item. |
| `principles` | Optional mapping with exactly one nonempty `path`, `document` or `text`. Use a file path, a Dispatch document reference or inline prose, respectively. |
| `projects.<PROJECT>` | Optional overrides for `kinds`, `instructions` and `principles`. Missing fields inherit from the owner. A GitHub item uses the project whose Dispatch `default_repo` matches its repository. |
| `github.orgs`, `github.teams` | Organizations and `organization/team` slugs that identify the review scope. Both default to an empty list. |
| `github.deploy_repositories` | Repository names in `organization/repository` form. To name a custom preview artifact, use an entry with `repository` and `preview_artifact`. The list defaults to empty, and the artifact name defaults to `preview`. |
| `credentials.dispatch` | A broker secret name for both permissions, or a mapping with `read` and `write` secret names. |
| `credentials.github` | One broker secret name for all configured organizations, or a map from each organization to a secret name or `read` and `write` mapping. |
| `credentials.grant_ttl` | Requested grant lifetime, `7d` by default. |
| `always_ask` | List of Dispatch project or issue keys, document slugs, `owner/repo`, `owner/repo#number`, `kind:<kind>`, or prose categories such as `a change to a permission boundary`. Any matching entry holds the item. Defaults to `[]`. |
| `sample` | Fraction of eligible items sent to the owner for an independent answer, from zero to one. Defaults to `0.10`. |
| `shadow_minimum_answers` | Minimum answers by the owner for each kind's measurement. Defaults to 20 for `approvals` and `questions`, and 10 for `code_owner_reviews` and `deployments`. |
| `review_at` | Daily review time in UTC in `HH:MMZ` form, `"03:00Z"` by default. |
| `learning` | `off` by default. Set `propose` to run `owner-proxy daily-run` with a separate daily schedule. It edits never-approved Specs, asks before changing approved Specs, and requests approval after verified changes. |
| `learning_to` | Dispatch issue for learning asks, as `dispatch://KEY-N` or `KEY-N`. It is required when `learning` is `propose` and ignored when `learning` is `off`. The proxy opens these asks in its own session's name. |
| `report_to` | Optional Dispatch issue for an isolated sink test. The launcher records the exact bound `http://127.0.0.1:<port>` origin in a private `0600` file and sets `OWNER_PROXY_ISOLATED_DISPATCH_ATTESTATION` to its absolute path. The subprocess uses that same origin for `DISPATCH_URL`. Leave this setting unset on deployed runs. |
| `report_project` | Legacy Dispatch project for report asks. Leave this unset on deployed runs. |
| `due` | Follow-through durations, by key. Defaults to `approval: 4h`, `answer: 4h`, `code_owner_review: 6h` and `deployment: 2h`. |

Schedule `owner-proxy daily-run --config <path>` in a Dispatch-authenticated session with access to the event store, model, and shared ledger. Use the same state directory for manual runs and the scheduled run so the lock covers both. The run uses the last saved source cursor and a ten-minute settle margin. Enable the schedule after the daily-run change merges and Check 12 passes.

Run failures are recorded in `${XDG_STATE_HOME:-$HOME/.local/state}/legion/owner-proxy/reports.jsonl`. The isolated sink test records each failure there before attempting its optional comment.

Use positive integers followed by `s`, `m`, `h` or `d` for durations. The parsed config keeps the YAML key names and stores durations in milliseconds.

### Effective mode

A project mode overrides the owner's mode for that kind. A configured `decide` needs the latest live shadow `round` with `measurement: shadow` for that kind at the scope that supplies the mode. The round must be `met` and meet the `owner_answers` minimum. The `shadow_report` receipt must match its kind, project, `round_id` and report reference. Its `answered_at` must follow or equal the round time and predate the config edit. Omit `project` for owner-wide records. A project inheriting the owner's mode uses the owner-wide round. Approvals and questions also need the latest owner-wide `round` with `measurement: historical` for their kind to be `met`. The evaluation writes the rounds and records the owner's acknowledgement of the shadow report.

When a prerequisite is missing, the effective mode is `shadow`. An active owner hold reaches every project. An active project hold applies within that project. `off` stays `off`.

### Graph items

`kinds.graph_items` defaults to `off` and is set at owner scope. A live graph kind requires `graph.person`, `graph.server` (an HTTP or HTTPS URL), `graph.repository` (`owner/repo`) and `due.graph_item` (the verdict deadline). `graph.metrics_project` optionally names the Google Cloud project for cost readings. Set `records` to a Dispatch project reference if `ledger` points elsewhere. If `ledger` is absent, `records` supplies its location.
