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
| `ledger` | A Dispatch project reference `dispatch://<PROJECT>`, a Dispatch document reference, or a file path. A project's ledger uses one document per day. A document or file uses dated sections. Entries are append-only. |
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
| `report_to` | Optional Dispatch issue reference for reports. Without it, report to the owner's Dispatch Inbox and notify the proxy session. |
| `report_project` | Dispatch project key for report asks when `report_to` is absent and the ledger is a document or file. |
| `due` | Follow-through durations, by key. Defaults to `approval: 4h`, `answer: 4h`, `code_owner_review: 6h` and `deployment: 2h`. |

Use positive integers followed by `s`, `m`, `h` or `d` for durations. The parsed config keeps the YAML key names and stores durations in milliseconds.

### Effective mode

A project mode overrides the owner's mode for that kind. A configured `decide` needs the latest live shadow round for that kind at the scope that supplies the mode. The round must meet the bound, include enough owner answers, and have a matching shadow report the owner answered before the config changed. A project inheriting the owner's mode uses the owner-wide round. An explicit project mode uses a round measured for that project. Approvals and questions also need their separate owner-wide historical bound to be met. When a prerequisite is missing, the effective mode is `shadow`. An active owner hold reaches every project. An active project hold applies within that project. `off` stays `off`.

### Graph items

`kinds.graph_items` defaults to `off` and is set at owner scope. A live graph kind requires `graph.person`, `graph.server` (an HTTP or HTTPS URL), `graph.repository` (`owner/repo`) and `due.graph_item` (the verdict deadline). `graph.metrics_project` optionally names the Google Cloud project for cost readings. Set `records` to a Dispatch project reference if `ledger` points elsewhere. If `ledger` is absent, `records` supplies its location.

The graph kind keeps its own entries in the `## graph_records` section of the day's record document in the `records` project, apart from the engine's `## graph_items` entries. A graph item's key is the GitHub URL of its record file, `https://github.com/<graph.repository>/blob/HEAD/<path>`, with each path segment URL-encoded. The kind maps the URL back to the path before each read, act and record.
