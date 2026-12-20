# A reduced corpus of the generator's form

This directory is a corpus in the form that `packages/envoy/loadtest/cmd/webhook-corpus` writes (`loadtest/envoyload/README.md`, "The generator's corpus").
`TestTheReplayReadsTheGeneratorsCorpus` replays it against the real webhook handlers and reads the route, event and action each handler counts every delivery under, and the other tests of `corpus_generator_test.go` change copies of it.

Its source is the corpus the generator writes at seed 1 from the mix of its committed session capture, not from the provisional mix.
That mix holds a Slack mention, so this sample covers one; it changes neither the harness's provisional profile nor any production rate.

The generator writes its full corpus only: 10,000 deliveries at the mix and 291 supplemental lines of the CI-lane phase, which are the two minute templates and 289 volume bodies (`ci_lane_phase` gives the phase 604,604,194 body bytes).
So the test data is a reduction of that corpus by `envoy-corpus reduce`.
Of each route, event and action at the mix, it keeps the one delivery with the smallest body of at most 16,384 bytes: 9 deliveries, among them GitHub `push` `none`, Slack `message` `none` and Slack `mention` `none`.
It leaves out every supplemental line and body, however small, so `large_bodies` is empty.
It copies each kept body, line of `deliveries.jsonl` and derived payload byte for byte.
The derived payloads are the generator's: the Slack `mention`, made from the recorded Slack `event_callback` payload and naming the empty schema, and the GitHub `merge_group` `destroyed`, made from `merge_group` `checks_requested`.

## How it was made

The generator is the one at commit `e211eb7712d9e593e8c6a58a40a355f2b7175b34`, whose recorded GitHub payloads map identifiers inside strings as well as in id fields.
Its mix is the file `captured-mix.json`, SHA-256 `e037b23da598a26ef3866ef73550caa3e28877a265c981c00783be7af06f1397`, used byte for byte.
`webhook-corpus mix` wrote that file at commit `8527e3bc1a7aa371e5f66c7b58b0d24a68399123` from the committed session capture, which `e211eb7712d9` holds unchanged; its `reading` names that commit.
In a checkout of commit `8527e3bc1a7aa371e5f66c7b58b0d24a68399123`, from `packages/envoy`, this command writes it:

```sh
go run ./loadtest/cmd/webhook-corpus mix -read loadtest/cmd/webhook-corpus/testdata/prometheus/session-capture.json -reading 'committed session capture at producer 8527e3bc1a7aa371e5f66c7b58b0d24a68399123; test reading only' -out /work/tmp/corpus-generation/captured-mix.json
```

In a checkout of commit `e211eb7712d9e593e8c6a58a40a355f2b7175b34`, from `packages/envoy`, this command writes the corpus of that mix at seed 1:

```sh
go run ./loadtest/cmd/webhook-corpus -mix /work/tmp/corpus-generation/captured-mix.json -seed 1 -out /work/tmp/corpus-generation/captured
```

That corpus's `manifest.json` has the SHA-256 `12e41e57d23a211b5c20da3442338871ee8c873cbe9084baa4f0682e40170aeb`, which the reduced `manifest.json` names in `reduced.from_manifest_sha256`.

The reduction was made by `envoy-corpus reduce` at commit `45e20ccc66ec378f1851b0e4235fe60778a4d804`, from `packages/envoy`:

```sh
go run ./loadtest envoy-corpus reduce -in /work/tmp/corpus-generation/captured -out /work/corpus-proof/captured-mix -max-body-bytes 16384
```

The files it wrote are the files here beside this `README.md`, byte for byte.
Its `manifest.json` has the SHA-256 `e0391df271d58b2e9cc165e7dbb9ee528a22b3dcd17c76e2f0d7f689a940d7d6`, which `reduce` prints on its last line.

`reduce` writes into a new directory, or one that holds nothing but this `README.md`, which it keeps.
To write the reduction here again, delete every file here but this `README.md` and give `-out loadtest/envoyload/testdata/generator-corpus`.

## The merged generator

The generator as merged to `main`, commit `ed2c0b3a1225d84ea230a69b442dff09de67dc3f`, writes the same corpus from the same `captured-mix.json` at seed 1.
In one builds Job (run `20261220T022846Z-05755a328490-eaa3`), with that commit checked out as the second tree and the mix staged byte for byte, from that tree's `packages/envoy`:

```sh
go run ./loadtest/cmd/webhook-corpus -mix /work/tmp/corpus-generation/captured-mix.json -seed 1 -out /work/tmp/corpus-generation/captured
```

Its `manifest.json` has the SHA-256 `12e41e57d23a211b5c20da3442338871ee8c873cbe9084baa4f0682e40170aeb`, the same as above.
Then `envoy-corpus reduce` at commit `05755a32849035342c59e3e1397f61753ac83ce6`, with the command above, wrote a reduction whose `manifest.json` has the SHA-256 `e0391df271d58b2e9cc165e7dbb9ee528a22b3dcd17c76e2f0d7f689a940d7d6` and whose files are the files here, byte for byte.
