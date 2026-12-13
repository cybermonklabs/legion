Captured: real answers of GitHub's REST API to the capturing pod's `gh`, on public heads of cybermonklabs/legion, trimmed with jq to the counts the provisional mix's ratio needs.

# check-runs.json

- Commands: `gh api 'repos/cybermonklabs/legion/commits?sha=main&per_page=50' --jq '.[].sha'`, which listed the 50 heads (the newest first, `eb2ad5c4146a7a6306bc27d6df8602cfc243dc96` to `c8dbe3a8ca49c7485c16591ca7549d50208b6f80`), then for each head, in that order, `gh api --paginate 'repos/cybermonklabs/legion/commits/<sha>/check-runs?filter=all&per_page=100' > <sha>.json`.
- Time: the list at 2026-12-07T13:15:16Z, the last head's answer by 2026-12-07T13:17:51Z (`date -u +%FT%TZ` before the list, after it and after the last call). Every call exited 0.
- Trim: each head's raw answer (gh's pages, one JSON object each) became one element by `jq -s -c --arg sha <sha> '{sha: $sha, total_count: .[0].total_count, check_runs_by_app: ([.[].check_runs[].app.slug] | group_by(.) | map({(.[0]): length}) | add // {})}' <sha>.json`, and the 50 elements, in the list's order, one array by `jq -s .`. The raw answers, 25 MB, are not kept.
- What it holds: for each head its sha, the answer's `total_count` and its check runs counted by their App's slug. Over the 50 heads, 8,386 check runs (`github-actions` 8,346, `legion-envoy` 40); each head's count by App adds up to its `total_count`, so the pages held every run.
- The provisional mix (`mix/provisional-2026-12-07.json`) reads it as 8,386 check_run created and 8,386 check_run completed deliveries; `TestAProvisionalMixIsNamedSoInTheManifest` holds the mix to it.

## Redactions

None: the trim keeps shas, counts and App slugs, all public on the repository's checks.
