**Outcome:** A space at the edge of bold, italic, strikethrough or a link, and a code block inside a typed block that holds a line of colons, are the same after a document is saved as Markdown and read again.

**Why:** The editor wrote three kinds of text that it then read back as another document. INFRA-8402 puts the editor's code in the server, in place of the Go copy, so what the editor writes has to read back the same first. These are causes 9, 13 and 28 of the plan of INFRA-10563.

**Change:**
- A picture, an address or an HTML tag inside a mark cuts the mark in two. The space beside the cut stays in the mark: `**a <b> b**` is written `**a&#32;**<b>**&#32;b**`, where it was `**a** <b> **b**`. In a link the space stays as it is: `[a ](u)<https://u.test>[ b](u)`.
- A space that is bold alone is written `&#97;**&#32;**&#98;`, as the Go copy writes it, where it was `a**** b`.
- This is also true of a word made bold with the space after it: `**two&#32;**&#116;hree`, where the space lost its bold before. The plain text of a copy is the same Markdown, so it shows these references too when the copy holds such a space and other text.
- A mark that ends in punctuation, in code or in a link with a space, right before a letter, stays a mark: `~~x.~~&#116;wo` and `**x[w ](u)**&#110;ext`. Without the reference, the sign does not close and the page shows it.
- Where the character beside the mark has no reference, as a control character has none, the space goes outside that mark, as on `main`. The other marks of the paragraph keep theirs.
- A typed address ends before a marked space: `www.a` before bold ` z` is written `www\.&#97;**&#32;z**`. Otherwise the address takes in the mark.
- The server's engine writes italic with `*` also where the document holds `_`. Where two such marks then stand side by side with one sign, they are written as one mark.
- A typed block whose code holds a line of colons gets a fence longer than that line, also where a tab stands before the colons in a quote or a list item.
- The server's engine writes the character references at a mark's edge in decimal, such as `&#160;` where it wrote `&#xA0;`. Only the spelling changes: both read as the same character.
- The space that a comment or a suggestion covers at a word's edge is still written outside its tag.

**Proven by:** the 113,587 texts of INFRA-10563's comparison, a real browser, and the package's tests. The browser and the tests ran on the build cluster at `6baecea7a300`, and the two comparisons at `7de0a98999a6`. After those commits only the generated `fixtures.json` and three lines of `docs/copied-files.md` changed (`git diff --stat 7de0a98999a6 adf5137f5edc`).
- **No text that reads back right today changes.** Of the 113,587 texts, 68,881 are read alike by the editor and by Go on `main` and read back the same. 0 of them get other bytes, and 0 are stored at one side only.
- **Fewer texts are lost, and none got worse.** The editor misreads what it wrote in 6,676 texts, where it was 7,724, and Go in 6,864, where it was 7,912. I compared each text with `main`: the editor writes 1,075 of them differently, and it misread each of those 1,075 on `main`. Now 1,048 read back the same document. In 11, one of two faults is gone, and the spacing of a list is still read wrongly. The other 16 are still misread.
- **In a browser:** I typed in a priority's description against a running Dispatch, left the field, reloaded the page and read the description again. The same four cases pass here and fail on `main` at `4618bd6750d1` (Chromium; run `20270102T093117Z-6baecea7a300-ef22`):

  | What I did | Stored and read again on `main` | With this change |
  | --- | --- | --- |
  | Typed "one **two** three" with the space after "two" bold too | `one **two** three`: the space is not bold | `one **two&#32;**&#116;hree`: the space is bold |
  | Typed a bold space between "a" and "b" | `a**** b`: the page shows the four asterisks | `&#97;**&#32;**&#98;`: the space is bold |
  | Edited a line below bold text with a picture in it | `**a** ![x](…) **b**`: both spaces lost their bold | `**a&#32;**![x](…)**&#32;b**`: both are bold |
  | Copied a callout whose code is `:::`, as text | the fence is `:::`, so the code ends the callout | the fence is `::::` |
- **Random documents made in the page:** the 113,587 texts cannot hold a document that only a person in the page can make, such as a control character beside bold text. So I ran the reviewer's 9,000 random documents (seeds 101 to 106), here and on `main` at `18b283ff099c`, in both engines (run `20270102T091752Z-7de0a98999a6-a27a`).
  - On the page, 0 of the 2,439 documents that read back right on `main` changed a byte, and 0 lost words that `main` keeps. 2,600 more read back right.
  - In the server's engine, 0 of 2,753 are misread now and 0 lost words. 102 of them get another spelling of the same character, such as `&#160;` for `&#xA0;`. 2,631 more read back right.
  - The rest are misread on both sides and have other causes.
- **The tests fail without the change.** The three test files of this change hold 126 tests. 36 fail without the patch of Milkdown, 43 without the pass over the edges of marks, and 8 without the longer fence. All pass with the three parts back (run `20270102T100645Z-6baecea7a300-916b`).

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

Three open pull requests change the same writer or the same page of documents. I merged each with this branch, onto `main` at `bea3eaf6b84b`, in both orders.

- **#22331 (`258e4ab75f98`) and #22544 (`341e448ba811`):** no conflict in either order.
- **#22303 (`09c88348a1e8`):** three conflicts, in either order.
  - In the imports of `packages/proof-editor/src/hard-break-before-html.ts`, keep `./mark-edge-spaces.js` and `./engine-reader.js`, and drop `remark-parse` and `unified`, as #22303 does.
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
