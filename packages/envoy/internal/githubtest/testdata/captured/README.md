# GitHub's answers, captured for the fake GitHub

Each file here is GitHub's answer to the request of one `contract` row of
`../answer-inventory.tsv` (its `capture` column names the file), and `openapi/` holds the answers
GitHub's OpenAPI description gives the App's own routes, which the `fake-only` App-JWT rows are held
to. `TestTheFakeAnswersEachRouteInGitHubsShape` (`../../fake_test.go`) sends each contract row's
request to the fake (`Fake`), seeded with the row's state, and holds the answer to its file: the same
status, the same media type, and every member the fake answers, at every depth, one GitHub's answer
holds too, of the same JSON type. A null on one side matches any type on the other only at a member
GitHub documents as nullable (`nullableInGitHub`): an open pull request's `merge_commit_sha`, for one,
is GitHub's test merge and the fake's null. GitHub answers many members the fake does not, which no
reader of the harness reads, and those are no difference. `TestTheAppJWTRoutesAnswerInTheShapeOfGitHubsDescription`
holds the App-JWT rows to `openapi/` the same way.

One member the fake answers is not GitHub's, on purpose (`extraMembers`): the list of a commit's pull
requests (`commit-pulls-open.json`, `commit-pulls-merged.json`) is GitHub's list form of a pull
request, which carries `merged_at` and no `merged`. The fake keeps `fake-github.ts`'s `merged` there,
since Dispatch reads it beside `merged_at` (delivery's `headRow`) and the harness's seeds mark a merge
with `merged` alone (`e2e/acceptance/ci-check.sh`'s `fake_pull`).

## The files

Each file is `{"status": <status>, "headers": {...}, "body": <body>}`: the status of GitHub's status
line, its `Content-Type` and `X-Github-Api-Version-Selected` headers where it sent them (every other
header dropped), and its body. A scratch program split each command's `-i` output into those three
and wrote the file; a JSON body was decoded and written back with its members in name order, two
spaces a level. The one body that is no JSON, `commit-sha-media-type.json`'s, is its text as a JSON
string.

The scrub, the same for every file: each list keeps its first element alone, and each string longer
than 256 bytes keeps its first 256, cut at a whole character. A commit's `message` that names a
co-author is replaced by `a commit message (scrubbed)`, and a signed commit's `payload` by
`a signed commit payload (scrubbed)`, so no person's name or address is copied here; both stay
strings. Every member name and every JSON type is GitHub's; no other value changed. No request but
the OpenAPI read's carried a credential to a repository other than `cybermonklabs/legion`, which is
public, and no answer holds a credential.

The captures were made on 2026-12-04 from the INFRA-7709 issue pod: the files below between 08:09Z
and 08:12Z, through `gh` holding a Legion App installation token for `cybermonklabs` (REST API
version `2022-11-28`), and through `curl` with no credential where the command says so. In the
commands, `R=repos/cybermonklabs/legion`, `M=https://api.github.com/repos/cybermonklabs/no-such-repository-infra-7709`
(a repository that does not exist), `F=9779143b0df5a0448e50371161646c1b5fc541db` (the repository's
first commit), `S=6fe28d84be4f4a4ccd6f4fb80383bc728cd6e6c1` (the merge commit of #5987) and
`U=0000000000000000000000000000000000000001` (a commit no repository holds).

| File | Command | Target and answer |
| --- | --- | --- |
| `installation-repositories.json` | `gh api -i 'installation/repositories?per_page=2'` | the Legion App's installation on `cybermonklabs`, `total_count` 3 |
| `installation-repositories-empty.json` | none | no target answers an empty list on demand: the installation holds repositories. The row compares with `installation-repositories.json`'s object (`emptyListBaseCapture`), an empty `repositories` having no element to compare |
| `graphql-search-empty.json` | `gh api -i graphql -f query="$Q" -f q='repo:cybermonklabs/legion is:pr is:merged merged:2000-01-01..2000-01-02'`, `$Q` the text of `searchPullRequestsQuery` (`internal/dispatch/delivery/github_prs.go`) | `issueCount` 0, `endCursor` null |
| `workflow-runs-not-found.json` | `curl -sS -i "$M/actions/workflows/ci.yaml/runs"` | 404 `{message, documentation_url, status}` |
| `actions-runs-not-found.json` | `curl -sS -i "$M/actions/runs?head_sha=$U"` | 404 |
| `check-runs-not-found.json` | `curl -sS -i "$M/commits/$U/check-runs"` | 404 |
| `commit-pulls-not-found.json` | `curl -sS -i "$M/commits/main/pulls"` | 404 |
| `compare-not-found.json` | `curl -sS -i "$M/compare/main...main"` | 404 |
| `branch-ref-not-found.json` | `curl -sS -i "$M/git/ref/heads/main"` | 404 |
| `commit-not-found.json` | `curl -sS -i "$M/commits/main"` | 404 |
| `tree-not-found.json` | `curl -sS -i "$M/git/trees/main:.dispatch/architecture"` | 404 |
| `blob-not-found.json` | `curl -sS -i "$M/git/blobs/$U"` | 404 |
| `repository-not-found.json` | `curl -sS -i "$M"` | 404 |
| `workflow-runs-empty.json` | `gh api -i "$R/actions/workflows/ci.yaml/runs?head_sha=$U"` | `total_count` 0 |
| `actions-runs-empty.json` | `gh api -i "$R/actions/runs?head_sha=$U"` | `total_count` 0 |
| `actions-runs.json` | `gh api -i "$R/actions/runs?head_sha=$S&per_page=2"` | `total_count` 124 |
| `pull-open.json` | `gh api -i $R/pulls/6852` | #6852, open, head `8d17e83dfc3bf915784c9af764b1365774df4985` |
| `pull-merged.json` | `gh api -i $R/pulls/5987` | #5987, merged at `$S` |
| `check-runs-empty.json` | `gh api -i $R/commits/$F/check-runs` | `total_count` 0: the first commit has no check run |
| `check-runs-in-progress.json` | `gh api -i "$R/commits/920154920fb0126aa96b11478425a5eca6b7a5b1/check-runs?per_page=100" --jq '{total_count: 1, check_runs: [.check_runs[] \| select(.status != "completed")][:1]}'` | the head of #7053, open, whose CI ran at the capture: its run `changelog-fragments`, queued, GitHub's own element. The capture of 2026-12-04T07:05:16Z the plan offers in its place was not needed |
| `check-runs-completed.json` | `gh api -i "$R/commits/$S/check-runs?per_page=100" --jq '{total_count: 1, check_runs: [.check_runs[] \| select(.status == "completed")][:1]}'` | `ci-ok (dispatch)`, completed |
| `check-runs-output.json` | `curl -sS -i 'https://api.github.com/repos/github/codeql-action/commits/41bf9a35366afb51f7914e6e631235676e24722a/check-runs?check_name=CodeQL&filter=all&per_page=100'`, its body through `jq -c '{total_count: 1, check_runs: [.check_runs[] \| select(.output.title != null)][:1]}'` | GitHub's own CodeQL run (App `github-advanced-security`) on the head of a closed pull request of the public `github/codeql-action`, its output's title `No new alerts in code changed by this pull request`. The plan's target, `$S` with `select(.output.title != null)`, answered none: no check run at `$S`, nor at the heads of #6852, #7053 and `main`, carries an output title, since GitHub Actions leaves a job's null and no App writes check runs on `cybermonklabs/legion`. `curl` with no credential, since the pod's `gh` reaches only the Legion App's installations and refuses `-i` for a repository of another owner |
| `commit-pulls-empty.json` | `gh api -i $R/commits/$F/pulls` | `[]`: the first commit is in no pull request |
| `commit-pulls-open.json` | `gh api -i $R/commits/8d17e83dfc3bf915784c9af764b1365774df4985/pulls` | #6852, the head of `pull-open.json` |
| `commit-pulls-merged.json` | `gh api -i $R/commits/$S/pulls` | #5987 |
| `compare-status.json` | `gh api -i $R/compare/main...main` | `status` identical |
| `branch-ref.json` | `gh api -i $R/git/ref/heads/main` | `main` at `0e86f0fabf735b4a2fa51064d0cd3395b43ffd2a` |
| `commit-unknown-sha.json` | `gh api -i $R/commits/$U` | 422 `No commit found for SHA: $U` |
| `commit-sha-media-type.json` | `gh api -i -H 'Accept: application/vnd.github.sha' $R/commits/main` | `application/vnd.github.sha; charset=utf-8`, the bare sha |
| `commit.json` | `gh api -i $R/commits/main` | `main`'s commit |
| `tree.json` | `gh api -i "$R/git/trees/main:.dispatch/architecture"` | the architecture directory at `main` |
| `tree-empty.json` | none | git holds no empty directory, and GitHub answers 404 for the empty tree object. The row compares with `tree.json`'s object, an empty `tree` having no element to compare |
| `blob.json` | `gh api -i $R/git/blobs/b3a610eba080d34de3ac584e523992a123efc708` | `broker-client.md`, the entry `tree.json` keeps |
| `repository-unauthenticated.json` | `curl -sS -i https://api.github.com/user` | 401 `Requires authentication` |
| `repository.json` | `gh api -i $R` | `cybermonklabs/legion` |

## `openapi/`

The App's own routes (`GET /repos/{owner}/{repo}/installation`, `POST
/app/installations/{installation_id}/access_tokens`, `GET /app/installations`) answer only a JWT the
App signs, and the pod holds no App key (`gh api repos/cybermonklabs/legion/installation` answered
`401 A JSON web token could not be decoded`), so their rows are `fake-only` and their shapes come from
GitHub's OpenAPI description, read at 08:12Z from `github/rest-api-description` at
`cc4c0f2eadf3cbd600c13c7adaf6c4e3dcc5f33f` (description version 1.1.4):

```sh
gh api -H 'Accept: application/vnd.github.raw' \
  repos/github/rest-api-description/contents/descriptions/api.github.com/api.github.com.json > "$d/api.json"
```

Each route's example is the one its answer's `$ref` names: the 200 of the installation read
`#/components/examples/installation` and its 404 `#/components/responses/not_found`, whose schema is
`#/components/schemas/basic-error`; the mint's 201 `#/components/examples/installation-token`; the
list's 200 `#/components/examples/base-installation-items`. Each file is `{status, body}`, written so:

```sh
jq '. as $api | {status: 200, body: ($api.components.examples.installation.value | .permissions = ($api.components.schemas["app-permissions"].properties | map_values("read")))}' "$d/api.json" > installation.json
jq '. as $api | {status: 201, body: ($api.components.examples["installation-token"].value | .token = "ghs_fake_example")}' "$d/api.json" > installation-token.json
jq '. as $api | {status: 200, body: ($api.components.examples["base-installation-items"].value | map(.permissions = ($api.components.schemas["app-permissions"].properties | map_values("read"))))}' "$d/api.json" > base-installation-items.json
jq '{status: 404, body: (.components.schemas["basic-error"].properties | map_values(if .type == "string" then "" else error("basic-error: a property of type \(.type)") end))}' "$d/api.json" > not-found.json
```

The scrub: an installation's `permissions` is the example's but one member per property of
`#/components/schemas/app-permissions` (57, each a string), each `read`, since the example names only
three permissions and the fake answers `actions` and `pull_requests` beside `contents`; the 404,
whose description gives a schema and no example, is one member per property of `basic-error`, each
an empty string, its type; the example installation token is replaced by `ghs_fake_example`, a
string as GitHub's is, so no token-shaped value is in the repository. Nothing else changed.
