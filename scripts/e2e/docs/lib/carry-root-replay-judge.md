# lib/carry-root-replay-judge.py

The judge of a cohort of the batch wrappers [`carry-root-replay-<batch>.sh`](../carry-root-replay.md): it reads the downloaded evidence directories of one cohort's batches and accepts or refuses the cohort.
Python 3.11 or later, standard library only; it runs no Go, Git or network command.

```sh
python3 scripts/e2e/lib/carry-root-replay-judge.py --y <Y> --fixture <F> --manifest-sha256 <hex> --producer <X> <evidence dir>...   # exit 0: the cohort is accepted
```

The four values are those of the record made before the dispatch: the execution commit `Y`, the fixture index commit `F`, the manifest's SHA-256 and the producer commit `X`.
Each evidence directory is one batch's evidence, as [the driver](carry-root-replay.md) writes it and the job uploads it.
It prints one JSON verdict on standard output: `accepted`, the four values, `batches`, which names each directory's batch, run ID, attempt, `ImageOS` and `ImageVersion` in the order of the batch table, and `refusals`, one sentence for each problem it finds.
It exits 0 only when it accepts the cohort and 1 when it refuses it.
A missing value, a value that is not lowercase hex of its length, or no directory is a usage error: it prints the error on standard error, no verdict, and exits 2.

## What it reads

From each directory it reads `run.json`, `toolchain.json`, `verdict.json`, `results.json`, `comparisons.json`, `coverage.json`, `timings.json` and `manifest.json`, and, for a split head's `H` and `Arm1`, the case record that `results.json` names under `commands_file`.
It reads no run it was not given and no verdict it did not read in those directories.
Beside itself it reads [`carry-root-replay.batches.json`](../../lib/carry-root-replay.batches.json), as the driver does, and the driver itself, whose batch table, toolchain field names and rewrite of diagnostics it uses, so the two cannot disagree on any of them.
Loading the driver runs none of it and writes no bytecode cache.
The heads come from the pins each batch's `run.json` repeats, never from a list of the judge's own, and every batch must repeat the same pins.

## The cohort

A cohort's batches are each pinned head and `pprime`.
A head that the batches file splits may be given instead as its three sub-batches `<head>-s1`, `<head>-s2` and `<head>-s3`: all three, and never beside the head's own batch.
A directory's batch is the one its `verdict.json` and `run.json` name, and a sub-batch of a head the batches file does not split is an unknown batch.
A head given in neither form, in both, or with a batch twice is refused for that and not counted further.

## What it accepts

It accepts only when every rule below holds, and otherwise names each problem it finds:

|rule|a refusal names|
|:---|:---|
|each directory holds every record above, readable as a JSON object, and names a known batch; no batch is given twice and no batch of the cohort is missing|the record and its error, the unknown name with the known batches, the directories of a repeated batch, or the missing batch with its sub-batches|
|each `run.json` has `checkout_head` and `GITHUB_SHA` equal to `--y`, `fixture_commit` to `--fixture`, `manifest_sha256` to `--manifest-sha256` and `producer_commit` to `--producer`|the batch, the field, its value and the given one|
|each `manifest.json` has the SHA-256 `--manifest-sha256`, so every batch's copy is byte-identical|the batch and the digest it has|
|every batch has the same Go SDK, native toolchain and policy, as below|the part, the field, each value with the batches that hold it, and every batch's `ImageOS` and `ImageVersion`|
|every `verdict.json` is complete and passing|the batch, both flags and its failures; a run its job's timeout cut off records none|
|each slot of the manifest, and `pprime/original`, is accounted, `measured` or `accounted` in `results.json`, in exactly one batch, and only by a batch that holds it; a split head's `H` and `Arm1` are measured in each of its three sub-batches|the slot and the batches that account it, or for a split head's `H` and `Arm1` the batches that measure it, or the batch that accounts a slot it does not hold|
|the sub-batches of a split head agree at its `H` and at its `Arm1` in each command kind's aggregate exit and exits by module, in the multiset of diagnostics after the driver's rewrite, and in the listed packages|the head, the slot, the two sub-batches, what differs and both values|
|every entry of `comparisons.json` has the state `equal`, and each measured `T(H)` and `Arm3` has one|the batch, the pair, its state and failures, or the case without a pair|
|every entry of `coverage.json` is `measured` with no failure, a root case's coverage comparison is `met` with no failure, and each measured case has an entry|the batch, the case and each field that is not so|
|an `Arm1` entry of `coverage.json` recorded as `source_failure`, under [the driver's](carry-root-replay.md) `Arm1` control-conflict rule, is accepted as recorded only while no `Arm3` of its head is compared or covered against it|the batch, each `Arm3` of that head that `comparisons.json` compares or `coverage.json` covers, and the `Arm1`, in place of the refusals of the two rules above for that entry|

## The toolchain

The Go SDK is `GOVERSION`, `GOROOT`, `GOOS` and `GOARCH` of the `go env -json` document in `go_environment.stdout`, and the `sha256` of `go`, `compile`, `link`, `vet`, `asm` and `cgo` under `tools`.
The native toolchain is the `path`, `sha256` and `--version` output of `gcc`, `g++` and `ld`, the `dpkg-query` output in `packages.stdout`, and `CC`, `CXX`, `CGO_ENABLED`, `CGO_CFLAGS`, `CGO_CPPFLAGS`, `CGO_CXXFLAGS`, `CGO_FFLAGS` and `CGO_LDFLAGS` of that `go env -json`.
The policy is every field of `policy`.
Its `GOCACHE`, `GOMODCACHE` and `GOPATH` must each lie in the batch's own scratch directory, the parent of its `GOCACHE`, and compare as paths under it, such as `<scratch>/gocache`; one that lies outside is refused by name.
A field a batch lacks is refused by name and never reads as equal.
The runner image's `ImageOS` and `ImageVersion` are never compared, since GitHub may give one batch a newer image than another, but every toolchain refusal names them for each batch, and a difference means a new cohort at the same `Y`.

The memory figures in `timings.json` are the driver's to require: the judge requires the file readable, and a batch whose checkpoint failed has a verdict that is not passing.

## The test

[`carry-root-replay-judge.test.ts`](../../lib/carry-root-replay-judge.test.ts) is a Bun test that needs python3 alone, so none of its rows skips.
It builds a cohort of evidence directories in the shape the driver writes, from the repository's own pins and batches file, with the first split head given as its three sub-batches.
Every case of that head carries one old `go vet` failure whose path names its batch's own worktree, so its sub-batches agree only after the driver's rewrite.
It holds three accepting controls: that cohort with one batch on another runner image, the ten head batches and `pprime`, and that cohort with `7807/Arm1` recorded as a source failure while each `Arm3` of #7807 is an ordinary pre-move conflict.
It runs the usage errors, which exit 2, and one negative control for each rule, each asserting the sentence that names the problem: a missing batch, a split head given as two of its sub-batches, a directory that lacks a record and one with an unreadable record, an unknown batch, a batch given twice, a head given in both forms, a timed-out batch whose verdict is incomplete, a different `Y`, `F`, manifest and `X`, a different Go SDK, native toolchain and policy each naming every image, a cache outside its scratch directory, a slot unaccounted and one accounted twice, a sub-batch that reports its head's `H` as accounted rather than measured, sub-batches whose `H` diagnostics, `Arm1` exits or `H` listings differ, a failing comparison, incomplete coverage, and the run `Arm3` slots of a head compared and covered against its `Arm1` recorded as a source failure.
