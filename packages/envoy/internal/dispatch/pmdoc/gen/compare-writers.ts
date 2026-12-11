// compare-writers.ts - every pmdoc fixture, and every editor state of editor-states.ts, written by
// each of this repository's Markdown writers at two checkouts, and each block whose writing
// changed between them, classified by the shapes the head may write otherwise.
//
//   bun run gen/compare-writers.ts --base <checkout> --head <checkout> [--fixtures <file>]
//
// Run it from pmdoc. Each checkout is the root of a checkout of this repository with its
// dependencies installed (`bun install`); Go must be on PATH. The base is the commit the head
// changes, checked out on its own.
//
// What it compares. The entries are the head's testdata/fixtures.json, or the file --fixtures
// names, in the same shape (only each entry's name and pm_json are read), and after them trees no
// Markdown reads back as: the entries of `unparsedFixtures` below, and each state of
// editor-states.ts under its name, a seed and one edit made once, in the head's live editor, at
// run time, whose document JSON both checkouts' writers take. Each top-level block of each entry's
// tree is put in a document of its own, and each of those documents, and each entry's whole
// document, is written by three writers, once with the base checkout's code and once with the
// head's:
//   go        pmdoc.Render, through render_blocks_test.go's TestRenderBlocks, which runs with
//             `go test` in the checkout's pmdoc;
//   headless  the Proof editor's headless engine (createHeadlessProof, src/lib-headless.ts), which
//             gen.ts writes the fixtures' rendered_by_milkdown with;
//   live      the Proof editor's live editor (createProofEditor, src/lib.ts), whose getMarkdown is
//             what a person's browser stores.
// Each checkout's Proof editor is imported by absolute path, so it resolves its own dependencies.
//
// How it classifies. The head may change how six shapes are written, and nothing else:
//   empty-first-paragraph    a list item whose first child is an empty paragraph and that holds
//                            another block after it;
//   quote-line               a paragraph or a heading inside a quote, at any depth, whose last
//                            text ends in a line feed followed only by whitespace;
//   end-break                a paragraph's or a heading's final run of hard breaks;
//   space-only-text          a text of U+0020 spaces or U+0009 tabs alone making up a whole mark
//                            (nested marks included), at a textblock's edge or after a hard
//                            break, or making up a task's first paragraph;
//   block-after-empty-item   a list item that holds a list whose last item holds only an empty
//                            paragraph (as Go's endsInEmptyItem), followed by another block;
//   block-after-a-container  a list item that holds a table, or a quote or a list that ends in a
//                            paragraph holding something (directly, or in a quote or a list it
//                            ends in, as Go's blockEndsInParagraph), followed by another block.
// A document's neutralized copy has the shapes taken out everywhere in it: each qualifying text
// of spaces or tabs alone is replaced by the word `neutral`, keeping its marks; then each final
// run of hard breaks and each quote line's whitespace, line feed included, is taken off (its text dropped
// where nothing is left); then each empty first paragraph is given `neutral`, a task's among
// them; then each empty item that ends a list before another block is given that word too; then
// each item that holds a block after a container is made spread, and its list, so every writer
// writes a blank line between its blocks at base and head alike. A document holds the shapes
// these passes find in the tree the earlier passes left: a first paragraph of hard breaks alone
// becomes an empty first paragraph, and a list whose empty last item is given words ends in a
// paragraph holding something, so the block after it is a block after a container. A block whose
// writing differs between base and head is, for each writer:
//   <shapes>  when it holds one or more shapes, the head writes Markdown for it and for its
//             neutralized copy, and that copy is written alike at base and head: the names of the
//             shapes it holds, joined with "+" in the order above (a base refusal the head writes
//             is classed so too);
//   other     when it holds none, the head refuses it or its neutralized copy, or that copy
//             differs too, which is what the comparison is there to catch.
// A block written alone does not show a writer's choice that rests on the block before it (the
// marker of a list after a list, the lines between two blocks), so each entry's whole document is
// compared too, by the same rule: a whole writing that fails it is listed as block "whole", class
// other.
//
// It prints one line per differing block: its entry, block, writer and class, base's and head's
// writings, and its neutralized copy's two writings where it is other but holds a shape. Then a
// count per writer and class. When any block is other, it then lists each such block and exits 1.
// Otherwise its last lines list, for each class, each block whose writing changed in it, with the
// writers that changed it, and it exits 0.
import {
  copyFileSync,
  existsSync,
  mkdtempSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import type * as Live from "@legion/proof-editor";
import type * as DocumentJSONModule from "@legion/proof-editor/document-json";
import type { DocumentJSON } from "@legion/proof-editor/document-json";
import type * as Headless from "@legion/proof-editor/headless";
import { Window } from "happy-dom";
import type * as YProsemirror from "y-prosemirror";
import type * as Yjs from "yjs";
import { parseScriptArgs } from "./args.ts";
import {
  type EditorState,
  editorStates,
  makeEdit,
  type TextSelectionClass,
} from "./editor-states.ts";

const usage =
  "usage: bun run gen/compare-writers.ts --base <checkout> --head <checkout> [--fixtures <file>]";
const { values } = parseScriptArgs(usage, {
  options: { base: { type: "string" }, head: { type: "string" }, fixtures: { type: "string" } },
  allowPositionals: false,
});
if (values.base === undefined || values.head === undefined) {
  console.error(usage);
  process.exit(2);
}
const checkouts = { base: resolve(values.base), head: resolve(values.head) };

type Rendering = { markdown: string } | { error: string };
type Writer = "go" | "headless" | "live";
const writers: Writer[] = ["go", "headless", "live"];
/** The shapes whose writing the head may change, in the order a class names them. */
const shapes = [
  "empty-first-paragraph",
  "quote-line",
  "end-break",
  "space-only-text",
  "block-after-empty-item",
  "block-after-a-container",
] as const;
type Shape = (typeof shapes)[number];

const pmdocPath = (checkout: string, ...path: string[]) =>
  join(checkout, "packages", "envoy", "internal", "dispatch", "pmdoc", ...path);

/** Writes each document in turn, a throw being that document's rendering. */
async function renderEach(
  documents: DocumentJSON[],
  write: (doc: DocumentJSON) => string | Promise<string>
): Promise<Rendering[]> {
  const renderings: Rendering[] = [];
  for (const doc of documents) {
    try {
      renderings.push({ markdown: await write(doc) });
    } catch (error) {
      renderings.push({ error: String(error) });
    }
  }
  return renderings;
}

// The Go writer: TestRenderBlocks in pmdoc's render_blocks_test.go, this script's companion, run
// the way differential.sh runs differential_test.go. A checkout older than the script does not
// have it: that checkout runs this script's copy, put in its pmdoc so that it compiles against
// that checkout's own pmdoc, and removed again however the run ends.
const renderTest = "render_blocks_test.go";
const ownRenderTest = join(import.meta.dir, "..", renderTest);

async function renderWithGo(checkout: string, documents: DocumentJSON[]): Promise<Rendering[]> {
  const pmdoc = pmdocPath(checkout);
  const test = join(pmdoc, renderTest);
  const scratch = mkdtempSync(join(tmpdir(), "compare-writers-"));
  let copied = false;
  const cleanUp = () => {
    if (copied) {
      copied = false;
      rmSync(test, { force: true });
      console.error(`removed ${test}`);
    }
    rmSync(scratch, { recursive: true, force: true });
  };
  // A signal ends the process without running `finally`, so an interrupted run cleans up here.
  const interrupted = () => {
    cleanUp();
    process.exit(130);
  };
  process.once("SIGINT", interrupted).once("SIGTERM", interrupted);
  try {
    if (!existsSync(test)) {
      copyFileSync(ownRenderTest, test);
      copied = true;
      console.error(`copied ${ownRenderTest} to ${test} for this run`);
    }
    const input = join(scratch, "documents.json");
    const output = join(scratch, "renderings.json");
    writeFileSync(input, JSON.stringify(documents));
    // -count=1: a cached pass would run no test and write no renderings.
    const run = Bun.spawn(["go", "test", "-count=1", "-run", "^TestRenderBlocks$", "."], {
      cwd: pmdoc,
      env: {
        ...process.env,
        GOFLAGS: "-p=2",
        GOMAXPROCS: "2",
        PMDOC_RENDER_BLOCKS_IN: input,
        PMDOC_RENDER_BLOCKS_OUT: output,
      },
      stdout: "pipe",
      stderr: "inherit",
    });
    const [log, status] = await Promise.all([new Response(run.stdout).text(), run.exited]);
    if (status !== 0)
      throw new Error(`go test -run '^TestRenderBlocks$' in ${pmdoc} exited ${status}:\n${log}`);
    const results: { markdown: string; error?: string }[] = JSON.parse(
      readFileSync(output, "utf8")
    );
    return results.map((result) =>
      result.error === undefined ? { markdown: result.markdown } : { error: result.error }
    );
  } finally {
    process.off("SIGINT", interrupted).off("SIGTERM", interrupted);
    cleanUp();
  }
}

/**
 * The two Proof editor writers of one checkout, its headless engine's reader, which builds
 * `unparsedFixtures`, and its live editor's edit, which makes the editor states. Its modules are
 * imported by a path known only at run time, so the imports cannot be static; the types are the
 * head's.
 *
 * Both writers take a fixture's JSON as the headless engine's parse built it, through
 * `documentFromJSON`: `Schema.nodeFromJSON` refuses an attribute that parse writes (an image's
 * null title, src/document-json.ts).
 */
async function proofWriters(checkout: string, window: Window) {
  const proofEditor = join(checkout, "packages", "proof-editor");
  const { createHeadlessProof }: typeof Headless = await import(
    join(proofEditor, "src", "lib-headless.ts")
  );
  const { documentFromJSON }: typeof DocumentJSONModule = await import(
    join(proofEditor, "src", "document-json.ts")
  );
  const { createProofEditor }: typeof Live = await import(join(proofEditor, "src", "lib.ts"));
  // The checkout's own Yjs, y-prosemirror and prosemirror-state, the ones its editor binds: a
  // Y.Doc of another copy fails Yjs's constructor checks, and a selection of another copy is no
  // caret to the editor's commands. Two checkouts load two copies, so Yjs warns that it "was
  // already imported"; each editor only ever meets its own.
  const { Doc }: typeof Yjs = await import(Bun.resolveSync("yjs", proofEditor));
  const { prosemirrorToYXmlFragment }: typeof YProsemirror = await import(
    Bun.resolveSync("y-prosemirror", proofEditor)
  );
  const { TextSelection }: { TextSelection: TextSelectionClass } = await import(
    Bun.resolveSync("@milkdown/kit/prose/state", proofEditor)
  );
  const blockSchema = JSON.parse(
    readFileSync(pmdocPath(checkout, "schema", "blocks.json"), "utf8")
  );
  const engine = await createHeadlessProof({ blockSchema });

  /**
   * Runs `run` on a fresh live editor over `ydoc`, built as tests/marks-editor.ts builds one:
   * Dispatch's margin configuration, over a Y.Doc seeded with the document, as a browser's editor
   * is seeded from the stored one. Only the window is shared.
   */
  async function withEditor<T>(
    ydoc: Yjs.Doc,
    proofMarks: boolean,
    run: (handle: Live.ProofEditorHandle) => T
  ): Promise<T> {
    const root = window.document.createElement("div");
    window.document.body.appendChild(root);
    try {
      const handle = await createProofEditor(root as unknown as HTMLElement, {
        heatMapMode: "hidden",
        onMarkClick: () => {},
        onMarkHover: () => {},
        user: { color: "#0369a1", name: "alice" },
        ydoc,
        blockSchema,
        proofMarks,
      });
      try {
        return run(handle);
      } finally {
        await handle.destroy();
      }
    } finally {
      root.remove();
    }
  }

  return {
    read: (markdown: string) => engine.parseMarkdown(markdown).toJSON() as DocumentJSON,
    headless: (documents: DocumentJSON[]) =>
      renderEach(documents, (doc) =>
        engine.serializeMarkdown(documentFromJSON(engine.schema, doc))
      ),
    live: (documents: DocumentJSON[]) =>
      renderEach(documents, (doc) => {
        const ydoc = new Doc();
        prosemirrorToYXmlFragment(
          documentFromJSON(engine.schema, doc),
          ydoc.getXmlFragment("prosemirror")
        );
        return withEditor(ydoc, true, (handle) => handle.getMarkdown());
      }),
    // An editor state: its seed read by the headless engine into a Y.Doc, a live editor over it,
    // and its edit made there. The editor writes no proof marks of its own, so the text an edit
    // types carries no authorship mark, which every writer would write as markup around it.
    edited: (state: EditorState) => {
      const ydoc = new Doc();
      prosemirrorToYXmlFragment(
        engine.parseMarkdown(state.seed),
        ydoc.getXmlFragment("prosemirror")
      );
      return withEditor(ydoc, false, (handle) => {
        makeEdit(handle.view, state.edit, TextSelection);
        return handle.view.state.doc.toJSON() as DocumentJSON;
      });
    },
  };
}

const isList = (node: DocumentJSON | undefined) =>
  node?.type === "bullet_list" || node?.type === "ordered_list";

/** `node` holding `content`, and no content at all where that is empty, as Node.toJSON writes a
 *  node with no children. */
function withContent(node: DocumentJSON, content: readonly DocumentJSON[]): DocumentJSON {
  const { content: _, ...rest } = node;
  return content.length > 0 ? { ...rest, content } : rest;
}

/** `node` with `rewrite` made of each node in it, each node's children before it; `quoted` is
 *  whether a quote stands around the node. */
function rewriteTree(
  node: DocumentJSON,
  rewrite: (node: DocumentJSON, quoted: boolean) => DocumentJSON,
  quoted = false
): DocumentJSON {
  const inner = quoted || node.type === "blockquote";
  const content = node.content?.map((child) => rewriteTree(child, rewrite, inner));
  return rewrite(content === undefined ? node : { ...node, content }, quoted);
}

/** Whether `block` ends in a paragraph that holds something, directly or in a quote or a list it
 *  ends in, which a line of text right after it would continue: blockEndsInParagraph in Go's
 *  render_list_spacing.go. */
function endsInParagraph(block: DocumentJSON | undefined): boolean {
  if (isList(block)) return endsInParagraph(block?.content?.at(-1)?.content?.at(-1));
  if (block?.type === "blockquote") return endsInParagraph(block.content?.at(-1));
  return block?.type === "paragraph" && Boolean(block.content?.length);
}

/** Whether list item `item` holds a block after a container: a table, or a quote or a list that
 *  ends in a paragraph holding something, followed by another block. */
function holdsBlockAfterContainer(item: DocumentJSON): boolean {
  const blocks = item.content ?? [];
  return blocks.some(
    (block, index) =>
      index < blocks.length - 1 &&
      (block.type === "table" ||
        ((block.type === "blockquote" || isList(block)) && endsInParagraph(block)))
  );
}

/** Whether `block` is a list whose last item holds only an empty paragraph: endsInEmptyItem in Go's
 *  render_list_spacing.go. */
function endsInEmptyItem(block: DocumentJSON): boolean {
  const last = isList(block) ? block.content?.at(-1)?.content : undefined;
  return last?.length === 1 && last[0]?.type === "paragraph" && !last[0].content?.length;
}

const trailingLineFeed = /\n\s*$/u;

/** Neutralize only whitespace whose placement changes its writing: a whole mark, a line's edge,
 *  or a task's entire first paragraph. A mark's span includes adjacent texts with nested marks. */
function neutralizeSpaces(node: DocumentJSON, found: Set<Shape>, taskWords = false): DocumentJSON {
  const children = node.content;
  if (!children) return node;
  const textblock = node.type === "paragraph" || node.type === "heading";
  const task = node.type === "list_item" && typeof node.attrs?.checked === "boolean";
  const wholeTaskText =
    taskWords &&
    children.every((child) => child.type === "text" && /^[ \t]+$/.test(child.text ?? ""));
  const content = children.map((child, index) => {
    if (textblock && child.type === "text" && /^[ \t]+$/.test(child.text ?? "")) {
      const wholeMark = child.marks?.some((mark) => {
        const carries = (other: DocumentJSON) =>
          other.marks?.some(
            (candidate) =>
              candidate.type === mark.type &&
              JSON.stringify(candidate.attrs) === JSON.stringify(mark.attrs)
          );
        let start = index;
        while (start > 0 && carries(children[start - 1])) start--;
        for (let at = start; at < children.length && carries(children[at]); at++) {
          if (children[at].type !== "text" || !/^[ \t]+$/.test(children[at].text ?? ""))
            return false;
        }
        return true;
      });
      if (
        wholeMark ||
        wholeTaskText ||
        index === 0 ||
        index === children.length - 1 ||
        children[index - 1].type === "hardbreak"
      ) {
        found.add("space-only-text");
        return { ...child, text: "neutral" };
      }
    }
    return neutralizeSpaces(child, found, task && index === 0);
  });
  return { ...node, content };
}

/**
 * `doc` with every shape taken out, and the shapes it holds, in their order. The head may change
 * how the shapes are written and nothing else, so the rest of the document, written in this copy,
 * must not change: a block whose copy changes is other, though it holds a shape.
 */
function neutralized(doc: DocumentJSON): { doc: DocumentJSON; shapes: Shape[] } {
  const held = new Set<Shape>();
  let neutral = neutralizeSpaces(doc, held);
  // End breaks and quote lines can expose another final break or quote line.
  neutral = rewriteTree(neutral, (node, quoted) => {
    const textblock = node.type === "paragraph" || node.type === "heading";
    const original = node.content ?? [];
    let content = original;
    for (;;) {
      const last = content.at(-1);
      if (textblock && last?.type === "hardbreak") {
        held.add("end-break");
        content = content.slice(0, -1);
      } else if (
        quoted &&
        textblock &&
        last?.type === "text" &&
        trailingLineFeed.test(last.text ?? "")
      ) {
        held.add("quote-line");
        const text = (last.text ?? "").replace(trailingLineFeed, "");
        content = text === "" ? content.slice(0, -1) : [...content.slice(0, -1), { ...last, text }];
      } else break;
    }
    return content === original ? node : withContent(node, content);
  });
  neutral = rewriteTree(neutral, (node) => {
    const [first, ...blocks] = node.content ?? [];
    if (
      node.type !== "list_item" ||
      first?.type !== "paragraph" ||
      first.content?.length ||
      blocks.length === 0
    )
      return node;
    held.add("empty-first-paragraph");
    const words = { ...first, content: [{ type: "text", text: "neutral" }] };
    return { ...node, content: [words, ...blocks] };
  });
  // Each empty item that ends a list before another block of its item is given the word too, so
  // that its list ends in a paragraph holding something, which the next pass takes.
  neutral = rewriteTree(neutral, (node) => {
    const blocks = node.content ?? [];
    const endsBeforeBlock = (block: DocumentJSON, index: number) =>
      index < blocks.length - 1 && endsInEmptyItem(block);
    if (node.type !== "list_item" || !blocks.some(endsBeforeBlock)) return node;
    held.add("block-after-empty-item");
    const content = blocks.map((list, index) => {
      if (!endsBeforeBlock(list, index)) return list;
      const items = list.content ?? [];
      const empty = items.slice(-1).map((item) => ({
        ...item,
        content: item.content?.map((paragraph) => ({
          ...paragraph,
          content: [{ type: "text", text: "neutral" }],
        })),
      }));
      return { ...list, content: [...items.slice(0, -1), ...empty] };
    });
    return { ...node, content };
  });
  // Each item that holds a block after a container is made spread at the list that holds it, so
  // that the list is made spread too.
  neutral = rewriteTree(neutral, (node) => {
    if (!isList(node) || !node.content?.some(holdsBlockAfterContainer)) return node;
    held.add("block-after-a-container");
    const content = node.content.map((item) =>
      holdsBlockAfterContainer(item) ? { ...item, attrs: { ...item.attrs, spread: true } } : item
    );
    return { ...node, attrs: { ...node.attrs, spread: true }, content };
  });
  return { doc: neutral, shapes: shapes.filter((shape) => held.has(shape)) };
}

const show = (rendering: Rendering) =>
  "error" in rendering
    ? `error ${JSON.stringify(rendering.error)}`
    : JSON.stringify(rendering.markdown);

// One happy-dom window serves every editor of both checkouts; it is the global one, as
// tests/dom-window.ts installs it, with its KeyboardEvent: the editor draws from
// `globalThis.document`, and its task and link keydown handlers ask whether an event is a
// `KeyboardEvent`.
const window = new Window();
Object.assign(globalThis, {
  document: window.document,
  window,
  KeyboardEvent: window.KeyboardEvent,
});
const proof = {
  base: await proofWriters(checkouts.base, window),
  head: await proofWriters(checkouts.head, window),
};

const fixturesPath = values.fixtures
  ? resolve(values.fixtures)
  : pmdocPath(checkouts.head, "testdata", "fixtures.json");
type Fixture = { name: string; pm_json: DocumentJSON };
const fixtures: Fixture[] = JSON.parse(readFileSync(fixturesPath, "utf8"));

// The editor's Enter and Tab make tight lists.
const tight = (node: DocumentJSON): DocumentJSON => ({
  ...node,
  ...(node.attrs !== undefined && "spread" in node.attrs
    ? { attrs: { ...node.attrs, spread: false } }
    : {}),
  ...(node.content === undefined ? {} : { content: node.content.map(tight) }),
});

/** `node` with each text `X` taken out of its paragraph. */
function emptied(node: DocumentJSON): DocumentJSON {
  if (node.content === undefined) return node;
  return withContent(node, node.content.filter((child) => child.text !== "X").map(emptied));
}

// Entries no Markdown reads back as, compared after the fixtures. The head's engine reads each one
// and makes its lists tight, and each text `X` is then taken out, so the task it opens is emptied,
// as when a person deletes a task's words: no Markdown reads an empty task back as a task. Each
// emptied task holds a code block, a quote or a footnote definition after its empty paragraph,
// first as a task list's second item and then as the first item of a sublist under words: an
// empty first paragraph, in a task.
const unparsedFixtures: { name: string; markdown: string }[] = [
  {
    name: "emptied-task-items-before-a-block",
    markdown: [
      "- [ ] A\n- [ ] X\n  ```\n  x\n  ```\n",
      "- [ ] B\n- [ ] X\n  > q\n",
      "- [ ] C[^n]\n- [ ] X\n  [^n]: note\n",
      "- P\n  - [ ] X\n    ```\n    x\n    ```\n",
      "- P\n  - [ ] X\n    > q\n",
      "- P[^m]\n  - [ ] X\n    [^m]: note\n",
    ].join("\nNext.\n\n"),
  },
];
for (const { name, markdown } of unparsedFixtures)
  fixtures.push({ name, pm_json: emptied(tight(proof.head.read(markdown))) });

// The editor states, after them: each made once, in the head's live editor, and written by both
// checkouts' writers as its JSON stands.
const editing = performance.now();
for (const state of editorStates)
  fixtures.push({ name: state.name, pm_json: await proof.head.edited(state) });
console.error(
  `editor states: ${editorStates.length} made in ${((performance.now() - editing) / 1000).toFixed(1)} s`
);

// Every document written, in one list each writer takes whole: per entry its whole document, then
// each of its blocks alone, and the neutralized copy of each that holds a shape. A document is
// written once however many units hold it (an entry of one block is that block's document too).
// Every block of every entry is written, not only the blocks of an entry whose whole writing
// differs: a run makes the editor states in about 20 s and writes about 4,400 documents per
// checkout in about a minute, most of it in the live editor (a fresh editor for each), and each
// checkout's `go test` takes 3 s with its build cached.
type Unit = {
  entry: string;
  block: number | "whole";
  doc: number;
  shapes: Shape[];
  neutral?: number;
};
const documents: DocumentJSON[] = [];
const documentIndex = new Map<string, number>();
/** The index of `doc` in `documents`, which it joins the first time it is seen. */
function documentAt(doc: DocumentJSON): number {
  const key = JSON.stringify(doc);
  let index = documentIndex.get(key);
  if (index === undefined) {
    index = documents.push(doc) - 1;
    documentIndex.set(key, index);
  }
  return index;
}
const units: Unit[] = fixtures.flatMap(({ name, pm_json }) =>
  [
    { block: "whole" as const, doc: pm_json },
    ...(pm_json.content ?? []).map((block, index) => ({
      block: index,
      doc: { type: "doc", content: [block] },
    })),
  ].map(({ block, doc }) => {
    const neutral = neutralized(doc);
    return {
      entry: name,
      block,
      doc: documentAt(doc),
      shapes: neutral.shapes,
      neutral: neutral.shapes.length > 0 ? documentAt(neutral.doc) : undefined,
    };
  })
);

const renderings = {} as Record<Writer, { base: Rendering[]; head: Rendering[] }>;
for (const writer of writers) {
  const sides = {} as { base: Rendering[]; head: Rendering[] };
  for (const side of ["base", "head"] as const) {
    const started = performance.now();
    sides[side] =
      writer === "go"
        ? await renderWithGo(checkouts[side], documents)
        : await proof[side][writer](documents);
    const seconds = ((performance.now() - started) / 1000).toFixed(1);
    console.error(`${writer} ${side}: ${documents.length} documents in ${seconds} s`);
  }
  renderings[writer] = sides;
}
await window.happyDOM.close();

// Each writer's count of the blocks in each class.
const counts = Object.fromEntries(writers.map((writer) => [writer, new Map<string, number>()]));
// Blocks a writer refuses at both checkouts alike: no difference, but nothing compared either.
const refusedByBoth: Record<Writer, number> = { go: 0, headless: 0, live: 0 };
const failures: string[] = [];
// Each class but other: each block it changes, with the writers that change it, in the order
// listed.
const changed = new Map<string, Map<string, Writer[]>>();
// Each writer's blocks are listed first, then its whole documents, as their units stand in order.
const blocksFirst = [...units].sort(
  (left, right) => Number(left.block === "whole") - Number(right.block === "whole")
);
for (const writer of writers) {
  const { base, head } = renderings[writer];
  for (const unit of blocksFirst) {
    const { doc, neutral } = unit;
    if (show(base[doc]) === show(head[doc])) {
      if ("error" in base[doc] && unit.block !== "whole") refusedByBoth[writer]++;
      continue;
    }
    const kind =
      neutral !== undefined &&
      "markdown" in head[doc] &&
      "markdown" in head[neutral] &&
      show(base[neutral]) === show(head[neutral])
        ? unit.shapes.join("+")
        : "other";
    // A whole document is listed only when it fails: each of its blocks that changed is listed.
    if (unit.block === "whole" && kind !== "other") continue;
    counts[writer].set(kind, (counts[writer].get(kind) ?? 0) + 1);
    // A block holding a shape that is other shows its neutralized copy's writings too.
    const neutralChange =
      neutral !== undefined && kind === "other"
        ? ` neutralized base ${show(base[neutral])} head ${show(head[neutral])}`
        : "";
    const name = `${unit.entry} block ${unit.block}`;
    console.log(
      `${name} ${writer} ${kind} base ${show(base[doc])} head ${show(head[doc])}${neutralChange}`
    );
    if (kind === "other") failures.push(`${name} (${writer})`);
    else {
      const inClass = changed.get(kind) ?? new Map<string, Writer[]>();
      inClass.set(name, [...(inClass.get(name) ?? []), writer]);
      changed.set(kind, inClass);
    }
  }
}

/** A class's place in the order its shapes take in `shapes`. */
const classOrder = (kind: string) =>
  kind
    .split("+")
    .map((shape) => shapes.indexOf(shape as Shape))
    .join(",");
const classes = [...changed.keys()].sort((left, right) =>
  classOrder(left).localeCompare(classOrder(right))
);
const blocks = units.filter((unit) => unit.block !== "whole");
const holding = shapes.map(
  (shape) => `${shape} ${blocks.filter((unit) => unit.shapes.includes(shape)).length}`
);
console.log(
  `\nsummary: ${blocks.length} blocks of ${fixtures.length} entries (${editorStates.length} of them editor states), holding each shape: ${holding.join(", ")}`
);
console.log(`  base ${checkouts.base}\n  head ${checkouts.head}`);
for (const writer of writers) {
  const line = [...classes, "other"]
    .map((kind) => `${kind} ${counts[writer].get(kind) ?? 0}`)
    .join(", ");
  console.log(`  ${writer}: ${line}; refused at both: ${refusedByBoth[writer]}`);
}
if (failures.length > 0) {
  console.log(
    `\nFAIL: ${failures.length} changed other than in a block that holds a shape, written alike at base and head once the shapes are taken out:`
  );
  for (const failure of failures) console.log(`  ${failure}`);
  process.exit(1);
}
console.log(
  "\nOK: every change is in a block that holds a shape, written alike at base and head once the shapes are taken out. The blocks each class changes:"
);
for (const kind of classes) {
  const inClass = changed.get(kind) ?? new Map<string, Writer[]>();
  console.log(`  ${kind}: ${inClass.size} blocks`);
  for (const [name, changers] of inClass) console.log(`    ${name} (${changers.join(", ")})`);
}
process.exit(0);
