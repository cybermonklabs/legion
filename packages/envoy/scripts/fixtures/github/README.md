# GitHub webhook fixtures

Each file is the body of one GitHub webhook delivery, which the listener's tests and `../../e2e-local.sh` post or decode as GitHub sends it.
An entry below names a fixture captured from GitHub and the command that captured it.

## pull-request-fork-opened.json

An open pull request of cybermonklabs/legion whose head is a fork's branch: #7169, from `Liam-DeVoe/legion`, captured on 2026-12-07.
It is the pull request as `gh api` answers it, cut to the fields the normalizer reads and wrapped in the event fields of `pull-request-opened.json` as `opened`:

```bash
gh api repos/cybermonklabs/legion/pulls/7169 | jq '{action: "opened", number, pull_request: {number, title, body, html_url, user: {login: .user.login}, head: {sha: .head.sha, ref: .head.ref, repo: {full_name: .head.repo.full_name}}, base: {ref: .base.ref}, state, draft, merged, updated_at}, sender: {login: .user.login, type: .user.type}, repository: {name: .base.repo.name, full_name: .base.repo.full_name, owner: {login: .base.repo.owner.login}}}'
```

## pull-request-fork-deleted.json

The same pull request as GitHub sends it once its fork is deleted, with `pull_request.head.repo` null.
It was built, not captured: none of the 18 closed fork pull requests of cybermonklabs/legion had a null head repository when it was made, as one GraphQL read of each one's `headRepository` answered on 2026-12-07.
It is the command above with `| .pull_request.head.repo = null` at the end of the jq filter.
