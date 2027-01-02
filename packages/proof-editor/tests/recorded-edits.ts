import { expect } from "bun:test";
import type { DocumentJSON } from "@legion/contracts/dispatch-editor-text";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { documentFromJSON } from "../src/document-json.js";
import { createEditRules } from "../src/edit-rules/index.js";
import type {
  AgentChange,
  EditAnswer,
  EditRequest,
  Given,
  Need,
  Place,
  Put,
  Refused,
  Unit,
} from "../src/edit-rules/messages.js";
import { withBlockIds } from "../src/editor/schema/block-ids.js";
import { type Misread, misreads, withoutUnwrittenMarks } from "../src/read-back.js";
import type { ServerText } from "../src/server-text.js";

interface RecordedOp extends Omit<AgentChange, "index"> {
  readonly index?: unknown;
}

export interface RecordedEdit {
  readonly name: string;
  readonly document: DocumentJSON;
  readonly times?: number;
  readonly ops?: readonly RecordedOp[];
  readonly decision?: { readonly op: string };
  readonly asked?: EditRequest["changes"];
  readonly many?: { readonly text: string; readonly times: number };
  readonly answer: { readonly blocks?: readonly DocumentJSON[]; readonly refusal?: string };
  readonly refused?: Refused;
}

const LONG_INDEX = /"index":(\d{16,})/g;

export function recordedEdit(row: string): RecordedEdit {
  return JSON.parse(row.replace(LONG_INDEX, '"index":{"digits":"$1"}'));
}

function indexText(index: unknown): string {
  const isLong = typeof index === "object" && index !== null && "digits" in index;
  return isLong ? String(index.digits) : JSON.stringify(index);
}

const DERIVED = new Set(["alignment", "blockId", "checked", "spread"]);

function documentOf({ document, times = 1 }: RecordedEdit): DocumentJSON {
  const content = [...(document.content ?? [])];
  const last = content.at(-1) as DocumentJSON;
  for (let count = 2; count <= times; count++) {
    content.push({ ...last, attrs: { ...last.attrs, blockId: `again${count}` } });
  }
  return { ...document, content };
}

export function operationsOf({ ops = [], decision }: RecordedEdit): readonly string[] {
  return decision === undefined ? ops.map(({ op }) => op) : [decision.op];
}

function changesOf({ ops = [], many, asked }: RecordedEdit): EditRequest["changes"] {
  if (asked !== undefined) return asked;
  const full = (words: string | undefined) =>
    many && words?.replaceAll("@MANY@", many.text.repeat(many.times));
  return ops.map(({ index, ...op }) => ({
    ...op,
    ...(index !== undefined && { index: indexText(index) }),
    ...(many && { markdown: full(op.markdown), with: full(op.with) }),
  })) as unknown as EditRequest["changes"];
}

function textsOf(text: ServerText, doc: ProseMirrorNode): readonly string[] {
  const [writing] = text.writeRuns([{ blocks: doc.children, place: "whole" }]);
  if (writing.kind !== "written") throw new Error(writing.reason);
  const bytes = Buffer.from(writing.markdown);
  return writing.starts.map((from, at) => bytes.toString("utf8", from, writing.starts[at + 1]));
}

function heldIn(doc: ProseMirrorNode, id: string): number {
  let held = 0;
  doc.descendants((node) => {
    if (node.attrs.blockId === id) held++;
  });
  return held;
}

function labelsIn(doc: ProseMirrorNode): readonly string[] {
  const labels: string[] = [];
  doc.descendants(({ type, attrs }) => {
    if (type.name === "footnote_definition") labels.push(attrs.label);
  });
  return labels;
}

export type Way = "whole" | "named" | "parts";

class Asking {
  readonly #rules: (request: EditRequest) => EditAnswer;
  readonly #doc: ProseMirrorNode;
  readonly #texts: readonly string[];
  readonly #changes: EditRequest["changes"];
  readonly #blocks = new Set<number>();
  readonly #parts: boolean;
  readonly #whole = new Set<number>();
  readonly #heldIds: Record<string, number> = {};
  #words: string[] = [];
  #ids = 8;
  readonly #asked: string[] = [];

  constructor(text: ServerText, doc: ProseMirrorNode, changes: EditRequest["changes"], way: Way) {
    this.#rules = createEditRules(text);
    this.#doc = doc;
    this.#texts = textsOf(text, doc);
    this.#changes = changes;
    this.#parts = way === "parts";
    for (const [at, block] of doc.children.entries()) {
      const own = JSON.stringify(block.toJSON());
      const named = (changes as readonly AgentChange[]).some(
        ({ block: id }) => id && own.includes(`"blockId":${JSON.stringify(id)}`)
      );
      if (named || way === "whole") this.#blocks.add(at);
      if (way === "whole") this.#whole.add(at);
    }
    for (const { block } of changes as readonly AgentChange[]) {
      if (block) this.#heldIds[block] = heldIn(doc, block);
    }
  }

  answer(): EditAnswer {
    for (;;) {
      const answer = this.#rules(JSON.parse(JSON.stringify(this.#request())));
      if (answer.is !== "missing") return answer;
      this.#asked.push(JSON.stringify(answer.needs));
      if (this.#asked.length > 4) throw new Error(`asked too often: ${this.#asked.join(", ")}`);
      for (const need of answer.needs) this.#give(need);
    }
  }

  #request(): EditRequest {
    return {
      op: "edit document",
      changes: this.#changes,
      given: [...this.#blocks].sort((one, other) => one - other).map((at) => this.#given(at)),
      blockCount: this.#doc.childCount,
      footnotes: labelsIn(this.#doc),
      freshIds: Array.from({ length: this.#ids }, (_, index) => `fresh${index}`),
      heldIds: this.#heldIds,
      words: this.#words,
      limits: { elements: 65_536, cells: 10_000 },
    };
  }

  #given(at: number): Given {
    const block = this.#doc.child(at);
    const named = this.#changes as readonly AgentChange[];
    const units = block.children.map((node, index): Unit => ({ at: index, node: node.toJSON() }));
    const last = units.length - 1;
    const inParts =
      this.#parts &&
      !this.#whole.has(at) &&
      !block.isTextblock &&
      last > 1 &&
      !this.#words.some((words) => block.child(last).textContent.includes(words)) &&
      !named.some(({ index }) => index === `${last}`);
    if (!inParts) {
      return { is: "block", unit: { at, node: block.toJSON(), markdown: this.#texts[at] } };
    }
    const around = block.copy().toJSON() as DocumentJSON;
    const children = units.slice(0, last) as unknown as readonly [Unit, ...Unit[]];
    return { is: "part", of: [{ at, around }], count: units.length, children };
  }

  #give(need: Need): void {
    switch (need.is) {
      case "document":
        for (const at of this.#doc.children.keys()) {
          this.#blocks.add(at);
          this.#whole.add(at);
        }
        return;
      case "blocks":
        for (const at of need.at) {
          this.#blocks.add(at);
          this.#whole.add(at);
        }
        return;
      case "blocks with words":
        this.#words = [...this.#words, ...need.words];
        for (const [at, block] of this.#doc.children.entries()) {
          if (need.words.some((words) => block.textContent.includes(words))) this.#blocks.add(at);
        }
        return;
      case "count of ids":
        for (const id of need.ids) this.#heldIds[id] = heldIn(this.#doc, id);
        return;
      case "fresh ids":
        this.#ids = need.count;
    }
  }
}

function within(
  holder: ProseMirrorNode,
  path: readonly number[],
  change: (holder: ProseMirrorNode) => ProseMirrorNode
): ProseMirrorNode {
  const [at, ...rest] = path;
  if (at === undefined) return change(holder);
  return holder.copy(holder.content.replaceChild(at, within(holder.child(at), rest, change)));
}

function withPuts(text: ServerText, doc: ProseMirrorNode, puts: readonly Put[]): ProseMirrorNode {
  return [...puts].reverse().reduce((held, { where, nodes }) => {
    if (where.is === "content") throw new Error("the edit of a whole paragraph names its content");
    return within(held, where.is === "blocks" ? [] : where.of, (holder) => {
      const children = [...holder.children];
      const added = nodes.map((node) => documentFromJSON(text.editor.schema, node));
      children.splice(where.from, where.to - where.from, ...added);
      return holder.type.create(holder.attrs, children);
    });
  }, doc);
}

function idsOf(doc: ProseMirrorNode): ReadonlySet<string> {
  const ids = new Set<string>();
  doc.descendants((node) => {
    if (node.attrs.blockId) ids.add(node.attrs.blockId);
  });
  return ids;
}

function comparable(doc: ProseMirrorNode, start: ProseMirrorNode): unknown {
  const held = idsOf(start);
  const named = new Map<string, string>();
  const nameOf = (id: string) => {
    if (held.has(id)) return id;
    if (!named.has(id)) named.set(id, `new ${named.size}`);
    return named.get(id);
  };
  return JSON.parse(JSON.stringify(doc), (key, value) =>
    key === "blockId" && typeof value === "string" ? nameOf(value) : value
  );
}

function withoutDerived(doc: ProseMirrorNode): unknown {
  return JSON.parse(JSON.stringify(doc), (key, value) => (DERIVED.has(key) ? undefined : value));
}

function positionOf(doc: ProseMirrorNode, { block, offset }: Place): number {
  let position = -1;
  let holder = doc;
  for (const at of block) {
    position++;
    for (const before of holder.children.slice(0, at)) position += before.nodeSize;
    holder = holder.child(at);
  }
  return position + offset;
}

function judged(
  refused: Refused,
  positionAt: (place: Place) => number
): { readonly change: number; readonly refusal: unknown } {
  const { change, refusal } = refused;
  const reduced = JSON.parse(JSON.stringify(refusal), (_, value) => {
    if (Array.isArray(value?.block) && typeof value.offset === "number") return positionAt(value);
    if (value?.is === "settled") return undefined;
    return value?.is === "refused" ? judged(value.refused, positionAt) : value;
  });
  return { change, refusal: reduced };
}

function compareRefusals(doc: ProseMirrorNode, answer: EditAnswer, recorded: Refused): void {
  if (answer.is !== "refused") throw new Error(`accepted, want ${JSON.stringify(recorded)}`);
  expect(judged(answer.refused, (place) => positionOf(doc, place))).toEqual(
    judged(recorded, ({ offset }) => offset)
  );
}

function misreadOf(
  text: ServerText,
  doc: ProseMirrorNode,
  blocks: readonly ProseMirrorNode[],
  place: "opening" | "inside"
): string | undefined {
  if (blocks.length === 0) return undefined;
  const [writing] = text.writeRuns([{ blocks, place, footnotes: labelsIn(doc) }]);
  if (writing.kind === "refused") return writing.reason;
  if (writing.same) return undefined;
  return "misread" in writing ? writing.misread : writing.unreadable;
}

function blockOf(doc: ProseMirrorNode, id: unknown): readonly ProseMirrorNode[] {
  const found: ProseMirrorNode[] = [];
  doc.descendants((node) => {
    if (id && node.attrs.blockId === id) found.push(node);
  });
  return found;
}

function misreadsIn(
  text: ServerText,
  doc: ProseMirrorNode,
  block: ProseMirrorNode
): readonly Misread[] {
  const [writing] = text.writeRuns([
    { blocks: [block], place: "inside", footnotes: labelsIn(doc), readBack: true },
  ]);
  if (!("read" in writing) || writing.read === undefined) return [];
  const among = (blocks: readonly ProseMirrorNode[]) => doc.type.create(null, blocks);
  return [...misreads(among([withoutUnwrittenMarks(block)]), among(writing.read))];
}

function misreadBefore(
  text: ServerText,
  start: ProseMirrorNode,
  written: ProseMirrorNode,
  { where, nodes }: Put
): boolean {
  const place = where.from === 0 ? "opening" : "inside";
  if (start.children.slice(1).some(({ type }) => type.name === "frontmatter")) return true;
  if (misreadOf(text, start, start.children.slice(where.from, where.to), place)) return true;
  const misread = written.children
    .slice(where.from, where.from + nodes.length)
    .filter((node) => misreadOf(text, written, [node], "inside"));
  const known = new Set<string>();
  const nameOf = ({ block, reason }: Misread) => JSON.stringify([block.attrs.blockId, reason]);
  for (const stale of start.children.flatMap((block) => misreadsIn(text, start, block))) {
    if (stale.block.attrs.blockId) known.add(nameOf(stale));
  }
  return (
    misread.length > 0 &&
    misread.every((node) => {
      if (misreadOf(text, start, blockOf(start, node.attrs.blockId), "inside")) return true;
      const inside = misreadsIn(text, written, node);
      return inside.length > 0 && inside.every((each) => known.has(nameOf(each)));
    })
  );
}

const JUDGES_THE_STORED_TEXT = /would be stored as (?:reads back otherwise|cannot be read back)/;

export function compareEdit(text: ServerText, edit: RecordedEdit, way: Way): void {
  const nodeOf = (json: DocumentJSON) => documentFromJSON(text.editor.schema, json);
  const stored = nodeOf(documentOf(edit));
  let minted = 0;
  const start = withBlockIds(stored, () => `given ${minted++}`);
  const answer = new Asking(text, start, changesOf(edit), way).answer();
  const steps = "steps" in answer ? answer.steps : [];
  const stepped = steps.reduce((doc, { put }) => withPuts(text, doc, put), start);
  if (edit.answer.refusal !== undefined) {
    if (edit.refused !== undefined) compareRefusals(stepped, answer, edit.refused);
    else if (answer.is === "settled" && JUDGES_THE_STORED_TEXT.test(edit.answer.refusal)) {
      const namesStay = String(labelsIn(start)) === String(labelsIn(stepped));
      if (namesStay) expect(answer.settled.map(({ same }) => same)).toContain(false);
    }
    return;
  }
  if (answer.is !== "settled") throw new Error(JSON.stringify(answer));
  const puts = answer.settled.map(({ put }) => put);
  const blocks = edit.answer.blocks as readonly DocumentJSON[];
  const wanted = nodeOf({ type: "doc", content: blocks });
  expect(comparable(withPuts(text, start, puts), stored)).toEqual(comparable(wanted, stored));
  expect(withoutDerived(stepped)).toEqual(withoutDerived(wanted));
  for (const { same, put } of answer.settled) {
    if (same) continue;
    const written = withPuts(text, start, [put]);
    if (misreadBefore(text, start, written, put)) continue;
    const { from } = put.where;
    const nodes = written.children.slice(from, from + put.nodes.length);
    const reason = misreadOf(text, written, nodes, from === 0 ? "opening" : "inside");
    throw new Error(`a text that read back is written as one that does not: ${reason}`);
  }
}
