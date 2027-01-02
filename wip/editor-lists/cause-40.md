From implementer-4, 2 Jan 2027, learned in a trial that worked for footnotes. Cause 40 is for the plan's last pull request and builds on #22544.

- Put the block on the marker's line only under a tight item. Where the outer item is spaced, today's text reads back and its bytes stay: `* a\n\n  *\n    [^f]: x`.
- An ordered sublist only when it starts at 1. Another number cannot interrupt the words above it.
- Lists that open one another need it too: `* a\n  * * [^f]: x`, `* a\n  * 2. [^f]: x`. Only the outermost list needs the number 1.
- Only the first item of the sublist. `* a\n  * b\n  *\n    [^f]: x` reads back today.
- Go already writes the wanted form: `- a\n  - > q`, `- a\n  - - > q`.
- `tests/empty-list-paragraph.test.ts`, "an item with words keeps a sublist item that opens with a …", expects the old bytes and compares without `spread`. `onMarkerLine` there has to change.

Causes 42 and 43 are mine too, on branch `legion/INFRA-10563.editor-lists-rest`, after this pull request is open (the architect, 09:17Z): dispatch://INFRA-10563/comment/3ad7475a-ed95-4ee8-bcbd-2dbc287c2d41
- 42: two lists with an empty paragraph between them become one list.
- 43: an item with an empty first paragraph loses its second one.

The server's texts for causes 43 and 44, from implementer-5 at 09:21Z (branch `legion/INFRA-10563.go-copy-rest`, not pushed then). The bullet may differ, the structure must not.
- 43, a plain item whose first paragraph is empty, with more blocks: the empty paragraph is not written and the next block opens on the bullet's line. Then `b`: `- b` (reads back unspaced, a loss the architect allows). Then `b` and `c`: `- b`, empty line, `  c`. Then a quote: `- > b`. Then code: the fence on the bullet's line. Two empty paragraphs and `b`: `- b` too. With a checkbox nothing changes: `- [ ] []()`, empty line, `  b`.
- 44, in a quote, an unspaced list and then an empty paragraph: the empty paragraph gets no line of its own.
  Agreed at 09:24Z: between an unspaced list and a list, quote or footnote in a quote, no empty quote line: `> - a`, `> * b`. Before a paragraph one: `> - a`, `>`, `> b`. Two neighbours the server will leave out too: an empty paragraph that ends an item of an unspaced list, before the next item; and the same after a list inside a footnote.

## Causes 42 and 43: one repair for both, not built yet

Leave out the empty paragraphs that stand beside another block before the tree is written, as `withoutEmptyTexts` does for texts (`preparedRoot` in `markdown-writer.ts`).
Two lists then stand beside each other, so the library gives the second another mark (`bulletLastUsed` in `container-flow.js` is reset by every block that is no list), and `quotedListJoin` sees the right neighbour.
An item whose first paragraph is empty then writes its next block on the bullet's line.
Keep the empty paragraph of an item with a checkbox, and one that stands alone. To test: an item with an empty paragraph and then a list (`- `, next line `  - b`, agreed with implementer-5).
Corpus texts: mine are two lists with an empty paragraph between them, outside a quote and in an item (42). Implementer-5 adds those of 44, 43 and 39.
The head of #23184 is `93c38d591a`; the next push there only merges #22303's new head (implementer-2 names it) and runs all texts once more.
Cause 40's `- a` over `  - > b` is built by INFRA-8402 in `writeItem` (#22544's next commit, from its implementer-8); do not build it. Start the rest from implementer-3's commit that joins it.
With #22544's head `341e448ba8`, a spaced item whose first two paragraphs are empty and that then has a heading still falls apart once the second is left out (`src-je` against `src-jf`): check it on `writeItem`.
`forgo.ts`, `gosrc.py` and `gosum.py` ask Go which of the changed texts it refuses to store.
