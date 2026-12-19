# Structural-carry fixtures

Each file here is one witness record: the Yjs frames real Chromium pages sent and received on real Dispatch processes while the witness harness held each writer's frames both ways, during a structural edit (a header-row delete, Tab, Shift-Tab, a whole-document replace) and a page's typing.
`tests/structural-carry-fixtures.test.ts` replays them in `TestCaptureReplaysTheRecord`.

## Where they come from

The witness run wrote one document per class and topology.
Each is read with `dispatch doc-read --issue <the witness issue> --artifact <document>`.
In a document, a record is a `## <case> <order>, <n> process(es)` heading, then a fenced `json` block whose one line is the record.
The fixtures take every record of the classes `T-menu-delete-type`, `T-api-delete-row`, `T-two-header-deletes`, `K-tab`, `K-shift-tab` and `K-markdown-replace`, at every order and process count the documents hold, and no `control:` record.

| File | Document | Heading |
| --- | --- | --- |
| `K-markdown-replace-api-while-held-1-process.json` | `witness-list-kind-and-tab-one-process-md` | `K-markdown-replace api-while-held, 1 process(es)` |
| `K-markdown-replace-api-while-held-2-processes.json` | `witness-list-kind-and-tab-two-processes-1-md` | `K-markdown-replace api-while-held, 2 process(es)` |
| `K-markdown-replace-page-before-api-1-process.json` | `witness-list-kind-and-tab-one-process-md` | `K-markdown-replace page-before-api, 1 process(es)` |
| `K-markdown-replace-page-before-api-2-processes.json` | `witness-list-kind-and-tab-two-processes-1-md` | `K-markdown-replace page-before-api, 2 process(es)` |
| `K-shift-tab-a-first-1-process.json` | `witness-list-kind-and-tab-one-process-md` | `K-shift-tab a-first, 1 process(es)` |
| `K-shift-tab-a-first-2-processes.json` | `witness-list-kind-and-tab-two-processes-1-md` | `K-shift-tab a-first, 2 process(es)` |
| `K-shift-tab-b-first-1-process.json` | `witness-list-kind-and-tab-one-process-md` | `K-shift-tab b-first, 1 process(es)` |
| `K-shift-tab-b-first-2-processes.json` | `witness-list-kind-and-tab-two-processes-2-md` | `K-shift-tab b-first, 2 process(es)` |
| `K-shift-tab-both-local-2-processes.json` | `witness-list-kind-and-tab-two-processes-2-md` | `K-shift-tab both-local, 2 process(es)` |
| `K-tab-a-first-1-process.json` | `witness-list-kind-and-tab-one-process-md` | `K-tab a-first, 1 process(es)` |
| `K-tab-a-first-2-processes.json` | `witness-list-kind-and-tab-two-processes-2-md` | `K-tab a-first, 2 process(es)` |
| `K-tab-b-first-1-process.json` | `witness-list-kind-and-tab-one-process-md` | `K-tab b-first, 1 process(es)` |
| `K-tab-b-first-2-processes.json` | `witness-list-kind-and-tab-two-processes-2-md` | `K-tab b-first, 2 process(es)` |
| `K-tab-both-local-2-processes.json` | `witness-list-kind-and-tab-two-processes-2-md` | `K-tab both-local, 2 process(es)` |
| `T-api-delete-row-api-while-held-1-process.json` | `witness-tables-one-process-md` | `T-api-delete-row api-while-held, 1 process(es)` |
| `T-api-delete-row-api-while-held-2-processes.json` | `witness-tables-two-processes-1-md` | `T-api-delete-row api-while-held, 2 process(es)` |
| `T-api-delete-row-page-before-api-1-process.json` | `witness-tables-one-process-md` | `T-api-delete-row page-before-api, 1 process(es)` |
| `T-api-delete-row-page-before-api-2-processes.json` | `witness-tables-two-processes-1-md` | `T-api-delete-row page-before-api, 2 process(es)` |
| `T-menu-delete-type-a-first-1-process.json` | `witness-tables-one-process-md` | `T-menu-delete-type a-first, 1 process(es)` |
| `T-menu-delete-type-a-first-2-processes.json` | `witness-tables-two-processes-2-md` | `T-menu-delete-type a-first, 2 process(es)` |
| `T-menu-delete-type-b-first-1-process.json` | `witness-tables-one-process-md` | `T-menu-delete-type b-first, 1 process(es)` |
| `T-menu-delete-type-b-first-2-processes.json` | `witness-tables-two-processes-2-md` | `T-menu-delete-type b-first, 2 process(es)` |
| `T-menu-delete-type-both-local-2-processes.json` | `witness-tables-two-processes-2-md` | `T-menu-delete-type both-local, 2 process(es)` |
| `T-two-header-deletes-a-first-1-process.json` | `witness-tables-one-process-md` | `T-two-header-deletes a-first, 1 process(es)` |
| `T-two-header-deletes-a-first-2-processes.json` | `witness-tables-two-processes-2-md` | `T-two-header-deletes a-first, 2 process(es)` |
| `T-two-header-deletes-b-first-1-process.json` | `witness-tables-one-process-md` | `T-two-header-deletes b-first, 1 process(es)` |
| `T-two-header-deletes-b-first-2-processes.json` | `witness-tables-two-processes-2-md` | `T-two-header-deletes b-first, 2 process(es)` |
| `T-two-header-deletes-both-local-2-processes.json` | `witness-tables-two-processes-2-md` | `T-two-header-deletes both-local, 2 process(es)` |

The reconnect capture comes from a real one-process browser run at commit `8c069b5fa98ca59f338d2f82915a45c17d7d2a7e`:

| File | Run | Heading |
| --- | --- | --- |
| `K-tab-b-offline-1-process.json` | Job `l3417-wit1-tab-03-kmg82`, record `witness-K-tab-b-offline.json` | `K-tab b-offline, 1 process(es)` |

This file is required by `carries through a captured SyncStep2` in `tests/structural-carry.test.ts`.
It includes the room's real SyncStep2, not a synthetic update, and four outgoing frames that the severed connection never sent.
The witness's order event `B's reconnect queued the room's SyncStep2` names this capture path.
The filter below retains each frame's `step` and the `never sent` frames.
The replay test covers the 28 records above and this reconnect capture.

## What a file holds

Every value is the record's own: each number and tree is unchanged, and each base64 value of the record is stored as lower-case hex of the same bytes.
Hex is used instead of base64 because a scan of added lines for private names reads runs of base64 letters as words.

| Field | The record's jq path |
| --- | --- |
| `document` | the document's artifact name |
| `heading` | the record's heading, without `## ` |
| `seed` | `.stored.seed.state`, re-encoded as lower-case hex |
| `pages.<P>.client` | `[.held[] \| select(.page == P and .direction == "out" and .frame.kind == "sync" and (.frame.step == "update" or .frame.step == "step2")) \| .frame.payload.inserts[].client] \| unique`, one client for every page |
| `pages.<P>.frames` | `.held[] \| select(.page == P and .frame.kind == "sync" and (.frame.step == "update" or .frame.step == "step2")) \| {direction, at, fate, step: .frame.step, base64: .frame.payload.base64}`, both directions in the record's order, with each frame's `base64` replaced by `hex`, the lower-case hex of the same bytes; of the files here, only `K-tab-b-offline-1-process.json` holds `step` |
| `events` | `.order.events`, whole |
| `tree` | `.merged.tree` |

`P` is each of `[.held[].page] | unique`.
No SyncStep1 (a state vector) and no awareness frame is taken.

## What the records show

- Every held sync frame of these 28 records is an `update`; none is a `step2`, so that arm of the path selects nothing.
  Every frame's `fate` is `released`.

- A record whose structural edit is an API write holds page B alone: the write reaches the page only as its incoming frames.

- `T-two-header-deletes` has no typist: pages A and B both delete the header row.

- In `T-menu-delete-type b-first, 2 process(es)` of `witness-tables-two-processes-2-md`, page B is client 1982426656.
  Its one incoming update deletes `{"client":1982426656,"clock":0,"length":7}`, clocks 0 to 6, every clock its four outgoing frames inserted.
  In `T-menu-delete-type a-first, 2 process(es)` of the same document, page B is client 673116998, and its one incoming update names none of its items.

- `.merged.tree` equals `.stored.final.tree` in every one of these records but `K-markdown-replace page-before-api, 2 process(es)`.

## How the row replays a record

Each page of a record is replayed on a bare `Y.Doc`, with no editor and so no carry, given the page's client.
The document applies the seed, then the page's frames in the order the page applied them:

- an outgoing frame at its own `at`, since the page applied its edit as it sent the frame and the hold delayed only the wire, even if a sever left it `never sent`;

- an incoming `released` frame at the first `released <P>'s incoming frames` event at or after its `at`, when the harness let it reach the page.

An incoming frame that a sever left `never sent` never reached the page and is not applied.
A `never sent` frame is accepted only beside the order's event `severed <P>'s connections while its step was held`.
No queued frame is accepted as applied.

`released <P>'s outgoing frames` and `the API write answered` place frames for the room and the other page, not for P's own replay: P's copy of another writer's edit is among P's incoming frames.

An outgoing frame runs as a local transaction: `Y.applyUpdate` inside `doc.transact(…, origin)`, whose transaction then sets `local` back to true.
`Y.applyUpdate` marks the transaction it joins remote (yjs `src/utils/encoding.js`, `readUpdateV2`), so the outer transaction alone does not keep the page's client: Yjs gives a document whose own client's clock moved under a remote transaction a new client, taking it for a clash of client IDs (`src/utils/Transaction.js:357-359`).
An incoming frame runs as a remote transaction.

The row holds every page to the record's `tree`, the loss included, with its own client and nothing pending.
It compares in the record's own tree shape, read from the `Y.XmlFragment`: an element's name and the attributes it holds, and one text node for each run of a text's delta, its formatting written as marks.
ProseMirror's reading through `yXmlFragmentToProseMirrorRootNode` does not match the record: it joins two adjacent runs of the same marks into one text node, where the `T-two-header-deletes` records hold "A" and "A1" as two runs, and it writes `colwidth: null`, which the record leaves out.

## How the files were made

With the six documents saved as `<document>.md` in the working directory, this filter saved as `capture.jq` there, and `out` naming this directory:

```jq
. as $record
| [.held[] | select(.frame.kind == "sync" and (.frame.step == "update" or .frame.step == "step2"))] as $sync
| {
    document: $document,
    heading: $heading,
    seed: .stored.seed.state,
    pages: ([.held[].page] | unique | map(. as $page | {
      key: $page,
      value: {
        client: ([$sync[] | select(.page == $page and .direction == "out") | .frame.payload.inserts[].client]
          | unique
          | if length == 1 then .[0] else error("page \($page) sent the inserts of \(length) clients") end),
        frames: [$sync[] | select(.page == $page) | {direction, at, fate, step: .frame.step, base64: .frame.payload.base64}]
      }
    }) | from_entries),
    events: .order.events,
    tree: .merged.tree
  }
```

````sh
out='<the path of this directory>'
for doc in witness-tables-one-process-md witness-tables-two-processes-1-md witness-tables-two-processes-2-md \
  witness-list-kind-and-tab-one-process-md witness-list-kind-and-tab-two-processes-1-md witness-list-kind-and-tab-two-processes-2-md; do
  grep -E '^## (T-menu-delete-type|T-api-delete-row|T-two-header-deletes|K-tab|K-shift-tab|K-markdown-replace) ' "$doc.md" |
    while IFS= read -r line; do
      heading="${line#\#\# }"
      name=$(printf '%s' "$heading" | sed -E 's/, 1 process\(es\)$/ 1 process/; s/, 2 process\(es\)$/ 2 processes/; s/ /-/g')
      awk -v h="$line" '$0 == h {found = 1; next} found && /^```json$/ {body = 1; next} body {print; exit}' "$doc.md" |
        jq --arg document "$doc" --arg heading "$heading" -f capture.jq > "$out/$name.json"
    done
done
OUT="$out" bun -e '
  import { readdirSync, readFileSync, writeFileSync } from "node:fs";
  import { join } from "node:path";
  const hex = (b64: string) => Buffer.from(b64, "base64").toString("hex");
  for (const file of readdirSync(process.env.OUT!).filter((name) => name.endsWith(".json"))) {
    const path = join(process.env.OUT!, file);
    const data = JSON.parse(readFileSync(path, "utf8"));
    data.seed = hex(data.seed);
    for (const page of Object.values(data.pages) as { frames: { direction: string; at: number; fate: string; step: string; base64: string }[] }[]) {
      page.frames = page.frames.map(({ direction, at, fate, step, base64 }) => ({ direction, at, fate, step, hex: hex(base64) }));
    }
    writeFileSync(path, `${JSON.stringify(data, null, 2)}\n`);
  }
'
bunx biome format --write "$out"/*.json
````

Biome's format leaves the written files as they are, byte for byte.

The recipe writes each frame's `step`.
Of the files here, only `K-tab-b-offline-1-process.json` holds it: the 28 records of the six documents are stored without `step`.
To write one of them as it is stored, leave `step` out of the filter's frame object and out of the script's frame map.
