import { beforeAll, describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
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
  Put,
  Refused,
  Unit,
} from "../src/edit-rules/messages.js";
import { createServerText, type ServerText } from "../src/server-text.js";
import { serverBlockSchema } from "./block-schema-fixture";

interface RecordedOp extends Omit<AgentChange, "index"> {
  readonly index?: unknown;
}

interface Recorded {
  readonly name: string;
  readonly document: DocumentJSON;
  readonly times?: number;
  readonly ops: readonly RecordedOp[];
  readonly many?: { readonly text: string; readonly times: number };
  readonly answer: { readonly blocks?: readonly DocumentJSON[]; readonly refusal?: string };
  readonly refused?: Refused;
}

const COMPARED = "../../envoy/internal/dispatch/docs/editcompare/testdata/";

function dataOf(name: string): string {
  return readFileSync(new URL(`${COMPARED}${name}`, import.meta.url), "utf8");
}

const OPERATIONS = ["replace", "insert", "delete", "move", "retype", "delete_row", "delete_column"];

const ruled: readonly string[] = JSON.parse(dataOf("ruled.json"));

const recorded: readonly Recorded[] = dataOf("answers.jsonl")
  .trimEnd()
  .split("\n")
  .map((line) => JSON.parse(line))
  .filter(({ ops }: Recorded) =>
    ops.every(({ op }) => ruled.includes(op) || !OPERATIONS.includes(op))
  );

const DERIVED = new Set(["alignment", "blockId", "checked", "spread"]);

let text: ServerText;
let rules: (request: EditRequest) => EditAnswer;

beforeAll(async () => {
  text = await createServerText(serverBlockSchema);
  rules = createEditRules(text);
});

function nodeOf(json: DocumentJSON): ProseMirrorNode {
  return documentFromJSON(text.editor.schema, json);
}

function documentOf({ document, times = 1 }: Recorded): ProseMirrorNode {
  const content = [...(document.content ?? [])];
  const last = content.at(-1) as DocumentJSON;
  for (let count = 2; count <= times; count++) {
    content.push({ ...last, attrs: { ...last.attrs, blockId: `again${count}` } });
  }
  return nodeOf({ ...document, content });
}

function changesOf({ ops, many }: Recorded): EditRequest["changes"] {
  const full = (words: string | undefined) =>
    many && words?.replaceAll("@MANY@", many.text.repeat(many.times));
  return ops.map(({ index, ...op }) => ({
    ...op,
    ...(index !== undefined && { index: JSON.stringify(index) }),
    ...(many && { markdown: full(op.markdown), with: full(op.with) }),
  })) as unknown as EditRequest["changes"];
}

function textsOf(doc: ProseMirrorNode): readonly string[] {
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

type Way = "whole" | "named" | "parts";

class Server {
  readonly #doc: ProseMirrorNode;
  readonly #texts: readonly string[];
  readonly #changes: EditRequest["changes"];
  readonly #blocks = new Set<number>();
  readonly #parts: boolean;
  readonly #whole = new Set<number>();
  readonly #heldIds: Record<string, number> = {};
  #words: string[] = [];
  #ids = 8;
  calls = 0;

  constructor(doc: ProseMirrorNode, changes: EditRequest["changes"], way: Way) {
    this.#doc = doc;
    this.#texts = textsOf(doc);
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
      this.calls++;
      const answer = rules(JSON.parse(JSON.stringify(this.#request())));
      if (answer.is !== "missing") return answer;
      for (const need of answer.needs) this.#give(need);
      expect(this.calls).toBeLessThan(5);
    }
  }

  #request(): EditRequest {
    return {
      op: "edit document",
      changes: this.#changes,
      given: [...this.#blocks].sort((one, other) => one - other).map((at) => this.#given(at)),
      blockCount: this.#doc.childCount,
      footnotes: [],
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

function withPuts(doc: ProseMirrorNode, puts: readonly Put[]): ProseMirrorNode {
  return puts.toReversed().reduce((held, { where, nodes }) => {
    if (where.is === "content") throw new Error("the edit of a whole paragraph names its content");
    return within(held, where.is === "blocks" ? [] : where.of, (holder) => {
      const children = holder.children.toSpliced(
        where.from,
        where.to - where.from,
        ...nodes.map(nodeOf)
      );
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

describe.each(["whole", "named", "parts"] as const)("a recorded edit from %s blocks", (way) => {
  test.each(recorded.map((row) => [`${row.ops.map(({ op }) => op).join(" ")}: ${row.name}`, row]))(
    "%s",
    (_, row) => {
      const edit = row as Recorded;
      const start = documentOf(edit);
      const answer = new Server(start, changesOf(edit), way).answer();
      if (edit.answer.refusal !== undefined) {
        if (edit.refused !== undefined) {
          expect(answer).toMatchObject({ is: "refused", refused: edit.refused });
        }
        return;
      }
      if (answer.is !== "settled") throw new Error(JSON.stringify(answer));
      const settled = withPuts(
        start,
        answer.settled.map(({ put }) => put)
      );
      const stepped = answer.steps.reduce((doc, { put }) => withPuts(doc, put), start);
      const blocks = edit.answer.blocks as readonly DocumentJSON[];
      const wanted = nodeOf({ type: "doc", content: blocks });
      expect(comparable(settled, start)).toEqual(comparable(wanted, start));
      expect(withoutDerived(stepped)).toEqual(withoutDerived(wanted));
      for (const { same } of answer.settled) expect(same).toBeTrue();
    }
  );
});
