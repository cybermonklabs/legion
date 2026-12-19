# Search task-origin baseline sources

`cases.json` names each source, its search kind and query, and the rows it covers in the search-origin context case table.
Markdown sources are files, not Go or browser-test strings.
An ask JSON file holds its authored question, option labels/descriptions and answer/selected labels.
A Markdown file used by an ask case supplies the question alone; it is the same file the corresponding document case reads.
`crlf-document.json` is a JSON string whose decoded value is the document's exact CRLF source.
It does not depend on a checkout preserving literal carriage returns.
`biome.json` leaves this directory out: `main.json` holds each input file's SHA-256 at the capture, so a formatter that rewrote a source's bytes would break the baseline.

## Capture on the pinned main

Use a checkout whose HEAD is `f6e969538d9747d457ad3cf40e39593b7e7e07c6`.
The successful baseline capture used only the capture harness and this directory overlaid on that checkout, with no producer changes.
The command below is the command recorded in `main.json`.
The producer subsequently migrated the harness to `SearchCut.Markdown` and shared its seeding with the live API invariant; repeating the pinned-main capture requires the original harness overlay retained with the capture Job, not that migrated file.
`DISPATCH_TEST_DATABASE_URL` must already name a real PostgreSQL server on which the test login can create databases and use Dispatch's extensions.
The API package's existing `storetest` harness makes a file-copy database with JIT off and drops its database when the test binary ends.
No database URL or credential is written into the capture.

```bash
cd packages/envoy && DISPATCH_TEST_DATABASE_URL="$DISPATCH_TEST_DATABASE_URL" DISPATCH_SEARCH_ORIGINS_BASE=f6e969538d9747d457ad3cf40e39593b7e7e07c6 DISPATCH_SEARCH_ORIGINS_CAPTURE="$PWD/internal/dispatch/api/testdata/search_task_origins/main.json" go test -tags testhooks -count=1 -timeout=10m -run '^TestCaptureSearchTaskOriginBaseline$' -v ./internal/dispatch/api/
```

The output is `packages/envoy/internal/dispatch/api/testdata/search_task_origins/main.json`, beside these sources.
`main.json` is the immutable raw baseline returned by the successful PostgreSQL 18.6 capture.
Do not regenerate it from the producer or hand-edit its headline/tree records.
With no `DISPATCH_SEARCH_ORIGINS_CAPTURE`, the capture test skips and writes nothing.
The base environment variable is a required declaration; the test does not run Git to establish the checkout's identity.
The Job must establish that identity before overlaying the harness.

The JSON contains the exact command above, the declared base, PostgreSQL's version, `lc_collate`, `lc_ctype`, and one `records` element per named case.
Each element has the input-file SHA-256, source kind, actual full `raw_source`, PostgreSQL's one-based character `window_start`, `raw_window`, the real statement's `normalized_window`, its `ts_headline` and sentinel pair, `marked_markdown` from main's `SearchSnippet`, and the API's `snippet` and `snippet_tree`.
Ask records also contain the authored fields read from the database, including the actual node answer used by `askSearchTextOf`.
`statement_snippet` and `statement_snippet_tree` preserve the scanner's reading before the past-time absent-field policy.
For the unknown-ask control, `snippet` and `snippet_tree` are null in this record because the API omitted them; `source_unknown` and `absent_fields` record why.
Its `raw_source` is the statement's event-derived candidate wording, not a claim that the original wording at the cut is known.

Each source gets its own project and owner issue.
Documents use real artifacts and byte-exact `artifact_versions` inserts, the older-build insertion pattern in `document_search_trigger_test.go`, so canonical rendering cannot remove uppercase boxes, normalize CRLF or move a boundary.
The production triggers index those versions.
This setup captures a reader of stored source, not what main's current upload writer accepts.
`ask-question-crlf` alone also restores its authored question bytes in the test's private database after the real route creates the ask, then reads them back and requires all five carriage returns.
Builds before writes stopped storing new carriage returns could store this shape; a current write cannot create it.
Every other ask fixture keeps its real write.
The document-at-cut case inserts its second source after taking the cut and searches at the earlier cut.
The unknown-ask case uses the existing older-release edit-event fixture and the real `RestoreDecidedWordings` pass before taking its cut.

The request is a real `GET /api/v1/search/results` with `keywords_only=true` and `Dispatch-Trees: 1`.
The request runs main's `searchPageAndTailReading` statement, `scanSearchRows` and `SearchSnippet` path.
The existing statement tracer records exactly which SQL and arguments the route sent, including as-of source shadows.
The capture reruns that statement to read its raw headline/window columns.
A separate PostgreSQL expression returns the window's character start and raw slice; the capture requires `search_text(raw_window)` to equal the actual statement's `src.text` byte for byte.
It does not reimplement PostgreSQL casing, character positions or normalization in Go.
It also checks the recomputed snippet/tree against the actual API response wherever the API supplies them.

After writing all records, the test checks the intended SQL-window prefixes/suffixes and Go-cut contents in `cases.json`.
A failed intended boundary leaves the observed records available for diagnosis and fails the capture; it must not be counted as coverage of that boundary.
The filler tokens keep the SQL-boundary windows short in whitespace-separated words while separating the search term from the boundary by PostgreSQL characters.
The trailing-text and lazy-continuation fixtures put the comment's closing `>` at character 4,000, so the full-source paragraph and its truncated window differ in sole-content status.
The prefix before the box in `sql-start-at-box.md` contains multibyte text and emoji; `sql-turkish-prefix.md` also exposes locale-dependent lowercasing before the window.
Only the database run establishes the resulting headline/snippet bytes.

## Case-table coverage

The `rows` keys in `cases.json` correspond to these rows, in case-table order.
A name without an extension refers to that case's `file` entry.
Every reused source still produces a separate document/ask record.

| Row key | Case-table row | Named cases / source files |
| --- | --- | --- |
| `short-tasks` | short checked/unchecked/upper task before heading or quote | `short-unchecked-heading.md`, `short-checked-quote.md`, `short-upper-heading.md`, `ask-question.json` |
| `go-partial` | over24word partial cut at the marker | `go-partial-marker.md`, `go-false-task-div.md`; also `ask-go-partial-marker` and `ask-go-false-task-div` reuse them as questions |
| `false-tasks` | task-like text inside an original div/fence, cut makes a false task | `go-false-task-div.md`, `sql-false-task-div.md`, `sql-false-task-fence.md`; ask controls `ask-go-false-task-div`, `ask-sql-false-task-fence` |
| `sql-starts` | SQL window starts at box, inside box, or at comment opener | `sql-start-at-box.md`, `sql-start-inside-box.md`, `sql-start-at-comment.md`; the three `ask-sql-start-*` counterparts reuse those sources |
| `sql-inside-comment` | SQL window starts inside the comment, no exact HTML node remains | `sql-start-inside-comment.md`, also `ask-sql-start-inside-comment` |
| `sql-ends` | SQL window ends before original trailing text/lazy continuation | `sql-end-before-trailing-text.md`, `sql-end-before-lazy-continuation.md`, also `ask-sql-end-before-trailing-text` |
| `nonqualifying` | later paragraph, text-before/text-after, ordinary/plain item, other value | `later-paragraph.md`, `text-before.md`, `text-after.md`, `plain-item.md`, `other-comment-value.md` |
| `nested` | qualifying nested task, plain item nested in task | `nested-task.md`, `plain-item-in-task.md` |
| `ordinals` | ordinary empty comment then qualifying comment, other HTML atoms between | `ordinary-then-task-html-atoms.md`; `ask-selected-label.json` separately preserves repeated label occurrences |
| `outside-cut` | qualifying task outside the cut | `task-outside-go-cut.md` |
| `ask-pieces` | question, option/description, answer/selected-label authored pieces | `ask-question.json`, `ask-option-label.json`, `ask-option-description.json`, `ask-answer-text.json`, `ask-selected-label.json`; the additional named ask boundary/normalization cases |
| `split-piece` | comment split across authored pieces | `ask-comment-split-pieces.json`; `ask-task-split-pieces.json` also checks that joining fields cannot manufacture task context |
| `unicode` | Unicode prefixes, emoji, Turkish casing, CRLF, long underscore normalization | `unicode-prefix.md`, `emoji-prefix.md`, `turkish-casing.md`, `sql-start-at-box.md`, `sql-turkish-prefix.md`, `crlf-document.json`, `ask-question-crlf.json`, `long-underscore-normalization.md`; also `ask-sql-start-at-box`, `ask-long-underscore-normalization` |
| `past-cut` | document at a past-time cut; unknown ask wording | `document-at-cut.md` with `document-after-cut.md`; `ask-unknown-at-cut.json` with `ask-before-undated-restore.json` |
| `body-mode` | body-mode comment/message/broadcast stays unchanged | `body-comment.md`, `body-message.md`; search has comment/message arms, not a broadcast arm (`searchPresentTexts`), so no invented broadcast hit is captured |

## Existing headline/tag evidence

The existing fixtures and test commands remain unchanged.
At this baseline, `api/search_headline_test.go` and `api/search_snippet_tags_test.go` obtain their headlines on real PostgreSQL; the measured headline/tag literals are in `pmdoc/fragment_test.go`, `pmdoc/headline_tags_test.go` and `pmdoc/display_json_test.go`.
Those API files do not read a headline/tag JSON golden or expose a capture environment variable.
This capture follows the existing opt-in database-test command pattern in `TestSearchReadSplitScript` and `testdata/search_split/README.md`, and the command/base/input-hash record pattern of `pmdoc/attribute_encodings_test.go`.
It adds a sibling of the existing `api/testdata/search_split` captures, not a replacement for their records or for the measured tag literals.

The existing real-PostgreSQL headline/tag cases can still be run from the repository root with:

```bash
go -C packages/envoy test -tags testhooks -count=1 -run '^(TestSearchScanTakesARowWithANullHeadline|TestSearchScanReadsTheSnippetOutOfTheTextTheHeadlineWasCutFrom|TestSearchSnippetsKeepTagTextInACommentAndADocument|TestSearchSnippetKeepsEveryTagShapeTheParserReads|TestSearchScanMarksAMatchInsideABlockOfHTMLTags|TestSearchSnippetsKeepTagsBesideStoredSentinels|TestASearchHitIsReadWithTheLastFreeSentinelPairAndAloneWhereNoneIsFree)$' ./internal/dispatch/api/
```

## Main symbols used by the harness

These are source locations used by the captured harness at `f6e969538d9747d457ad3cf40e39593b7e7e07c6`, before the producer migration.
They describe that capture, not the current producer's signatures.
Paths below are relative to `packages/envoy/internal/dispatch/`.

| Symbol | Main location |
| --- | --- |
| `newRegisteredTestServer`, `testServerOptions` | `api/server_test.go:463`, `api/server_test.go:133`; its `settle` and `tracer` fields at 172 and 262 |
| `createInteractionIssue` | `api/interactions_test.go:146` |
| `asOfUpload`, `asOfWrite`, `databaseCut` | `api/as_of_equality_test.go:153`, `:122`, `:715` |
| `decodeBody`, `awaitBackgroundWrites` | `api/server_test.go:916`, `:882` |
| `safeHorizon`, `fillTextVersionsPast`, `asOfReachMargin` | `api/suggestion_outcomes_test.go:670`, `api/search_as_of_test.go:59`, `:51` |
| `treesRequest` | `api/display_trees_test.go:23` |
| `rawSearchHit`, `rawSearchResults`, `rawString` | `api/search_ask_test.go:34`, `:19`, `:66` |
| `statementCounter`, `sentStatement`, `statementCounter.mark` | `api/socket_admission_test.go:34`, `:25`, `:64` |
| `askSearchTextOf`, `asks.NodeAnswerJSONOf` | `api/ask_rows.go:237`, `asks/node_answer.go:200` |
| `appendAskEventAsAnEarlierRelease` | `api/as_of_undated_writes_test.go:200` |
| `model.NewAskEditEventPayload`, `model.NewAskEditPrevious` | `model/model.go:3181`, `:2892` |
| `docs.Service.RestoreDecidedWordings` | `docs/decided_wording.go:125` |
| `searchScanSettings`, `searchKeywordScan`, `searchMaxLimit` | `api/search.go:1154`, `:1002`, `:44` |
| `texttrees.ModeOfKind` | `texttrees/texttrees.go:91` |
| `pmdoc.SearchSnippet`, `pmdoc.DisplaySnippetJSON`, `markSnippet` | `pmdoc/fragment.go:188`, `pmdoc/display_json.go:181`, `api/search.go:2997` |

The route enters `runKeywordSearch` (`api/search.go:2560`), uses the tail built by `searchPageAndTailReading` (`:541`) with `searchPresentTexts` (`:491`) or `searchAsOfTexts` (`api/search_as_of.go:568`), then calls `scanSearchRows` (`api/search.go:2855`).
The scanner calls `SearchSnippet` at `api/search.go:2943` and `DisplaySnippetJSON` at `:2950`.
The internal SQL window is at `api/search.go:567-569`, and its headline/sentinel columns at `:517-529`.
The absent-wording policy is `searchAsksAtTheCut` (`api/search_as_of.go:1397`).
The captured harness used no task-origin producer or stored-version-hook symbol.

## Producer invariants

`task-comments.json` is separately derived eligibility metadata, not a replacement for `main.json`.
`TestSearchTaskCommentOrigins` reads every raw record through both snippet-tree builders and requires byte-identical JSON.
`TestSearchTaskCommentsSurviveBothSourceCuts` seeds the same named files on real PostgreSQL, checks source/window/headline/snippet/tree equality with the baseline, checks the optional ordinals, and reads each result again without `Dispatch-Trees`.
The unknown-ask control requires the context field to be absent and named in the past-time absent-fields header.

Search binds two statement parameters after the acting credential for the extra statement columns: whether the request reads display trees, and the request's as-of cut, null at the present.
The statement's text is the same whatever their values, and the scan setup and bounds are unchanged.
No extra source-reading statement is sent.
The statement selects its full source and authored ask pieces only for tree requests whose window contains the exact comment, outside body mode.
At a cut it applies the existing unknown-wording predicate before selecting an ask's origin inputs.
The window start is PostgreSQL's own character position; Go only counts UTF-8 runes to locate those characters.
Source-to-window alignment permits inserted spaces only and verifies that the original bytes reconstruct exactly.
Each needed authored piece is classified once per hit, and a comment spanning field boundaries is ineligible.
The source ledger is transient and is never stored in Markdown, `text_trees`, a display cache or a search-record row.

