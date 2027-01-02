import { appendFileSync } from "node:fs";
import type { Node as PmNode, Schema } from "@milkdown/kit/prose/model";
import { Step } from "@milkdown/kit/prose/transform";
import { type StepsAnswer, type StepsRequest, stepsOp } from "../src/engine-steps";
import { type Gap, nearest, seenIn, touchedBy, windowOf } from "../src/engine-window";
import type { Verdict } from "../src/steps/server";
import type { Commit } from "../src/steps/side";

export const story = { of: "" };
export const isPad = (node: PmNode): boolean => String(node.attrs.blockId ?? "").startsWith("pad");

export function padded(doc: PmNode, chars: { take(n: number): string }, pads: number): PmNode {
  if (!pads) return doc;
  const { schema } = doc.type;
  let n = 0;
  const pad = (i: number): PmNode => {
    const attrs = () => ({ blockId: `pad${n++}` });
    const line = () => schema.node("paragraph", attrs(), schema.text(chars.take(4)));
    if (i % 7 === 3) return schema.node("hr", attrs());
    if (i % 7 === 5)
      return schema.node("bullet_list", attrs(), [
        schema.node("list_item", attrs(), [line()]),
        schema.node("list_item", attrs(), [line()]),
      ]);
    return line();
  };
  const some = (count: number) => Array.from({ length: count }, (_, i) => pad(i));
  const half = Math.ceil(doc.childCount / 2);
  return doc.type.create(doc.attrs, [
    ...some(pads),
    ...doc.children.slice(0, half),
    ...some(Math.ceil(pads / 2)),
    ...doc.children.slice(half),
    ...some(pads),
  ]);
}

interface Late {
  readonly doc: PmNode;
  readonly version: number;
  readonly since: readonly Commit[];
  readonly batch: StepsRequest["batch"];
  readonly known: readonly Verdict[];
  readonly twice: boolean;
  readonly ids: readonly string[];
  readonly out: { readonly commits: readonly Commit[]; readonly verdicts: readonly Verdict[] };
}

const ops = new Map<Schema, ReturnType<typeof stepsOp>>();
const counts: Record<string, number> = {};
const kinds: Record<string, [all: number, same: number, gaps: number]> = {};
const count = (name: string, n = 1) => {
  counts[name] = (counts[name] ?? 0) + n;
};
const NEAREST = Number(process.env.NEAREST ?? 20);
const BESIDE = Number(process.env.BESIDE ?? 1);

const plain = (value: unknown): unknown => JSON.parse(JSON.stringify(value));
const parts = ({ commits, verdicts }: Late["out"]) => ({
  steps: commits.map(({ key, kind, step, put, map }) => plain({ key, kind, step, put, map })),
  results: plain(verdicts),
});

function textAfter(doc: PmNode, answer: StepsAnswer, blocks: readonly PmNode[][]): PmNode {
  return doc.type.create(
    doc.attrs,
    answer.blocks.flatMap((one) =>
      "block" in one ? [doc.type.schema.nodeFromJSON(one.block)] : blocks.slice(one[0], one[1]).flat()
    )
  );
}

const sorted = (value: unknown): unknown =>
  Array.isArray(value)
    ? value.map(sorted)
    : value && typeof value === "object"
      ? Object.fromEntries(
          Object.entries(value)
            .sort(([a], [b]) => (a < b ? -1 : 1))
            .map(([key, one]) => [key, sorted(one)])
        )
      : value;
const same = (a: unknown, b: unknown) => JSON.stringify(sorted(a)) === JSON.stringify(sorted(b));

export function compare(late: Late): void {
  const { doc, version, since, batch, known, out } = late;
  const { schema } = doc.type;
  let run = ops.get(schema);
  if (!run) ops.set(schema, (run = stepsOp(schema)));
  let at: [number, number][];
  try {
    at = touchedBy(batch.steps, (step) => Step.fromJSON(schema, step as never).getMap());
  } catch (error) {
    count(`no places: ${(error as Error).message}`);
    return;
  }
  const own = at;
  if (!process.env.UNSEEN) at = [...own, ...seenIn(batch.waiting, schema)];
  const want = parts(out);
  let after = doc;
  for (const { step } of out.commits) after = Step.fromJSON(schema, step as never).apply(after).doc as PmNode;
  const entries = windowOf(
    doc.children.map((node) => node.nodeSize),
    since.map(({ map }) => map),
    at,
    BESIDE
  );
  const inside = entries.filter(({ size }) => !size).map(({ from }) => from);
  const gaps = entries.length - inside.length;
  const wholeBlocks = doc.children.map((node) => [node]);
  const windowBlocks = entries.map(({ from, to }) => doc.children.slice(from, to));
  const cut = { ...batch, waiting: nearest(batch.waiting, NEAREST) };
  const bites = !same(cut.waiting, batch.waiting);
  const overlap = windowOf(doc.children.map((node) => node.nodeSize), since.map(({ map }) => map), [], 0)
    .filter(({ size }) => !size)
    .some(({ from }) =>
      windowOf(doc.children.map((node) => node.nodeSize), since.map(({ map }) => map), own, 0, true)
        .filter(({ size }) => !size)
        .some((one) => one.from === from)
    );
  count("late batches");
  count("late batches with a step of others in the same block", overlap ? 1 : 0);
  count("late batches with a gap", gaps ? 1 : 0);
  count("blocks left out", doc.childCount - inside.length);
  count("blocks in all", doc.childCount);
  count("late batches of several gestures", new Set(batch.waiting.edits.map(({ group }) => group)).size > 1 ? 1 : 0);
  count("late batches with words below a table or in a paragraph of their own", out.verdicts.some(({ rescued }) => rescued) ? 1 : 0);
  count("late batches that the nearest 20 change", bites ? 1 : 0);
  for (const kind of new Set(batch.waiting.edits.map(({ kind }) => kind))) {
    const row = (kinds[kind] ??= [0, 0, 0]);
    row[0]++;
    if (overlap) row[1]++;
    if (gaps) row[2]++;
  }
  const forms: [string, boolean, StepsRequest["batch"], boolean][] = [
    ["whole", false, batch, true],
    ["window", true, batch, gaps > 0],
    ["nearest 20", false, cut, bites],
    ["window and nearest 20", true, cut, bites && gaps > 0],
  ];
  for (const [name, small, sent, asked] of forms) {
    if (!asked) continue;
    count(`${name}: asked`);
    const request = {
      op: "steps",
      version,
      blocks: small
        ? entries.map(({ from, size }): unknown => (size ? ({ gap: size } as Gap) : doc.child(from).toJSON()))
        : doc.children.map((node) => node.toJSON() as unknown),
      batch: sent,
      since: since.map(({ key, map, put }) => ({ key, map, ...(put ? { put } : {}) })),
      known,
      ids: late.ids,
    };
    let fault = "";
    let got: unknown;
    try {
      const answer = run(JSON.parse(JSON.stringify(request)) as StepsRequest, 0);
      if ("outside" in answer) {
        count(`${name}: outside the window, so Go asks again with the whole text`);
        continue;
      }
      got = { steps: plain(answer.steps), results: plain(answer.results) };
      const { steps, results } = got as { steps: unknown; results: unknown };
      const now = textAfter(doc, answer, small ? windowBlocks : wholeBlocks);
      if (!now.eq(after)) fault = "another text";
      else if (!same(steps, want.steps)) fault = "the same text by other steps";
      else if (!same(results, want.results)) fault = "the same text, another result";
    } catch (error) {
      got = String((error as Error).stack).slice(0, 900);
      fault = `no answer: ${(error as Error).message.slice(0, 80)}`;
    }
    if (!fault) {
      count(`${name}: the same`);
      continue;
    }
    count(`${name}: ${fault}`);
    const line = { of: story.of, form: name, fault, kinds: batch.waiting.edits.map(({ kind }) => kind), twice: late.twice, want, got, request, at, doc: doc.toJSON() };
    console.log(`DIFFERENT ${name}: ${fault} | ${story.of} | ${line.kinds.join()}`);
    if (process.env.DIFFERENT) appendFileSync(process.env.DIFFERENT, `${JSON.stringify(line)}\n`);
  }
}

export const compared = (): void => console.log("WINDOWS", JSON.stringify({ counts, kinds }));
