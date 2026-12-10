# A reduced corpus of the generator's form

This directory is a corpus in the form that `packages/envoy/loadtest/cmd/webhook-corpus` writes (`loadtest/envoyload/README.md`, "The generator's corpus").
`TestTheReplayReadsTheGeneratorsCorpus` replays it against the real webhook handlers, and `TestAGeneratorCorpusFileThatDiffersFromItsManifestIsRefused` changes copies of it.

The generator writes only its full mix: 10,000 deliveries and two large bodies, 10,011 files and about 218 MB.
So the test data is a reduction of that corpus by `envoy-corpus reduce`: of each route, event and action, the one delivery with the smallest body of at most 16,384 bytes, its body, its line of `deliveries.jsonl` and its derived payload copied byte for byte.

## How it was made

The input is the corpus that the generator at commit `3401a4ae12d5dd04966d6f82288e3bf50eb94392` writes from its committed provisional mix at seed 1.
In a checkout of that commit:

```sh
cd packages/envoy && go run ./loadtest/cmd/webhook-corpus -mix loadtest/cmd/webhook-corpus/mix/provisional-2026-12-07.json -seed 1 -out <dir>
```

That corpus's `manifest.json` has the SHA-256 `edf45d593ec22dc828cbb27ecf2d50610af2f81b64fc2484e9857e206eabc0e6`, which the reduced `manifest.json` names in `reduced.from_manifest_sha256`.

Then, from this tree:

```sh
cd packages/envoy && go run ./loadtest envoy-corpus reduce -in <dir> -out loadtest/envoyload/testdata/generator-corpus -max-body-bytes 16384
```

`reduce` writes into a directory that holds nothing but this `README.md`, which it keeps, and prints the new `manifest.json`'s SHA-256 on its last line.
To make the reduction again, delete every file here but this `README.md` first.
