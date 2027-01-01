# Owner proxy config

The command reads `${XDG_CONFIG_HOME:-$HOME/.config}/legion/owner-proxy.yaml` unless you pass `--config <path>`. A parse error stops the proxy and is reported. Start the proxy again after correcting the file.

```yaml
owner:
  email: <owner-email>
  github: <owner-login>
ledger: dispatch://<PROJECT>
report_to: dispatch://<ISSUE>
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
| `specs` | Maps project keys to lists of Dispatch document references. A list may name a document from another project. The judge uses the last approved version of each listed document. |
| `principles` | Optional mapping with exactly one nonempty `path`, `document` or `text`. Use a file path, a Dispatch document reference or inline prose, respectively. The judge reads it when the project has no approved Spec document. |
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
| `report_to` | Required destination for failure notices. Use `dispatch://<ISSUE>` or `file:<path>`. Relative file paths resolve from the config directory. |
| `report_ceiling` | Positive integer. Defaults to 3. The last notice covers all remaining new causes from the wake. |
| `learning` | `off` or `propose`. Defaults to `off`. |
| `learning_to` | The Dispatch learning issue. Required when `learning` is `propose`. |
| `due` | Follow-through durations, by key. Defaults to `approval: 4h`, `answer: 4h`, `code_owner_review: 6h` and `deployment: 2h`. |

Each wake groups failures by type and by the source, item, or grant that failed.
Further occurrences of an open cause add details to the ledger.
A source recovery notice lists the items found after the outage.
A cause can send another notice after a complete wake observes that it has cleared.
A notice that would exceed 50 items or 32,000 JavaScript string code units gives the counts and the first items.
The full list is a linked document on the configured issue or stays in the configured report file.
File destinations receive JSON lines. Dispatch destinations require the bound `http://127.0.0.1:<port>` origin in `DISPATCH_URL` and a matching private `0600` attestation file named by `OWNER_PROXY_ISOLATED_DISPATCH_ATTESTATION`.
The proxy keeps its delivery journal in `${XDG_STATE_HOME:-$HOME/.local/state}/legion/owner-proxy/reports.jsonl`.

After an act succeeds, the manual cover runs `owner-proxy record-cover-act --entry-json - --config <path>` from its own session.
The JSON input contains `kind`, `item`, `revision`, `acted_at`, `answer`, and the source receipt `link`, with `project` when known.
The report compares the recorded act with the proxy verdict for the same item and revision.

Use positive integers followed by `s`, `m`, `h` or `d` for durations. The parsed config keeps the YAML key names and stores durations in milliseconds.

### Effective mode

A project mode overrides the owner's mode for that kind. A configured `decide` needs the latest live shadow `round` with `measurement: shadow` for that kind at the scope that supplies the mode. The round must be `met` and meet the `owner_answers` minimum. The `shadow_report` receipt must match its kind, project, `round_id` and report reference. Its `answered_at` must follow or equal the round time and predate the config edit. Omit `project` for owner-wide records. A project inheriting the owner's mode uses the owner-wide round. Approvals and questions also need the latest owner-wide `round` with `measurement: historical` for their kind to be `met`. The evaluation writes the rounds and records the owner's acknowledgement of the shadow report.

When a prerequisite is missing, the effective mode is `shadow`. An active owner hold reaches every project. An active project hold applies within that project. `off` stays `off`.

### Graph items

`kinds.graph_items` defaults to `off` and is set at owner scope. A live graph kind requires `graph.person`, `graph.server` (an HTTP or HTTPS URL), `graph.repository` (`owner/repo`) and `due.graph_item` (the verdict deadline). `graph.metrics_project` optionally names the Google Cloud project for cost readings. Set `records` to a Dispatch project reference if `ledger` points elsewhere. If `ledger` is absent, `records` supplies its location.
