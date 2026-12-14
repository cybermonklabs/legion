// engine-dump.ts - the editor engine's answer to every input of the side-by-side run.
//
//   bun engine-dump.ts --root <engine tree> --in <inputs.jsonl> --out <dump.jsonl>
//       [--engine auto|host|headless] [--strict-soft-breaks space|line|inline]
//   bun engine-dump.ts --root <engine tree> --serve [--engine auto|host|headless]
//
// Writes one JSON line per input, in input order, in the shape of the Go dump (dump_test.go), so
// compare.ts pairs the two field by field. Each of pmdoc's entry points is answered by the engine
// read its caller moves to (POLICIES below); a fact or a read the engine does not give is
// {unsupported}, which compare.ts counts apart from every difference. --strict-soft-breaks reads
// every strict-mode policy with that soft-break option: `line` is the run's negative control.
// With --serve it builds its engine once and answers each request {in, out} of standard input in
// turn (serve.ts), as the production read's long-lived step.
import { parseArgs } from "node:util";
import { BLOCK_ID, canonicalTree, dropMintedIds, stableJSON, treeDifference } from "./canonical.ts";
import {
  type BlockSpan,
  createParityEngine,
  DISPLAY_POLICIES,
  type JSONNode,
  type ReadAnswer,
  type ReadPolicy,
  type SoftBreaks,
} from "./engine.ts";
import { htmlRanges } from "./html-slash.ts";
import { jsonlWriter, records } from "./jsonl.ts";
import { STORE_LIMIT } from "./rendering-limit.ts";
import { serve } from "./serve.ts";

const { values } = parseArgs({
  options: {
    root: { type: "string" },
    in: { type: "string" },
    out: { type: "string" },
    engine: { type: "string", default: "auto" },
    "strict-soft-breaks": { type: "string", default: "space" },
    serve: { type: "boolean", default: false },
    reads: { type: "string" },
  },
});
if (!values.root || (!values.serve && (!values.in || !values.out))) {
  console.error(
    "usage: bun engine-dump.ts --root <engine tree> (--in <inputs.jsonl> --out <dump.jsonl> | --serve) [--reads <policies>]"
  );
  process.exit(2);
}
const softBreaks = values["strict-soft-breaks"] as SoftBreaks;
/** --reads: the read policies a record holds, and nothing else (no fact, no write): the
 *  production read's base engine dump, whose trees compare.ts takes from `parse` and
 *  `display_latest` alone. */
const only = values.reads ? new Set(values.reads.split(",")) : undefined;
const engine = await createParityEngine(values.root, values.engine as "auto" | "host" | "headless");
console.error(
  `engine-dump: ${engine.kind} adapter; write caller ${engine.kind === "host" ? "server" : "browser"}`
);

const strict: ReadPolicy = { softBreaks, rawHtml: "refuse", typedBlocks: "strict", mintIds: true };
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
  ...DISPLAY_POLICIES,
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

/** The writing of a tree input, with the answer of the write of a tree a client built
 *  (built_tree, pmdoc's RenderBuiltTree): the engine's writing, held to the document bound. */
function treeWriteOf(tree: JSONNode): Write {
  const written = writeOf(tree);
  if (written.markdown === undefined) return written;
  const bytes = Buffer.byteLength(written.markdown, "utf8");
  const builtTree =
    bytes <= STORE_LIMIT
      ? { value: true }
      : { refusal: { message: `the tree writes ${bytes} bytes, past the document bound` } };
  return { ...written, facts: { ...written.facts, built_tree: builtTree } };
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
  const writes = !only || only.has("written") || only.has("written_replacement");
  const written = writes && "doc" in parsed ? writeOf(parsed.doc) : undefined;
  const reads: Record<string, Read> = {};
  for (const [name, policy] of Object.entries(POLICIES)) {
    if (only && !only.has(name)) continue;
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
  if (only) return { id: input.id, source: input.source, reads };
  const syntax =
    "doc" in parsed && parsed.syntax !== undefined
      ? parsed
      : engine.kind === "host"
        ? engine.read(
            markdown,
            { ...strict, typedBlocks: "none", mintIds: false, syntaxOnly: true },
            true
          )
        : undefined;
  const facts: Record<string, unknown> = {
    tasks:
      "doc" in parsed ? { value: tasksOf(parsed.doc) } : { unsupported: "the strict read refuses" },
    display_exact: { value: "doc" in parsed },
    source_starts:
      "doc" in parsed && parsed.blocks
        ? {
            value: parsed.blocks
              .filter((block) => block.path.length === 1)
              .map((block) => block.from),
          }
        : { unsupported: "the engine gives no block starts" },
  };
  facts.html_ranges =
    syntax && "doc" in syntax && syntax.syntax !== undefined
      ? { value: htmlRanges(syntax.syntax as Parameters<typeof htmlRanges>[0]) }
      : { unsupported: "the engine gives no HTML source ranges" };
  const record: Record<string, unknown> = { id: input.id, source: input.source, reads, facts };
  if (written) record.write = written;
  return record;
}

/** Writes the dump of every input of `input` to `output`. */
function dumpFile(input: string, output: string) {
  const out = jsonlWriter(output);
  for (const record of records<Input>(input)) {
    out.write(
      record.md === undefined
        ? { id: record.id, source: record.source, write: treeWriteOf(record.tree as JSONNode) }
        : textRecord(record, record.md)
    );
  }
  out.close();
}

if (values.serve) {
  await serve((request) => dumpFile(request.in as string, request.out as string));
} else {
  dumpFile(values.in as string, values.out as string);
}
