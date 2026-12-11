/**
 * Markdown parse policies shared between the headless engine and display surfaces, kept separate
 * from `./lib-headless.ts` so the display entry carries no unified/remark imports for two types.
 */

/**
 * What a single newline inside a paragraph (a CommonMark soft break) becomes. `'space'`, the
 * default, is what a document means by it: agents hard-wrap Markdown at a column, and the
 * lines are one paragraph (`remarkSoftBreakAsSpace`). `'line'` keeps it as a line break, for
 * text whose author meant the lines as lines: a model's streamed turn in the live view, where
 * `First, check the config.\nThen, verify the credentials.` is two lines, and joining them
 * reads as the one run-on line the document default would make of it.
 */
export type SoftBreaks = "space" | "line";

/**
 * What raw HTML in the source becomes. Neither policy throws over it and neither draws it as
 * HTML: the schema has no node for a block of raw HTML, so the parse draws that block as a
 * paragraph of the same characters (`remarkHtmlBlockParagraphs`, ./html-blocks.ts), and an
 * inline tag-shaped span stays the commonmark preset's `html` atom, whose DOM is a span of its
 * own value as text. The two differ in the HTML comment alone. `'refuse'`, the default, is what
 * a document means by it: a comment is kept as the characters its author wrote, which is how a
 * document writes one back byte for byte. `'text'` is what a comment, message or reply body
 * means by it: an HTML comment draws as nothing, as GitHub draws it (`remarkRawHtmlAsText`), so
 * the `<!-- legion: … -->` footer an agent appends is not read back to a reader, while every
 * other raw HTML still reads as the literal text its author typed.
 */
export type RawHtml = "refuse" | "text";
