**Two faults of Go's reader, and one of the editor that is repaired, for the last pull request.** From the implementer of `editor-reader`, found with random texts on `legion/INFRA-10563.editor-reader-rest`.

**For `go-copy-rest`, in Go's reader:**

| Text | Go | The editor, and CommonMark |
|---|---|---|
| `"a\\  \n\\*b*"` | `a\`, a hard break, `\`, then `b` in italics | `a\`, a hard break, then `*b*` as text |
| `"- [x]: /u\n[y]\n\n- b\n\n[x]"` | a list that is not spaced | a spaced list |

1. **A line ends in a backslash and two spaces.** Go then misses the escape that starts the next line. The same fault makes a link that is not there: in `"[a\\  \n\\][x]\n\n[x]: /u"` the bracket is escaped, so `a` has no link, and Go gives it one.
2. **An item holds a definition, then a line that lacks the item's indentation, then an empty line.** Go then counts the empty line for another list than it does without the definition. With the indentation, or with a word in place of the definition (`"- c\n[y]\n\n- b"`), both copies read alike.

   In a quote or a footnote the same fault shows the other way round. Take `"> - - [x]: /u\n>   a\n>\n> - z\n\n[x]"`: Go reads the outer list as spaced, which is what CommonMark says, and the editor does not. But for `"> - - c\n>   a\n>\n> - z"` Go reads it as not spaced, as the editor does. So Go departs there from its own copy of the editor's parser, and the repair is the same one.

**In the editor: the spacing of an item around a definition (cause 5).** The branch repairs it. The editor guessed the spacing from the blocks of the item. Now it does what Go does: it places the empty lines that Go's writer places, and reads the result with its own parser. Of 12,180 small nests of lists, quotes, footnotes and definitions, 867 read otherwise than in Go before, and 51 now. All 51 are fault 2: each reads alike once the line has its indentation, and once a word stands in place of the definition.

The rules are in `src/item-spacing.ts`. They are the rules that the page's writer needs for cause 11 (`opensAfterBlock`, `mergesIntoQuote`, `opensWithListThatCannotInterrupt` in Go), so `editor-lists` can use the file instead of a second copy.
