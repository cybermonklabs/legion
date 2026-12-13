# dispatch-inline-clients.sh

The live caller matrix of `dispatch artifact --content`, the inline upload whose stored-spelling guard (`storedUpload`, `packages/envoy-client/src/dispatch-commands/stored-spelling.ts`) sends a text only when Dispatch's round trip stores it as written, but for a final line feed or the order of a typed block's attributes.
Real clients call real `envoy-dispatch` servers; nothing stands in for either, and the stored effects of each call are read back from the server that took it.

## Run on a build runner

Do not run this proof in an issue pod.
Before it runs, the checkout holds main's history and the release tags (`.github/scripts/fetch-main-history.sh`) and the unmerged producer candidate's commit (`git fetch --filter=blob:none origin c77946ca9f96311f1aa8a8563257c6586ae4c682`).

```sh
psql "$LEGION_TEST_PG_DSN" -c 'create extension if not exists vector'
DATABASE_URL=$LEGION_TEST_PG_DSN INLINE_CLIENTS_EVIDENCE_DIR=/path/to/empty/evidence \
  bash scripts/e2e/dispatch-inline-clients.sh
```

`DATABASE_URL` names a loopback database holding `vector`.
[`lib/two-builds.sh`](lib/two-builds.md) empties its public schema before each server, each server migrates it from nothing, and one server runs on it at a time.
Go needs the pinned clang for the switch's Markdown engine (README.md, "Development"), and `RELEASED_CLI_TGZ` may supply the released archive.
The script registers under `elsewhere` in `.github/e2e-scripts.json`: a CI checkout carries none of the commits it builds.

## The builds

| Label | Server | Client |
| --- | --- | --- |
| `serving-predecessor` | `6cece6d2631cdcae657df24b08c873a9acc6e08d`, built by `packages/envoy/scripts/build-dispatch-build.sh` as the two-build CI job builds its previous build | its own `dispatch.js` from the same build |
| `comparison-main` | `9e78cb990a2efe948a5a6f99921e11fcb0d1f243`, the switch's base, by the same script | its own `dispatch.js` |
| `unmerged-producer-candidate` | `c77946ca9f96311f1aa8a8563257c6586ae4c682`, the head of the unmerged pull request #9376, as the shared harness's base build | none: #9376 changes no client |
| `switch` | this checkout, as the shared harness's head build | `packages/envoy-client/scripts/build-dispatch-cli.sh` of this checkout |
| none | none | `released-21.115.0`, the verified `@sjawhar/pi-envoy@21.115.0` from [`lib/released-cli.sh`](lib/released-cli.md) |

`serving-predecessor` is the build the producer change's owner reported production serving since 2026-12-12T01:58:02Z; this run does not observe production.
`comparison-main` is a comparison, not a deployed predecessor, and `unmerged-producer-candidate` is not a serving build.
`builds.json` records each binary's and bundle's SHA-256, the released archive's integrity and the settings each server ran with.

## The inputs

Each seed goes through every server's writer, `POST /api/v1/markdown/round-trip` with `new_document` true, which is the round trip the client's own guard makes, and each distinct answer is an input whose provenance names every build whose writer produced those bytes:

- a typed block's empty attribute;

- a picture caption holding HTML characters and `_`;

- a mention link beside an escaped `e`;

- an ask block with options, for its effects on asks and block ids.

The controls are constructed: `*` bullets where the server writes `-`, a typed block's attributes in another order, a text with no final line feed, an ask that breaks its content rule, and one block id on two blocks.
Every input is constructed; none is production text.
`inputs/` keeps each input's bytes, and `generators/` each writer's request and answer.

## The cells

Each client uploads each input to an issue of its own on each server, through a recording proxy, with `dispatch artifact --issue <key> --name probe.md --content <input>`.
After the call the driver reads, from the server, the issue's documents and asks, the stored version's bytes (`GET /api/v1/artifacts/{id}/versions/{n}?download=true`), the live text with its asks and blocks, and the document's approval.
A call that stores nothing must leave the issue's documents and asks as they were.
`cells/<server>/<client>/<input>/cell.json` keeps the exact command, the client's output, every route the client called with its request and answer, and the storage before and after; `stored.md` keeps the stored bytes.

## The classes

Each cell is placed against the same client's call with the same input on `serving-predecessor`:

- class 1: the predecessor stored nothing, and neither did this server;

- class 2: the predecessor stored the input, and this server stored nothing, a compatibility failure;

- class 3: the predecessor stored nothing and this server stored the input, or both stored it with different effects: stored bytes, version, asks by block id and state, blocks by type and byte range with a typed block's written id, or approval;

- unchanged accepted: both stored it with the same effects.

A block id the server mints for a block its text names none for is random, and an ask's own id is the server's, so neither is compared; each is recorded.
`matrix.md` holds the table, `matrix.json` every cell, `boundaries.json` each class 2 and class 3 cell with its input and the predecessor's cell, and `predecessor-rows-differences.json` every cell where `comparison-main` or `unmerged-producer-candidate` differs from `serving-predecessor`.
Standard output holds one JSON row per cell and the summary line.

## How it fails

The run fails when a build, a server or a client cannot start, when a call that stored nothing changed storage, and when the predecessor, through its own client, does not keep its deliberate outcomes: the final-line-feed control stored with one line feed added, the attribute-order control stored in the server's order, and the bullets, the invalid ask and the repeated id stored nothing.
Its exit says the matrix was collected, not that the callers are compatible: a class 2 cell is a compatibility failure, which the summary line names as `"compatibility":"FAIL"`.

## Negative controls

- `control-predecessor-as-switch`: the predecessor's own binary in the switch's place, on a freshly emptied database, must give no class 2 or class 3 cell; a comparison of anything but behaviour, such as a random id, fails it.

- One stored digest of that control changed by hand, for the predecessor client's final-line-feed cell, must be caught as class 3, and nothing else may be.

## The two-input continuation mode

`bash scripts/e2e/dispatch-inline-clients.sh --continuation` builds only the serving predecessor and this checkout's server.
It uses the same database reset, login and server lifecycle as the matrix, but runs none of the matrix cells or client builds.
Use an empty evidence directory so the earlier matrix's receipts and inputs stay unchanged.

It reads two rows of `pmdoc/testdata/typed-block-parity.json` by their case names and checks their SHA-256 before sending them:

- `quote-two-spaces`: `> a\n>     :::ask{urgency="med"}  \n> b\n`, SHA-256 `0c12ad39808d79d6838291ebdf6bd96d01f5962c59527c148c82e3b20ef3d6de`;

- `quote-unspaced-control`: `> a\n>     :::ask{urgency="med"}\n> b\n`, SHA-256 `2cbcbb3279318a48885276ff624d1f5a65e63a191f3f386f34c890de5ed86540`.

Each goes once through `POST /api/v1/issues/{key}/artifacts`, the public whole-document Markdown upload with JSON `content`, on each server.
No inline CLI stored-spelling guard stands before this write, and no test hook or alternate parser policy is enabled.
The evidence under `continuation/<server>/` keeps the exact input, request and answer, the issue's storage before and after, and, for an accepted write, the stored bytes, live text and blocks, display tree, version read and approval.
`continuation-builds.txt` records the actual two commits and binary digests.

For the accompanying parser measurement, use `build_dump` and `go_dump` from `scripts/engine-parity/lib.sh` on the same two inputs, with the existing `api/written_test.go`, `api/render_test.go` and `api/parse_test.go` registrations.
The dump's `reads.written` is the actual `ParseWritten` result, `facts.written_rendering` is its rendering, and `write.read_back` is the read-back of the rendered parse tree.
The output also keeps error sentinels, wrapped Go error types and the exact refusal message.
Check that the `parse` and `written` trees are the same before using that `write.read_back` for the written tree, or pass the written rendering through the same dump again.
The dump runs in a disposable archive; neither the shared parity helpers nor parser code changes.

These Markdown surfaces say nothing about native-tab, browser-editor or Yjs behavior.
Those surfaces are unmeasured by this mode.

## The predecessor paragraph mode

`bash scripts/e2e/dispatch-inline-clients.sh --normalized31` checks what this checkout's server does with the paragraph the serving predecessor stores for the quoted two-space input.
The input is these 31 bytes: `> a :::ask{urgency="med"}\` and a line feed, then `> b` and a line feed, SHA-256 `a7fc293b40005c3b3ce2565f658061a9c316ff70d8cad0316c2d36f20fa31a9b`.

The run uses one emptied database.
The serving predecessor stores the bytes in two documents and in one comment through its public upload and comment routes, and records the version it left.
It then stops, and this checkout's server starts on the same database with no reset, so it migrates the predecessor's schema forward and reads the predecessor's rows.
The current server records:

- the plain text read and the read with blocks, asks and the Latest display tree;

- metadata, live blocks, the newest version with its typed blocks and Version display tree, and the exact stored bytes;

- the comment list with its Body display trees;

- a bounded search for `urgency`;

- a reference-target read for each live block.

It then makes one public doc-edit replace of `b` with `c` in the first document.
After the edit, it waits for this server's block index, then records what it holds, as the next paragraphs say.
It then makes one whole-document upload of the second document's text exactly as this server returned it before the edit, which is an agent client's unchanged save.
After the save, it waits and records in the same way.
For each write it records the request, answer, stored bytes, version and approval.
Test hooks stay off.

Each wait is bounded by two intervals of this checkout's `BlockIndexReconcileInterval` (`internal/dispatch/docs/block_index.go`), read as `dispatch-two-builds.sh` reads it for its drain.
The server's own block-index reconciliation runs on its own lease and schedule; the mode does not index, re-store, repair or call any route that forces either.
An `unsettled: false` read shows only that the text is settled, so the wait also reads the database.
It waits until each document's text read answers `unsettled: false` and its `document_block_versions` row has `version` and `store_version` at the document's latest stored version, with `store_owed_at` and `windows_owed_at` null.

When the wait ends, `normalized31/h-<phase>-index-rows.json` keeps, as the database holds them, both documents' `document_block_versions` rows, their latest stored versions and their `document_blocks` rows.
`h-<phase>-block-index-log.txt` keeps the server's `block index` log lines, and the phase is `after-edit` or `after-save`.
The mode then reads each document's text, its blocks route, a reference-target read of each block the predecessor's version held and a search for `urgency`.
`h-<phase>-index-result.json` keeps these reads and each document's writes, with every column still owed and the path of the server that owes it.
That path is the reconciliation's owed-document arm for `version`, `store_version` and `store_owed_at`, and its window arm for `windows_owed_at`.

A debt left at the bound is a finding, and so are an unsettled text, a block id that differs from the predecessor's, a block target that does not resolve, and a search that misses a fixture.
The run records both phases, then fails, naming each phase with a finding.
The second document's new version is the explicit upload's own versioned write.
It is kept apart from the edit's version and is not evidence of R9's rule that a renderer change alone writes no version.
The mode records approval as the server answers it and exercises no approval carry or restore.

A refusal or changed reading is kept as evidence.
The mode does not repair it and does not replace the predecessor's bytes.
A browser tab save and Yjs behavior are outside this mode.
