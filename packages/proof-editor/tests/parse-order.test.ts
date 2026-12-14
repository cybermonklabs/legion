import { afterEach, expect, spyOn, test } from "bun:test";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import type { EditorView } from "@milkdown/kit/prose/view";
import { ParserState } from "@milkdown/transformer";
import { accept, suggestReplace } from "proof-sdk-upstream/src/editor/plugins/marks";
import { createHeadlessProof } from "../src/lib-headless.js";
import { blocks, serverBlockSchema } from "./block-schema-fixture";
import { type CostShape, measuredRowCeilingMs, parsedWithinCostBounds } from "./cpu-time";
import { withMarksEditor } from "./marks-editor";
import { refusalsWhileTextRefused } from "./refused-parser";

const spies: { mockRestore(): void }[] = [];
afterEach(() => {
  for (const spy of spies.splice(0)) spy.mockRestore();
});

async function builtBy(
  create: { mock: { calls: unknown[][]; results: { value: unknown }[] } },
  what: string,
  act: () => unknown
): Promise<unknown> {
  const before = create.mock.calls.length;
  await act();
  const built = create.mock.calls.slice(before);
  if (built.length !== 1) {
    throw new Error(`UNKNOWN: ${what} built ${built.length} processors, not the one it reads with`);
  }
  return create.mock.results[before]?.value;
}

/** Accepts, in `view`, a suggestion that replaces the document's `old` with `markdown`:
 *  `proof-sdk-upstream`'s marks plugin parses it with the parser the editor hands it, `parserCtx`
 *  (`setDefaultMarkdownParser` in src/lib.ts). */
function acceptReplacingOld(view: EditorView, markdown: string): void {
  const suggestion = suggestReplace(view, "old", "human:bob", markdown, { from: 1, to: 4 });
  if (suggestion === null) throw new Error("the suggestion was not written");
  if (!accept(view, suggestion.id)) throw new Error("the suggestion was not accepted");
}

/** `node`'s inline content: each text, each `html` atom with its value, each hard break with its
 *  `isInline` (`true` draws as a space, `false` as a line break), each other leaf by type. */
function inline(node: ProseMirrorNode): string[] {
  const content: string[] = [];
  node.forEach((child) => {
    if (child.isText) content.push(child.text ?? "");
    else if (child.type.name === "html") content.push(`html ${child.attrs.value}`);
    else if (child.type.name === "hardbreak")
      content.push(`hardbreak isInline=${child.attrs.isInline}`);
    else content.push(child.type.name);
  });
  return content;
}

/** An ask as the server writes it, with two of its `server` attributes. */
const ANSWERED_ASK =
  ':::ask{#a1 urgency="high" state="answered" answered_by="sami"}\nWhich?\n\n- A\n:::\n';

/** A directive the block schema has no type of. */
const UNKNOWN_DIRECTIVE = ":::bogus\nbody\n:::\n";

/** A text the rows' text runner refuses (./refused-parser.ts) once the parser's document is open. */
const REFUSED = "The host refuses this text.";

/** A run of spaces that no line ending follows, in a text that holds one, so the soft-break step
 *  reads it: `remarkLineBreak`'s `/[\t ]*(?:\r?\n|\r)/g` reads such a run again from each of its
 *  places. */
const SPACES: CostShape = {
  name: "a run of 100,000 spaces, a word and a soft break",
  grow: (size) => `x${" ".repeat(size)}x\ny`,
  full: 100_000,
};

test(
  "mode-parameterized plugins preserve every live and headless mode contract",
  async () => {
    const plain = await createHeadlessProof();
    const strict = await createHeadlessProof({ blockSchema: serverBlockSchema });
    const readOnly = await createHeadlessProof({ blockSchema: serverBlockSchema, readOnly: true });

    expect(
      inline(plain.parseMarkdown("alpha\nbeta", "space").child(0)),
      "softBreaks 'space' joins the lines of a paragraph with a space"
    ).toEqual(["alpha beta"]);
    expect(
      inline(plain.parseMarkdown("alpha\nbeta", "line").child(0)),
      "softBreaks 'line' keeps them as lines"
    ).toEqual(["alpha", "hardbreak isInline=false", "beta"]);
    expect(
      inline(plain.parseMarkdown("alpha <!-- note --> beta", "space", "refuse").child(0)),
      "rawHtml 'refuse' keeps an HTML comment as the characters written"
    ).toEqual(["alpha ", "html <!-- note -->", " beta"]);
    expect(
      inline(plain.parseMarkdown("alpha <!-- note --> beta", "space", "text").child(0)),
      "rawHtml 'text' draws an HTML comment as nothing"
    ).toEqual(["alpha  beta"]);

    expect(
      () => strict.parseMarkdown(UNKNOWN_DIRECTIVE),
      "typedBlocks 'strict' refuses a directive the block schema has no type of"
    ).toThrow('unknown typed block "bogus"');
    expect(
      blocks(readOnly.parseMarkdown(UNKNOWN_DIRECTIVE)),
      "typedBlocks 'readOnly' draws it as its fence lines"
    ).toEqual([
      ["paragraph", ":::bogus"],
      ["paragraph", "body"],
      ["paragraph", ":::"],
    ]);
    const readOnlyAsk = readOnly.parseMarkdown(ANSWERED_ASK).child(0);
    expect(
      [readOnlyAsk.type.name, readOnlyAsk.attrs.urgency, readOnlyAsk.attrs.state],
      "typedBlocks 'readOnly' keeps a typed block typed without its server attributes"
    ).toEqual(["ask", "high", undefined]);

    expect(
      await refusalsWhileTextRefused(plain.schema, REFUSED, () => {
        expect(() => plain.parseMarkdown(REFUSED), "the parse refuses the text").toThrow(
          "The host refused a text runner."
        );
      }),
      "the headless parse reaches the refusing runner"
    ).toBe(1);
    expect(blocks(plain.parseMarkdown("after")), "the headless parse after a refused one").toEqual([
      ["paragraph", "after"],
    ]);
    expect(blocks(strict.parseMarkdown("after")), "the strict parse after its refusal").toEqual([
      ["paragraph", "after"],
    ]);

    const parsers = spyOn(ParserState, "create");
    spies.push(parsers);
    await withMarksEditor(
      "old\n",
      async ({ view }) => {
        // The parser the editor's `parserCtx` builds at its first parse, a suggestion's accept: the
        // engine's (src/lib-headless.ts), which src/lib.ts puts there with soft breaks 'inline'.
        const built = await builtBy(parsers, "a suggestion's accept", () =>
          acceptReplacingOld(view, "x")
        );
        const parse = built as (markdown: string) => ProseMirrorNode;
        expect(
          inline(parse("alpha\nbeta").child(0)),
          "softBreaks 'inline' reads a soft break as the commonmark preset's hard break drawn as a space"
        ).toEqual(["alpha", "hardbreak isInline=true", "beta"]);
        const spaces = parsedWithinCostBounds(
          `softBreaks 'inline' in the live parser's read of ${SPACES.name}`,
          SPACES,
          parse
        );
        const [run, ...rest] = inline(spaces.child(0));
        expect(run?.length, "the run of spaces stays in its text").toBe(SPACES.full + 2);
        expect(rest, "the soft break after it reads as one").toEqual([
          "hardbreak isInline=true",
          "y",
        ]);
      },
      { blockSchema: serverBlockSchema }
    );

    await withMarksEditor(
      "",
      async ({ handle, view }) => {
        handle.setMarkdown("alpha\nbeta");
        expect(
          inline(view.state.doc.child(0)),
          "setMarkdown reads a soft break as a space"
        ).toEqual(["alpha beta"]);
        handle.setMarkdown("alpha <!-- note --> beta");
        expect(inline(view.state.doc.child(0)), "setMarkdown keeps an HTML comment").toEqual([
          "alpha ",
          "html <!-- note -->",
          " beta",
        ]);
        handle.setMarkdown(UNKNOWN_DIRECTIVE);
        expect(
          blocks(view.state.doc),
          "typedBlocks 'live' draws an unknown directive as its fence lines"
        ).toEqual([
          ["paragraph", ":::bogus"],
          ["paragraph", "body"],
          ["paragraph", ":::"],
        ]);
        handle.setMarkdown(ANSWERED_ASK);
        const ask = view.state.doc.child(0);
        expect(
          [ask.type.name, ask.attrs.urgency, ask.attrs.state, ask.attrs.answered_by],
          "typedBlocks 'live' keeps a typed block's server attributes"
        ).toEqual(["ask", "high", "answered", "sami"]);
        expect(
          await refusalsWhileTextRefused(view.state.schema, REFUSED, () => {
            expect(() => handle.setMarkdown(REFUSED), "setMarkdown refuses the same text").toThrow(
              "The host refused a text runner."
            );
          }),
          "setMarkdown reaches the live schema's refusing runner"
        ).toBe(1);
        handle.setMarkdown("after");
        expect(blocks(view.state.doc), "setMarkdown after a refused one").toEqual([
          ["paragraph", "after"],
        ]);
      },
      { blockSchema: serverBlockSchema }
    );
  },
  measuredRowCeilingMs
);

test("a suggestion's accept parses its soft break through the editor's parserCtx as an inline hard break", async () => {
  // `proof-sdk-upstream`'s marks plugin parses an accepted suggestion's markdown with the parser the
  // editor hands it, `parserCtx` (`setDefaultMarkdownParser` in src/lib.ts).
  await withMarksEditor("old\n", ({ view }) => {
    const suggestion = suggestReplace(view, "old", "human:bob", "alpha\nbeta", { from: 1, to: 4 });
    if (suggestion === null) throw new Error("the suggestion was not written");
    expect(accept(view, suggestion.id), "the accept").toBe(true);
    expect(
      inline(view.state.doc.child(0)),
      "the accepted soft break is the hard break the editor draws as a space"
    ).toEqual(["alpha", "hardbreak isInline=true", "beta"]);
  });
});
