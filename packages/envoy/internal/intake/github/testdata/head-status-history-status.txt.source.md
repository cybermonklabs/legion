Captured: a real answer of GitHub's REST API, read without a token, on a public head of kubernetes/kubernetes, not of cybermonklabs/legion.

# head-status-history-status.txt

- Command: `curl -sS -i -H 'Accept: application/vnd.github+json' -H 'X-GitHub-Api-Version: 2022-11-28' 'https://api.github.com/repos/kubernetes/kubernetes/commits/0313e485ce721a36c07d1b1f41a108c3620adecb/status?per_page=100'`
- Time: 2026-12-07T12:08:19Z (`date -u +%FT%TZ` just before the call; the answer's `date` header is `Mon, 07 Dec 2026 12:08:19 GMT`).
- Why not cybermonklabs/legion, why curl and no token, and how the head was found: head-status-history-statuses.txt.source.md says. The head is 0313e485ce721a36c07d1b1f41a108c3620adecb, of kubernetes/kubernetes#144430, merged.
- What it holds: `HTTP/2 200` and the combined status: `"state": "success"`, `"total_count": 14` and the latest status of each of the 14 contexts, among them `pull-publishing-bot-validate` at `success`, whose full history (pending, failure, pending, success) is in head-status-history-statuses.txt. No `link` header: one page. The `repository` object is kubernetes/kubernetes.
- Form: curl's output, byte for byte: `HTTP/2 200 ` and each header line in lower case ending in `\r\n`, an empty `\r\n` line, then the body as GitHub sends it to a caller without a token, indented JSON with a newline at its end. The rate-limit headers are an unauthenticated caller's (`x-ratelimit-limit: 60`).

## Redactions

None: the body names no private repository, host, account or key of the deployment; `legion leak-check text` and `.github/scripts/check-private-names.sh` passed on the file.
