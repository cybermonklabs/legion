# GitHub answers of merged and open pull requests

Each `.json` file but `merged-null.json` is the whole answer of one `gh api` read of the public repository `cybermonklabs/legion`, captured at 2026-12-04T11:36:43Z.
One edit is made to a capture: in `6553.json`'s `body`, the pull request's description text, the name of one model provider is replaced by the words `a model provider's` at its three places (the jq program `.body |= gsub("<the name>"; "a model provider's")`, written with `jq -cj`), since the repository's leak check refuses that name beside contract words; no test reads the description, and every other byte is the capture's.
The merger tests read them (`pull_request_heads_test.go`, `merger_fill_test.go`): the GitHub-read rows decode the pull requests through `pullRequestPayload`, and the event rows build each webhook body from these objects alone and pass it through the listener's own writer (`contracts.GithubEnvelopes`).

| File | Command | What it is |
| --- | --- | --- |
| `6553.json` | `gh api repos/cybermonklabs/legion/pulls/6553` | A pull request a person merged: `merged_by.login` `sjawhar`, `type` `User`. |
| `6944.json` | `gh api repos/cybermonklabs/legion/pulls/6944` | A pull request an App merged: `merged_by.login` `legion-implementer[bot]`, `type` `Bot`. |
| `open.json` | `gh api repos/cybermonklabs/legion/pulls/7104` | An open pull request: `merged` is false and `merged_by` is null. 7104 is the number `gh pr list --repo cybermonklabs/legion --state open --limit 1 --json number --jq '.[0].number'` named at the capture. |
| `repository.json` | `gh api repos/cybermonklabs/legion` | The repository object a webhook body carries. |
| `commit-pulls-6944.json` | `gh api repos/cybermonklabs/legion/commits/3dbd603c6b6893298db051d418ded75b809988be/pulls` | The pull requests GitHub lists for `6944.json`'s `merge_commit_sha`: one element, the list form of 6944, which carries `merged_at` and no `merged` or `merged_by` key. |
| `merged-null.json` | `jq '.merged_by = null' 6553.json` | Not a capture: `6553.json` with its one member `merged_by` set to null, a merged pull request GitHub names no merger for. |

`merged-null.json` is an edit because no capture of that shape exists: `gh pr list --state merged --json number,mergedBy`, read 2026-12-04, found no merged pull request with no merger in the 1,000 newest merged pull requests of cybermonklabs/legion, the 500 newest of sjawhar/legion or the 500 newest of the deployment repository (0 each).
