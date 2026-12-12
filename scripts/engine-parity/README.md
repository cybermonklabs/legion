# Engine parity

Before Dispatch's server moves its Markdown reading and writing from `pmdoc` (Go, on goldmark) to the editor's engine, this tool runs both on the same inputs and sorts every difference by kind.

- Stage 1 runs `pmdoc` at a base revision N beside the editor's engine at a head H, before the server switches.
- Stage 2 runs `pmdoc`'s own exported functions at N beside the same functions at H, where they call the engine through the server's adapter: the same Go dump at both revisions, so every caller's answer is compared.

## What it compares

Each input is a Markdown text or a ProseMirror document (a tree the editor holds).

For a text, the run compares:

- each read policy's tree, or its refusal: `parse` (`Parse`), `parse_rendering` (`ParseRendering`), `written` and `written_replacement` (`ParseWritten` and `ParseWrittenAsReplacement`, with their read-back check), `fragment` and `fragment_open` (`ParseFragment` after and at a document's start), `fragment_into_ask` and `fragment_into_decision` (`ParseFragmentInto`), `inline` (`ParseInline`) and `display_latest`, `display_version` and `display_body` (`ReadForDisplay` in each mode);
- the source facts each caller uses: `source_starts` (`ParseWithSourceStarts`), `outline` (`RenderingOutline`), `version_source` (`VersionSource`), `question_blocks`, `decision_card`, `tasks` (`CountTasksMarkdown`), `leading_block_marker`, `leading_task_checkbox`, `measure` (`MeasureDocument`), `display_json_<mode>` (`DisplayJSON`), `written_rendering`, and the reference index's and excerpts' `code_ranges` (`text.CodeRanges`), `mentions` (`mentions.Mentions`) and `head_refs` (`mentions.HeadRefs` at 24, 80 and 280 characters);
- the writing of the tree `parse` reads, where both sides read the text as one tree: the Markdown bytes (`Render`), each identified block's offsets and written attributes (`RenderWithBlockOffsets`), the layout (`RenderWithLayout`) and the tree the bytes read back as.

For a tree, it compares the writing alone: the bytes, the offsets, the layout and the read-back.

A refusal is compared by its sentinel errors (`errors.Is` on each exported `Err…` of the revision) at stage 2, and as a refusal against a reading at stage 1, where the engine has no sentinels.
Trees are compared in one canonical form (`canonical.ts`): every attribute the editor's schema declares filled from its default, marks sorted, adjacent text under equal marks joined, and every block id that the text a tree was read from does not hold dropped, since no two readers mint ids alike.
A read-back is held to the tree written with ids and the strong and emphasis `marker` aside, as `pmdoc`'s own check holds it.

At stage 1, each `pmdoc` entry point is answered by the engine read its caller moves to (`POLICIES` in `engine-dump.ts`):

| pmdoc | engine |
| --- | --- |
| `Parse`, `ParseRendering`, `ParseFragment` at a document's start | strict read, soft breaks `space`, raw HTML refused |
| `ParseWritten`, `ParseWrittenAsReplacement` | strict read, then the write and its read-back, refused where the read-back is another tree |
| `ReadForDisplay` `DisplayVersion` | strict read |
| `ReadForDisplay` `DisplayLatest` | read-only read |
| `ReadForDisplay` `DisplayBody` | read-only read, raw HTML as text |
| `Render` and its variants | write, after stripping the marks `Render` does not write (Proof and Dispatch anchors) |

A read or a fact the engine does not give is counted as uncompared, with its reason, never as equal.
Until the server's engine host (`packages/proof-editor/src/engine-host.ts`) is in the head, the engine is the headless entry point (`createHeadlessProof`), which gives no source facts, block offsets or layouts, reads no fragment without front matter and has no inline-only or typed-block-children read.
`engine.ts` is the one module the run reaches the engine through: it takes the host where the head has it, with its block offsets and source starts, and the headless entry point otherwise.

## The kinds

Each field of each input is equal, uncompared, or a difference of one kind:

- **(a)** the spelling difference: the Markdown differs only where the engine (or the head) writes a backslash escape and the base a character reference of the same character, and both read back as the same tree.
- **(b)** a change that a requirement of the spec makes.
  Only a named rule of `compare.ts` makes a difference of kind (b), and each names one requirement:
  - R7: a later line `</ tag` after a hard break is text, where the base refuses it or reads it otherwise;
  - R1, R2, R3, R4, R5 (the writer): the candidate's writing reads back as the tree and the base's does not, named by the tree's shape (R4 leading spaces, R3 U+0009, U+00A0, U+3000 or U+FEFF at a mark's edge, R1 punctuation or an astral symbol beside a letter, R5 touching or nested marks or a mark over a delimiter alone, R2 a `_` mark inside a word or a strikethrough beside punctuation);
  - R2: the base's read-back holds U+FFFD where the tree holds none and the candidate keeps the text;
  - R2: the candidate's read-back is the tree less only the strong, emphasis or strikethrough ranges whose delimiter run stands right beside U+000B or U+0085, with all text kept;
  - the write's read-back check (`written`, `written_replacement`): the base refuses a text because its writing misreads it, and the candidate's writing reads back under one of the writer rules.
- **(c)** every other difference, in text, marks, attributes, node structure, ids, source facts, refusals or bytes, in a class named by its field and the shape of the difference: the first place two trees differ (`node paragraph≠code_block`, `marks -strong`, `attrs list_item.spread`, `text`), which side refuses, or for bytes whose read-backs are equal the kinds of their differing places (`spelling, read-backs equal: literal/reference` is the engine writing a character where the base writes its reference).

A byte difference that is not of kind (a) is counted apart, as **pending spelling** (`spelling under the pending kind (a) rule: <shape>`), only where all of these hold, until the rule that would make it kind (a) is approved:

- both writings read back as the same tree: text, marks and their markers, attributes, node structure and ids;
- neither writing, nor its read-back, is refused;
- each block the base's writing identifies is identified, in the same order and with its type, in the candidate's block offsets (a writing that identifies no block meets this; one whose engine gives no offsets does not);
- writing the candidate's read-back again gives the candidate's bytes.

Any other byte difference stays kind (c).
The report prints the pending count beside the three kinds, a column of its own in the table, and each pending class with its count and smallest example.

## The inputs

`collect-inputs.ts` writes the input sets, each line naming its source:

- `corpus`: `pmdoc/testdata/corpus`, `corpus-display` and `corpus-errors`;
- `splices`: each case of `pmdoc/testdata/splices.json`, its Markdown, replacement and engine tree;
- `inventories`: the trees of `packages/proof-editor/tests/fixtures/inline-unicode-boundaries.json` (with each fixture's seed Markdown), `inline-writer-trees.json` and `inline-touching-edges.json`, the touching-marks probe's generated trees (`packages/proof-editor/scripts/touching-marks-probe/gen-trees.ts`), and the review's link, two-mark and first-set trees, which `probe-trees.ts` rebuilds;
- `generated`: the documents of `pmdoc/gen`'s six corpus generators (the exhaustive one over `~ \ * _ a` and a space, up to `--exhaustive-length`, 6 by default);
- `tests`: every string literal of every test file that `test-sources.txt` names, and every string and tree of the JSON tables there, each read as a Markdown text with the base's answer as its reference (`literals.ts`).
  Add each test file the switch deletes or rewrites to `test-sources.txt`; `sources.tsv` beside the sets holds each file's count of inputs.

Each source drops a repeat of its own text or tree, so a generator's two equal trees count once.

## Running it

`run.sh` collects the inputs, builds the Go dump at each revision, runs the dumps in shards side by side and compares them.
Run it in a builds-linux pod, never in an issue pod: the full set is about 200,000 inputs.

```sh
# Stage 1: pmdoc at N against the engine of this checkout, with the negative control.
bash scripts/engine-parity/run.sh --base <N> --stage 1 --negative-control --out <dir>
# Stage 2: pmdoc at N against pmdoc at H, whose functions call the engine.
CGO_ENABLED=1 CC=clang CXX=clang++ bash scripts/engine-parity/run.sh --base <N> --head <H> --stage 2 --out <dir>
# One set only, or inputs of your own ({id, source, md} or {id, source, tree} lines).
bash scripts/engine-parity/run.sh --base <N> --sets corpus
bash scripts/engine-parity/run.sh --base <N> --inputs <file.jsonl>
```

`--head` is a revision, checked out as a worktree with `bun install`, or a directory holding such a checkout; it defaults to this checkout.
`--counts-only` prints counts alone.
`--engine host|headless` forces one engine; `--shards` sets how many dumps run side by side (`nproc` by default).

The pod needs Go and Bun at the repository's versions, jq, git with the base commit fetched (`git fetch --depth 1 origin <N>`) and `bun install --frozen-lockfile` run; stage 2 also needs clang (21) and libc++ for the head's cgo build, and `ENGINE_PARITY_HEAD_PREBUILD`, where set, is a command run in the head's tree before its build, such as the step that makes the engine's bundle.
With `legion-remote-test.sh` (theorem-labs/agent-infra `legion/remote-test`), at a pushed commit:

```sh
legion-remote-test.sh --ref <commit> --namespace builds-linux --cpus 7 --mem 12Gi --deadline 5400 \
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

`run.sh --production --base <N> [--head <rev|dir>] [--stage 1|2]` reads Dispatch's stored texts and prints aggregate counts only.
By default it runs stage 2: each caller's final answer, after that caller's policies, from `pmdoc` at N against `pmdoc` at the head H (by default this checkout), the display trees N serves included.
It refuses `--out`, `--inputs` and `--negative-control`, so no text is written outside its own temporary directory and nothing but the stored texts is compared.
It needs Dispatch's read-only database login, which only an INFRA pod running as INFRA's pod account takes (theorem-labs/agent-infra `legion/references/reads.md`, "Dispatch's database"), and Go, Bun, jq and psql in that pod, and Bun's packages for a worktree of N (it runs `bun install --frozen-lockfile` there).

`production.sh` reads each stored-text class with one read-only query, a page at a time in key order, each page one run of that page's command:

| Class | Stored texts |
| --- | --- |
| `production:document-latest` | each document's latest version |
| `production:document-approved` | each version of a document that a review approved |
| `production:comment` | each comment that replies to nothing |
| `production:reply` | each comment that replies to a comment, sits in an ask's thread or answers a comment |
| `production:message` | each message, a reply or a broadcast's copy among them |
| `production:ask` | each ask's question |
| `production:priority-description` | each priority's description |

It writes the texts as JSONL under a `mktemp -d` that a trap removes however the run ends, and runs there the Go dump at N and at H and the engine dump of a worktree of N (the browser's parser at N).
A failed dump shard's log stays under the removed directory and is not printed.
`ENGINE_PARITY_DATABASE_URL`, where set, names a scratch database to read in place of production, with the same queries; it is how the read is tested.

### What a production run prints

Every name it prints is drawn from the closed vocabulary of `closed.ts`, which cannot quote a text: no text, id, example, project or message is printed, and a difference whose label would carry anything else is printed as `other`.

- `production: <class>: <n> texts`, the count of each class.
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
  | `spelling escape/literal` | the kinds of a writing's differing places, for bytes whose read-backs are equal |
  | `rule R3`, `rule R2 U+0085`, `rule R7` | the requirement of a kind (b) rule |
  | `text changed`, `value changed`, `tree changed`, `bytes changed, read-backs changed`, `encoding changed, trees equal`, `no display JSON at the base`, `writing refused at the candidate` and the other fixed labels of `closed.ts` | what their words say |
  | `other` | anything else |

- The U+0085 boundary class: the stored texts in which a strong, emphasis or strikethrough range has U+0085 right outside one edge and punctuation or whitespace right inside the same edge (`nel-boundary.ts`).
  It is recognized on each parser's tree at N, `pmdoc`'s (its whole-document read, or its display read where that refuses) and the engine's, never on the Markdown, so a text counts where either parser keeps the range.
  For each class it prints the texts in the class, those where only `pmdoc`'s tree, only the engine's tree or both hold such a range, and for each mark and for isolated and overlapping ranges (another of the three marks sharing a character) the texts and each tree's ranges.

`bun test scripts/engine-parity/closed-vocabulary.test.ts` holds the vocabulary to this: a label any part of which a text could supply is `other`, a refusal is named by its kind and never its message, a counts-only report of fixture texts prints none of their words or ids, and the U+0085 boundary class counts a text whose range only one parser keeps.

## Files

- `collect-inputs.ts`, `literals.ts`, `probe-trees.ts`: the input sets.
- `dump_test.go` and `api/*_test.go`: the Go dump, built with the tag `engineparity` inside a copy of a revision's `packages/envoy`; each api file registers one part of `pmdoc`'s API, so a revision that lacks it leaves that file out.
- `engine.ts`: the one module the engine is reached through; `engine-dump.ts`: the engine's dump.
- `canonical.ts`: the canonical tree and the shape of a difference; `compare.ts`: the kinds and the report; `jsonl.ts`: the line reader and writer.
- `closed.ts`: the closed vocabulary of a counts-only report; `nel-boundary.ts`: the U+0085 boundary class; `closed-vocabulary.test.ts`: their test.
- `run.sh`: the driver; `production.sh`: the production read.
