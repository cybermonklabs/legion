**Outcome:** A space at the edge of bold, italic, strikethrough or a link, and a code block inside a typed block that holds a line of colons, are the same after a document is saved as Markdown and read again.

**Why:** The editor wrote three kinds of text that it then read back as another document. INFRA-8402 puts the editor's code in the server, in place of the Go copy, so what the editor writes has to read back the same first. These are causes 9, 13 and 28 of the plan of INFRA-10563.

**Change:**
- A picture, an address or an HTML tag inside a mark cuts the mark in two. The space beside the cut stays in the mark: `**a <b> b**` is written `**a&#32;**<b>**&#32;b**`, where it was `**a** <b> **b**`. In a link the space stays as it is: `[a ](u)<https://u.test>[ b](u)`.
- A space that is bold alone is written `&#97;**&#32;**&#98;`, as the Go copy writes it, where it was `a**** b`.
- This is also true of a word made bold with the space after it: `**two&#32;**&#116;hree`, where the space lost its bold before. The plain text of a copy is the same Markdown, so it shows these references too when the copy holds such a space and other text.
- A mark that ends in punctuation, in code or in a link with a space, right before a letter, stays a mark: `~~x.~~&#116;wo` and `**x[w ](u)**&#110;ext`. Without the reference, the sign does not close and the page shows it.
- Where the character beside the mark has no reference, as a control character has none, the space goes outside that mark, as on `main`. The other marks of the paragraph keep theirs.
- Where such a mark cannot be read back with the space outside either, the whole paragraph is written as on `main`: a reference at one mark can change how the next one is read, so none is added there.
- A typed address ends before a marked space: `www.a` before bold ` z` is written `www\.&#97;**&#32;z**`. Otherwise the address takes in the mark.
- The server's engine writes italic with `*` also where the document holds `_`. Two italic or bold marks that then stand side by side with one sign are written as one mark: `*1**b***` where it was `*1****b***`.
- A typed block whose code holds a line of colons gets a fence longer than that line, also where a tab stands before the colons in a quote or a list item.
- The server's engine writes the character references at a mark's edge in decimal, such as `&#160;` where it wrote `&#xA0;`. Only the spelling changes: both read as the same character.
- In a heading of level 3 to 6 or a table cell, a hard break after a space is written as nothing. The server's engine no longer writes `&#xNAN;` after it, as `main` does before a mark that begins in punctuation.
- The space that a comment or a suggestion covers at a word's edge is still written outside its tag.

**Proven by:** random documents, the 113,587 texts of INFRA-10563's comparison, a real browser, and the package's tests. All ran on the build cluster at `578f26ac35ac`, with `main` at `18b283ff099c` or `4618bd6750d1` beside it.
- **On the page, no text that reads back right today changes.** I made 75,000 random documents in the page, here and on `main` (run `20270102T133157Z-578f26ac35ac-ca68`, seeds 700, 900, 1300, 2000 and 5100). 22,493 of them read back right on `main`. 0 of those change a byte. 0 documents lose words that `main` keeps, and 26,692 more read back right.
- **No document that the server stores undamaged today is refused.** I gave the text of each of those documents to the server's own check, `pmdoc.ParseWritten`. Of the 19,687 that are stored undamaged from `main`'s page, all 19,687 are stored undamaged from this one. The separate count of INFRA-10563 says the same for the server's engine: 8,027 kept on `main`, and 8,027 kept here (same run, `COUNT`).
- **Documents that `main` stores damaged, and that are refused now, are counted apart:** 1,340 of the same documents. I read the 76 that the run prints. 68 have a mark that begins or ends in a no-break or wide space, such as `**q **` with a wide space. `main` stores its signs as words. In the other 8, Go pairs the signs of neighbouring marks otherwise. Of the documents made of code in typed blocks, 105 that the editor already read otherwise are refused now, and all 9,023 that are stored right stay so.
- **In the server's engine, other bytes but the same document.** 0 of 24,634 that read back right on `main` are misread now. 1,372 of them get other bytes: 1,213 in the spelling of a reference alone, and 159 because two marks are joined or one letter becomes a reference.
@@ALL@@
- **In a real browser, on a server of this head and on one of `main`** (run `20270102T134603Z-578f26ac35ac-dfc8`, Chromium). I typed into the description of a priority, left the field and loaded the page again. All four cases pass here, and all four fail on `main`:

  | Case | Stored by `main` | Stored here |
  | --- | --- | --- |
  | "two " typed bold inside "one two three" | `one **two** three`: the space is no longer bold | `one **two&#32;**&#116;hree` |
  | a space typed bold between two letters | `a**** b`: the signs are words | `&#97;**&#32;**&#98;` |
  | an edit beside bold text with a picture in it | `**a** ![x](…) **b**`: both spaces are no longer bold | `**a&#32;**![x](…)**&#32;b**` |
  | a callout whose code holds a line of colons, copied as text | fails | passes |
- **The tests fail without the change.** The three test files of this change hold 155 tests, and all pass. I took out one part at a time and put it back (run `20270102T133801Z-578f26ac35ac-2a4e`):

  | Without | Tests that fail |
  | --- | --- |
  | the patch of Milkdown | 53 |
  | the pass over the edges of marks | 67 |
  | the longer fence | 8 |
  | the spaces outside, in a paragraph written as on `main` | 1 |
  | leaving out a break that is not written | 3 |
  | joining marks of one sign | 2 |
  | the reference that the server's engine needs at a letter | 3 |

**Not proven:**
- I tried the browser cases in Chromium only, not in Firefox or Safari.
- Texts that the editor or Go still misreads after this change have other causes in the plan of INFRA-10563. One is close to this change, and `main` misreads it too: a plain space at the end of a paragraph is lost (`a**b**&#32;`).
- Half an emoji beside a mark that ends in punctuation is not repaired here. #22303 repairs it.

## How it works

- `patches/@milkdown%2Ftransformer@7.22.1.patch` changes one line of Milkdown's serializer, which moved each edge space out of its mark. `packages/proof-editor/docs/upstream.md` has the row.
- `src/mark-edge-spaces.ts` runs over the tree before it is written. At each place where a mark starts or ends, it looks at each run of `*`, `_` or `~` there, as the engine in use writes it, and at the two characters that will stand beside it in the Markdown, and applies the rule by which the editor's reader opens and closes the run. Only a space or a letter that stops the run becomes a character reference: `**a **b` is not bold, and `**~~x.~~**a` needs none.
- The texts stay `text` nodes, because other parts of the writer look for them: the escape of a colon, a heading of two lines, and an address in angle brackets. For the time of one write, a `text` handler stands around the one in use, and puts the references around an edge that needs them.
- `src/typed-block-fence.ts` wraps the handler of `mdast-util-directive`, and counts the indent of a line of colons in columns from where the block stands, as both readers do.
- `pmdoc/testdata/fixtures.json` holds what the editor writes, so 13 of its 437 entries change: 10 for a space or a letter and 3 for a fence. In one of them `main` wrote `\&#x61;`, an escaped ampersand, for a backslash and a letter. `testdata/span-escape.json` has one case in another spelling (`&#97;` for `&#x61;`).
- The two new modules are behind handlers that the page and the server's engine already share, so `lib.ts` and `lib-headless.ts` do not change.

## Other pull requests

Three open pull requests change the same writer or the same page of documents. I merged each with this branch, onto `main` at `8fc2950b6ac6`, in both orders.

- **#22331 (`258e4ab75f98`) and #22544 (`d5c5fe5a8fe8`):** no conflict in either order.
- **#22303 (`11f6c6798055`):** three conflicts, in either order.
  - In the imports of `packages/proof-editor/src/hard-break-before-html.ts`, keep `./mark-edge-spaces.js`, with both of its names, and `./engine-reader.js`, and drop `remark-parse` and `unified`, as #22303 does.
  - In `packages/proof-editor/tests/span-escape.test.ts`, keep #22303's side. Both make the same test expect the same bytes, and #22303 rewrites the lines around it.
  - `packages/envoy/internal/dispatch/pmdoc/testdata/fixtures.json` is generated: run `bun run gen` in `pmdoc/gen` after the merge.
- **What the other two writers must keep:** #22303 and #22331 each give the writer a root handler of their own that calls `hardBreakHandlers.root`, and each spreads `hardBreakHandlers`. The new pass runs through those two, as `writingMarkEdges` around the write, so a later change that drops one turns it off.
- **Tests on the merged trees:** this change's tests and theirs passed on merges with earlier heads (#22331 at `3f45b14c`, #22303 at `9bfb0681`), with an earlier commit of this branch. I did not run them again at the heads above, so neither root handler has run with this round's code.

## Verification

The commands ran on the build cluster through `legion-remote-test.sh --sh`, each from the repository root:

| Command | Result |
| --- | --- |
| `bun run --cwd packages/proof-editor typecheck` | exit 0 |
| `bun run --cwd packages/proof-editor test` | 5,237 pass, 0 fail |
| `bun run --cwd packages/envoy/internal/dispatch/pmdoc/gen check` | exit 0 |
| `go -C packages/envoy test -tags testhooks ./internal/dispatch/pmdoc/...` | exit 0 |
| `bunx biome check --diagnostic-level=warn` on the changed files of `packages/proof-editor` | exit 0 |
| `go -C tools/uncomment test ./...` | exit 0 |
| `bun run --cwd packages/dispatch typecheck` | exit 0 |
| `bun run --cwd packages/dispatch test` | 25,225 and 22 pass, 0 fail |

- The logs of these commands: run `20270102T093114Z-6baecea7a300-5701`.
- The comparison of all texts with `main` at `4618bd6750d1`: run `20270102T090803Z-7de0a98999a6-0b11`.
- Each run keeps its logs and rows under its run id in the results of the build cluster. The handoff of this step on INFRA-8402 gives the address.

Checks: `dispatch results --issue INFRA-8402` at `adf5137f5edc1de53893cfc0420a3f244cc883d7`. Those checks are about the change of engine as a whole, and none is decided by this pull request alone.
