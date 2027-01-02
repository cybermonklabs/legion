import { writeFileSync } from "node:fs";
import { parseArgs } from "node:util";
import { Fragment, type Node as PmNode, Slice } from "@milkdown/kit/prose/model";
import { ReplaceStep, type Step, Transform } from "@milkdown/kit/prose/transform";
import type { Batch } from "../src/engine-steps";
import { seenIn } from "../src/engine-window";
import { doStep, finer, MoveStep, namesFor, opOf, wentBy } from "../src/steps/carry";
import { type Commit, type Edit, Side } from "../src/steps/side";
import { rng, type Rng, rowsOf, schema, textOf, Writer } from "./texts";

export interface Case {
  readonly between: number;
  readonly edit: "letter" | "paste" | "move";
  readonly near: boolean;
  readonly batch: Batch;
  readonly at: readonly (readonly [number, number])[];
  readonly since: readonly Commit[];
  readonly ids: readonly string[];
}
interface Line {
  readonly pos: number;
  readonly node: PmNode;
  readonly top: number;
  readonly parent: string;
}

export function linesOf(doc: PmNode): Line[] {
  const out: Line[] = [];
  doc.forEach((block, offset, top) => {
    if (block.type.name === "paragraph") out.push({ pos: offset, node: block, top, parent: "doc" });
    if (block.type.name === "bullet_list")
      block.forEach((item, at) => {
        out.push({ pos: offset + at + 2, node: item.firstChild as PmNode, top, parent: "list_item" });
      });
  });
  return out;
}
const find = (doc: PmNode, id: string): { pos: number; node: PmNode } => {
  let found: { pos: number; node: PmNode } | undefined;
  doc.descendants((node, pos) => {
    if (found || node.isInline) return false;
    if (node.attrs.blockId === id) found = { pos, node };
    return !found;
  });
  if (!found) throw new Error(`no block ${id}`);
  return found;
};

export function batchOf(
  key: string,
  kind: string,
  gestures: readonly (readonly Step[])[],
  base: PmNode,
  version: number,
  first = 0
): Batch {
  const side = Side.open(base, version);
  const edits: Edit[] = [];
  let text = side.text;
  let n = first;
  for (const [group, step] of gestures.flatMap((steps, i) =>
    steps.flatMap((one) => (gestures.length === 1 ? finer(one, base) : [one])).map((one) => [first + i + 1, one] as const)
  )) {
    const put = namesFor(step, text, side.tools());
    const op = opOf(step, text, put, side.next, false);
    const out = doStep(step, text, put, side.next);
    if (!out) throw new Error(`the page refuses ${JSON.stringify(step.toJSON())}`);
    edits.push({
      key: `${key}:${++n}`,
      kind,
      group,
      op,
      done: [out.done],
      auto: false,
      repair: false,
      on: { from: text, to: out.text, steps: [out.done] },
    });
    text = out.text;
  }
  return { version, steps: side.wire(edits), waiting: side.waiting(edits) };
}

function caseOf(doc: PmNode, version: number, between: number, n: number, r: Rng, letters = 1): Case {
  const edit = (["letter", "paste", "move"] as const)[n % 3] as Case["edit"];
  const near = between > 0 && n % 2 === 1;
  const lines = linesOf(doc).filter(({ node }) => node.content.size > 45);
  const own = r.pick(
    lines.filter(({ parent }) => (edit === "move" ? parent === "list_item" : parent === "doc"))
  );
  const others = lines.filter(({ top }) => Math.abs(top - own.top) > 1);
  const beside =
    edit === "move"
      ? (lines.filter(({ top, pos }) => top === own.top && pos !== own.pos).at(-1) ?? own)
      : own;
  const writers = Array.from({ length: Math.min(5, between) }, (_, i) => {
    const line = near && i === 0 ? beside : others.length ? r.pick(others) : own;
    return { id: line.node.attrs.blockId as string, left: 40 };
  });
  let base = doc;
  const joined = new Map<string, string>();
  const nameOf = (id: string): string => joined.get(id) ?? id;
  const back: Commit[] = [];
  for (let j = 0; j < between; j++) {
    const writer = writers[j % writers.length] as (typeof writers)[number];
    const tr = new Transform(base);
    const { pos, node } = find(base, nameOf(writer.id));
    const key = `o${j % writers.length}:${between - j}/0`;
    if (near && j === 0) {
      const at = edit === "move" ? pos - 1 : pos;
      const size = (base.nodeAt(at) as PmNode).nodeSize;
      const own = base.nodeAt(at) as PmNode;
      const { nodeAfter } = base.resolve(at + size);
      const { nodeBefore } = base.resolve(at);
      const name = (block: PmNode) =>
        (edit === "move" ? (block.firstChild as PmNode) : block).attrs.blockId as string;
      if (nodeAfter?.type === own.type) {
        joined.set(name(nodeAfter), name(own));
        tr.join(at + size, edit === "move" ? 2 : 1);
      } else if (nodeBefore?.type === own.type) {
        joined.set(name(own), name(nodeBefore));
        tr.join(at, edit === "move" ? 2 : 1);
      }
    }
    if (!tr.steps.length) {
      const most = node.content.size;
      const place = pos + 1 + Math.min(most - 1, Math.max(1, writer.left--));
      tr.delete(place - 1, place);
    }
    const [step] = tr.steps as [Step];
    back.push({ key, kind: "type", map: wentBy(step.invert(base)) });
    base = tr.doc;
  }
  const since = back.reverse();
  const id = own.node.attrs.blockId as string;
  const place = find(base, nameOf(id));
  let steps: Step[];
  let at: [number, number][];
  if (edit === "letter") {
    const p = place.pos + 1 + Math.min(30, place.node.content.size);
    steps = [new ReplaceStep(p, p, new Slice(Fragment.from(schema.text("x")), 0, 0))];
    at = [[p, p]];
  } else if (edit === "paste") {
    const writer = new Writer(r);
    const p = place.pos + 1 + Math.min(30, place.node.content.size);
    const pasted = [40, 90, 60].map((bytes) => writer.paragraph(bytes));
    const tr = new Transform(base).replace(p, p, new Slice(Fragment.from(pasted), 1, 1));
    steps = tr.steps;
    at = [[p, p]];
  } else {
    const $item = base.resolve(place.pos - 1);
    const list = $item.parent;
    const item = $item.nodeAfter as PmNode;
    const index = $item.index();
    const to = (index + 2) % list.childCount;
    let target = $item.start();
    for (let i = 0; i < to; i++) target += list.child(i).nodeSize;
    if (to > index) target += list.child(to).nodeSize;
    if (target === $item.pos || target === $item.pos + item.nodeSize) target = $item.start() === $item.pos ? $item.end() : $item.start();
    steps = [new MoveStep($item.pos, $item.pos + item.nodeSize, target)];
    at = [
      [$item.pos, $item.pos + item.nodeSize],
      [target, target],
    ];
  }
  const writer = new Writer(r);
  const gestures = [steps];
  if (edit === "letter")
    for (let i = 1; i < letters; i++) {
      const p = (at[0] as [number, number])[0] + i;
      gestures.push([new ReplaceStep(p, p, new Slice(Fragment.from(schema.text("x")), 0, 0))]);
    }
  const batch = batchOf(`w${n}`, edit, gestures, base, version - between);
  return {
    between,
    edit,
    near,
    batch,
    at: [...at, ...seenIn(batch.waiting, schema)],
    since,
    ids: Array.from({ length: 4 }, () => writer.id()),
  };
}

export interface CaseFile {
  readonly rows: number;
  readonly size: number;
  readonly version: number;
  readonly blocks: readonly { readonly block: unknown; readonly size: number }[];
  readonly cases: readonly Case[];
}

export function casesOf(rows: number, each: number, betweens: readonly number[], seed: number, letters = 1): CaseFile {
  const doc = textOf(rows, seed);
  const r = rng(seed + 1);
  const version = 1000;
  const cases = betweens.flatMap((between) =>
    Array.from({ length: each }, (_, n) => caseOf(doc, version, between, n, r, letters))
  );
  return {
    rows: rowsOf(doc),
    size: doc.content.size,
    version,
    blocks: doc.children.map((block) => ({ block: block.toJSON(), size: block.nodeSize })),
    cases,
  };
}

if (import.meta.main) {
  const { values } = parseArgs({
    options: {
      rows: { type: "string" },
      each: { type: "string", default: "60" },
      between: { type: "string", default: "0,1,5,20,100" },
      seed: { type: "string", default: "515" },
      letters: { type: "string", default: "1" },
      out: { type: "string" },
    },
  });
  const file = casesOf(
    Number(values.rows),
    Number(values.each),
    (values.between as string).split(",").map(Number),
    Number(values.seed),
    Number(values.letters)
  );
  const json = JSON.stringify(file);
  writeFileSync(values.out as string, json);
  const words = file.blocks.reduce((sum, { block }) => sum + JSON.stringify(block).length, 0);
  const size = (pick: (c: Case) => unknown) => {
    const all = file.cases.map((c) => JSON.stringify(pick(c)).length).sort((a, b) => a - b);
    return `${all[all.length >> 1]} most ${all.at(-1)}`;
  };
  console.log(
    `${values.out}: ${file.rows} blocks, ${file.size} places, text as JSON ${words} bytes, ${file.cases.length} cases, batch ${size((c) => c.batch)} bytes, of it what the edits stood beside ${size((c) => c.batch.waiting)}, since ${size((c) => c.since)}`
  );
}
