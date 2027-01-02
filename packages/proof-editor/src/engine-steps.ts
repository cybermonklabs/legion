import type { Node as PmNode, Schema } from "@milkdown/kit/prose/model";
import { Step } from "@milkdown/kit/prose/transform";
import { relaxAskContentCheck } from "./ask-content.js";
import type { BlockSchema } from "./block-schema.js";
import { type DocumentJSON, documentFromJSON } from "./document-json.js";
import { createHeadlessProof } from "./lib-headless.js";
import { sound, type Went, wentBy } from "./steps/carry";
import { mergeLate, type Verdict } from "./steps/server";
import type { Commit, Waiting, Wire } from "./steps/side";
import { type Gap, Outside, seenIn, Shrunk } from "./engine-window";

export const speedClock = (): number => {
  const scope = globalThis as { speedClock?: () => number; performance?: { now(): number } };
  return scope.speedClock?.() ?? scope.performance?.now() ?? 0;
};

export interface Batch {
  readonly version: number;
  readonly steps: readonly Wire[];
  readonly waiting: Waiting;
}

export interface StepsRequest {
  readonly op: "steps";
  readonly version: number;
  readonly blocks: readonly (DocumentJSON | Gap)[];
  readonly batch: Batch;
  readonly since: readonly Commit[];
  readonly known?: readonly Verdict[];
  readonly ids: readonly string[];
}

export type Entry = readonly [from: number, to: number] | { readonly block: unknown; readonly size: number };

export interface StepsAnswer {
  readonly version: number;
  readonly steps: readonly { key: string; kind: string; step: unknown; map: Went; put?: unknown }[];
  readonly blocks: readonly Entry[];
  readonly results: readonly Verdict[];
  readonly times: Record<string, number>;
}

function relaxTables(schema: Schema): void {
  const { table, table_header_row, table_row } = schema.nodes;
  if (!table) return;
  table.validContent = (content) => {
    for (let i = 0; i < content.childCount; ++i) {
      const row = content.child(i);
      if (row.type !== table_row && !(i === 0 && row.type === table_header_row)) return false;
      if (!table.allowsMarks(row.marks)) return false;
    }
    return true;
  };
}

export async function stepsSchema(blockSchema: BlockSchema): Promise<Schema> {
  const { schema } = await createHeadlessProof({ blockSchema });
  relaxTables(schema);
  relaxAskContentCheck(schema);
  return schema;
}

export function entriesOf(was: PmNode, is: PmNode): Entry[] {
  const out: Entry[] = [];
  const old = (from: number, to: number) => {
    const last = out.at(-1);
    if (Array.isArray(last) && last[1] === from) out[out.length - 1] = [last[0], to];
    else if (to > from) out.push([from, to]);
  };
  const least = Math.min(was.childCount, is.childCount);
  let head = 0;
  while (head < least && was.child(head) === is.child(head)) head++;
  let tail = 0;
  while (
    tail < least - head &&
    was.child(was.childCount - 1 - tail) === is.child(is.childCount - 1 - tail)
  )
    tail++;
  old(0, head);
  const middle = new Map<PmNode, number>();
  for (let i = head; i < was.childCount - tail; i++) middle.set(was.child(i), i);
  for (let i = head; i < is.childCount - tail; i++) {
    const node = is.child(i);
    const at = middle.get(node);
    if (at === undefined) out.push({ block: node.toJSON(), size: node.nodeSize });
    else old(at, at + 1);
  }
  old(was.childCount - tail, was.childCount);
  return out;
}

export function stepsOp(schema: Schema) {
  const run = stepsIn(schema);
  return (request: StepsRequest, began: number): StepsAnswer | { readonly outside: string } => {
    try {
      return run(request, began);
    } catch (error) {
      if (error instanceof Outside) return { outside: error.message };
      throw error;
    }
  };
}

function stepsIn(schema: Schema) {
  return (request: StepsRequest, began: number): StepsAnswer => {
    const times: Record<string, number> = {};
    let at = began;
    const lap = (name: string) => {
      const now = speedClock();
      times[name] = now - at;
      at = now;
    };
    lap("parse");
    const { version, batch, known } = request;
    const doc = schema.topNodeType.create(
      null,
      request.blocks.map((one) =>
        "gap" in one
          ? (schema.nodes.paragraph as NonNullable<typeof schema.nodes.paragraph>).create()
          : documentFromJSON(schema, one)
      )
    );
    lap("tree");
    const shrunk = Shrunk.of(request.blocks, doc, request.since);
    const since = shrunk ? shrunk.since : request.since;
    let wires: readonly Wire[] = batch.steps;
    if (shrunk && batch.version === version)
      wires = shrunk.steps(wires, (step) => Step.fromJSON(schema, step as never).getMap());
    let results: readonly Verdict[] = [];
    if (batch.version !== version) {
      const told = new Map(known?.map((one) => [one.key, one]));
      let next = 0;
      if (shrunk && !shrunk.has(seenIn(batch.waiting, schema)))
        throw new Outside("a block that the writer saw is in a part of the text that did not come");
      const waiting = shrunk ? shrunk.waiting(batch.waiting) : batch.waiting;
      const merge = () =>
        mergeLate(
          waiting,
          since,
          doc,
          (key) => told.get(key),
          () => {
            const id = request.ids[next++];
            if (id === undefined) throw new Error("the request brings too few block ids");
            return id;
          }
        );
      const merged = shrunk ? shrunk.within(merge) : merge();
      wires = merged.wire;
      results = merged.verdicts;
    }
    lap("carry");
    let now = doc;
    const maps: Went[] = [];
    for (const wire of wires) {
      const step = Step.fromJSON(schema, wire.step as never);
      const next = step.apply(now);
      if (!next.doc) throw new Error(`refused ${wire.key}: ${next.failed}`);
      now = next.doc;
      if (!sound(now)) throw new Error(`refused ${wire.key}: the text would break the schema`);
      maps.push(wentBy(step));
    }
    lap("apply");
    const steps = wires.map((wire, i) => ({ ...wire, map: maps[i] as Went }));
    const answer = {
      version: version + wires.length,
      steps: shrunk ? shrunk.grown(steps) : steps,
      blocks: entriesOf(doc, now),
      results,
      times,
    };
    lap("blocks");
    return answer;
  };
}
