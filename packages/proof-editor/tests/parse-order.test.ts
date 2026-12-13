/**
 * The live editor (`src/lib.ts`) and the headless engine (`src/lib-headless.ts`) read Markdown
 * through one list of remark plugins, in one order: a plugin one of them registers and the other
 * does not, or registers at another place, reads the same body as another document in the page
 * than in every surface the engine serves. The first rows read the processors each side really
 * builds, through `ParserState.create` and `SerializerState.create` of `@milkdown/transformer`,
 * which Milkdown's own parser and serializer plugins call too, and compare their attachers: the
 * plugin functions, in the order they were registered. The list's steps that take a mode are one
 * plugin each in every parse, so the next row holds what each mode reads, through the parses that
 * register it, and the last what a suggestion's accept reads through the editor's shared parser.
 */

import { afterEach, expect, spyOn, test } from "bun:test";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import type { EditorView } from "@milkdown/kit/prose/view";
import { ParserState, SerializerState } from "@milkdown/transformer";
import { accept, suggestReplace } from "proof-sdk-upstream/src/editor/plugins/marks";
import remarkParse from "remark-parse";
import remarkStringify from "remark-stringify";
import { createHeadlessProof } from "../src/lib-headless.js";
import { remarkWholeCharacterReferences } from "../src/whole-character-references.js";
import { remarkWithoutEmptyTexts } from "../src/without-empty-texts.js";
import { blocks, serverBlockSchema } from "./block-schema-fixture";
import { type CostShape, measuredRowCeilingMs, parsedWithinCostBounds } from "./cpu-time";
import { withMarksEditor } from "./marks-editor";
import { refusalsWhileTextRefused } from "./refused-parser";

// Loaded rather than imported, so this file also runs on a tree that has no shared list yet, and
// fails there on what the parsers register rather than on the import.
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

/**
 * A label for each attacher, for a failure to read: its function name, or the start of its source
 * for an anonymous one. A second function under a label already given takes `#2`, so two equal
 * labels are always one function.
 */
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

/** The labels of the remark plugins `processor` registers, in order, less `infrastructure`. */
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

/**
 * Runs `act`, and answers what it answered with the one processor it built a parser or serializer
 * over, read from `create`'s calls, and what `create` built over it. Any other count is a build
 * this row does not know how to read.
 */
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

/** Accepts, in `view`, a suggestion that replaces the document's `old` with `markdown`:
 *  `proof-sdk-upstream`'s marks plugin parses it with the parser the editor hands it, `parserCtx`
 *  (`setDefaultMarkdownParser` in src/lib.ts). */
function acceptReplacingOld(view: EditorView, markdown: string): void {
  const suggestion = suggestReplace(view, "old", "human:bob", markdown, { from: 1, to: 4 });
  if (suggestion === null) throw new Error("the suggestion was not written");
  if (!accept(view, suggestion.id)) throw new Error("the suggestion was not accepted");
}

test("live editor parserCtx and setMarkdown processors match headless parseProcessor plugins and order, and equal MARKDOWN_REMARK_PLUGINS", async () => {
  const parsers = spyOn(ParserState, "create");
  spies.push(parsers);
  const label = attacherLabels();
  const plugins = (processor: Processor) =>
    pluginsOf(processor, label, [remarkParse, remarkStringify]);

  let live: { parserCtx: string[]; setMarkdown: string[] } | undefined;
  await withMarksEditor(
    "old\n",
    async ({ handle, view }) => {
      // The editor's engine builds the parser of a pair of policies at its first parse with that
      // pair: `parserCtx`'s at a suggestion's accept, `setMarkdown`'s at its first import.
      const [parserCtx] = await builtBy(parsers, "a suggestion's accept", () =>
        acceptReplacingOld(view, "x")
      );
      const [setMarkdown] = await builtBy(parsers, "setMarkdown", () => handle.setMarkdown("x"));
      live = { parserCtx: plugins(parserCtx), setMarkdown: plugins(setMarkdown) };
    },
    { blockSchema: serverBlockSchema }
  );
  const { parseMarkdown } = await createHeadlessProof({ blockSchema: serverBlockSchema });
  const [parseProcessor] = await builtBy(parsers, "parseMarkdown", () => parseMarkdown("x"));
  const headless = plugins(parseProcessor);

  expect(
    live,
    `the live editor's parsers register other remark plugins, or the same in another order, than the headless parser's ${headless.join(", ")}`
  ).toEqual({ parserCtx: headless, setMarkdown: headless });
  const list = sharedList("MARKDOWN_REMARK_PLUGINS").map(label);
  expect(
    { ...live, headless },
    `a parser registers other remark plugins than MARKDOWN_REMARK_PLUGINS, ${list.join(", ")}`
  ).toEqual({ parserCtx: list, setMarkdown: list, headless: list });
});

test("headless parseProcessor registers MARKDOWN_REMARK_PLUGINS in order across every policy combination", async () => {
  const parsers = spyOn(ParserState, "create");
  spies.push(parsers);
  const label = attacherLabels();

  // One engine for each pair of construction options, and a parser of each for each pair of parse
  // policies, as `parseMarkdown` builds one per pair.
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

  const { parseMarkdown, serializeMarkdown } = await createHeadlessProof({
    blockSchema: serverBlockSchema,
  });
  const [parseProcessor, doc] = await builtBy(parsers, "parseMarkdown", () => parseMarkdown("x"));
  // The writer is built at the first write, and again after a write that threw (./lib-headless.ts).
  const [serializeProcessor] = await builtBy(serializers, "the first serializeMarkdown", () =>
    serializeMarkdown(doc)
  );
  const parser = pluginsOf(parseProcessor, label, [remarkParse, remarkStringify]);
  const serializer = pluginsOf(serializeProcessor, label, [
    remarkStringify,
    remarkWithoutEmptyTexts,
    remarkWholeCharacterReferences,
  ]);

  expect(
    serializer,
    `the headless serializer registers its syntax extensions in another order than its parser, which registers ${parser.join(", ")}`
  ).toEqual(parser.filter((plugin) => serializer.includes(plugin)));
  expect(serializer, "the headless serializer registers other syntax extensions").toEqual(
    sharedList("SERIALIZER_REMARK_PLUGINS").map(label)
  );
});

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
        const [, , built] = await builtBy(parsers, "a suggestion's accept", () =>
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
