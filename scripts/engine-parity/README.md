# Engine parity

Before Dispatch's server moves its Markdown reading and writing from `pmdoc` (Go, on goldmark) to the editor's engine, this tool runs both on the same inputs and sorts every difference by kind.

- Stage 1 runs `pmdoc` at a base revision N beside the editor's engine at a head H, before the server switches.
- Stage 2 runs `pmdoc`'s own exported functions at N beside the same functions at H, where they call the engine through the server's adapter: the same Go dump at both revisions, so every caller's answer is compared.

## What it compares

Each input is a Markdown text or a ProseMirror document (a tree the editor holds).

For a text, the run compares:

- each read policy's tree, or its refusal: `parse` (`Parse`), `parse_rendering` (`ParseRendering`), `written` and `written_replacement` (`ParseWritten` and `ParseWrittenAsReplacement`, with their read-back check), `fragment` and `fragment_open` (`ParseFragment` after and at a document's start), `fragment_into_ask` and `fragment_into_decision` (`ParseFragmentInto`), `inline` (`ParseInline`) and `display_latest`, `display_version` and `display_body` (`ReadForDisplay` in each mode);
- the source facts each caller uses: `source_starts` (`ParseWithSourceStarts`), `outline` (`RenderingOutline`), `version_source` (`VersionSource`), `question_blocks`, `decision_card`, `tasks` (`CountTasksMarkdown`), `leading_block_marker`, `leading_task_checkbox`, `measure` (`MeasureDocument`), `display_json_<mode>` (`DisplayJSON`), `display_exact` (`DisplayExact`, which sets a priority's `description_tree_exact` and decides whether a writer's editor may take the markdown; at stage 1, whether the engine's strict read answers a tree), `written_rendering`, and the reference index's and excerpts' `code_ranges` (`text.CodeRanges`), `mentions` (`mentions.Mentions`) and `head_refs` (`mentions.HeadRefs` at 24, 80 and 280 characters);
- the writing of the tree `parse` reads, where both sides read the text as one tree: the Markdown bytes (`Render`), each identified block's offsets and written attributes (`RenderWithBlockOffsets`), the layout (`RenderWithLayout`) and the tree the bytes read back as.

For a tree, it compares the writing alone: the bytes, the offsets, the layout and the read-back, and `built_tree`, whether the write of a tree a client built (`RenderBuiltTree`, which refuses a writing past the document bound of 1,048,576 bytes) writes the tree or refuses it.
No stored text reaches that write, so only a tree input answers it.
At stage 1 each side's offsets index its own writing, so offsets are compared only where the two writings are the same bytes (otherwise they are uncompared, and the byte difference is `write:markdown`'s); there the id, type and span of each block type `pmdoc`'s writer identifies are compared, and a list item the engine also identifies is left to the stage-2 comparison of `pmdoc`'s own offsets (`write-offsets.test.ts`).

A refusal is compared by its sentinel errors (`errors.Is` on each exported `Err…` of the revision) at stage 2, and as a refusal against a reading at stage 1, where the engine has no sentinels.
Trees are compared in one canonical form (`canonical.ts`): every attribute the editor's schema declares filled from its default, marks sorted, adjacent text under equal marks joined, and every block id that the text a tree was read from does not hold dropped, since no two readers mint ids alike.
A read-back is held to the tree written with ids and the strong and emphasis `marker` aside, as `pmdoc`'s own check holds it.

At stage 1, each `pmdoc` entry point is answered by the engine read its caller moves to (`POLICIES` in `engine-dump.ts`):

| pmdoc | engine |
| --- | --- |
| `Parse`, `ParseRendering`, `ParseFragment` at a document's start | strict read, soft breaks `space`, raw HTML refused |
| `ParseWritten`, `ParseWrittenAsReplacement` | strict read, then the write and its read-back, refused where the read-back is another tree |
| `ReadForDisplay` `DisplayVersion` | live read, misplaced typed blocks drawn as literal source, soft breaks `space`, raw HTML refused, no ids minted, block HTML's terminal line feeds trimmed |
| `ReadForDisplay` `DisplayLatest` | read-only read, misplaced typed blocks drawn as literal source, soft breaks `space`, raw HTML refused, no ids minted, block HTML's terminal line feeds trimmed |
| `ReadForDisplay` `DisplayBody` | read-only read, misplaced typed blocks drawn as literal source, soft breaks `space`, raw HTML as text, no ids minted |
| `Render` and its variants | write, after stripping the marks `Render` does not write (Proof and Dispatch anchors) |
| `RenderBuiltTree` | the same write, refused where its bytes pass the document bound |

The display rows are `DISPLAY_POLICIES` in `engine.ts`.
`bash scripts/engine-parity/display-policies.test.sh --head <dir>` builds the head's Go dump and compares each mode's host and headless readings independently with the server's own `ReadForDisplay` readings.
It records the selected kind and build for each result, SHA-256 identities for the imported adapter and engine entry points, and the server dump binary's SHA-256.
Its inputs reuse `pmdoc/testdata/display-reading-placement.json`, the block-cut and literal-tag fixtures, and soft-break, HTML and refused-directive controls.
For each kind, removing `displayMisplaced` must change the quoted misplaced typed block's reading in every mode; reading Version with strict typed blocks must also change a reading and fail the comparison.

`--boundaries` runs only two discriminating cases and their controls through both kinds: a Body span that draws nothing between a misplaced typed block and formatted neighbours, with an authored empty mark control, and the existing 100- and 101-deep strong inputs.
Past the bound, both kinds must give the same inline-bound refusal and the server must show the literal Markdown; within it, both must equal the server.
The parity adapter's headless read-only and live display factories request that inline bound, as the server's display caller does.

A read or a fact the engine does not give is counted as uncompared, with its reason, never as equal.
Until the server's engine host (`packages/proof-editor/src/engine-host.ts`) is in the head, the engine is the headless entry point (`createHeadlessProof`), which gives no source facts, block offsets or layouts, reads no fragment without front matter and has no inline-only or typed-block-children read.
`engine.ts` is the one module the run reaches the engine through: it takes the host where the head has it, with its block offsets and source starts, and the headless entry point otherwise.
The host writes in the server caller context; the public headless facade writes in the browser caller context.
`engine-dump.ts` names that role in its log.
A comparison with the Go dump compares matching writer roles only when the candidate uses the host.
An explicit `--engine headless` compares the browser writer with the server writer; it retains every byte difference and is not evidence that the server preserves its own frozen bytes.

## The kinds

Each field of each input is equal, uncompared, or a difference of one kind:

- **(a)** the spelling difference: the Markdown differs only where the engine (or the head) writes a backslash escape and the base a character reference of the same character, and both read back as the same tree.
- **(b)** a change that a requirement of the spec makes.
  Only a named rule of `compare.ts` makes a difference of kind (b), and each names one requirement:
  - R7: a later line `</ tag` after a hard break is text, where the base refuses it or reads it otherwise;
  - R1, R2, R3, R4, R5 (the writer): the candidate's writing reads back as the tree and the base's does not, named by the tree's shape (R4 leading spaces, R3 U+0009, U+00A0, U+3000 or U+FEFF at a mark's edge, R1 punctuation or an astral symbol beside a letter, R5 touching or nested marks or a mark over a delimiter alone, R2 a `_` mark inside a word or a strikethrough beside punctuation);
  - R2: the base's read-back holds U+FFFD where the tree holds none and the candidate keeps the text;
  - the write's read-back check (`written`, `written_replacement`): the base refuses a text because its writing misreads it, and the candidate's writing reads back under one of the writer rules.
- **(c)** every other difference, in text, marks, attributes, node structure, ids, source facts, refusals or bytes, in a class named by its field and the shape of the difference: the first place two trees differ (`node paragraph≠code_block`, `marks -strong`, `attrs list_item.spread`, `text`), which side refuses, or for bytes whose read-backs are equal the kinds of their differing places (`spelling, read-backs equal: literal/reference` is the engine writing a character where the base writes its reference).
  Eleven of its classes are named for what a caller sees, each recognized on the two answers, never on the Markdown alone: these four, and the seven line-ending classes after them.
  - `refusal ErrRenderTooLarge→none, writing within the document bound`: `write:built_tree`, where the base refuses a tree with `ErrRenderTooLarge` and the candidate writes it, its writing within the document bound;
  - `display drawn whole as literal text where the base read its blocks alone`: a display read (`read:display_<mode>`, `fact:display_json_<mode>`) the base made by reading each top-level block alone after its whole read refused a block, which the base's class fact `display_blocks_alone` records (`api/display_blocks_alone_test.go`, never compared), where the candidate refuses the read (at stage 1, since the server draws a refused display read as the text's literal lines) or draws the whole text as its literal lines.
    The engine rereads a text's blocks only where its whole read meets a misplaced typed block or a refused link definition.
    The class does not depend on the soft-break mode, which changes only how soft breaks are drawn, so the run counts it in the space mode alone.
  - `delimiter run beside U+FEFF a mark at the candidate, text at the base`: a read tree (`read:<policy>`, `fact:display_json_<mode>`) where the candidate marks a run (emphasis, strong or strikethrough) with U+FEFF right outside one edge, and the base holds the same run as text between its delimiters, the U+FEFF on the same side, as `a\uFEFF_b_` reads.
    The editor's parser counts U+FEFF as whitespace, goldmark as neither whitespace nor punctuation, so an `_` run beside it flanks for the editor alone.
    The class also bears on LINUX-3831's U+FEFF measurement under LINUX-2406's ruling on whitespace characters beside marks.
  - `fence with a character reference in its info string, code at the candidate, text at the base`: a read tree where the candidate holds a code block whose language is the first info word of a fence line the base holds as paragraph text, that word holding a character reference and each reference read as one character (`` ```&amp; `` is a code block in language `&` to the engine, and `main` refuses the block and draws its lines).
    A search snippet (`fact:*snippet*`) whose answers differ in a text whose `read:display_latest` trees differ so is counted in the class too, since the cut follows the whole text's reading; `fence_info_snippet_hits` (`api/fence_info_snippet_test.go`) is the snippet of the last non-blank line before and the first after each such fence line.

The six line-ending classes of kind (c), one for each position, are recognized on the two trees alone (`crlf-positions.ts`).
Each is `line ending in <position>, its LF form at the candidate, a CR kept at the base`, where the position is `a paragraph's words` (any textblock's but a code block's: a heading's, a table cell's, a mark's and a link's words included), `inline code` (CommonMark's code span), `a code block`, `inline HTML`, `a picture's alt text` or `a link's or picture's title`.
A read tree (`read:<policy>`, `fact:display_json_<mode>`) is in a class where its two trees differ only at values in which the base keeps the carriage return of a CR LF or a lone CR and the candidate reads the value as its LF form reads, and the first such place names the class.
In a value that keeps its line feeds, each CR LF and lone CR is a line feed, and a code block also loses the stray CR `main`'s reader keeps after its last line; in a paragraph's words, the line ending is the space or the line a soft break reads as.
A field whose trees also differ otherwise keeps the class of that difference, and the census of the line-ending positions (under "What a production run prints") still counts its text.
`main`'s Go reader keeps the CR of a CR LF in inline code, a code block, inline HTML and a title, and so in alt text that holds such inline code or HTML, and reads a lone CR as a line feed; it reads the text of a write, a fragment and a display with line feeds alone (`LineFeeds`), so at stage 2 the classes fall on `read:parse` and `read:parse_rendering`.
`main`'s browser engine also kept a CR in a paragraph's words, of a CR LF or a lone CR, which the census counts on the base engine's trees.
The examples are the `crlf-*` and `lone-cr-*` texts of `required-inputs.ts`, and `slash-callers.sh --inputs` runs them through every server and browser caller at `main` and at the head.

The seventh line-ending class, `lone CR that main's code reader and measure do not take for a line ending`, is a source fact's: `fact:code_ranges` (`text.CodeRanges`) or `fact:measure` (`MeasureDocument`) of a text that holds a CR no line feed follows, where the two answers differ and the same fact of the text's LF form (each CR LF and lone CR written as a line feed) answers alike at both sides.
Each side's class fact `lone_cr_lf_form` (`api/lone_cr_lf_form_test.go`, never compared, null for a text with no lone CR) holds those LF-form answers.
`main`'s code reader reads ```` ```\ra\rb\r```\r ```` as inline code and the head as a code block, and the two measure it otherwise.

A byte difference that is not of kind (a) is counted apart, as **pending spelling** (`spelling under the pending kind (a) rule: <shape>`), only where all of these hold, until the rule that would make it kind (a) is approved:

- both writings read back as the same tree: text, marks and their markers, attributes, node structure and ids;
- neither writing, nor its read-back, is refused;
- each block the base's writing identifies is identified, in the same order and with its type, in the candidate's block offsets (a writing that identifies no block meets this; one whose engine gives no offsets does not);
- writing the candidate's read-back again gives the candidate's bytes.

Any other byte difference stays kind (c).
The report prints the pending count beside the three kinds, a column of its own in the table, and each pending class with its count and smallest example.

## The inputs

### Input coverage

The reference revision N is the `main` commit merged into the head (`49c6a355c8d3758573cd917e23fd7599fdb0198b` at H46 `18c96ae3`).
Every input is answered by that revision, not by a replacement expectation.

| Input class | Read by | From |
| --- | --- | --- |
| `pmdoc` corpora | set `corpus` | `pmdoc/testdata/corpus`, `corpus-display`, `corpus-errors` |
| Splices | set `splices` | `pmdoc/testdata/splices.json`: each case's Markdown, replacement and tree |
| Unicode-boundary, writer and touching-edge trees | set `inventories` | `inline-unicode-boundaries.json` (with each seed), `inline-writer-trees.json`, `inline-touching-edges.json` |
| Touching-mark, link, two-mark and first-set probe trees | set `inventories` | `touching-marks-probe/gen-trees.ts`, `gen-u0085-trees.ts` and `gen-first-set.ts`, `probe-trees.ts` |
| Generated documents | set `generated` | the base's six `pmdoc/gen` generators |
| Test inputs at the base and the head | set `tests` | the string literals and JSON tables of each path in `test-sources.txt` and each test or fixture path changed or deleted between the base and the head (`test-sources.ts`) |
| Item-corpus cut inputs | `run.sh` with set `tests` | the base's item-corpus generators, through `callers/api` |
| Two-list trees (ordered, one or two empty paragraphs, at the top, in a quote or in a list item) and raw HTML after a hard break | set `inventories` | `required-inputs.ts` |
| Web-address paragraph ends: trees, recorded spellings, omit-break candidates, and the quoted `&#10;` text with its controls | set `inventories` | `url-end-inputs.ts`, `required-inputs.ts` |
| The 135 web-address probe trees and their writings | set `inventories` | `fixtures/url-probes.json` |
| Attention-matrix projections | set `inventories` | `attention-corpus.ts` |
| Broker extract inputs | set `inventories` | `fixtures/spec-extract.jsonl` and `required-inputs.ts`; every text also goes through the broker callers |
| Typed-block cut controls | set `inventories` | `fixtures/block-cuts.jsonl` |
| U+FEFF before an underscore run, with a control; the five closing-`pre` list spellings, as browser and rendered bytes where they differ | set `inventories` | `required-inputs.ts` |
| The eight paired span rows of `pmdoc/testdata/display-html-provenance.json`, and a closed and an opening-alone span of each `data-proof` kind and of `data-dispatch="ask"` | set `inventories` | `required-inputs.ts` |
| Check blocks with quoted or bare empty `program`, with and without `subject`, and absent/nonempty controls | set `inventories` | `required-inputs.ts` |
| The named kind (c) classes: 38 one-letter code spans before a span of 200,000 backticks, a tree `main`'s writer of a built tree refuses as past the document bound; a refused fenced code block, then an autolink in 100 nested strong, a text `main`'s display reads a block at a time and the engine refuses whole; `a\uFEFF_b_`; `` ```&amp; `` as a fence, alone and after an image whose alt text a search hits | set `inventories` | `required-inputs.ts` |
| Emphasis over `x~` right before U+1FFFE, a tree whose writing the engine spells with `[]()` before that character, which no text both parsers read alike holds | set `inventories` | `required-inputs.ts` |
| The line-ending classes: a CR LF in inline code, in a fenced and an indented code block, in inline HTML, in a link's and a picture's title, in inline code and inline HTML inside a picture's alt text and in a paragraph, and a lone CR in a paragraph and in a fenced code block | set `inventories` | `required-inputs.ts` |
| Browser-writer → Go-reader refusals | set `inventories` | `fixtures/projection-read-errors.jsonl` |
| Unquoted-slash HTML values: every reader row, and every tree of both rollout sets with its seed Markdown as a separate text, as the shared file holds them at the head | set `inventories` | `fixtures/html-unquoted-slash-reader-rows.json`; `packages/proof-editor/tests/fixtures/html-unquoted-slash-trees.json` (`slash-inputs.ts`) |
| Document-edit operations | set `operations`; `run.sh` | `OPERATIONS` in `collect-inputs.ts`; `run.sh` also applies `fixtures/html-replacement.jsonl` for the `<br>` class |

An input a test builds only at run time is in the run only where a row above reads it.

`collect-inputs.ts` writes the input sets, each line naming its source:

- `corpus`: `pmdoc/testdata/corpus`, `corpus-display` and `corpus-errors`;
- `splices`: each case of `pmdoc/testdata/splices.json`, its Markdown, replacement and engine tree;
- `inventories`: the trees of `packages/proof-editor/tests/fixtures/inline-unicode-boundaries.json` (with each fixture's seed Markdown), `inline-writer-trees.json` and `inline-touching-edges.json`, the touching-marks probe's generated trees (`packages/proof-editor/scripts/touching-marks-probe/gen-trees.ts`), the link trees, which `probe-trees.ts` rebuilds, the two-mark and first-set trees, which it takes from the touching-marks probe's `gen-u0085-trees.ts` and `gen-first-set.ts`, and the web-address paragraph ends (`url-end-inputs.ts`): the four trees of dispatch://LINUX-3461/artifact/url4-json with three quote controls as `probe:url-ends`, the spellings `main`'s writers recorded for the four as `probe:url-ends-written`, and the omit-break candidate spellings of the three trailing-break trees as `probe:url-ends-candidate`, each answered at the base like every other input;
- `generated`: the documents of the base N's six `pmdoc/gen` corpus generators (the exhaustive one over `~ \ * _ a` and a space, up to `--exhaustive-length`, 6 by default). `run.sh` archives those generators at N and passes `--generator-root`, so removing the head's comparison generators cannot remove their inputs from the run;
- `tests`: every string literal of every test file that `test-sources.txt` names, and every string and tree of the JSON tables there, each read as a Markdown text with the base's answer as its reference (`literals.ts`), from this checkout and from the base N alike (`run.sh` extracts those paths at N and passes them as `--base-root`), so a test or table the change deletes or rewrites keeps the inputs N held; an input both hold is written once.
  The run also discovers every changed or deleted Go and TypeScript test path between the base and head, including renamed files' old paths and changed JSON fixtures.
  A JSON file is read value by value, as Go's `json.Decoder` reads it, because `gh api --paginate` writes one value per page into one file; a file that is not JSON stops the run with its path and the character where its bad value starts.
  `sources.tsv` records each file's count of collected inputs.
  Literal scanning does not execute arbitrary test generators; the explicit inventories cover the named constructed trees and broker rune-bound inputs.
  With the tests set selected, `run.sh` also builds the base API test binary and executes the three item-corpus generators at N: 1,152 opener cases, 66 tab/container cases and 7,000 PCG cases. These 8,218 runtime inputs keep their `item-corpus:openers`, `item-corpus:tabs` and `item-corpus:random` sources.
- `operations`: the document-edit operation inputs, `{id, source, op: {document, edits}}`: a replacement of the task item `- [ ] a`, selected by its marker, with `- [x] ` alone (`main` refuses it); a replacement of `Body.` in `Intro.\n\nBody.` by `<br>` (`main` refuses it, the engine stores a paragraph); and an insert of `Inserted paragraph` at an anchor in a table cell (`main` puts a paragraph after the table).
  An operation is compared by its outcome, not by a reading of Markdown: `ops/docs_dump_test.go`, copied into a revision's `internal/dispatch/docs`, applies it with that package's own `parseInput` and `applyAlone` and writes its refusal (the error's Go type and the field it names) or the tree it stores and that tree's rendering, as the fields `edit:outcome` and `edit:markdown`.
  In both stages the head's real document service answers the operation inputs, separately from the browser engine's Markdown dump.

Each source drops a repeat of its own text or tree, except the attention matrix, whose original case counts retain duplicate projections.

`fixtures/url-probes.json` contains all 135 original trees and each distinct writing recorded at `747715948069bcbe398a5d0d9a731d4b77d10f36`: probe16 has 89 trees, probe17 has 10, and probe18 has 36.
They come from `dispatch://LINUX-3425/artifact/tester-url-probes-35c10d7e-tar-gz@v1`, whose SHA-256 is `c58555ad51a7015bc1e2b72f683d2b1f9214a5a5f05907893a8a2520e60ad9c7`.
Recorded readings are not expectations.

`attention-corpus.ts` reconstructs all 62,239 rows of `dispatch://LINUX-2768/artifact/attention-matrix-corpus-ec218fbc-tgz@v1`.
Before returning their formula-free projections it checks the exact original JSONL SHA-256, `ec218fbced765802e6abdd0771b480dd4a8dc2d6c510922d7e20cf976ac8958b`.
Its source families retain every occurrence, so the counts reconcile with the matrix's 20,736 cases in each enumerated family and 31 named cases.

`fixtures/projection-read-errors.jsonl` retains 162 unresolved browser-writer → Go-reader refusal rows byte for byte, SHA-256 `e56afbd539ea399762225bf00cd55561e0b88b62b6feeba421750607cb77beee`.
The captured producer compared `463bd9097e96104ed7264ff06a5301c3efcede5d` with `47db61791228a58a99b917bcb3a630bedf5d3ede`; those are provenance, not this run's reference revision.
Each row retains its authored tree, formula-free projection, both browser writings, Go errors and text digests, direction, full revisions, corpus/comparator identity and shard/Job provenance.
The collector adds each projection as `inherited:projection-read-error` and the exact browser bytes as `inherited:projection-read-error-written`.
Literal `$x$` in a projection remains text; the native formula tree is retained only as provenance.
The producer's `equal` field means identical bytes and nonempty Go errors, not a successful read or evidence of a browser refusal.
No row receives an allowance or an intentional-policy classification from that field.
`projection-refusals.ts` reports each row's current writing, its read-back, and every supplied reader's answer on the recorded bytes, with the actual trees and refusals.
Pass the retained rows through the normal stage-2 dump, and provide actual browser dumps separately with `--browser` and `--head-browser`; neither is inferred from Go's answers.

`callers/judge/spec_extract_dump_test.go` calls the broker's actual `specExtract` at both revisions.
At the head, `callers/api/outline_dump_test.go` first calls the server's actual `documentOutline` on the same Markdown, and the broker's own `checkOutline` checks that answer before the extract is cut.
The broker is built without a JavaScript dependency; the outline producer is the separate API test binary, as the server is separate in production.
`fact:spec_extract` compares the exact model-visible output text, without tree normalization or changes to strings that look like minted ids.
The corpus, test strings and explicit bound inputs run through it; `fixtures/spec-extract.jsonl` adds setext and marked-heading cases, an ATX control, a no-heading control and the empty document.
`bash scripts/engine-parity/spec-extract.test.sh --base <N> --head <H>` checks the actual callers and the refusal of a missing or out-of-range outline.

`fixtures/block-cuts.jsonl` adds six typed-block controls, including a block in a quote, a list, indentation changes and an outside footnote.
`callers/api/block_cuts_dump_test.go` compares each revision's real item cut (`itemblocks.Split`, `blockTextContent`) and document cut (`docs.VersionRenderingBlocks`, `visitTypedBlocks`, `registerBlockTree`).
Each cut's final display tree is compared exactly; no id, whitespace, mark or structure normalization is applied. The head's cut is also compared with that block's content in its containing parse under the same display policy. Non-production item inputs compare both body and latest modes; production comments, replies and messages use body, asks use latest, and documents use their document cuts in latest mode. Priority descriptions have no block-cut caller.
The in-place comparison uses the cut's parsed document tree, not the API's omission of a field for empty text; its node and mark comparison remains exact.
Each document cut also retains the exact `model.ArtifactBlock` from `VersionRenderingBlocks`, including its type, token, references, attributes and byte offsets into the retained rendering.
`cut:fields` compares the type, semantic token, references and written attributes independently of the cut's final tree.
Offsets that move with a valid writing of the same block are reported in the evidence, not counted as changed block membership.
`bash scripts/engine-parity/block-cuts.test.sh --base <N> --head <H>` exercises the real callers on all 8,218 item-corpus inputs and the six controls, and rejects malformed input.
The test retains `final-callers.jsonl`, with every item cut that differs from its in-place reading, its public input and both revisions' full caller records.
Its inventory separates unchanged main final answers from candidate final-answer changes; neither category claims exact in-place preservation.
It also sends two different chunks and then the first again through each persistent cut process, checks exact batch/RPC answers and cache release, and checks that the head's repeated chunk avoids the engine's first-call build cost.

## Running it

`run.sh` collects the inputs, builds the Go dump at each revision, runs the dumps in shards side by side and compares them.
Run it in a builds-linux pod, never in an issue pod; the collector prints the size of each set.

```sh
# Stage 1: pmdoc at N against the engine of this checkout, with the negative control.
CGO_ENABLED=1 CC=clang CXX=clang++ bash scripts/engine-parity/run.sh --base <N> --stage 1 --negative-control --out <dir>
# Stage 2: pmdoc at N against pmdoc at H, whose functions call the engine.
CGO_ENABLED=1 CC=clang CXX=clang++ bash scripts/engine-parity/run.sh --base <N> --head <H> --stage 2 --out <dir>
# One set only, or inputs of your own ({id, source, md} or {id, source, tree} lines).
bash scripts/engine-parity/run.sh --base <N> --sets corpus
bash scripts/engine-parity/run.sh --base <N> --inputs <file.jsonl>
```

`--head` is a revision, checked out as a worktree with `bun install`, or a directory holding such a checkout; it defaults to this checkout.
`--counts-only` prints counts alone.
`--engine host|headless` forces one engine; `--shards` sets how many dumps run side by side (`nproc` by default).

The pod needs Go and Bun at the repository's versions, jq, git with the base commit fetched (`git fetch --depth 1 origin <N>`) and `bun install --frozen-lockfile` run.
Both stages need clang (21), libc++ and the head's engine bundle for the real caller dumps.
`ENGINE_PARITY_HEAD_PREBUILD`, where set, runs in the head's archived tree before its build.
With `legion-remote-test.sh` (theorem-labs/agent-infra `legion/remote-test`), at a pushed commit:

```sh
legion-remote-test.sh --ref <commit> --namespace builds-linux --cpus 7 --mem 12Gi --deadline 3300 \
  --sh 'git fetch --depth 1 origin <N> && bun install --frozen-lockfile && bash scripts/engine-parity/run.sh --base <N> --stage 1 --negative-control --out /work/parity'
```

### What it prints

`run.sh` prints the count of inputs, then `compare.ts`'s report:

- the count of each kind, of the equal fields and of the uncompared ones;
- a table of input class, field and the count of each kind and of the uncompared fields (an input class is a source; each language's test files count as one class);
- each class of kinds (b), (c) and (a) with its count and its smallest example, the input's id and text;
- the count of uncompared fields by field and reason.

`--report <file>` (set by `run.sh` in `<out>/report.jsonl`) holds every difference, one line each: id, source, field, kind and class.
The negative control runs the corpus again with the engine's strict read taking soft breaks as `line` in place of `space`, prints its counts and fails the run unless kind (c) counts more than nothing.
A Go api file that does not compile at a revision is left out of that revision's dump and named on standard error (`run.sh: base: leaves out api_….go`), and its fields are uncompared there.

## Production

`run.sh --production --base <N> [--head <rev|dir>] [--stage 1|2] [--scratch <dir>] [--budget <seconds>] [--workers <n>] [--job]` reads Dispatch's stored texts a bounded chunk at a time and prints aggregate counts only.
By default it runs stage 2: each caller's final answer, after that caller's policies, from `pmdoc` at N against `pmdoc` at the head H (by default this checkout), with the base engine's trees for the stored-text classes.
It refuses `--out`, `--inputs` and `--negative-control`.
It needs Dispatch's read-only database login, which only an INFRA pod running as INFRA's pod account takes (theorem-labs/agent-infra `legion/references/reads.md`, "Dispatch's database"), Go, Bun, jq and psql, and Bun's packages for a worktree of N.

It reads every stored text the check names, by class:

| Class | Stored texts |
| --- | --- |
| `production:document-latest` | each document's latest version |
| `production:document-approved` | each version of a document that a review approved |
| `production:comment` | each comment that replies to nothing |
| `production:reply` | each comment that replies to a comment, sits in an ask's thread or answers a comment |
| `production:message` | each message, a reply or a broadcast's copy among them |
| `production:ask` | each ask's question |
| `production:priority-description` | each priority's description |

**Invocations.** Each invocation does the work that fits in `--budget` seconds (170 by default, so one invocation with its checkpoint and cleanup stays inside an issue pod's 3-minute rule), then exits 3: run the same command again, with the same `--scratch` (`$TMPDIR/engine-parity-production` by default).
Without `--job`, a budget above 170 seconds is refused unless `ENGINE_PARITY_DATABASE_URL` names a scratch database; `--job` lifts that cap for a Job whose whole-run limit INFRA approved, which then runs one invocation to the end and keeps the checkpoint for a restart.
The first invocations build the Go dump at N, the Go dump at H and a worktree of N with its packages, a step each while the budget lasts; a build is not split, so a cold build can take longer than one budget.
Then `production.ts` plans and reads.
One coordinator, `production.ts`, reads the chunks one statement at a time through `production.sh`, so the run holds one database connection at a time, and `--workers` pipelines (1 by default) compute them side by side; a count above 1 is for a measured count INFRA approved.
The exit status is 0 when every text is read (the scratch directory is then removed), 3 when work remains, 5 when a text changed or went away since the plan, 2 when the checkpoint cannot be resumed, 1 on a failure.

**The plan.** Before any text is read, the first invocation reads the byte sizes of the ten largest stored document versions (first, so a statement timeout there costs nothing), then the population: each class's keys, content revisions and Markdown bytes, no text, keyset-paged.
It prints the planned texts and bytes of each class and their total, and the chunk limits, and refuses to start where the scratch directory holds less free space than the measured bound: the peak temporary bytes per Markdown byte of a chunk (`ENGINE_PARITY_PEAK_RATIO`) times the largest chunk (the chunk limit and one more text), plus the checkpoint state.
A document version's key names the version, which never changes; a comment's, message's, ask's or priority description's revision is the md5 of its text at the plan, and a priority is keyed by the md5 of its id.

**A chunk.** A chunk is the next population entries of one class, up to `ENGINE_PARITY_CHUNK_BYTES` bytes of Markdown or what the rest of the budget has time for at the measured rate, after the work already in flight.
Its texts are read in pages: each statement looks up a list of keys and returns their texts as JSON only while the answer stays under `ENGINE_PARITY_PAGE_BYTES` (20,000,000 by default), so a page ends after the first text that brings the answer to that bound, and a text over it is a page of its own.
A text whose revision differs from the plan's, or that is gone, is counted as changed or gone and not read.
Before each chunk the run reads the database's CPU (Cloud Monitoring's `cloudsql.googleapis.com/database/cpu/utilization` for `dispatch-60a4923`, or `ENGINE_PARITY_CPU_COMMAND`'s answer where set): at or above 80% it waits, at or above 85%, or where the reading fails, it reads no more and stops resumable once the chunks in flight are committed; a statement timeout does the same.
Only a text whose full SHA-256 and caller context neither a committed chunk nor a chunk in flight computes is written to the chunk's input file; every occurrence still adds its result to its class's counts, and the first occurrence of a text in a class to the distinct-text counts.
Document latest and approved versions share the document context; comments, replies and messages share item body; asks use item latest; priority descriptions have no cut caller.

**Pipelines.** A pipeline is one process of each step, started once and kept across chunks: the Go dump at N, the candidate (the Go dump at H, or at stage 1 the engine dump of the head), the base engine's dump, the two cut callers, the base broker, the head outline caller, the head broker and the comparison.
With `ENGINE_PARITY_CALLER_DATABASE_URL` set, two more processes apply the controlled rebuild and approval-carry scenarios below.
Each answers one request a chunk (`serve.ts`), so no later chunk pays for a process's start or an engine's build.
A controlled row whose database or fixture setup fails ends its request unsuccessfully, without `engine-parity-done`.
The coordinator rejects the chunk before comparing or checkpointing it, so a resume reads that chunk again.
Script-owned files copied only into the parity test binaries replace pmdoc's display-tree and verdict caches after each chunk and the API's footnote-parse cache after each caller chunk.
They add no product API and do not close or replace the engine instances.
The production summary reports the peaks of the released caches in bytes; no previous chunk's text or tree is retained for reuse.
A chunk waits in the queue for an idle pipeline; a new pipeline starts, up to `--workers`, only where the memory limit (`ENGINE_PARITY_MEMORY_BYTES`, by default the container's) holds one more at the largest pipeline memory measured (`ENGINE_PARITY_PIPELINE_BYTES` before one is measured).
The chunks queued and running together are at most twice the pipelines the memory allows, and their measured temporary space (`ENGINE_PARITY_PEAK_RATIO` times their computed bytes, and for the next chunk its limit and the largest text) stays within the free space less the checkpoint's.
A pipeline deletes its chunk's files, the input file first, as soon as the chunk's results are read; the coordinator keeps only the texts' hashes and sizes.

**The commit.** The coordinator alone holds the computed hashes, the results, the counts and the cursor, and commits the chunks in chunk order: a chunk that finishes before an earlier one waits, so the cursor never passes an unfinished chunk.
A chunk commits its results, both counts and the cursor in one rename of the checkpoint, after appending to two logs whose committed lengths the checkpoint holds; a chunk stopped or killed before its commit contributes nothing and is read again, once, after a resume.
The files that hold texts (the database's answers and the inputs), then the dumps, go first on any exit, a signal included; a resume refuses a checkpoint whose population, builds, policies or classifier differ, and takes any worker count.
The last chunk reconciles each class's texts read, changed and gone with its planned texts and bytes.

The checkpoint under `<scratch>/state` holds the population's keys, revisions and sizes, the full SHA-256 of each computed text with its caller context (document, item body, item latest or no cut caller), its result's number and the classes it occurred in, the results (field, kind and closed label lists), the counts, the cursor and the measurements (each class's chunks, bytes, texts and CPU seconds, each step's CPU seconds and start-up CPU seconds, each computed chunk's texts, bytes and CPU seconds, the coordinator's CPU seconds and read seconds, and the peaks); it is never printed and is removed when the run completes.
`ENGINE_PARITY_DATABASE_URL`, where set, names a scratch database to read in place of production, with the same statements; it is how the read is tested (`production.test.sh`).

### What a production run prints

Every name it prints is drawn from the closed vocabulary of `closed.ts`, which cannot quote a text: no text, tree, hash, row key, revision, id, example, project, message or checkpoint content is printed, and a difference whose label would carry anything else is printed as `other`.
A failed statement prints its SQLSTATE alone.

- `production: the ten largest stored document versions, bytes of Markdown, largest first:`, then on a line each the byte size (`octet_length`) of the Markdown of the ten largest versions of any document in `artifact_versions`; a row that is not a number is refused.
- `production: <class>: <n> texts, <bytes> bytes of Markdown planned` for each class, the total, the chunk limits and the free and needed space.
- `production: started pipeline <i>: 10 processes` when a pipeline starts (12 with the controlled callers), and `production: finished chunk <n> on pipeline <i>` when its files are gone.
- `production: chunk <n>: <class>: <t> texts, <d> new to the class, <c> computed, <b> bytes, <s> s, peak memory <m> bytes, temporary files <w> bytes` at each commit, in chunk order.
- At the end, for each class, the texts read, changed and gone against the planned texts and bytes, and its chunks, bytes, computed bytes and texts, pipeline seconds, CPU seconds and CPU seconds per MB computed; then each step's CPU seconds over every chunk and its processes' start-up CPU seconds; the coordinator's CPU seconds and the reads' seconds and bytes; the cost fit, a least-squares fit of each computed chunk's step CPU seconds to a cost a chunk, a cost a text and a cost a megabyte; the most pipelines at once, the most chunks in flight and the largest pipeline memory; and the peak memory and temporary bytes per byte.
  A step's CPU seconds count the work it did, a chunk read again after a stop included; the classes' and the fit's count committed chunks once.
- The count of each kind, and a table of class, field and the count of each kind and of the uncompared fields.
  A field is one caller's answer: `read:<policy>` (a read policy, `read:display_latest` and its siblings being the display trees served), `fact:<source fact>` and `write:<part>`.
- A table of class, field, kind and difference label with its count.
  The labels:

  | Label | What changed |
  | --- | --- |
  | `node paragraph→code_block` | a node's type, both types the editor's schema declares |
  | `content of bullet_list +list_item` | a node of a declared type gained (`+`) or lost (`-`) under another |
  | `mark -strong +emphasis` | declared marks lost (`-`) or gained (`+`) |
  | `mark attribute link` | a declared mark's attributes |
  | `attribute code_block.language` | declared attributes of a declared node type |
  | `refusal none→ErrBlockHTML+ErrSchema` | the refusal's kind before and after: `pmdoc`'s sentinel errors, else the Go error type of a listed package (`*pmdoc.MarkNotAllowedError`), else `panic` or `refusal`, or `none`; never a message |
  | `fact field Headings.Start` | the field of a source fact that changed, from the fact types' own field names |
  | `spelling escape/literal`, `spelling +empty-link` | the kinds of a writing's differing places, for bytes whose read-backs are equal: an escape, a reference or a character as it is, or an empty link `[]()` the writer adds or drops |
  | `rule R3`, `rule R2 U+FFFD`, `rule R7` | the requirement of a kind (b) rule |
  | `refusal ErrRenderTooLarge→none, writing within the document bound`, `display drawn whole as literal text where the base read its blocks alone`, `delimiter run beside U+FEFF a mark at the candidate, text at the base`, `fence with a character reference in its info string, code at the candidate, text at the base` | the four named classes of kind (c), one row a field; a stored text never reaches `write:built_tree`, so the first counts nothing here |
  | `line ending in a paragraph's words, its LF form at the candidate, a CR kept at the base`, and the same for `inline code`, `a code block`, `inline HTML`, `a picture's alt text` and `a link's or picture's title`; `lone CR that main's code reader and measure do not take for a line ending` | the seven line-ending classes of kind (c), one row a field |
  | `text changed`, `value changed`, `tree changed`, `bytes changed, read-backs changed`, `encoding changed, trees equal`, `no display JSON at the base`, `writing refused at the candidate` and the other fixed labels of `closed.ts` | what their words say |
  | `other` | anything else |

- The U+0085 boundary class: the stored texts in which a strong, emphasis or strikethrough range has U+0085 right outside one edge and punctuation or whitespace right inside the same edge (`nel-boundary.ts`).
  It is recognized on each parser's tree at N, `pmdoc`'s (its whole-document read, or its display read where that refuses) and the engine's, never on the Markdown, so a text counts where either parser keeps the range.
  For each class it prints the texts in the class, those where only `pmdoc`'s tree, only the engine's tree or both hold such a range, and for each mark and for isolated and overlapping ranges (another of the three marks sharing a character) the texts and each tree's ranges.
- The hard-break HTML class, `html-after-hard-break-marker-line` (`html-after-break.ts`): the stored texts with an inline HTML node after a hard break of the same paragraph or heading whose value holds a line after its first that, past its spaces and tabs, opens with a list or block marker (a bullet or ordered list item, a block quote, an ATX heading, a code fence, a thematic break, a setext underline or a directive fence).
  Goldmark, `pmdoc`'s reader at N, reads such a value with the later line's indentation removed; the engine removes at most three columns, keeping the rest in the value, and with fewer than four the marker opens a block.
  It is recognized on the same two trees as the U+0085 class.
  For each class it prints the texts in the class, those where only `pmdoc`'s tree, only the engine's tree or both hold such a value, the texts the two trees read differently (a value in the class in one tree is no HTML value of the other), and of those the texts that would read the same with each later line's indentation removed on both sides.
- The raw-HTML value class, `html-value-block-line` (`html-after-break.ts`): the stored texts with an inline HTML value, with or without a hard break before it, whose later line opens a list or block marker after zero to three columns of indentation.
  Tabs advance to the next multiple of four columns; a later line starting with a tab or four spaces is a control outside the class.
  For each class it prints the same presence, changed-value and indentation-only counts as the hard-break class, in a separate table.
- The two autolink paragraph-end classes (`autolink-ends.ts`), the two paragraph ends after an autolink that no writer and reader pair at `main` keeps, each recognized on the same two trees, which name the autolink's address, and then on the Markdown for that address at a line's end:
  - `autolink-hard-break-paragraph-end`: a paragraph whose last inline is a hard break written after an autolink, `<…>\` or a bare address then `\` at the paragraph's end. The tree holds the autolink and then a backslash as text, or a bare address that took the backslash in; the Markdown line that ends with the address and the backslash tells it from an escaped backslash (`<…>\\`), whose tree is the same.
  - `quote-autolink-marker-line-end`: a quote paragraph that ends after an autolink, then a line that holds only the quote marker, which leaves no trace in the tree.

  For each class it prints the texts in the class, and those where only `pmdoc`'s tree, only the engine's tree or both hold it.
- Under `distinct texts:`, the same tables again over each class's distinct texts: a text that occurs twice in a class counts once there.
- `html-tag-alone-paragraph`, a case of "a paragraph read as HTML or as text" (`html-paragraph.ts`): the texts in which either tree holds a paragraph whose one inline is one inline-HTML tag alone on its line, such as a replacement by `<br>`, split by how the parsers read it: `pmdoc` refuses the whole-document read as block HTML where the engine reads the tag, both read it as HTML, one reads it as HTML and the other as text, or another reading.
  Like the other stored-text classes, a stage-1 run counts it too, on the candidate's trees.
  For each text that holds a standalone `<br>` paragraph in either tree, the run also counts the document-edit consequence of the named replacement of `Body.` in `Intro.\n\nBody.\n` by `<br>`, using `fixtures/html-replacement.jsonl` through each revision's real `parseInput` and `applyAlone`.
  It prints `refusal-to-stored-paragraph`, `stored-paragraph-to-refusal`, `both-refuse`, `both-store`, `other` or `uncompared`. Both stages use the real document service at H for this caller comparison.
- `table-last-row-next-line`, a case of "a paragraph read as code, a table, a list, a quote or a heading" (`table-row-line.ts`): the texts with a line right after a table's last row that would open indented code (four columns or a tab), an ordered list item not numbered 1 or an empty list item, such as `    | A11 | new |` after `| A10 | old |`.
  The line is found on the Markdown (a top-level table outside fenced code, its body up to a blank line), and each parser's tree says where it went: a table under the same header with more body rows took it as a row, as goldmark does at N; one with exactly the rows before it and then a code block or a list read it as another block, as the editor's parser does.
  For each class it prints the texts in the class and, for the first such line of each, those where `pmdoc` reads a row and the engine a block, the other way, both a row, both a block, or another reading.
- The main-refusal classes (`main-refusals.ts`): texts `main` refuses and the engine reads otherwise, each recognized by `main`'s own refusal words, so a class is exactly what `main`'s reader finds, and a text `main` refuses first for another reason is outside it.
  The classes: `empty-item-blank-line-in-item` (an empty list item followed by a blank line inside another list item, `- t\n\n  -\n\n  para\n`); `indented-code-after-list`, `indented-code-after-quote`, `lazy-line-after-table`, `lazy-line-in-typed-block` and `lone-dash-under-table` (group A of `pmdoc`'s refusals); `malformed-directive` (a typed opening `main`'s directive grammar refuses, groups B, C and D); `leaf-or-text-directive` (group D's leaf and text directives); `fence-info-decodes` (`main`'s cross-parser guard on a fenced code block whose first info word changes under Markdown decoding, such as the browser's `~~~~&#x20;` writing of a struck space).
  `fence-info-decodes` counts the refusal and each caller's answer; it accepts no writing and changes no caller policy.
  It prints each input class's texts per class (zero included) and, per read or fact, how many of them got each pair of answers: at `main` `refuses with the class's words`, `refuses otherwise`, `falls back block by block` (a display read or fact where `main`'s whole-document read refused with the class's words, so `main`'s display read the blocks one at a time) or `answers`; at the head `answers`, `opens a typed block`, `answers as literal directive text`, `refuses with the class's words`, `refuses with an undeclared attribute`, `refuses with the nesting bound` or `refuses otherwise`; `no answer` where a side has none.
  Groups B, C and D share `main`'s words, and the head's answer tells them apart.
  It needs no base engine's trees, so every run counts it, stage 1 and stage 2 alike.
- The mixed build (`mixed-inputs.ts`, a step of its own): where the head reads a text and stores it as other bytes it reads back, `main`'s own dump reads those bytes, as a `main` server does after the head stored them.
  It prints each input class's texts the head stores otherwise and, per main-refusal class, the texts whose stored bytes a `main` read (not a display read) refuses with the class's words, split into those whose original text `main` read and those it refused too; for example `x[^n]\n\n* [^n]: | a |\n      | - |\n      | b |\n  tail\n`, which the head stores as bytes `main` refuses as a lazy line after a table.
- `rendering-over-1mib` (`rendering-limit.ts`): the texts of at most 1,048,576 bytes that the head renders (writes their parse tree, as the store renders a version), with how many renderings are over the store's 1 MiB bound at `main`, at the head, at the head alone, and at the head where `main` refused the text and so rendered nothing (for one, the engine pads table cells, and `main` refuses a text past its element budget).
- `data-proof-literal` and `data-dispatch-literal` (`data-proof.ts`) are separate classes: literal authored, flagged, approved, comment or suggestion `data-proof` tags, and literal `data-dispatch="ask"` tags.
  They are recognized independently on inline HTML opening tags and the corresponding editor marks, using the base browser's trees in a stage-2 production run.
  Each class prints its texts by reading (`main` HTML and the engine the mark, both the mark, both HTML, other), tag kind, whether `main`'s tree holds an unclosed span (an opening tag with no `</span>` after it among its siblings, such as an opening tag alone on its line before another block, which the engine reads as a mark over that block or drops) or a closed one, and whether the head's writing retains a tag of that family.
  Each caller field's outcome is counted separately: the display and written reads, writer Markdown and offsets, and read-back.
  A separate `controlled-scenario caller outcomes` table applies the same fixed legacy-version rebuild and approved-version upload to each occurrence's text; these are not that occurrence's production history, and do not enter the ordinary caller totals.
  Its fields are `controlled:rebuild_tree`, `controlled:rebuild_markdown` and `controlled:approval_carry`, compared between the two builds with the same outcome kinds.
  Without a controlled-caller database, each field prints the closed label `not run` for every input class, including classes with no literal tags.
  Unknown `data-dispatch` kinds have a separate defect count, not an accepted reading class.
- `feff-before-underscore` (`feff-underscore.ts`): the texts whose Markdown holds U+FEFF right before an underscore run, such as `\ufeff_under_ Quokka words`, split by how the two trees read the run: `main` as text with its underscores and the engine as emphasis, both as emphasis, both as text, or another reading.
  For the texts in it, each caller field's outcome is counted, among them the display reads and the search snippet of each such line (`fact:feff_snippet_hits`, `api/feff_snippet_test.go`, `SearchSnippet` in latest display with the first word after the U+FEFF as the hit).
- `closing-tag-list-item` (`closing-tag-item.ts`): the texts with a list item whose first line is a complete closing HTML tag followed by another block, such as `* </pre>\n  * Bravo\n`, split by how the two trees read it: `main` keeps the following block and the engine reads the tag and the later lines as one HTML block (CommonMark's type-7 HTML block, which runs to a blank line or the item's end), both keep the block, both absorb, or another reading.
  For the texts in it, each caller field's outcome is counted: every read's tree or refusal, the source facts, the writer's offsets and `display_exact`.
- `html-unquoted-slash` (`html-slash.ts`): the texts whose native HTML source ranges at the head hold an opening tag with a later slash in an unquoted attribute value, such as `<img src=img/a.png>` or `<kbd a=//b>`.
  Quoted values, first-character-only slashes, fenced code, code spans and escaped literal tags are not counted.
  It prints text counts by position (mid-line, first line, block-path line) and each field's outcome per position; at stage 2 these are the server callers' answers at the base and the head.
  Type-6 tags behind only `[]()` guards, and type-6 tags at a line's start, are also counted apart. A write that drops a guard can put the tag where its read-back opens block HTML; `read:written` records `ParseWritten` (and thus `ParseForWrite`) for upload and agent-write callers.
  The source places are the parser's own (`html_ranges`, `api/html_ranges_test.go`, and the engine's syntax tree at stage 1), not a Markdown scanner's, and never appear in the counts-only output.
  The native ranges are a classifier fact, not a caller answer, so their absence at a base with no engine is not a difference.
- `code-block-after-html-block` (`snippet-fence.ts`): the texts where a code block the head's code reader reads (`text.CodeRanges`, which reads the editor parser's tree at H) holds a byte other than whitespace that no code block of `main`'s scanner covers, such as code after a fence that opens below a closed HTML comment block (where `main`'s scanner pairs the fences otherwise and covers only the fence lines); it compares the two revisions' `code_ranges` facts, so a stage-2 run (the production read's) counts it.
  For the search cut inside such a block it also compares `SearchSnippet` (latest display) at both revisions: the fact `snippet_fence_hits` (`api/snippet_fence_test.go`) picks, from the bytes alone, up to three headlines (the first non-blank line after each fence-marker line that follows a line opening with `<`, its first word as the hit), so both revisions answer the same hits.
  It prints per class the texts both revisions answered the facts for, those in the class, those of them after a line opening with `<`, their hits, the hits whose answers differ by code-block framing alone (with the fence lines dropped, one answer holds the other) and those that differ otherwise, and the hits and differing hits of texts outside the class.
- `typed-block-content-cut`: per source class, the number of texts and typed cuts examined, cuts whose bytes alone changed, changed final trees, changed refusals, changed block membership, changed typed-block fields or semantic tokens, and head cuts that differ from their in-place content.
  Bytes alone and in-place diagnostics are not kind (c); each changed B/H caller outcome, final tree or typed-block field is.
  The `cut:outcome`, `cut:text_tree` and `cut:fields` labels are fixed phrases, never text, tokens or ids.
- `trailing whitespace-only code lines`: a separate diagnostic subset of the in-place differences, where the only change is whitespace-only lines at the end of code. The original cut, the head cut and the in-place trees remain in the non-production difference artifact. In-place differences do not by themselves enter the main/head kind counts: unchanged main losses need no new permission, but do not establish exact in-place preservation. Actual caller changes remain counted separately; production prints the diagnostic text and cut counts under each source class.

The line-ending census, `carriage-return-line-ending` (`crlf-positions.ts`), counts by position the texts in which a read of `pmdoc` at the base keeps a CR that the candidate's read of the same policy reads as its LF form, wherever it stands and whatever else differs, and the texts in which the base engine's tree keeps one that the candidate's tree reads so, where the run gives the base engine's trees, as the production read does.
For each class of texts it prints each position, zero included, with its texts in `pmdoc`'s reading alone, in the base engine's tree alone and in both, then each field's outcome for those texts by position.
For the seventh class it prints, for each class of texts and each of the two facts, zero included, the texts with a lone CR whose LF form both sides answered and those of them in the class.

`bun test scripts/engine-parity/closed-vocabulary.test.ts` holds the vocabulary to this: a label any part of which a text could supply is `other`, a refusal is named by its kind and never its message, a counts-only report of fixture texts prints none of their words or ids, the U+0085 boundary class counts a text whose range only one parser keeps, the hard-break HTML class counts the named row's HTML with its `- y` line and not the same HTML with no marker on that line, each autolink class counts its spellings as this checkout's engine reads them and not its controls (a hard break inside a paragraph, an escaped backslash, a link written `[…](…)`, a heading, code, and the quote with no marker-only line), and the table-row line class counts each of its shapes after a table's last row as this checkout's engine reads them, against goldmark's extra row, and not a plain row, a line after a blank line, an item numbered 1 or a table in fenced code.

`production.test.sh` holds the production read to its design against a seeded scratch database (`ENGINE_PARITY_DATABASE_URL`, and `ADMIN_DATABASE_URL` for its one edit): the chunked run prints the whole run's totals; a text over the page bound is a page of its own, a page ends inside a class, and no page of more than one text passes the bound by more than its largest text; the run holds one connection at a time; a repeated text is computed once and counted at each occurrence; one pipeline's processes, started once, answer every chunk; the space refusal comes before any text is read; a stopped run resumes and a killed chunk is read again, both to the whole run's totals; a resume refuses another build, policy, classifier or population; SIGTERM then SIGKILL leaves no file that holds a text; the run reads nothing at 85% CPU and pauses at 80%; at most 30 invocations of a 60-second budget finish the run, each printing its committed chunk on standard error; three workers give the whole run's totals with one connection, commit in chunk order when a later chunk finishes first (chunk 1 held back 20 s by `ENGINE_PARITY_CHUNK_DELAY`), and delete each finished chunk's files while another chunk's are on disk (`ENGINE_PARITY_FILES_LOG`); chunks finished but lost to a kill at an earlier chunk's commit are read again and counted once; a memory limit that holds one pipeline runs one, and space for one chunk keeps one chunk's files on disk at a time (`ENGINE_PARITY_SPACE_BYTES`), both to the whole run's totals; a text edited after the plan is counted as changed and no complete run is claimed; and no output line names a text, key or hash.

`sizes.test.sh` holds the sizes read to its design against the same database: the whole read prints the table one statement per class over the whole database gives (written from `production.ts`'s population statements, so the sizes read's statements hold to the production read's rows) and removes its scratch directory; pages of one block, 3 rows and 2,000 bytes give the same table, so distinct texts are counted across pages, each page within its bounds and a larger text a page alone, through one connection at a time; many invocations of 4 statements give the same table, and no state holds a row's id; the read reads nothing at 85% CPU and pauses at 80%; a statement past the statement timeout stops it resumable and a resume finishes it; a resume refuses another script's state; `--explain` prints each class's plan, and a one-block window of the comments is a TID range scan; and no output line names a text, key or hash.

## Controlled rebuild and approval carry

`ops/controlled_docs_test.go`, copied into each revision's own `internal/dispatch/docs` test binary, calls that revision's real `RebuildDocument` and `CarryUploadedApproval`.
It does not reproduce either function's logic.
Every selected input gets a new database through that revision's `storetest.Open`; the row's database is dropped after the row.
Only literal-tag inputs need these databases; non-tag inputs retain their place in the dump.

The fixed fixture has an open issue, a document whose version 1 holds the exact input text with no renderer stamp, and no ask rows or approval request.
The rebuild starts with a deliberately unloadable CRDT history, calls `RebuildDocument` from the stored version (no supplied replacement), commits, and reads the resulting persisted CRDT's tree and rendering.
The carry approves version 1 as the fixture user, parses the same text through `parseInput`, renders it with `renderTreeWithOffsets`, queues version 2, and calls `CarryUploadedApproval` with no cached read-back.
The test form gate `formKept` finds no form break, so this scenario measures the carry rules alone.
Its final answer records whether version 2 received a review, its state, kind and carried-from version.
Each path retains its real refusal or panic as an outcome instead of treating it as equality or silently omitting it.
A failed database or fixture setup is a failed dump request, not a caller refusal or a `not run` result.
Minted block ids are normalized as in the ordinary dumps; source-held ids remain compared.
Neither scenario reconstructs a production document's history, form-gate decision, ask state or reviewer context, and neither proves completeness for those histories.

Set `ENGINE_PARITY_CALLER_DATABASE_URL` only to a test server owned by this run alone: a Job sidecar or an equivalent disposable server whose lifetime ends with the run.
The venue must remove that server when a run is killed, because a killed process cannot drop its row's cloned database.
The script does not choose or provision that venue; the production read's reviewer approves it.
Without the setting, the controlled fields are `not run` and the production read and ordinary comparison counts are unchanged.
The guard parses both targets with libpq, without connecting, and refuses the setting when its host and database match the read target, regardless of credentials.
It refuses an ambiguous target it cannot check and prints no connection value.
The docs binaries receive only the explicit test-server DSN as their test connection; no production connection is passed to a caller.
The production statements remain read-only, with one production connection at a time.
Build and policy identities include the controlled binaries, fixture policy and whether those callers ran, so a resume cannot mix their answers.

`fixtures/doc-callers.jsonl` has one constructed row for each of the five Proof kinds and the Dispatch ask kind, and joins the inventories set.
A stage-2 fixture run also reads the base browser's trees, as production does, to recognize both tag classes.
In a remote runner Job, use its own PostgreSQL sidecar:

```sh
export ENGINE_PARITY_CALLER_DATABASE_URL="$DISPATCH_TEST_DATABASE_URL"
bash scripts/engine-parity/doc-callers.test.sh --base <N> --head <H> --out <dir>
bun scripts/engine-parity/doc-callers-control.ts
bun test --timeout 47000 --preload @legion/test-fixtures/row-deadline scripts/engine-parity
```

The fixture check runs `run.sh` without `--production`, prints both builds' fixture answers and refuses malformed input.
It also runs `controlled-requests.test.sh`: a literal-tag serve request fails without acknowledgment against an unavailable disposable database and answers against the working one.
The same harness gives the coordinator one constructed text in a separate disposable database: a failed controlled worker leaves the chunk's cursor, hashes and results uncommitted, and a resume with the working caller database completes it.
It also checks that enabling controlled callers refuses a checkpoint written without them before starting any step.
The controls independently replace each of the three comparisons with a self-comparison in a temporary copy and require the regression test to fail.


## The sizes read

`run.sh --sizes [--scratch <dir>] [--budget <seconds>] [--job]` reads, for each class of the production read, its texts and their bytes and its distinct texts and their bytes, and prints those counts alone (`sizes.ts`).
It sizes the production read from distinct texts per class, which a cost estimate needs in place of one from total bytes, and runs before the production read, with the same login, bounds and venue.
It needs Bun and psql and the read-only login, and runs as the production read does: each invocation under `timeout(1)` within `--budget` seconds (170 by default, more only with `--job`), one at a time on a scratch directory, exiting 3 where work remains and 0 when the table is printed (its state is then removed).

**What it reads.** The classes have the production read's rows: each document's latest version, each approved version of a document, each comment, reply, message, ask and priority description.
Each class is read in its table's physical order, one read-only statement a page through `production.sh`, so the read holds one connection at a time and sends no setting: the login's statement timeout stays in force, and a statement past it stops the read resumable (smaller `ENGINE_PARITY_SIZES_BYTES` or `ENGINE_PARITY_SIZES_BLOCKS` give smaller pages on the resume).
Before each statement it waits while the database reads at or above 80% CPU and stops at 85%, as the production read does.
A class's first statement reads its table's size in blocks (`pg_relation_size`); then each page scans one window of at most `ENGINE_PARITY_SIZES_BLOCKS` heap blocks (4,096, 32 MiB) from the position after the last row read, by `ctid` (a TID range scan, which needs no index and sorts only the window's rows).
It takes at most `ENGINE_PARITY_SIZES_ROWS` of the window's rows (10,000), sums their stored lengths (`octet_length`, which reads a stored value's length without decompressing it) and hashes with `md5` only the rows before the running sum passes `ENGINE_PARITY_SIZES_BYTES` (128,000,000), and one more text; a row past that comes back with no hash and starts the next page, and a page that ends its window moves to the next window.
So each statement's work is bounded by the window, the rows and the bytes, each heap block is read once a class, and no statement reads a class's population again.
A page ordered by a row's id would leave that to the planner: on the scratch database's small tables it chose a scan and sort of the whole table over the primary key's index, and nothing rules that choice out at production's sizes.
The tables: `artifacts` for a document's latest version (each artifact's by the unique index on `artifact_versions (artifact_id, number)`) and its approved versions (by `artifact_reviews_by_artifact`, then that index), `comments` for comments and replies (read once for each), `messages`, `asks` and `priority_nodes`.
The state holds a position (a block, an offset, and for an approved version the version's number), never a row's id or a priority's name.
A row moved or added while its class is read can be missed or counted twice, and a row added past the table's size at the class's start is not read: the figure sizes the read, and the production read takes its own population and content revisions.

**Distinct texts.** The MD5 of each page's texts joins its class's set, held across pages and invocations under `<scratch>/state` (each distinct MD5 with its bytes, never printed, removed at the end), so a text is distinct once in its class however the pages fall; the union of the classes' sets gives the distinct texts across classes.
MD5 here is a sizing statistic only: the comparison keys its texts by full SHA-256 and caller context within one build, policy and classifier, and still processes and counts every occurrence of its classes.
Two texts with one MD5 and different bytes would count once; at about a million texts the chance of that is below 10^-24.

**What it prints.** On standard error, each class's texts, bytes, distinct texts, distinct bytes and pages as it ends, and the statements, seconds and largest page hashed; on standard output, the table:

```text
sizes: production's stored texts by class; distinct by the MD5 of each text, a sizing statistic
class	texts	bytes	distinct texts	distinct bytes
document-latest	…
…
all classes, distinct within each class	…
all classes, distinct across classes	…
```

`--explain` prints each class's first page's plan (`EXPLAIN`, which runs nothing) for review in place of the table; with the login in an INFRA pod, it shows production's own plans.

## The unquoted-slash callers

`bash scripts/engine-parity/slash-callers.sh --base <N> --head <H> --out <dir>` compares each caller's answer at N with the same caller's answer at H, not the engine with pmdoc.
Run it in CI or builds-linux: it builds both revisions and runs their own packages and page modules, and reads no stored text.
The inputs are every reader row of `fixtures/html-unquoted-slash-reader-rows.json` and every tree of the shared set file `packages/proof-editor/tests/fixtures/html-unquoted-slash-trees.json` (`htmlNodeTrees` and `literalTextTrees`), with its seed Markdown, read by `slash-inputs.ts` as the file stands at the head: nothing copies it or fixes its count, and `slash-rows.ts` fails where one of its inputs has no row.
`--inputs <file>` takes inputs of your own in place of the slash inputs, as the line-ending classes' examples are run, and `slash-rows.ts --own-inputs` then requires no slash row.
Each tree stays a tree; its Markdown is another input, never a replacement for it.

The server answers are run.sh's stage-2 dumps: pmdoc at N beside pmdoc at H, each read, source fact, write and read-back.
The browser answers come from each revision's own page modules under its DOM test preloads: the loaded engine's direct parse (soft breaks as spaces and as lines), `storedReading` for a text with no server tree, and `setMarkdown` in a read-only and in an editable editor (`VersionView`, `PriorityDescription`).
`rows.jsonl` holds each input with both final answers of every caller and the head's position classes; `slash-rows.ts` compares canonical trees without block ids and prints each differing field with its rows.
`server-report.txt`, the dumps and the browser logs stay beside it.
For the `[]()`-guarded type-6 rows, `read:written` is `ParseWritten(markdown, nil)` at each revision: the parse and read-back that `ParseForWrite` makes.

Run N against the unpatched head, N against the patched head, and the unpatched head against the patched head, each at a recorded commit, to separate the correction from the rest of the change.

## Files

- `collect-inputs.ts`, `literals.ts`, `probe-trees.ts`: the input sets.
- `dump_test.go` and `api/*_test.go`: the Go dump, built with the tag `engineparity` inside a copy of a revision's `packages/envoy`; each api file registers one part of `pmdoc`'s API, so a revision that lacks it leaves that file out.
- `engine.ts`: the one module the engine is reached through, and the display read policies; `engine-dump.ts`: the engine's dump; `display-policies.test.sh`: the display policies' test.
- `canonical.ts`: the canonical tree and the shape of a difference; `compare.ts`: the kinds and the report; `counts.ts`: the counts and their tables; `jsonl.ts`: the line reader and writer.
- `closed.ts`: the closed vocabulary of a counts-only report; `nel-boundary.ts`: the U+0085 boundary class; `html-after-break.ts`: the hard-break HTML class; `autolink-ends.ts`: the two autolink paragraph-end classes; `closed-vocabulary.test.ts`: their test.
- `url-end-inputs.ts`: the web-address trees, `main`'s spellings of them and the omit-break candidate spellings.
- `run.sh`: the driver, with `lib.sh`, its steps; `production.ts`: the production read's coordinator, plan, pipelines and checkpoint; `serve.ts`: the protocol of its long-lived steps; `database.ts`: its one connection and CPU gate; `production.sh`: its one read-only statement; `production.test.sh`: its test.
- `sizes.ts`: the sizes read; `sizes.test.sh`: its test.
- `ops/docs_dump_test.go`: the document-edit operation dump, built in a copy of a revision's `internal/dispatch/docs`.
- `html-paragraph.ts`: the tag-alone paragraph class; `table-row-line.ts`: the table-row line class; `main-refusals.ts`: the main-refusal classes and the mixed-build count; `mixed-inputs.ts`: the mixed build's inputs; `data-proof.ts`: the `data-proof` and `data-dispatch` tag classes; `closing-tag-item.ts`: the closing-tag list item class; `snippet-fence.ts`: the snippet-fence class; `rendering-limit.ts`: the 1 MiB rendering class.
- `fixtures/projection-read-errors.jsonl`: the inherited browser-writer → Go-reader refusal rows; `projection-refusals.ts`: their per-row writer, read-back and reader answers.
- `html-slash.ts`, `html-slash.test.ts`: the unquoted-slash class and its counts; `api/html_ranges_test.go`: its native source ranges; `slash-inputs.ts`: its constructed inputs (the shared set file and `fixtures/html-unquoted-slash-reader-rows.json`); `slash-callers.sh`, `slash-rows.ts`, `callers/web/browser-callers.ts`: each revision's final caller answers on those inputs.
- `api/built_tree_test.go`: the write of a built tree; `api/display_blocks_alone_test.go`: the class fact of a display read a block at a time; `api/fence_info_snippet_test.go`: the snippets beside a fence whose info string holds a character reference; `api/lone_cr_lf_form_test.go`: the class fact of the lone-CR class; `crlf-positions.ts`: the seven line-ending classes and their census; `named-classes.test.ts`: the named classes of kind (c), the line-ending census, and their controls.
