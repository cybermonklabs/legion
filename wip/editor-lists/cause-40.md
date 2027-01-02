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
