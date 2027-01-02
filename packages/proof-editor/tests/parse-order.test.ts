import { afterEach, expect, spyOn, test } from "bun:test";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { AllSelection } from "@milkdown/kit/prose/state";
import { ParserState } from "@milkdown/transformer";
import { accept, suggestReplace } from "proof-sdk-upstream/src/editor/plugins/marks";
import * as Y from "yjs";
import { type CreateProofEditorOptions, createProofEditor } from "../src/lib";
import { BLOCK_ID_ATTR, createHeadlessProof } from "../src/lib-headless.js";
import { childElement, peerUpdate } from "./block-id-paste-fixture";
import { blocks, serverBlockSchema } from "./block-schema-fixture";
import { type CostShape, measuredRowCeilingMs, parsedWithinCostBounds } from "./cpu-time";
import { withDomWindow } from "./dom-window";
import { withMarksEditor } from "./marks-editor";
import { copySelection } from "./paste";

const spies: { mockRestore(): void }[] = [];
afterEach(() => {
  for (const spy of spies.splice(0)) spy.mockRestore();
});

async function builtBy<T>(
  create: { mock: { calls: unknown[][]; results: { value: unknown }[] } },
  what: string,
  act: () => T | Promise<T>
): Promise<[T, unknown]> {
  const before = create.mock.calls.length;
  const result = await act();
  const built = create.mock.calls.slice(before);
  if (built.length !== 1) {
    throw new Error(`UNKNOWN: ${what} built ${built.length} processors, not the one it reads with`);
  }
  return [result, create.mock.results[before]?.value];
}

function liveEditorOptions(): CreateProofEditorOptions {
  return {
    blockSchema: serverBlockSchema,
    heatMapMode: "hidden",
    onMarkClick: () => {},
    onMarkHover: () => {},
    user: { color: "#0369a1", name: "alice" },
    ydoc: new Y.Doc(),
  };
}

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

const ANSWERED_ASK =
  ':::ask{#a1 urgency="high" state="answered" answered_by="sami"}\nWhich?\n\n- A\n:::\n';

const UNKNOWN_DIRECTIVE = ":::bogus\nbody\n:::\n";

const REFUSED = 'see <span data-dispatch="bogus">this</span> now';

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
      () => plain.parseMarkdown(REFUSED),
      "the parse refuses a span it has no parser for"
    ).toThrow("Cannot match target parser");
    expect(blocks(plain.parseMarkdown("after")), "the headless parse after a refused one").toEqual([
      ["paragraph", "after"],
    ]);
    expect(blocks(strict.parseMarkdown("after")), "the strict parse after its refusal").toEqual([
      ["paragraph", "after"],
    ]);

    const parsers = spyOn(ParserState, "create");
    spies.push(parsers);
    await withDomWindow(async (window) => {
      const root = window.document.body.appendChild(window.document.createElement("div"));
      const [handle, built] = await builtBy(parsers, "createProofEditor", () =>
        createProofEditor(root as unknown as HTMLElement, liveEditorOptions())
      );
      const parse = built as (markdown: string) => ProseMirrorNode;
      try {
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
      } finally {
        await handle.destroy();
      }
    });

    await withMarksEditor(
      "",
      ({ handle, view }) => {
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
        expect(() => handle.setMarkdown(REFUSED), "setMarkdown refuses the same span").toThrow(
          "Cannot match target parser"
        );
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

const LIST = "* first\n* second\n";

const QUOTED_CALLOUT = "> :::callout{#c1}\n> Body.\n> :::\n";

const MISSING_ID = 'typed block "callout" is missing blockId';

test("a document the headless writer refuses leaves none of its blocks in the next one written", async () => {
  const { schema, parseMarkdown, serializeMarkdown } = await createHeadlessProof({
    blockSchema: serverBlockSchema,
  });
  const refused = JSON.parse(JSON.stringify(parseMarkdown(QUOTED_CALLOUT)), (key, value) =>
    key === BLOCK_ID_ATTR ? null : value
  );
  expect(() => serializeMarkdown(schema.nodeFromJSON(refused))).toThrow(MISSING_ID);
  expect(serializeMarkdown(parseMarkdown(LIST))).toBe(LIST);
});

test("a document the page's writer refuses leaves none of its blocks in the next getMarkdown or copy", async () => {
  await withMarksEditor(
    "",
    ({ handle, view, ydoc }) => {
      const afterRefusal = (write: () => string): string => {
        handle.setMarkdown(QUOTED_CALLOUT);
        peerUpdate(ydoc, (fragment) =>
          childElement(childElement(fragment, 0), 0).removeAttribute(BLOCK_ID_ATTR)
        );
        expect(() => handle.getMarkdown()).toThrow(MISSING_ID);
        handle.setMarkdown(LIST);
        return write();
      };
      expect({
        getMarkdown: afterRefusal(() => handle.getMarkdown()),
        copy: afterRefusal(() => {
          view.dispatch(view.state.tr.setSelection(new AllSelection(view.state.doc)));
          return copySelection(view).text;
        }),
      }).toEqual({ getMarkdown: LIST, copy: LIST });
    },
    { blockSchema: serverBlockSchema }
  );
});

test("a suggestion's accept parses its soft break through the editor's parserCtx as an inline hard break", async () => {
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
