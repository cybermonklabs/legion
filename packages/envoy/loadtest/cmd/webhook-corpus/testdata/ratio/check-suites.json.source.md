Captured: real answers of GitHub's REST API to the capturing pod's `gh`, on public heads of cybermonklabs/legion, trimmed with jq to the counts the provisional mix's ratio needs.

# check-suites.json

- Commands: the 50 heads of check-runs.json.source.md, from the same list, then for each head, in that order, `gh api --paginate 'repos/cybermonklabs/legion/commits/<sha>/check-suites?per_page=100' > <sha>.json`, each right after that head's check-runs call.
- Time: between 2026-12-07T13:15:17Z and 2026-12-07T13:17:51Z, as check-runs.json.source.md gives. Every call exited 0.
- Trim: each head's raw answer became one element by `jq -s -c --arg sha <sha> '{sha: $sha, total_count: .[0].total_count, check_suites_by_app: ([.[].check_suites[].app.slug] | group_by(.) | map({(.[0]): length}) | add // {})}' <sha>.json`, and the 50 elements, in the list's order, one array by `jq -s .`. The raw answers, 13 MB, are not kept.
- What it holds: for each head its sha, the answer's `total_count` and its check suites counted by their App's slug. Over the 50 heads, 1,703 check suites: `github-actions` 1,553, and `legion-envoy`, `legion-implementer` and `legion-reviewer` one each on every head; each head's count by App adds up to its `total_count`.
- The provisional mix reads the `github-actions` suites as 1,553 check_suite completed deliveries and the 50 heads as 50 check_suite requested deliveries, one for the suite GitHub makes on each head for `legion-envoy`; `TestAProvisionalMixIsNamedSoInTheManifest` holds the mix to it.

## Redactions

None: the trim keeps shas, counts and App slugs, all public on the repository's checks.
