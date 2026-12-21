// Regenerate fixtures.json, splices.json, task-form-near.json, task-form-live.json,
// task-form-paste.json, typed-fence-lines.json, testdata/engine-answers.json,
// testdata/plan-with-pull-request.json and schema/editor-node-names.json from the browser editor.
// The staged plan comes from testdata/plan-with-pull-request.md, outside the writable corpus.
// task-form-live.json also takes testdata/task-form-live-main.json, which
// `bun run gen/capture-main-live.ts --main <checkout>` writes from task-form-live.ts's MAIN.
// With --check, compare the fixtures without writing them. With --questions, take the engine
// inputs from the given JSONL file instead of testdata/engine-answers.json.
// Run `bash gen/engine-answers.sh` from pmdoc to record new questions and regenerate the answers.
import { readdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { createProofEditor } from "@legion/proof-editor";
import { type DocumentJSON, documentFromJSON } from "@legion/proof-editor/document-json";
import { readDocument } from "@legion/proof-editor/reading";
import { Window } from "happy-dom";
import type { Node as ProseMirrorNode } from "prosemirror-model";
import { Transform } from "prosemirror-transform";
import * as Y from "yjs";
import { withNullAlignmentsAsNone } from "../../../../../proof-editor/src/table-cell-alignment.ts";
import {
  pasteDifferences,
  pasteStages,
  unstamped,
  withLiveReader,
} from "../../../../../proof-editor/tests/live-paste.ts";
import { parseScriptArgs } from "./args.ts";
import {
  createEngine,
  createMarkdownReader,
  decodeUpdate,
  editUpdate,
  entityNames,
  readBlockSchema,
  yjsUpdateOf,
} from "./engine.ts";
import {
  LIVE_ALIGNMENT_POLICY,
  liveFixtures,
  liveSchemaDefaults,
  MAIN,
  mainReadings,
  taskFormInputs,
} from "./task-form-live.ts";

const usage = "usage: bun gen.ts [--check | --questions <file>]";
const {
  values: { check, questions: questionsPath },
} = parseScriptArgs(usage, {
  options: { check: { type: "boolean", default: false }, questions: { type: "string" } },
  allowPositionals: false,
});
if (check && questionsPath !== undefined) {
  console.error(`--questions cannot be used with --check\n${usage}`);
  process.exit(2);
}

const here = import.meta.dir;
const corpus = join(here, "..", "testdata", "corpus");
const out = join(here, "..", "testdata", "fixtures.json");
const spliceOut = join(here, "..", "testdata", "splices.json");
const stagedPlanOut = join(here, "..", "testdata", "plan-with-pull-request.json");

// One happy-dom document draws every file's reading: `readDocument` serializes into the document
// it is given, and a window per corpus file would buy nothing. It is also the global one, because
// the commonmark preset's inline `html` node draws itself from `globalThis.document` rather than
// from the document the serializer hands its `toDOM`.
const domWindow = new Window();
const domDocument = domWindow.document as unknown as Document;
Object.assign(globalThis, { document: domDocument });

async function renderFixture(path: string, name: string) {
  let blockNumber = 0;
  const engine = await createEngine(false, () => `b-${String(++blockNumber).padStart(6, "0")}`);
  const markdown = readFileSync(path, "utf8");
  const doc = engine.parseMarkdown(markdown);
  return {
    name,
    markdown,
    pm_json: doc.toJSON(),
    yjs_update_v1_b64: yjsUpdateOf(doc),
    rendered_by_milkdown: engine.serializeMarkdown(doc),
    reading: readDocument(doc, domDocument),
  };
}

const fixtures = [];
for (const file of readdirSync(corpus)
  .filter((f) => f.endsWith(".md"))
  .sort()) {
  fixtures.push(await renderFixture(join(corpus, file), file.replace(/\.md$/, "")));
}

// A reader can load this stored document, but the writers checked over the corpus cannot create it.
const stagedPlan = await renderFixture(
  join(here, "..", "testdata", "plan-with-pull-request.md"),
  "plan-with-pull-request"
);
const nextStagedPlan = `${JSON.stringify([stagedPlan], null, 2)}\n`;

// Near misses may be refused by the engine, and a document Go refuses cannot join the corpus.
// Keep each reading or refusal beside the headless writer's output without requiring a round trip.
const taskFormNear = join(here, "..", "testdata", "task-form-near");
const taskFormNearOut = join(here, "..", "testdata", "task-form-near.json");
const nearFixtures = [];
for (const file of readdirSync(taskFormNear)
  .filter((f) => f.endsWith(".md"))
  .sort()) {
  let blockNumber = 0;
  const engine = await createEngine(false, () => `b-${String(++blockNumber).padStart(6, "0")}`);
  const markdown = readFileSync(join(taskFormNear, file), "utf8");
  let doc: ProseMirrorNode;
  try {
    doc = engine.parseMarkdown(markdown);
  } catch (error) {
    nearFixtures.push({ name: file.replace(/\.md$/, ""), markdown, err: String(error) });
    continue;
  }
  nearFixtures.push({
    name: file.replace(/\.md$/, ""),
    markdown,
    pm_json: doc.toJSON(),
    yjs_update_v1_b64: yjsUpdateOf(doc),
    rendered_by_milkdown: engine.serializeMarkdown(doc),
  });
}
const nextTaskFormNear = `${JSON.stringify(nearFixtures, null, 2)}\n`;

// Record the task form's live trees and each plain-text paste's changes with tests/live-paste.ts.
// The header of task-form-live.ts states the live policies and raw-capture tie.
const testdata = join(here, "..", "testdata");
const taskFormLiveOut = join(testdata, "task-form-live.json");
const taskFormPasteOut = join(testdata, "task-form-paste.json");
const taskForm = taskFormInputs(testdata);
const pmJsonOf = new Map<string, DocumentJSON>();
for (const fixture of fixtures) pmJsonOf.set(fixture.name, fixture.pm_json);
for (const fixture of nearFixtures) {
  if ("pm_json" in fixture) pmJsonOf.set(fixture.name, fixture.pm_json);
}
const { schema, readMarkdown } = await createMarkdownReader();
const mainTrees = mainReadings(join(testdata, "task-form-live-main.json"), taskForm);
const blockSchema = readBlockSchema();
const defaults = liveSchemaDefaults(blockSchema);
const schemaDefaultPolicy = {
  rule: `${defaults.names} absent -> null; preserve every other attribute, text, mark and node`,
  implementation: "packages/proof-editor/src/document-json.ts#documentFromJSON",
  raw_capture: "task-form-live-main.json: pinned-main captures without live-policy derivation",
} as const;
// MAIN's raw capture stays unchanged. Derive the absent attributes from the current schema as
// null, and supply "none" for null-aligned cells and headers. liveFixtures refuses other changes.
function deriveLiveTree(tree: DocumentJSON): DocumentJSON {
  return withNullAlignmentsAsNone(documentFromJSON(schema, tree)).toJSON() as DocumentJSON;
}
const liveTrees = await withLiveReader(blockSchema, (read) =>
  liveFixtures(taskForm, mainTrees, pmJsonOf, read, deriveLiveTree, defaults)
);
const pastes = [];
for (const [index, { name, live_pm_json: tree }] of liveTrees.entries()) {
  const { markdown } = taskForm[index];
  const parsed = unstamped(tree);
  const outcome = await pasteStages(blockSchema, markdown, parsed);
  if (!("stages" in outcome)) {
    throw new Error(`${name}: the live editor refuses to paste its live tree: ${outcome.refused}`);
  }
  pastes.push({ name, differences: pasteDifferences(parsed, outcome.stages) });
}
const taskFormLive = {
  schema: "pmdoc/task-form-live/v1",
  main: MAIN,
  soft_breaks: "inline",
  schema_defaults: schemaDefaultPolicy,
  table_alignments: LIVE_ALIGNMENT_POLICY,
  fixtures: liveTrees,
};
const nextTaskFormLive = `${JSON.stringify(taskFormLive, null, 2)}\n`;
const taskFormPaste = {
  schema: "pmdoc/task-form-paste/v1",
  main: MAIN,
  schema_defaults: schemaDefaultPolicy,
  table_alignments: LIVE_ALIGNMENT_POLICY,
  fixtures: pastes,
};
const nextTaskFormPaste = `${JSON.stringify(taskFormPaste, null, 2)}\n`;

let spliceBlockNumber = 0;
const engine = await createEngine(false, () => `b-${String(++spliceBlockNumber).padStart(6, "0")}`);

// These are browser-oracle replaceRange cases. A single paragraph replacement
// is sliced open to model Splice's inline paragraph replacement contract.
type ReplaceRangeCase = {
  name: string;
  markdown: string;
  replacement: string;
  inline?: boolean;
} & (
  | { point?: never; at?: never; from: string; to: string }
  | { point: "doc-start" | "doc-end"; at?: never; from?: never; to?: never }
  | {
      point: "after" | "before" | "after-textblock" | "before-textblock";
      at: string;
      from?: never;
      to?: never;
    }
);

const replaceRangeInputs: ReplaceRangeCase[] = [
  {
    name: "paragraph-inline",
    markdown: "Alpha first.\n\nSecond omega.\n",
    from: "first.",
    to: "Second",
    replacement: "X\n",
    inline: true,
  },
  {
    name: "paragraph-multiblock",
    markdown: "Alpha first.\n\nSecond omega.\n",
    from: "first.",
    to: "Second",
    replacement: "X\n\nY\n",
  },
  {
    name: "paragraph-list",
    markdown: "Alpha first.\n\nSecond omega.\n",
    from: "first.",
    to: "Second",
    replacement: "- X\n- Y\n",
  },
  {
    name: "list-item-code",
    markdown: "- target\n- next\n",
    from: "target",
    to: "target",
    replacement: "```\ncode\n```\n",
  },
  {
    name: "list-items-paragraph",
    markdown: "- one\n- two\n- three\n",
    from: "one",
    to: "two",
    replacement: "X\n",
    inline: true,
  },
  {
    name: "task-list-open-checked",
    markdown: "- [ ] keep\n- [x] one\n- [ ] two\n",
    from: "one",
    to: "two",
    replacement: "X\n",
    inline: true,
  },
  {
    name: "task-list-open-unchecked",
    markdown: "- [x] keep\n- [ ] one\n- [x] two\n",
    from: "one",
    to: "two",
    replacement: "X\n",
    inline: true,
  },
  {
    name: "list-items-join-inline",
    markdown: "- a one\n- two b\n",
    from: "one",
    to: "two",
    replacement: "X\n",
    inline: true,
  },
  {
    name: "table-cells-join-inline",
    markdown: "| left | right |\n| :--- | :--- |\n| a one | two b |\n",
    from: "one",
    to: "two",
    replacement: "X\n",
    inline: true,
  },
  {
    name: "nested-list-item-to-parent-next-inline",
    markdown: "- parent\n  - nested tail\n- head sibling\n",
    from: "tail",
    to: "head",
    replacement: "X\n",
    inline: true,
  },
  {
    name: "heading-into-paragraph-inline",
    markdown: "# Heading tail\n\nParagraph head after\n",
    from: "tail",
    to: "head",
    replacement: "X\n",
    inline: true,
  },
  {
    name: "blockquote-last-paragraph-to-following-paragraph-inline",
    markdown: "> first\n>\n> tail\n\nhead after\n",
    from: "tail",
    to: "head",
    replacement: "X\n",
    inline: true,
  },
  {
    name: "open-side-deeper-than-close-side-inline",
    markdown: "- parent\n  - child tail\n- head sibling\n",
    from: "tail",
    to: "head",
    replacement: "X\n",
    inline: true,
  },
  {
    name: "close-side-deeper-than-open-side-inline",
    markdown: "- parent tail\n  - head child\n- sibling\n",
    from: "tail",
    to: "head",
    replacement: "X\n",
    inline: true,
  },
  {
    name: "task-list-replacement-in-plain-bullet",
    markdown: "- a target c\n- keep\n",
    from: "target",
    to: "target",
    replacement: "- [x] done\n- [ ] todo\n",
  },
  {
    name: "heading-into-following-list-item-inline",
    markdown: "# Heading tail\n\n- head item\n- after\n",
    from: "tail",
    to: "head",
    replacement: "X\n",
    inline: true,
  },
  {
    name: "list-item-into-following-heading-inline",
    markdown: "- tail\n\n# head after\n",
    from: "tail",
    to: "head",
    replacement: "X\n",
    inline: true,
  },
  {
    name: "blockquote-into-following-list-inline",
    markdown: "> tail\n\n- head item\n- after\n",
    from: "tail",
    to: "head",
    replacement: "X\n",
    inline: true,
  },
  {
    name: "blockquote-last-paragraph-into-following-list-inline",
    markdown: "> first\n>\n> tail\n\n- head item\n- after\n",
    from: "tail",
    to: "head",
    replacement: "X\n",
    inline: true,
  },
  {
    name: "blockquote-list",
    markdown: "> alpha\n>\n> beta\n",
    from: "alpha",
    to: "beta",
    replacement: "- X\n- Y\n",
  },
  {
    name: "headings-paragraph",
    markdown: "# Alpha first.\n\n## Second omega.\n",
    from: "first.",
    to: "Second",
    replacement: "X\n",
  },
  {
    name: "code-blocks-paragraph",
    markdown: "```go\nAlpha first.\n```\n\n```js\nSecond omega.\n```\n",
    from: "first.",
    to: "Second",
    replacement: "X\n",
  },
  {
    name: "heading-code",
    markdown: "# a target c\n",
    from: "target",
    to: "target",
    replacement: "```\ncode\n```\n",
  },
  {
    name: "code-list",
    markdown: "```\na target c\n```\n",
    from: "target",
    to: "target",
    replacement: "- X\n- Y\n",
  },
  {
    name: "table-cell-code",
    markdown: "| head |\n| :--- |\n| a target c |\n",
    from: "target",
    to: "target",
    replacement: "```\ncode\n```\n",
  },
  {
    name: "table-cell-inline",
    markdown: "| head |\n| :--- |\n| a target c |\n",
    from: "target",
    to: "target",
    replacement: "X\n",
    inline: true,
  },
  {
    name: "table-header-into-first-body-cell-inline",
    markdown: "| a tail |\n| :--- |\n| head b |\n| after |\n",
    from: "tail",
    to: "head",
    replacement: "X\n",
    inline: true,
  },
  {
    name: "insert-inline-after-quote",
    markdown: "Alpha first. omega.\n",
    at: "first.",
    point: "after",
    replacement: "X\n",
    inline: true,
  },
  {
    name: "insert-inline-at-textblock-start",
    markdown: "Alpha omega.\n",
    at: "Alpha",
    point: "before",
    replacement: "X\n",
    inline: true,
  },
  {
    name: "insert-inline-at-textblock-end",
    markdown: "Alpha omega.\n",
    at: "omega.",
    point: "after",
    replacement: "X\n",
    inline: true,
  },
  {
    name: "insert-blocks-after-quote-splits-paragraph",
    markdown: "Alpha first. omega.\n",
    at: "first.",
    point: "after",
    replacement: "- X\n- Y\n",
  },
  {
    name: "insert-block-at-doc-start",
    markdown: "Body.\n",
    point: "doc-start",
    replacement: "# Title\n",
  },
  {
    name: "insert-block-at-doc-end",
    markdown: "Body.\n",
    point: "doc-end",
    replacement: "Tail.\n",
  },
  {
    name: "insert-block-after-heading-textblock",
    markdown: "# Title\n\nBody.\n",
    at: "Title",
    point: "after-textblock",
    replacement: "Intro.\n",
  },
  {
    name: "insert-block-before-heading-textblock",
    markdown: "# Title\n\nBody.\n",
    at: "Title",
    point: "before-textblock",
    replacement: "Lead.\n",
  },
  {
    name: "insert-paragraph-after-list-item-textblock",
    markdown: "- one\n- two\n",
    at: "one",
    point: "after-textblock",
    replacement: "extra\n",
  },
  {
    name: "callout-paragraph-and-code",
    markdown: "Intro.\n\n:::callout{#c1}\nWhich one?\n:::\n",
    from: "Which",
    to: "one?",
    replacement: "Which?\n\n```\ncode\n```\n",
  },
  {
    name: "callout-paragraph-and-list",
    markdown: ":::callout{#c1}\nWhich one?\n:::\n",
    from: "Which",
    to: "one?",
    replacement: "Which?\n\n- X\n- Y\n",
  },
  {
    name: "callout-paragraph-and-heading",
    markdown: ":::callout{#c1}\nWhich one?\n:::\n",
    from: "Which",
    to: "one?",
    replacement: "Which?\n\n## Heading\n",
  },
  {
    name: "callout-in-list-item-code",
    markdown: "- item\n\n  :::callout{#c1}\n  Which one?\n  :::\n",
    from: "Which",
    to: "one?",
    replacement: "Which?\n\n```\ncode\n```\n",
  },
  {
    name: "callout-in-blockquote-code",
    markdown: "> :::callout{#c1}\n> Which one?\n> :::\n",
    from: "Which",
    to: "one?",
    replacement: "Which?\n\n```\ncode\n```\n",
  },
  {
    name: "nested-callout-code",
    markdown: ":::callout{#outer}\nOuter.\n\n:::callout{#inner}\nWhich one?\n:::\n",
    from: "Which",
    to: "one?",
    replacement: "Which?\n\n```\ncode\n```\n",
  },
  {
    name: "callout-across-paragraphs-code",
    markdown: ":::callout{#c1}\nFirst tail.\n\nhead second.\n:::\n",
    from: "tail",
    to: "head",
    replacement: "X\n\n```\ncode\n```\n",
  },
];
const replaceRangeCases = replaceRangeInputs.map((replace) => {
  const { name, markdown, replacement, inline = false } = replace;
  const doc = engine.parseMarkdown(markdown);
  const inserted = engine.parseMarkdown(replacement);
  const transformed = new Transform(doc);
  let fromPos: number;
  let toPos: number;
  if (replace.point === undefined) {
    fromPos = quotePosition(doc, replace.from);
    toPos = quotePosition(doc, replace.to) + replace.to.length;
  } else {
    switch (replace.point) {
      case "doc-start":
        fromPos = 0;
        break;
      case "doc-end":
        fromPos = doc.content.size;
        break;
      case "after":
        fromPos = quotePosition(doc, replace.at) + replace.at.length;
        break;
      case "before":
        fromPos = quotePosition(doc, replace.at);
        break;
      case "after-textblock":
        fromPos = doc.resolve(quotePosition(doc, replace.at)).after();
        break;
      case "before-textblock":
        fromPos = doc.resolve(quotePosition(doc, replace.at)).before();
        break;
    }
    toPos = fromPos;
  }
  const slice = inline
    ? inserted.slice(1, inserted.content.size - 1)
    : inserted.slice(0, inserted.content.size);
  transformed.replaceRange(fromPos, toPos, slice);
  return {
    name,
    markdown,
    from: replace.from,
    to: replace.to,
    at: replace.at,
    point: replace.point,
    replacement,
    pm_json: transformed.doc.toJSON(),
  };
});
// Cases conform to the pmdoc/replace-range-oracle/v1 schema: {schema, cases},
// each case a browser-oracle ProseMirror replaceRange result Splice must match.
const replaceRangeOracle = {
  schema: "pmdoc/replace-range-oracle/v1",
  cases: replaceRangeCases,
};
const nextSplices = `${JSON.stringify(replaceRangeOracle, null, 2)}\n`;

function quotePosition(doc: ProseMirrorNode, quote: string): number {
  let result = -1;
  doc.descendants((node, pos) => {
    if (node.isText) {
      const offset = node.text?.indexOf(quote) ?? -1;
      if (offset >= 0) {
        result = pos + offset;
        return false;
      }
    }
    return result < 0;
  });
  if (result < 0) throw new Error(`quote not found: ${quote}`);
  return result;
}
// Where the browser editor's parser ends a typed block. Each case is a tree and the markdown the Go
// renderer writes for it: a callout, alone or inside a blockquote, a list item, a footnote
// definition or another callout, whose code holds a line of colons, inside the container the case
// names. The engine reads whether the markdown keeps the tree's blocks - the callout holding its
// code - or ends a typed block at the line. The renderer's fences are held to keeping every case
// whole (directive_fence_test.go).
type TreeJSON = { type: string; content?: TreeJSON[]; text?: string };
const treeShape = (node: TreeJSON): string =>
  node.type === "code_block"
    ? `code_block${JSON.stringify((node.content ?? []).map((child) => child.text ?? "").join(""))}`
    : node.type === "text" || node.type === "hardbreak" || node.type === "footnote_reference"
      ? ""
      : `${node.type}(${(node.content ?? []).map(treeShape).filter(Boolean).join(",")})`;
const docShape = (node: ProseMirrorNode): string => {
  if (node.type.name === "code_block") return `code_block${JSON.stringify(node.textContent)}`;
  if (node.isInline) return "";
  const children: string[] = [];
  node.forEach((child) => {
    const shape = docShape(child);
    if (shape) children.push(shape);
  });
  return `${node.type.name}(${children.join(",")})`;
};
const fenceOut = join(here, "..", "testdata", "typed-fence-lines.json");
const fenceCases: { name: string; tree: TreeJSON; markdown: string }[] = JSON.parse(
  readFileSync(fenceOut, "utf8")
);
// One case per line, so a changed verdict is one changed line.
const nextFences = `[\n${fenceCases
  .map(({ name, tree, markdown }) =>
    JSON.stringify({
      name,
      tree,
      markdown,
      engine_closes: docShape(engine.parseMarkdown(markdown)) !== treeShape(tree),
    })
  )
  .map((line) => `  ${line}`)
  .join(",\n")}\n]\n`;

// The names the browser editor's ProseMirror schema carries, which pmdoc's nodeTypes and
// markTypes are held to (editor_node_names_test.go names every deliberate difference).
const editorNamesOut = join(here, "..", "schema", "editor-node-names.json");
const nextEditorNames = `${JSON.stringify(
  {
    nodes: Object.keys(engine.schema.nodes).sort(),
    marks: Object.keys(engine.schema.marks).sort(),
  },
  null,
  2
)}\n`;

type EngineQuestion = { kind: string; input: string };
const answersOut = join(here, "..", "testdata", "engine-answers.json");
let currentAnswers: string | undefined;
try {
  currentAnswers = readFileSync(answersOut, "utf8");
} catch (error) {
  if ((error as NodeJS.ErrnoException).code !== "ENOENT") throw error;
}
let questions: EngineQuestion[];
try {
  questions =
    questionsPath === undefined
      ? JSON.parse(currentAnswers ?? "[]")
      : readFileSync(questionsPath, "utf8")
          .split("\n")
          .filter((line) => line.trim())
          .map((line) => JSON.parse(line));
} catch (error) {
  throw new Error(`could not read engine inputs from ${questionsPath ?? answersOut}`, {
    cause: error,
  });
}

const names = await entityNames();
// The live editor (`createProofEditor`) writes the markdown a `serialize` question asks for: its
// serializer is the one a person's browser runs. It is built as
// packages/proof-editor/tests/marks-editor.ts builds it, in the global happy-dom window, over a
// Y.Doc of its own, with the block schema a browser's editor is built with, and each question
// replaces its whole document through the editor's own import, `setDocumentJSON`. ProseMirror's
// view reads the global `window`, which the readings above do not need, so it is installed here,
// after them.
Object.assign(globalThis, { window: domWindow });
const proofRoot = domDocument.body.appendChild(domDocument.createElement("div"));
const proof = await createProofEditor(proofRoot as unknown as HTMLElement, {
  blockSchema: readBlockSchema(),
  heatMapMode: "hidden",
  onMarkClick: () => {},
  onMarkHover: () => {},
  user: { color: "#0369a1", name: "alice" },
  ydoc: new Y.Doc(),
});
function writeWithProofEditor(input: string) {
  try {
    proof.setDocumentJSON(JSON.parse(input));
    return proof.getMarkdown();
  } catch (error) {
    return { err: String(error) };
  }
}
// The headless engine (`createHeadlessProof`) writes the markdown a `serialize-headless` question
// asks for: the writer each corpus fixture's rendered_by_milkdown comes from, here the splice
// cases' engine, built as each file's is, with the block schema. It rebuilds the document's JSON
// against its own schema through `documentFromJSON`, as compare-writers.ts does, since
// `Schema.nodeFromJSON` refuses an attribute the readers write
// (packages/proof-editor/src/document-json.ts).
function writeWithHeadlessProof(input: string) {
  try {
    return engine.serializeMarkdown(documentFromJSON(engine.schema, JSON.parse(input)));
  } catch (error) {
    return { err: String(error) };
  }
}
// A `named-markdown` question is the JSON text of `{"name": …, "markdown": …}`: a markdown a Go
// test wrote, under the name a test of packages/proof-editor finds it by in this file. Its answer
// is the engine's reading of the markdown, as a `markdown` question's is. namedMarkdown is the
// markdown such an input holds, or undefined for an input that is not one.
function namedMarkdown(input: string): string | undefined {
  let question: unknown;
  try {
    question = JSON.parse(input);
  } catch {
    return undefined;
  }
  if (typeof question !== "object" || question === null || Array.isArray(question)) {
    return undefined;
  }
  const { name, markdown, ...rest } = question as Record<string, unknown>;
  if (typeof name !== "string" || typeof markdown !== "string" || Object.keys(rest).length > 0) {
    return undefined;
  }
  return markdown;
}
function readNamedMarkdown(input: string) {
  const markdown = namedMarkdown(input);
  if (markdown === undefined) {
    throw new Error(`invalid named-markdown question: ${input}`);
  }
  return readMarkdown(markdown);
}
const answerers = {
  decode: { inputs: new Set<string>(), run: (input: string) => decodeUpdate(schema, input) },
  edit: {
    inputs: new Set<string>(),
    run: (input: string) => Buffer.from(editUpdate(schema, input)).toString("base64"),
  },
  "entity-names": { inputs: new Set([""]), run: () => names },
  markdown: { inputs: new Set<string>(), run: readMarkdown },
  "named-markdown": { inputs: new Set<string>(), run: readNamedMarkdown },
  serialize: { inputs: new Set<string>(), run: writeWithProofEditor },
  "serialize-headless": { inputs: new Set<string>(), run: writeWithHeadlessProof },
};
for (const { kind, input } of questions) {
  if (
    !Object.hasOwn(answerers, kind) ||
    typeof input !== "string" ||
    (kind === "entity-names" && input !== "") ||
    (kind === "named-markdown" && namedMarkdown(input) === undefined)
  ) {
    throw new Error(`invalid engine question: ${JSON.stringify({ kind, input })}`);
  }
  answerers[kind as keyof typeof answerers].inputs.add(input);
}
const answers = [];
for (const kind of (Object.keys(answerers) as (keyof typeof answerers)[]).sort()) {
  const { inputs, run } = answerers[kind];
  for (const input of [...inputs].sort()) {
    answers.push(JSON.stringify({ kind, input, answer: run(input) }));
  }
}
// One answer per line so an engine change that affects one input changes one line.
const nextAnswers = `[\n  ${answers.join(",\n  ")}\n]\n`;

const next = `${JSON.stringify(fixtures, null, 2)}\n`;
if (check) {
  const current = readFileSync(out, "utf8");
  const currentSplices = readFileSync(spliceOut, "utf8");
  if (
    current !== next ||
    readFileSync(stagedPlanOut, "utf8") !== nextStagedPlan ||
    currentSplices !== nextSplices ||
    readFileSync(taskFormNearOut, "utf8") !== nextTaskFormNear ||
    readFileSync(taskFormLiveOut, "utf8") !== nextTaskFormLive ||
    readFileSync(taskFormPasteOut, "utf8") !== nextTaskFormPaste ||
    readFileSync(fenceOut, "utf8") !== nextFences ||
    readFileSync(editorNamesOut, "utf8") !== nextEditorNames
  ) {
    console.error("generated pmdoc fixtures are stale: run `bun run gen`");
    process.exit(1);
  }
  if (currentAnswers !== nextAnswers) {
    console.error("engine-answers.json is stale: run `bun run gen`");
    process.exit(1);
  }
  console.log(
    `fixtures up to date (${fixtures.length} documents, ${replaceRangeCases.length} splice cases)`
  );
  console.log(`engine-answers.json up to date (${answers.length} answers)`);
  console.log(`task-form-near.json up to date (${nearFixtures.length} documents)`);
  console.log(`task-form-live.json up to date (${liveTrees.length} documents)`);
  console.log(`task-form-paste.json up to date (${pastes.length} pastes)`);
} else {
  writeFileSync(out, next);
  writeFileSync(stagedPlanOut, nextStagedPlan);
  writeFileSync(spliceOut, nextSplices);
  writeFileSync(taskFormNearOut, nextTaskFormNear);
  writeFileSync(taskFormLiveOut, nextTaskFormLive);
  writeFileSync(taskFormPasteOut, nextTaskFormPaste);
  writeFileSync(fenceOut, nextFences);
  writeFileSync(editorNamesOut, nextEditorNames);
  writeFileSync(answersOut, nextAnswers);
  console.log(`wrote ${fixtures.length} documents and ${replaceRangeCases.length} splice cases`);
  console.log(`wrote engine-answers.json (${answers.length} answers)`);
  console.log(`wrote task-form-near.json (${nearFixtures.length} documents)`);
  console.log(`wrote task-form-live.json (${liveTrees.length} documents)`);
  console.log(`wrote task-form-paste.json (${pastes.length} pastes)`);
}
await proof.destroy();
await domWindow.happyDOM.close();
