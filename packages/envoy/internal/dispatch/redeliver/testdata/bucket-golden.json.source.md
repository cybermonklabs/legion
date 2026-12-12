# Redelivery bucket golden

The record, cursor, index-marker and pending-entry bytes come from the public frozen commit `ef98b5a8b0430caa72fb4cf3738b55504d9a89b7` of `cybermonklabs/legion` (pull request #6989), not from intake's serializer.
Read on 2026-12-11 at 19:20:11 UTC, printed by `date -u +%Y-%m-%dT%H:%M:%SZ` before the reads.

```sh
gh api 'repos/cybermonklabs/legion/contents/packages/envoy/internal/dispatch/redeliver?ref=ef98b5a8b0430caa72fb4cf3738b55504d9a89b7' --jq '.[] | [.type, .name, .sha, .size] | @tsv'
gh api 'repos/cybermonklabs/legion/contents/packages/envoy/internal/dispatch/redeliver/testdata/bucket-golden.json?ref=ef98b5a8b0430caa72fb4cf3738b55504d9a89b7' -H 'Accept: application/vnd.github.raw'
gh api 'repos/cybermonklabs/legion/contents/packages/envoy/internal/dispatch/redeliver/doc.go?ref=ef98b5a8b0430caa72fb4cf3738b55504d9a89b7' -H 'Accept: application/vnd.github.raw'
gh api 'repos/cybermonklabs/legion/contents/packages/envoy/internal/dispatch/redeliver/bucket_golden_test.go?ref=ef98b5a8b0430caa72fb4cf3738b55504d9a89b7' -H 'Accept: application/vnd.github.raw'
```

The directory listing identified the actual test filename before its read.
The raw file hashes matched the listed Git blob ids:

|Source|Git blob id|SHA-256|
|---|---|---|
|`testdata/bucket-golden.json`|`30c3ec0c90691bd718ed05d13a7e4db270df7369`|`22b036f309f09baeab4696103d1c1f062b9468fb3c2416c4a912da082ffdb286`|
|`doc.go`|`8930e20c88f31428b86d2928e9aecd5408cec0f2`|`ca28249df8e852d7a2954c3248d0ff5ea75556ff61224c3491d5bc4671b37816`|
|`bucket_golden_test.go`|`2406fc02a84d77fdda493809441a91f31e86d966`|`bc400f5ea22628f98679770c71c0780488e00981318a100bac6faa2bf5a07dc9`|

The sole addition to the frozen golden is the `stopped` row: replica `example-stopped-replica`, at `2026-01-15T10:01:50Z`.
Those are fixed example inputs to the existing `redeliver.WriteStopped` writer; its exact key and JSON members are checked beside the six frozen record states by `TestTheRedeliveryBucketKeepsItsFormat`.
The imported test adds that writer call and uses the current complete-scan API, which already excludes deletes from its callback; the package comment adds the marker contract.
No captured delivery, identifier, timestamp, record member, cursor or pending key was changed.
The identifiers above 2^53 remain JSON integers and are compared without float64 conversion.
This is a deterministic bucket-format golden, not an App-token capture or production result.
