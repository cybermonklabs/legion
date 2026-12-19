Captured: a real answer of GitHub's REST API to the pod's GitHub App, on a public head of cybermonklabs/legion.

# head-open-status.txt

- Command: `gh api -i 'repos/cybermonklabs/legion/commits/e0144254f0243aac0805f7e5404b2f08f0af275d/status?per_page=100'`
- Time: 2026-12-07T11:20:38Z (`date -u +%FT%TZ` just before the call).
- The head: the open head of head-open-check-runs.txt (cybermonklabs/legion#6837).
- What it holds: `HTTP/1.1 200 OK`, the combined status of a head that has no commit status: `"state":"pending"`, `"total_count":0`, `"statuses":[]`, with the `repository` object, `commit_url` and `url`. The rate-limit headers are whole.
- Form: gh's own output, byte for byte (status line `\n`, header lines `\r\n`, an empty `\r\n` line, the body with no newline at its end).

## No head with statuses of one context

The plan asks for a head whose statuses hold a pending, a success and a failure of one context. No public head of cybermonklabs/legion holds any commit status, so that fixture is captured from a public head of kubernetes/kubernetes instead, as head-status-history-status.txt and head-status-history-statuses.txt. The reads that found none here:

- the combined `status` of the head of each of the 100 most recently updated pull requests, open, merged and closed (`gh api graphql`, `pullRequests(states:[OPEN,MERGED,CLOSED],first:100,orderBy:{field:UPDATED_AT,direction:DESC})`, each node's `commits(last:1){nodes{commit{oid status{state contexts{context state}}}}}`; answer written 2026-12-07T11:18:25Z) was null for every one;
- so was that of the last 100 commits of `main`, back to 2026-12-06T22:46:57Z (`defaultBranchRef{target{... on Commit{history(first:100){nodes{oid committedDate status{state contexts{context state}}}}}}}`; 11:18:34Z);
- so was that of the 100 oldest pull requests, created 2026-01-31 to 2026-03-28 (`pullRequests(first:100,orderBy:{field:CREATED_AT,direction:ASC})`; 11:19:00Z);
- so was that of the 28 pull requests a search found created on 2026-05-01 to 05-04, 07-01 to 07-02, 09-01 to 09-02 and 10-20 to 10-21 (`search(type:ISSUE,first:60,query:"repo:cybermonklabs/legion is:pr created:<range>")`; 11:19:17Z);
- and this head's own `statuses` list is empty (head-open-statuses.txt), as are the merged and two-page heads' lists.

This repository's CI reports through check runs (`.github/actions/ci-ok-report/action.yml` posts ci-ok as a check run; no workflow or script under `.github/` calls a `statuses` endpoint), which is why no head has one.

## Redactions

None: the file is gh's output byte for byte.
