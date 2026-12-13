# The parity fuzz with the correctness fix in its oracle

`bun run parity-fuzz` (packages/proof-editor/scripts/parity-fuzz.ts) compares the workspace's
patched Markdown parsers with an oracle of the unpatched packages, and with the change on
`legion/LINUX-3830` the oracle also holds micromark's pull request 273
(`scripts/parity-oracle/micromark@4.0.2.patch`), so the comparison keeps the correctness fix and
tests only the optimizations.

- `full-c4249cd5/` (script `full-c4249cd5.sh`): the full run at the product head `c4249cd5`, Job
  `l3830-parity`, run `20261213T180637Z-c4249cd5b130-0d26`, archive sha256
  `85d187d517d69de9ddade9bd1216ca11deceab40c62639bb9809abce84d0bce2`.
  - `parity.log`: patched against the oracle, 76,854 documents and 461,124 comparisons with 8
    differences: the documents `bare-person-address-holding-a-dot` and
    `bare-person-address-holding-a-hyphen`, each as a corpus file and as a fixture, in its gfm and
    gfm+typed trees (an autolink of
    `dispatch://person/<name>@example.com` that the workspace cuts at the `.` or `-`). The bound
    check passes (2,903 documents read differently past the bound; `pmdoc.Parse` and
    `pmdoc.ParseForWrite` refuse all 2,903). The run fails on those 8 differences alone.
  - `control-no-fix.log`: with the oracle's correctness patch removed, the script refuses to run
    ("the oracle lacks a correctness fix in micromark/lib/initialize/document.js,
    micromark/dev/lib/initialize/document.js").
  - `control-no-fix-no-check.log`: with that check removed as well, the comparison finds 1,806
    differences, among them every indented-code corpus document the correction changes
    (`empty-items-in-a-quote-after-indented-code.md` first).
- `pair-9e78cb99/` and `pair-c4249cd5/` (script `pair.sh`, `--phase patches --documents 2000
  --deep 200 --lazy 200`): the same comparison at `main` `9e78cb99`, the product's base, and at
  `c4249cd5`, runs `20261213T190811Z-9e78cb990a2e-b95f` (archive sha256
  `4452c855b62c54961500b4318ccc3430ca12c376f15cc4973f5694876f0aa975`) and
  `20261213T190812Z-c4249cd5b130-05be` (archive sha256
  `e0ad06fbe1a15d94b6002c46e72f7604cc0eaa49f099b0df5842e506528de679`). Both fail on the same 8 rows
  (those two documents as corpus files and fixtures, gfm and gfm+typed) and nothing else
  (`parity-patches.log`; `summary.txt` counts the fixture rows): `main` holds the person-address difference
  already, so it is not this change's.

The runner's pod logs name the deployment's storage and cluster; they stay beside the archives in
the deployment's storage, linked from LINUX-3830's Dispatch comment that names this commit. Pod
log sha256 (the copies the runner fetched): full run
`7a2309f015dfded79a1bf1c60bf50381be43a1a2cd405346eb8f920950164e08` (cut where the runner's client
stopped following; the stored log is whole), pairs
`0c29c0050e2a89e1ead43764e8418eeb19ac1fd317497487e3099c37b46586a9` and
`a8bb58f125cf47355d537d98de3a76de40f01f9563f5e6b18cbe74a079becf2a`.
