|Run|Head|What ran|Result|
|---|---|---|---|
|`20270102T131804Z-6f2536f2d55d-6052`|`6f2536f2`|`go vet`, `gofmt`, the tests of the change, five controls, the reviewer's probes, the whole packages|one test failed by its own helper, which `a4d23c34` repairs, and the whole packages reached the 10-minute limit of plain `go test`, so the Bazel targets below judge them; each control fails; the probes find no difference in the order of marks in 40,000 texts and no new refusal|
|`20270102T131913Z-6f2536f2d55d-cf77`|`6f2536f2`|18 Bazel targets: `pmdoc`, `itemblocks`, `api/core`, `texttrees`, `texttreefill`, `storetest`, the dead-code checks, `//:gazelle_test`, `//:changelog_fragments_test`, the guides' line breaks|17 pass; `pmdoc_test_shard_1` failed by the same test alone|
|20270102T133730Z-a4d23c34515f-ea02|`a4d23c34`|23 Bazel targets: all eight of `pmdoc`, `conversations_test` and `graph_test` with their parts, the other small ones of `documents` and `graph`|@@AR@@|
|20270102T133730Z-a4d23c34515f-87dd|`a4d23c34`|the three parts of `documents_test` and `edit_time_test`, in a Job of their own|4 of 4 pass|

`a4d23c34` differs from `6f2536f2` in one line of one test helper.

The controls, each of which breaks one rule and must turn tests red:

- a field refuses a text above the limit, as it did before;
- a display reads every mark;
- the pass over the whole tree sorts the marks again;
- the attributes of a mark are not kept after they are encoded;
- a text keeps its marks in the order in which they open.
