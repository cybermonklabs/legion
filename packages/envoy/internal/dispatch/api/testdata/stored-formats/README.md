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
`f18` captures the newest `legion-envoy-v*` tag in the history of `0b8d586f9ea30a216ca00f29d2a7c1418cae5e60`, the merge base of this tree and `origin/main` when it was captured.
`f19` captures the newest `legion-envoy-v*` tag in the history of `843acbaa181a3a27152f30c7c6799c7d97766d39`, the merge base of this tree and `origin/main` when it was captured.
`f20` captures the newest `legion-envoy-v*` tag in the history of `ecd205863fe5f5778b4f87bb82027163b295f310`, the merge base of this tree and `origin/main` when it was captured.
`f21` captures the newest `legion-envoy-v*` tag in the history of `8d2eb38266121b187acf5710b430b5fb2e18a838`, the merge base of this tree and `origin/main` when it was captured.
`f22` captures the newest `legion-envoy-v*` tag in the history of `a190916b99eefe75f670911e83d946daf12c6f83`, the merge base of this tree and `origin/main` when it was captured.
`f23` captures the newest `legion-envoy-v*` tag in the history of `6cece6d2631cdcae657df24b08c873a9acc6e08d`, the merge base of this tree and `origin/main` when it was captured.
At the base of the answers for `f01` to `f18`, `bd020c22329d07371a0fb3b30e331649b6995957`, `packages/envoy/scripts/build-dispatch-build.sh --previous-release` resolved `legion-envoy-v35.148.0`, commit `65bde2ca4aa257a2bad66b01a91547825fb570e2`, when those answers were recorded, and resolves `legion-envoy-v35.149.0`, commit `8f32a8a38936b050e74f0b3f6a4d067735b7a595`, tagged after them; both write the same pair as `f18`, manifest 15 and renderer 4.
At `f20`'s answers base, `4bbe69c2761a69b2aec34d1b392f63c0504a25d2`, `packages/envoy/scripts/build-dispatch-build.sh --previous-release` resolves `legion-envoy-v35.156.0`, commit `4bbe69c2761a69b2aec34d1b392f63c0504a25d2`, which writes the same pair as `f20`, manifest 15 and renderer 6.
At `f21`'s answers base, `8d2eb38266121b187acf5710b430b5fb2e18a838`, `packages/envoy/scripts/build-dispatch-build.sh --previous-release` resolves `legion-envoy-v36.2.0`, commit `e9be8ea275d1d61de1133c044cb5fdb6effc3e22`, the release `f21` captures, manifest 15 and renderer 7.
At `f22`'s answers base, `a190916b99eefe75f670911e83d946daf12c6f83`, `packages/envoy/scripts/build-dispatch-build.sh --previous-release` resolved `legion-envoy-v36.4.0`, commit `69dae6245ca1d8b91d10e078379e7af1e5d15a22`, the release `f22` captures, when `f22` was captured, and resolves `legion-envoy-v36.4.1`, commit `25de62135b9b7398d27b2a434e53f3d14ae8f603`, tagged after it, whose capture equals `f22` row for row; both write the same pair as `f22`, manifest 15 and renderer 8.
At `f23`'s answers base, `6cece6d2631cdcae657df24b08c873a9acc6e08d`, `packages/envoy/scripts/build-dispatch-build.sh --previous-release` resolves `legion-envoy-v36.7.0`, commit `6cece6d2631cdcae657df24b08c873a9acc6e08d`, the release `f23` captures, manifest 16 and renderer 9.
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

## The recorded answers

`<fixture>/answers.json` holds the answers of that fixture's base commit to its document, and `TestEveryStoredFormatIsAdmittedAndReadsBackAsAtTheBase` (`stored_formats_test.go`) holds this build's answers to them.
`f01` to `f18` use main at `bd020c22329d07371a0fb3b30e331649b6995957`; `f19` uses main at `843acbaa181a3a27152f30c7c6799c7d97766d39`; `f20` uses main at `4bbe69c2761a69b2aec34d1b392f63c0504a25d2`; `f21` uses main at `8d2eb38266121b187acf5710b430b5fb2e18a838`; `f22` uses main at `a190916b99eefe75f670911e83d946daf12c6f83`; `f23` uses main at `6cece6d2631cdcae657df24b08c873a9acc6e08d`.
The test stores the three rows over the versions a server of its own writes, reads them through each read that serves or parses a stored version, and writes each id and time the server makes as a placeholder; it compares every other member of each answer whole.
For `f01` to `f18`, the answers are recorded in `git archive bd020c22329d07371a0fb3b30e331649b6995957 packages/envoy` with only this directory and three test files of `internal/dispatch/api/` copied in (`stored_formats_test.go`, and `version_text_delta_test.go` and `version_text_routes_test.go`, whose helpers it calls), from its `packages/envoy`, with `DISPATCH_TEST_DATABASE_URL` naming a database of its own: `go test -count=1 -run '^TestEveryStoredFormatIsAdmittedAndReadsBackAsAtTheBase$/^f(0[1-9]|1[0-8])$' ./internal/dispatch/api/ -update-stored-formats`.
Only `f01/answers.json` to `f18/answers.json` from that run are copied back here.
For `f19`, the answers are recorded the same way in `git archive 843acbaa181a3a27152f30c7c6799c7d97766d39 packages/envoy` with `f19/rows.jsonl` and the same three test files copied in, with `-run '^TestEveryStoredFormatIsAdmittedAndReadsBackAsAtTheBase$/^f19$'`.
Its `f19/answers.json` is then copied back here.
For `f20`, the answers are recorded the same way in `git archive 4bbe69c2761a69b2aec34d1b392f63c0504a25d2 packages/envoy` with `f20/rows.jsonl` and the same three test files copied in, with `-run '^TestEveryStoredFormatIsAdmittedAndReadsBackAsAtTheBase$/^f20$'`.
Its `f20/answers.json` is then copied back here.
For `f21`, the answers are recorded the same way in `git archive 8d2eb38266121b187acf5710b430b5fb2e18a838 packages/envoy` with every fixture's `rows.jsonl` and the same three test files copied in, with `-run '^TestEveryStoredFormatIsAdmittedAndReadsBackAsAtTheBase$/^f[0-9]+$'`; that run writes `f01/answers.json` to `f20/answers.json` byte for byte as they are here.
Its `f21/answers.json` is then copied back here.
For `f22`, the answers are recorded the same way in `git archive a190916b99eefe75f670911e83d946daf12c6f83 packages/envoy` with every fixture's `rows.jsonl` and the same three test files copied in, with `-run '^TestEveryStoredFormatIsAdmittedAndReadsBackAsAtTheBase$/^f[0-9]+$'`; that run writes `f01/answers.json` to `f21/answers.json` byte for byte as they are here.
Its `f22/answers.json` is then copied back here.
For `f23`, the answers are recorded the same way in `git archive 6cece6d2631cdcae657df24b08c873a9acc6e08d packages/envoy` with every fixture's `rows.jsonl` and the same three test files copied in, with `-run '^TestEveryStoredFormatIsAdmittedAndReadsBackAsAtTheBase$/^f[0-9]+$'`; that run writes `f01/answers.json` to `f22/answers.json` byte for byte as they are here.
Its `f23/answers.json` is then copied back here.
