|Run|Head|What ran|Result|
|---|---|---|---|
|`20270102T131804Z-6f2536f2d55d-6052`|`6f2536f2`|`go vet`, `gofmt`, the tests of the change, five controls, the reviewer's probes, the whole packages|one test failed by its own helper, which `a4d23c34` repairs; each control fails; the probes find no difference in the order of marks in 40,000 texts and no new refusal|
|`20270102T131913Z-6f2536f2d55d-cf77`|`6f2536f2`|18 Bazel targets: `pmdoc`, `itemblocks`, `api/core`, `texttrees`, `texttreefill`, `storetest`, the dead-code checks, `//:gazelle_test`, `//:changelog_fragments_test`, the guides' line breaks|17 pass; `pmdoc_test_shard_1` failed by the same test alone|
|@@A@@|`a4d23c34`|@@AT@@|@@AR@@|
|@@B@@|`a4d23c34`|the three parts of `documents_test` and `edit_time_test`, in a Job of their own|@@BR@@|

`a4d23c34` differs from `6f2536f2` in one line of one test helper.

The controls, each of which breaks one rule and must turn tests red:

- a field refuses a text above the limit, as it did before;
- a display reads every mark;
- the pass over the whole tree sorts the marks again;
- the attributes of a mark are not kept after they are encoded;
- a text keeps its marks in the order in which they open.
