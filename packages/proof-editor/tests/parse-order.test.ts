import { afterEach, expect, spyOn, test } from "bun:test";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { ParserState, SerializerState } from "@milkdown/transformer";
import { accept, suggestReplace } from "proof-sdk-upstream/src/editor/plugins/marks";
import remarkParse from "remark-parse";
import remarkStringify from "remark-stringify";
import * as Y from "yjs";
import { type CreateProofEditorOptions, createProofEditor } from "../src/lib";
import { createHeadlessProof } from "../src/lib-headless.js";
import { remarkWithoutEmptyTexts } from "../src/without-empty-texts.js";
import { blocks, serverBlockSchema } from "./block-schema-fixture";
import { type CostShape, measuredRowCeilingMs, parsedWithinCostBounds } from "./cpu-time";
import { withDomWindow } from "./dom-window";
import { withMarksEditor } from "./marks-editor";

let sharedLoadError: unknown;
const shared = await import("../src/remark-plugins.js").catch((error: unknown) => {
  sharedLoadError = error;
  return null;
});

function sharedList(name: "MARKDOWN_REMARK_PLUGINS" | "SERIALIZER_REMARK_PLUGINS"): unknown[] {
  if (shared === null) {
    throw new Error(
      `src/remark-plugins.ts, which exports ${name}, did not load: ${sharedLoadError}`
    );
  }
  return [...shared[name]];
}

const spies: { mockRestore(): void }[] = [];
afterEach(() => {
  for (const spy of spies.splice(0)) spy.mockRestore();
});

function attacherLabels(): (attacher: unknown) => string {
  const labels = new Map<unknown, string>();
  const given = new Map<string, number>();
  return (attacher) => {
    const known = labels.get(attacher);
    if (known !== undefined) return known;
    const plugin = attacher as (...args: never[]) => unknown;
    const base = plugin.name || `anonymous ${plugin.toString().replace(/\s+/g, " ").slice(0, 60)}`;
    const count = (given.get(base) ?? 0) + 1;
    given.set(base, count);
    const label = count === 1 ? base : `${base}#${count}`;
    labels.set(attacher, label);
    return label;
  };
}

interface Processor {
  attachers: [unknown, ...unknown[]][];
}

function pluginsOf(
  processor: Processor,
  label: (attacher: unknown) => string,
  infrastructure: unknown[]
): string[] {
  return processor.attachers
    .map(([attacher]) => attacher)
    .filter((attacher) => !infrastructure.includes(attacher))
    .map(label);
}

async function builtBy<T>(
  create: { mock: { calls: unknown[][]; results: { value: unknown }[] } },
  what: string,
  act: () => T | Promise<T>
): Promise<[Processor, T, unknown]> {
  const before = create.mock.calls.length;
  const result = await act();
  const built = create.mock.calls.slice(before);
  if (built.length !== 1) {
    throw new Error(`UNKNOWN: ${what} built ${built.length} processors, not the one it reads with`);
  }
  return [built[0][1] as Processor, result, create.mock.results[before]?.value];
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

test("live editor remarkCtx and setMarkdown processors match headless parseProcessor plugins and order, and equal MARKDOWN_REMARK_PLUGINS", async () => {
  const parsers = spyOn(ParserState, "create");
  spies.push(parsers);
  const label = attacherLabels();
  const plugins = (processor: Processor) =>
    pluginsOf(processor, label, [remarkParse, remarkStringify]);

  const live = await withDomWindow(async (window) => {
    const root = window.document.body.appendChild(window.document.createElement("div"));
    const [remarkCtx, handle] = await builtBy(parsers, "createProofEditor", () =>
      createProofEditor(root as unknown as HTMLElement, liveEditorOptions())
    );
    try {
      const [setMarkdown] = await builtBy(parsers, "setMarkdown", () => handle.setMarkdown("x"));
      return { remarkCtx: plugins(remarkCtx), setMarkdown: plugins(setMarkdown) };
    } finally {
      await handle.destroy();
    }
  });
  const { parseMarkdown } = await createHeadlessProof({ blockSchema: serverBlockSchema });
  const [parseProcessor] = await builtBy(parsers, "parseMarkdown", () => parseMarkdown("x"));
  const headless = plugins(parseProcessor);

  expect(
    live,
    `the live editor's parsers register other remark plugins, or the same in another order, than the headless parser's ${headless.join(", ")}`
  ).toEqual({ remarkCtx: headless, setMarkdown: headless });
  const list = sharedList("MARKDOWN_REMARK_PLUGINS").map(label);
  expect(
    { ...live, headless },
    `a parser registers other remark plugins than MARKDOWN_REMARK_PLUGINS, ${list.join(", ")}`
  ).toEqual({ remarkCtx: list, setMarkdown: list, headless: list });
});

test("headless parseProcessor registers MARKDOWN_REMARK_PLUGINS in order across every policy combination", async () => {
  const parsers = spyOn(ParserState, "create");
  spies.push(parsers);
  const label = attacherLabels();

  const registered: Record<string, string[]> = {};
  for (const readOnly of [false, true]) {
    for (const blockSchema of [serverBlockSchema, undefined]) {
      const { parseMarkdown } = await createHeadlessProof({ blockSchema, readOnly });
      for (const softBreaks of ["space", "line"] as const) {
        for (const rawHtml of ["refuse", "text"] as const) {
          const policy = `readOnly=${readOnly} blockSchema=${blockSchema ? "present" : "absent"} softBreaks=${softBreaks} rawHtml=${rawHtml}`;
          const [processor] = await builtBy(parsers, `parseMarkdown with ${policy}`, () =>
            parseMarkdown("x", softBreaks, rawHtml)
          );
          registered[policy] = pluginsOf(processor, label, [remarkParse, remarkStringify]);
        }
      }
    }
  }

  expect(Object.keys(registered), "the combinations the row reads").toHaveLength(16);
  const list = sharedList("MARKDOWN_REMARK_PLUGINS").map(label);
  expect(
    registered,
    `a policy's parser registers other remark plugins than MARKDOWN_REMARK_PLUGINS, ${list.join(", ")}`
  ).toEqual(Object.fromEntries(Object.keys(registered).map((policy) => [policy, list])));
});

test("headless serializeProcessor syntax extensions follow the parser plugin order and equal SERIALIZER_REMARK_PLUGINS", async () => {
  const parsers = spyOn(ParserState, "create");
  const serializers = spyOn(SerializerState, "create");
  spies.push(parsers, serializers);
  const label = attacherLabels();

  const [serializeProcessor, { parseMarkdown, serializeMarkdown }] = await builtBy(
    serializers,
    "createHeadlessProof",
    () => createHeadlessProof({ blockSchema: serverBlockSchema })
  );
  const [parseProcessor, doc] = await builtBy(parsers, "parseMarkdown", () => parseMarkdown("x"));
  serializeMarkdown(doc);
  const parser = pluginsOf(parseProcessor, label, [remarkParse, remarkStringify]);
  const serializer = pluginsOf(serializeProcessor, label, [
    remarkStringify,
    remarkWithoutEmptyTexts,
  ]);

  expect(
    serializer,
    `the headless serializer registers its syntax extensions in another order than its parser, which registers ${parser.join(", ")}`
  ).toEqual(parser.filter((plugin) => serializer.includes(plugin)));
  expect(serializer, "the headless serializer registers other syntax extensions").toEqual(
    sharedList("SERIALIZER_REMARK_PLUGINS").map(label)
  );
});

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
      const [, handle, built] = await builtBy(parsers, "createProofEditor", () =>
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
