# Stored formats

Each directory holds the `artifact_versions` rows that one Dispatch release wrote, captured from that release by `packages/envoy/scripts/capture-stored-formats.sh`.
A stored format is the pair of the writing release's block manifest version (`pmdoc/schema/blocks.json`, `version`) and its renderer version (`pmdoc/render.go`, `RendererVersion`), each read from that release's tag.
`<fixture>/rows.jsonl` is `select to_jsonb(v) - 'search' from artifact_versions v order by number`, one row a line, read once the release's server had stopped.
Each file holds four rows, each holding the synthetic document.
Three are the uploaded document's versions, which share one `artifact_id`: `number` 1 is its upload, 2 the replacement, which adds one closing paragraph, and 3 the named version, whose `summary` is `Captured stored format`.
The fourth, the one row of the other `artifact_id`, is version 1 of the issue's spec, which the issue's create wrote with the same document.
The document is synthetic, built by the script from the release's own tree, and no row holds production text.
No row records a schema version: each is a row from before the record.

`f01` to `f16` were captured one after another in one Kubernetes Job, and `f17` and `f18` each in a Job of its own the same way: in a blobless clone of this repository at `/scratch/legion` with its tags, the script at its path there, on Postgres 18.7 with vector 0.8.7, each on an empty database made for it and dropped after it.
The script read each release's own `go.mod` with `GOTOOLCHAIN=auto` from a Go 1.24 bootstrap, so each server was built with the Go its release names.
`f19` was captured in a Kubernetes Job of its own, in a depth-1 checkout of this tree's branch with the tag `legion-envoy-v35.153.0` fetched beside it, the script at its path there, on PostgreSQL 18.6 with vector 0.8.7, on an empty database made for it, with Go 1.27.3 as the bootstrap and `GOTOOLCHAIN=auto`; a foreign server held the first port the script tried, so the script served on another port, which changes no row.
`f20` was captured in a Kubernetes Job of its own, in a depth-1 checkout of this tree's branch with the tag `legion-envoy-v35.155.0` fetched beside it, the script at its path there, on PostgreSQL 18.6 with vector 0.8.7, on an empty database made for it, with Go 1.27.3 as the bootstrap and `GOTOOLCHAIN=auto`; a foreign server held the first port the script tried, so the script served on another port, which changes no row.
`f21` was captured in a Kubernetes Job of its own, in a depth-1 checkout of this tree's branch with the tag `legion-envoy-v36.2.0` fetched beside it, the script at its path there, on PostgreSQL 18.6 with vector 0.8.7, on an empty database made for it, with Go 1.27.3 as the bootstrap and `GOTOOLCHAIN=auto`; a foreign server held the first port the script tried, so the script served on another port, which changes no row.
`f22` was captured in a Kubernetes Job of its own, in a depth-1 checkout of this tree's branch with the tag `legion-envoy-v36.4.0` fetched beside it, the script at its path there, on PostgreSQL 18.6 with vector 0.8.7, on an empty database made for it, with Go 1.27.3 as the bootstrap and `GOTOOLCHAIN=auto`; a foreign server held the first port the script tried, so the script served on another port, which changes no row.
`f23` was captured in a Kubernetes Job of its own, in a depth-1 checkout of this tree's branch with the tag `legion-envoy-v36.7.0` fetched beside it, the script at its path there, on PostgreSQL 18.6 with vector 0.8.7, on an empty database made for it, with Go 1.27.3 as the bootstrap and `GOTOOLCHAIN=auto`; a foreign server held the first port the script tried, so the script served on another port, which changes no row.
`f24` was captured in a Kubernetes Job of its own, in a depth-1 checkout of this tree's branch with the tag `legion-envoy-v40.22.0` fetched beside it, the script at its path there, on PostgreSQL 18.6 with vector 0.8.7, on an empty database made for it, with Go 1.27.3 as the bootstrap and `GOTOOLCHAIN=auto`; a foreign server held the first port the script tried, so the script served on another port, which changes no row.
`f25`, `f26`, `f27` and `f28` were each captured in a Kubernetes Job of its own, in a checkout of this tree's head `75c220182fac482bf8eb5a63a83d3a60fa3ca73e` with the tag fetched beside it at depth 1, the script at its path there, on PostgreSQL 18.6 with vector 0.8.7, on an empty database made for it and dropped after it, with Go 1.27.3 as the bootstrap and `GOTOOLCHAIN=auto`.
`f29` was captured in a Kubernetes Job of its own, in a checkout of this tree's commit `e3b2c0ef3a99745f1797aa9b0d42fca01a3f22a7` with the tag `legion-envoy-v40.36.0` fetched beside it at depth 1, the script at its path there, on PostgreSQL 18.6 with vector 0.8.7, on an empty database made for it and dropped after it, with Go 1.27.3 as the bootstrap and `GOTOOLCHAIN=auto`.
`f18` captures the newest `legion-envoy-v*` tag in the history of `0b8d586f9ea30a216ca00f29d2a7c1418cae5e60`, the merge base of this tree and `origin/main` when it was captured.
`f19` captures the newest `legion-envoy-v*` tag in the history of `843acbaa181a3a27152f30c7c6799c7d97766d39`, the merge base of this tree and `origin/main` when it was captured.
`f20` captures the newest `legion-envoy-v*` tag in the history of `ecd205863fe5f5778b4f87bb82027163b295f310`, the merge base of this tree and `origin/main` when it was captured.
`f21` captures the newest `legion-envoy-v*` tag in the history of `8d2eb38266121b187acf5710b430b5fb2e18a838`, the merge base of this tree and `origin/main` when it was captured.
`f22` captures the newest `legion-envoy-v*` tag in the history of `a190916b99eefe75f670911e83d946daf12c6f83`, the merge base of this tree and `origin/main` when it was captured.
`f23` captures the newest `legion-envoy-v*` tag in the history of `6cece6d2631cdcae657df24b08c873a9acc6e08d`, the merge base of this tree and `origin/main` when it was captured.
`f24` captures the newest `legion-envoy-v*` tag in the history of `faa4b347ceba2c01219ec5540f431fc21a39578f`, the merge base of this tree and `origin/main` when it was captured.
`f25` to `f28` each capture the newest `legion-envoy-v*` tag of a (manifest, renderer) pair that releases between `f23` and `f24` wrote and no other fixture holds: (16, 10), (16, 11), (17, 11) and (17, 10).
The rows of `f25` and `f28`, both renderer 10, equal the rows of `f24` in every column but `id`, `artifact_id`, `created_at`, `authors`, `document_token`, `doc_update_version`, `sha256`, `head_version` and `doc_update_row`; the rows of `f26` and `f27`, both renderer 11, equal each other in the same columns and no other fixture's.
`f29` captures the newest `legion-envoy-v*` tag in the history of `c2d5629723e750109bab17842fb8af5263079aa8`, the merge base of this tree and `origin/main` when it was captured; its rows, manifest 19 and renderer 12, equal no other fixture's.
That tag is `legion-envoy-v40.36.0`, commit `0f4806a975c3f2f798b854ed62c0903aba8a4e65`, manifest 19 and renderer 12; `legion-envoy-v40.37.0`, tagged at `c2d5629723e750109bab17842fb8af5263079aa8` after `f29` was captured, writes rows equal to `f29`'s.
Each line gives the fixture, the tag, the tag's commit, the (manifest, renderer) pair and the command that captured it:

- `f01`: `legion-envoy-v0.41.0`, commit `4ae6136e40965319a0e1cc3a985295a8f8b04b0e`, no pmdoc (markdown stored as sent), no renderer: `CAPTURE_DATABASE_URL='postgres://postgres@127.0.0.1:5432/capture_f01?sslmode=disable' /scratch/legion/packages/envoy/scripts/capture-stored-formats.sh legion-envoy-v0.41.0 /scratch/out/stored-formats/f01`

- `f02`: `legion-envoy-v1.5.0`, commit `6154949d2543adb378aee3e0b2f024b600477bc1`, pmdoc with no block manifest, no renderer: `CAPTURE_DATABASE_URL='postgres://postgres@127.0.0.1:5432/capture_f02?sslmode=disable' /scratch/legion/packages/envoy/scripts/capture-stored-formats.sh legion-envoy-v1.5.0 /scratch/out/stored-formats/f02`

- `f03`: `legion-envoy-v1.44.0`, commit `7aecebe336d49eb197e944e265a9a7ee17588f45`, manifest 1, no renderer: `CAPTURE_DATABASE_URL='postgres://postgres@127.0.0.1:5432/capture_f03?sslmode=disable' /scratch/legion/packages/envoy/scripts/capture-stored-formats.sh legion-envoy-v1.44.0 /scratch/out/stored-formats/f03`

- `f04`: `legion-envoy-v29.0.0`, commit `c84ed54228dc6bfe6b67401b01ed7902da263896`, manifest 2, no renderer: `CAPTURE_DATABASE_URL='postgres://postgres@127.0.0.1:5432/capture_f04?sslmode=disable' /scratch/legion/packages/envoy/scripts/capture-stored-formats.sh legion-envoy-v29.0.0 /scratch/out/stored-formats/f04`

- `f05`: `legion-envoy-v30.6.0`, commit `a4c0ff994adc50fe79ca0e3b07ddde3af8aff708`, manifest 3, no renderer: `CAPTURE_DATABASE_URL='postgres://postgres@127.0.0.1:5432/capture_f05?sslmode=disable' /scratch/legion/packages/envoy/scripts/capture-stored-formats.sh legion-envoy-v30.6.0 /scratch/out/stored-formats/f05`

- `f06`: `legion-envoy-v30.11.1`, commit `aee2873c54ee79703b833e0fc3e19e47112a1481`, manifest 3, renderer 1: `CAPTURE_DATABASE_URL='postgres://postgres@127.0.0.1:5432/capture_f06?sslmode=disable' /scratch/legion/packages/envoy/scripts/capture-stored-formats.sh legion-envoy-v30.11.1 /scratch/out/stored-formats/f06`

- `f07`: `legion-envoy-v34.11.8`, commit `48f0725f3c18ae62242a472389b800ca65d7a85a`, manifest 4, renderer 1: `CAPTURE_DATABASE_URL='postgres://postgres@127.0.0.1:5432/capture_f07?sslmode=disable' /scratch/legion/packages/envoy/scripts/capture-stored-formats.sh legion-envoy-v34.11.8 /scratch/out/stored-formats/f07`

- `f08`: `legion-envoy-v34.37.0`, commit `22c18baa631906917baf7fb31ae4ef6b0341a0d0`, manifest 5, renderer 1: `CAPTURE_DATABASE_URL='postgres://postgres@127.0.0.1:5432/capture_f08?sslmode=disable' /scratch/legion/packages/envoy/scripts/capture-stored-formats.sh legion-envoy-v34.37.0 /scratch/out/stored-formats/f08`

- `f09`: `legion-envoy-v35.4.0`, commit `bafbb6986ab38b1aa9f6bd72ebc34fd3bfa6e846`, manifest 5, renderer 3: `CAPTURE_DATABASE_URL='postgres://postgres@127.0.0.1:5432/capture_f09?sslmode=disable' /scratch/legion/packages/envoy/scripts/capture-stored-formats.sh legion-envoy-v35.4.0 /scratch/out/stored-formats/f09`

- `f10`: `legion-envoy-v35.17.1`, commit `bfc96213c7cb3d9e7f13def5b9736e56c321b356`, manifest 5, renderer 4: `CAPTURE_DATABASE_URL='postgres://postgres@127.0.0.1:5432/capture_f10?sslmode=disable' /scratch/legion/packages/envoy/scripts/capture-stored-formats.sh legion-envoy-v35.17.1 /scratch/out/stored-formats/f10`

- `f11`: `legion-envoy-v35.32.1`, commit `227c04863d51ca7f87924638da3d66d7aa67345b`, manifest 6, renderer 4: `CAPTURE_DATABASE_URL='postgres://postgres@127.0.0.1:5432/capture_f11?sslmode=disable' /scratch/legion/packages/envoy/scripts/capture-stored-formats.sh legion-envoy-v35.32.1 /scratch/out/stored-formats/f11`

- `f12`: `legion-envoy-v35.56.0`, commit `5e2a1c5622fa1cebeab1e38f5fe7780fd3af515b`, manifest 7, renderer 4: `CAPTURE_DATABASE_URL='postgres://postgres@127.0.0.1:5432/capture_f12?sslmode=disable' /scratch/legion/packages/envoy/scripts/capture-stored-formats.sh legion-envoy-v35.56.0 /scratch/out/stored-formats/f12`

- `f13`: `legion-envoy-v35.60.3`, commit `6fc1d5de1455c4c7d3b909dc446e9e9ad96f2650`, manifest 8, renderer 4: `CAPTURE_DATABASE_URL='postgres://postgres@127.0.0.1:5432/capture_f13?sslmode=disable' /scratch/legion/packages/envoy/scripts/capture-stored-formats.sh legion-envoy-v35.60.3 /scratch/out/stored-formats/f13`

- `f14`: `legion-envoy-v35.75.1`, commit `db2f36fd8acbf81b5112d80292758999eb50855d`, manifest 11, renderer 4: `CAPTURE_DATABASE_URL='postgres://postgres@127.0.0.1:5432/capture_f14?sslmode=disable' /scratch/legion/packages/envoy/scripts/capture-stored-formats.sh legion-envoy-v35.75.1 /scratch/out/stored-formats/f14`

- `f15`: `legion-envoy-v35.78.0`, commit `4a5720f4d293a1cd9b5a2a7e1c90e1bf5af2739f`, manifest 12, renderer 4: `CAPTURE_DATABASE_URL='postgres://postgres@127.0.0.1:5432/capture_f15?sslmode=disable' /scratch/legion/packages/envoy/scripts/capture-stored-formats.sh legion-envoy-v35.78.0 /scratch/out/stored-formats/f15`

- `f16`: `legion-envoy-v35.100.0`, commit `172e85fc300ce9563a51744d92473190d55d302c`, manifest 13, renderer 4: `CAPTURE_DATABASE_URL='postgres://postgres@127.0.0.1:5432/capture_f16?sslmode=disable' /scratch/legion/packages/envoy/scripts/capture-stored-formats.sh legion-envoy-v35.100.0 /scratch/out/stored-formats/f16`

- `f17`: `legion-envoy-v35.126.0`, commit `08971c64c94f37d10c6c4053c0f9ea267b6a97be`, manifest 14, renderer 4: `CAPTURE_DATABASE_URL='postgres://postgres@127.0.0.1:5432/capture_f17?sslmode=disable' /scratch/legion/packages/envoy/scripts/capture-stored-formats.sh legion-envoy-v35.126.0 /scratch/out/stored-formats/f17`

- `f18`: `legion-envoy-v35.133.0`, commit `760ef63cb3275ccd5313bbaeec84ff217fe790e9`, manifest 15, renderer 4: `CAPTURE_DATABASE_URL='postgres://postgres@127.0.0.1:5432/capture_f18?sslmode=disable' /scratch/legion/packages/envoy/scripts/capture-stored-formats.sh legion-envoy-v35.133.0 /scratch/out/stored-formats/f18`

- `f19`: `legion-envoy-v35.153.0`, commit `a26809ea85b19c291fea8caf9afa62a15c06a1a1`, manifest 15, renderer 5: `CAPTURE_DATABASE_URL='postgres://postgres:ci@localhost:5432/capture_1?sslmode=disable' GOTOOLCHAIN=auto bash packages/envoy/scripts/capture-stored-formats.sh legion-envoy-v35.153.0 /work/capture-1`

- `f20`: `legion-envoy-v35.155.0`, commit `9fba6e119a2d46d12a4e8cef7c325917df52256f`, manifest 15, renderer 6: `CAPTURE_DATABASE_URL='postgres://postgres:ci@localhost:5432/capture_1?sslmode=disable' GOTOOLCHAIN=auto bash packages/envoy/scripts/capture-stored-formats.sh legion-envoy-v35.155.0 /work/capture-1`

- `f21`: `legion-envoy-v36.2.0`, commit `e9be8ea275d1d61de1133c044cb5fdb6effc3e22`, manifest 15, renderer 7: `CAPTURE_DATABASE_URL='postgres://postgres:ci@localhost:5432/capture_1?sslmode=disable' GOTOOLCHAIN=auto bash packages/envoy/scripts/capture-stored-formats.sh legion-envoy-v36.2.0 /work/capture-1`

- `f22`: `legion-envoy-v36.4.0`, commit `69dae6245ca1d8b91d10e078379e7af1e5d15a22`, manifest 15, renderer 8: `CAPTURE_DATABASE_URL='postgres://postgres:ci@localhost:5432/capture_1?sslmode=disable' GOTOOLCHAIN=auto bash packages/envoy/scripts/capture-stored-formats.sh legion-envoy-v36.4.0 /work/tmp/capture-1`

- `f23`: `legion-envoy-v36.7.0`, commit `6cece6d2631cdcae657df24b08c873a9acc6e08d`, manifest 16, renderer 9: `CAPTURE_DATABASE_URL='postgres://postgres:ci@localhost:5432/capture_1?sslmode=disable' GOTOOLCHAIN=auto bash packages/envoy/scripts/capture-stored-formats.sh legion-envoy-v36.7.0 /work/tmp/capture-1`

- `f24`: `legion-envoy-v40.22.0`, commit `87437742b5753044612a4bf274bf038b703b8821`, manifest 18, renderer 10: `CAPTURE_DATABASE_URL='postgres://postgres:ci@localhost:5432/capture_1?sslmode=disable' GOTOOLCHAIN=auto bash packages/envoy/scripts/capture-stored-formats.sh legion-envoy-v40.22.0 /work/tmp/capture-1`

- `f25`: `legion-envoy-v37.0.0`, commit `49c6a355c8d3758573cd917e23fd7599fdb0198b`, manifest 16, renderer 10: `CAPTURE_DATABASE_URL='postgres://postgres:ci@localhost:5432/capture_1?sslmode=disable' GOTOOLCHAIN=auto bash packages/envoy/scripts/capture-stored-formats.sh legion-envoy-v37.0.0 /work/tmp/capture-1`

- `f26`: `legion-envoy-v38.2.1`, commit `3f9d84b7698d32c41c646c968015a3057829c6e0`, manifest 16, renderer 11: `CAPTURE_DATABASE_URL='postgres://postgres:ci@localhost:5432/capture_1?sslmode=disable' GOTOOLCHAIN=auto bash packages/envoy/scripts/capture-stored-formats.sh legion-envoy-v38.2.1 /work/tmp/capture-1`

- `f27`: `legion-envoy-v38.4.1`, commit `ddbd91c95fba4433f2afa8a0d9c06cce519ac4e2`, manifest 17, renderer 11: `CAPTURE_DATABASE_URL='postgres://postgres:ci@localhost:5432/capture_1?sslmode=disable' GOTOOLCHAIN=auto bash packages/envoy/scripts/capture-stored-formats.sh legion-envoy-v38.4.1 /work/tmp/capture-1`

- `f28`: `legion-envoy-v38.4.4`, commit `a1394b1a829f18445f763fa4b17cde76af93bca5`, manifest 17, renderer 10: `CAPTURE_DATABASE_URL='postgres://postgres:ci@localhost:5432/capture_1?sslmode=disable' GOTOOLCHAIN=auto bash packages/envoy/scripts/capture-stored-formats.sh legion-envoy-v38.4.4 /work/tmp/capture-1`

- `f29`: `legion-envoy-v40.36.0`, commit `0f4806a975c3f2f798b854ed62c0903aba8a4e65`, manifest 19, renderer 12: `CAPTURE_DATABASE_URL='postgres://postgres:ci@localhost:5432/capture_1?sslmode=disable' GOTOOLCHAIN=auto bash packages/envoy/scripts/capture-stored-formats.sh legion-envoy-v40.36.0 /work/tmp/capture-1`

## The recorded answers

`<fixture>/answers.json` holds the expected answers, and `TestEveryStoredFormatIsAdmittedAndReadsBackAsAtTheBase` (`stored_formats_test.go`) holds this build's answers to them.
The answers of `f01` to `f29` are those of main at `5e9d58cdce4a7531eb99b9232204b6616491b93f`, recorded in `git archive 5e9d58cdce4a7531eb99b9232204b6616491b93f packages/envoy`, from its `packages/envoy`, with `DISPATCH_TEST_DATABASE_URL` naming a database of its own: `go test -count=1 -run '^TestEveryStoredFormatIsAdmittedAndReadsBackAsAtTheBase$/^f[0-9]+$' ./internal/dispatch/api/ -update-stored-formats`.
The flag `-update-stored-formats` writes this build's answers there, and `go test` knows it only with `-tags testhooks`, so run `go test $(scripts/nats-server-stamp.sh) -tags testhooks -count=1 -run '^TestEveryStoredFormatIsAdmittedAndReadsBackAsAtTheBase$/^f[0-9]+$' ./internal/dispatch/api/tests/artifacts/ -update-stored-formats` at the commit of `main` that your branch starts from, and never on a branch that changes an answer.
`Dispatch-Caller` describes the current request's credential, not the stored format; `internal/dispatch/routes/caller_header_test.go` checks it against the same credential's identity read.
The test stores the three rows over the versions a server of its own writes, reads them through the reads that `answers.json` names, and writes each id and time the server makes as a placeholder; it compares every other member of each answer whole.
For each ask entry of `f03` to `f29`, the expected answer holds `question_document`, the document that the reader resolves the ask's text against.
The expected answer of `GET /api/v1/issues/{key}/decisions` leaves out `decisions` and `document`, which the answer of that commit also holds and this API does not give: `entries` holds each of those decisions.
In `f03` to `f14` the stored versions record `state="open"` on the ask block and the version that the server writes does not, and the state is no part of a version's text: the expected reason of the approval carried to that version says that the text is unchanged.
For each `spec-form` entry, the expected `Link` header names the route's successor, `GET /api/v2/artifacts/{id}/spec-form`.
