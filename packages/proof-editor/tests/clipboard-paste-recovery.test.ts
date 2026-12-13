import { expect, test } from "bun:test";
import { withMarksEditor } from "./marks-editor";
import { pastePlainText, withHTMLElementGlobal } from "./paste";
import { refusalsWhileTextRefused } from "./refused-parser";

// Milkdown's own `parser` plugin builds `parserCtx`'s ParserState once, at boot, and never
// rebuilds it (@milkdown/core: `ctx.set(parserCtx, ParserState.create(schema, remark))`).
// `parsePlainText` (src/clipboard-paste.ts) reads that same singleton for every text/plain paste
// (`ctx.get(parserCtx)(text)`, uncaught), so a parse that throws once it has opened the document -
// here a text runner of this editor's own schema (./refused-parser.ts) - would leave its stack
// open and poison every later paste in the same editor, for the rest of the session.
//
// `view.someProp("handlePaste", f => f(view, event, slice))` is what a real browser paste event
// reaches (prosemirror-view's `doPaste`); happy-dom does not deliver a synthetic paste event to
// ProseMirror's own listener (marks-editor.ts's `press` makes the same call for keydown), so the
// harness calls it directly, exercising the real clipboard plugin's `handlePaste` unmodified.

const REFUSED = "The host refuses this paste.";

test("a refused paste leaves the next paste's text intact instead of poisoning every later one", async () => {
  await withMarksEditor("", async ({ view }) => {
    expect(
      await refusalsWhileTextRefused(view.state.schema, REFUSED, () => {
        expect(() => pastePlainText(view, REFUSED)).toThrow("The host refused a text runner.");
      }),
      "the paste reaches the editor schema's refusing runner"
    ).toBe(1);

    const table =
      '| a | b |\n| --- | --- |\n| **bold** | <span data-dispatch="ask" data-id="a1" data-by="human:alice">q</span> |\n';
    expect(() => withHTMLElementGlobal(() => pastePlainText(view, table))).not.toThrow();
    expect(view.state.doc.textContent).toContain("q");
    expect(view.state.doc.textContent).toContain("bold");
    const types: string[] = [];
    let sawTable = false;
    view.state.doc.descendants((node) => {
      if (node.type.name === "table") sawTable = true;
      for (const mark of node.marks) types.push(mark.type.name);
      return true;
    });
    expect(sawTable).toBe(true);
    expect(types).toContain("strong");
    expect(types).toContain("dispatchAsk");

    expect(() => pastePlainText(view, "and another")).not.toThrow();
    expect(view.state.doc.textContent).toContain("and another");
  });
});
