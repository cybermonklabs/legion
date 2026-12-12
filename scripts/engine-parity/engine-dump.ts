// engine-dump.ts - the editor engine's answer to every input of the side-by-side run.
//
//   bun engine-dump.ts --root <engine tree> --in <inputs.jsonl> --out <dump.jsonl>
//       [--engine auto|host|headless] [--strict-soft-breaks space|line|inline] [--parse-only]
//
// Writes one JSON line per input, in input order, in the shape of the Go dump (dump_test.go), so
// compare.ts pairs the two field by field. Each of pmdoc's entry points is answered by the engine
// read its caller moves to (POLICIES below); a fact or a read the engine does not give is
// {unsupported}, which compare.ts counts apart from every difference. --strict-soft-breaks reads
// every strict-mode policy with that soft-break option: `line` is the run's negative control.
// --parse-only gives each text its strict read alone, as reads.parse, and no fact or write: the
// cross reads of attention.sh, where one engine reads what another writer wrote.
import { parseArgs } from "node:util";
import { BLOCK_ID, canonicalTree, dropMintedIds, stableJSON, treeDifference } from "./canonical.ts";
import {
  type BlockSpan,
  createParityEngine,
  type JSONNode,
  type ReadAnswer,
  type ReadPolicy,
  type SoftBreaks,
} from "./engine.ts";
import { jsonlWriter, records } from "./jsonl.ts";

const { values } = parseArgs({
  options: {
    root: { type: "string" },
    in: { type: "string" },
    out: { type: "string" },
    engine: { type: "string", default: "auto" },
    "strict-soft-breaks": { type: "string", default: "space" },
    "parse-only": { type: "boolean", default: false },
  },
});
if (!values.root || !values.in || !values.out) {
  console.error(
    "usage: bun engine-dump.ts --root <engine tree> --in <inputs.jsonl> --out <dump.jsonl>"
  );
  process.exit(2);
}
const softBreaks = values["strict-soft-breaks"] as SoftBreaks;
const engine = await createParityEngine(values.root, values.engine as "auto" | "host" | "headless");

/** Each read policy of pmdoc's API and the engine read its caller moves to. A whole-document
 *  read, a write and a version's display read are the strict read, which refuses what the
 *  document service refuses (the editing engine, as pmdoc/gen/differential.sh holds the version
 *  display to); a document's display read is the read-only read, and a body's is the read-only
 *  read with raw HTML as text. `written` adds the write's read-back check. A fragment read after
 *  a document's start reads no front matter, which only an engine with that policy answers; the
 *  engine has no read inside a typed block's children and no inline-only read. */
const strict: ReadPolicy = { softBreaks, rawHtml: "refuse", typedBlocks: "strict", mintIds: true };
const readOnly: ReadPolicy = {
  softBreaks: "space",
  rawHtml: "refuse",
  typedBlocks: "readOnly",
  mintIds: false,
};
const POLICIES: Record<string, ReadPolicy | "written" | "unsupported"> = {
  parse: strict,
  parse_rendering: strict,
  written: "written",
  written_replacement: "written",
  fragment: { ...strict, frontMatter: false },
  fragment_open: strict,
  fragment_into_ask: "unsupported",
  fragment_into_decision: "unsupported",
  inline: "unsupported",
  display_latest: readOnly,
  display_version: { ...strict, softBreaks: "space" },
  display_body: { ...readOnly, rawHtml: "text" },
};

/** The marks pmdoc's writer writes (renderedMarkTypes): its Render strips every other mark (the
 *  anchors) and joins the runs they split, and so does this side before the engine writes. */
const WRITTEN_MARKS: Record<string, true> = {
  link: true,
  strong: true,
  emphasis: true,
  strike_through: true,
  inlineCode: true,
};

function withoutAnchorMarks(node: JSONNode): JSONNode {
  const out: JSONNode = { ...node };
  if (node.marks) {
    const marks = node.marks.filter((mark) => WRITTEN_MARKS[mark.type]);
    if (marks.length > 0) out.marks = marks;
    else delete out.marks;
  }
  if (node.content) out.content = node.content.map(withoutAnchorMarks);
  return out;
}

type Read = { tree: JSONNode } | { refusal: { message: string } } | { unsupported: string };

function readOf(answer: ReadAnswer, markdown: string): Read {
  if ("doc" in answer) return { tree: dropMintedIds(answer.doc, markdown) };
  if ("refusal" in answer) return { refusal: { message: answer.refusal } };
  return answer;
}

interface Write {
  markdown?: string;
  refusal?: { message: string };
  facts?: Record<string, unknown>;
  read_back?: Read;
  /** Whether writing the read-back tree again gives the same bytes. */
  rewrites_same?: boolean;
}

/** Each identified block of `tree` the engine wrote, as pmdoc's BlockOffset names it (ID, Type,
 *  From, To), in document order: pmdoc writes an offset for every block that carries an id. */
function offsetsOf(tree: JSONNode, blocks: BlockSpan[]) {
  return blocks.flatMap(({ path, from, to }) => {
    let node: JSONNode | undefined = tree;
    for (const index of path) node = node?.content?.[index];
    const id = node?.attrs?.[BLOCK_ID];
    return typeof id === "string" && id !== ""
      ? [{ ID: id, Type: node?.type, From: from, To: to }]
      : [];
  });
}

/** The writing of `tree`, which keeps the ids it was read with: the engine writes a typed block's
 *  id into its opening line, as pmdoc does, and compare.ts holds every minted id as one. */
function writeOf(tree: JSONNode): Write {
  const written = withoutAnchorMarks(tree);
  const answer = engine.write(written);
  if ("refusal" in answer) return { refusal: { message: answer.refusal } };
  const offsets =
    answer.blocks === undefined
      ? { unsupported: "the engine gives no block offsets" }
      : { value: offsetsOf(written, answer.blocks) };
  const back = engine.read(answer.markdown, strict);
  const again = "doc" in back ? engine.write(withoutAnchorMarks(back.doc)) : undefined;
  return {
    markdown: answer.markdown,
    facts: { offsets, layout: { unsupported: "the engine gives no layout" } },
    read_back: readOf(back, answer.markdown),
    rewrites_same: again !== undefined && "markdown" in again && again.markdown === answer.markdown,
  };
}

/** A write's refusal of `doc`, whose writing is `written`, where it reads back as another tree,
 *  as ParseWritten refuses it: the read-back is held to the tree with its anchors stripped, ids
 *  and markers aside, and the refusal names where the two first differ (a shape, no text). */
function writtenRead(doc: JSONNode, written: Write, markdown: string): Read {
  if (written.refusal) return { refusal: written.refusal };
  const back = written.read_back;
  if (back === undefined || !("tree" in back)) {
    return { refusal: { message: "the Markdown the document would be stored as is refused" } };
  }
  const options = { dropIds: true, dropMarker: true };
  const shape = treeDifference(
    canonicalTree(withoutAnchorMarks(doc), engine.schema, options),
    canonicalTree(back.tree, engine.schema, options)
  );
  if (shape !== undefined) {
    return {
      refusal: {
        message: `the Markdown the document would be stored as reads back otherwise: ${shape}`,
      },
    };
  }
  return { tree: dropMintedIds(doc, markdown) };
}

/** The task items of a tree as pmdoc's CountTasks counts them: a list item whose `checked` is
 *  set and whose first paragraph holds text. */
function tasksOf(tree: JSONNode): { Done: number; Total: number } {
  const progress = { Done: 0, Total: 0 };
  const walk = (node: JSONNode) => {
    const first = node.content?.[0];
    const empty = first?.type === "paragraph" && (first.content ?? []).length === 0;
    if (node.type === "list_item" && typeof node.attrs?.checked === "boolean" && !empty) {
      progress.Total++;
      if (node.attrs.checked) progress.Done++;
    }
    for (const child of node.content ?? []) walk(child);
  };
  walk(tree);
  return progress;
}

interface Input {
  id: string;
  source: string;
  md?: string;
  tree?: JSONNode;
}

function textRecord(input: Input, markdown: string): Record<string, unknown> {
  // One engine read per distinct policy; the host's strict read also answers the source facts.
  const answers = new Map<string, ReadAnswer>();
  const answer = (policy: ReadPolicy) => {
    const key = stableJSON(policy);
    let held = answers.get(key);
    if (held === undefined) {
      held = engine.read(markdown, policy, policy === strict && engine.kind === "host");
      answers.set(key, held);
    }
    return held;
  };
  const parsed = answer(strict);
  const written = "doc" in parsed ? writeOf(parsed.doc) : undefined;
  const reads: Record<string, Read> = {};
  for (const [name, policy] of Object.entries(POLICIES)) {
    if (policy === "unsupported") {
      reads[name] = { unsupported: "the engine has no read for this policy" };
    } else if (policy === "written") {
      reads[name] =
        "doc" in parsed && written
          ? writtenRead(parsed.doc, written, markdown)
          : readOf(parsed, markdown);
    } else {
      reads[name] = readOf(answer(policy), markdown);
    }
  }
  const facts: Record<string, unknown> = {
    tasks:
      "doc" in parsed ? { value: tasksOf(parsed.doc) } : { unsupported: "the strict read refuses" },
    source_starts:
      "doc" in parsed && parsed.blocks
        ? {
            value: parsed.blocks
              .filter((block) => block.path.length === 1)
              .map((block) => block.from),
          }
        : { unsupported: "the engine gives no block starts" },
  };
  const record: Record<string, unknown> = { id: input.id, source: input.source, reads, facts };
  if (written) record.write = written;
  return record;
}

const out = jsonlWriter(values.out);
for (const input of records<Input>(values.in)) {
  if (input.md === undefined) {
    out.write({ id: input.id, source: input.source, write: writeOf(input.tree as JSONNode) });
  } else if (values["parse-only"]) {
    const reads = { parse: readOf(engine.read(input.md, strict), input.md) };
    out.write({ id: input.id, source: input.source, reads });
  } else {
    out.write(textRecord(input, input.md));
  }
}
out.close();
