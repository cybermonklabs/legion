import { expect, test } from "bun:test";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { accept, suggestReplace } from "proof-sdk-upstream/src/editor/plugins/marks";
import * as Y from "yjs";
import type { DocumentJSON } from "../src/document-json";
import { createHeadlessProof } from "../src/lib-headless.js";
import { type MarksEditor, withMarksEditor } from "./marks-editor";

const BY = "a reader";

function nested(depth: number): unknown {
  let value: unknown = "innermost";
  for (let level = 0; level < depth; level += 1) {
    value = level % 2 === 0 ? [value] : { in: value };
  }
  return value;
}

type Run = readonly [text: string, marks: readonly (readonly [type: string, attrs: unknown])[]];

interface Input {
  readonly name: string;
  readonly code: string;
  readonly marks: readonly {
    readonly attrs: Record<string, unknown>;
    readonly quote: string;
    readonly type: string;
  }[];
  readonly expected: readonly Run[];
}

const INPUTS: readonly Input[] = [
  {
    code: "past words, kept words, plain",
    expected: [
      ["past words, ", []],
      ["kept words", [["proofFlagged", { by: BY, id: nested(99) }]]],
      [", plain", []],
    ],
    marks: [
      { attrs: { by: BY, id: nested(100) }, quote: "past words", type: "proofFlagged" },
      { attrs: { by: BY, id: nested(99) }, quote: "kept words", type: "proofFlagged" },
    ],
    name: "flags whose id nests 100 and 99 deep",
  },
  {
    code: "strong words, plain",
    expected: [["strong words, plain", []]],
    marks: [{ attrs: {}, quote: "strong words", type: "strong" }],
    name: "strong, which a code block does not allow",
  },
];

function rangeOf(input: Input, quote: string): { from: number; to: number } {
  const from = input.code.indexOf(quote);
  return { from, to: from + quote.length };
}

function fence(input: Input): string {
  const meta = input.marks.map(({ attrs, quote, type }) => ({
    attrs,
    ...rangeOf(input, quote),
    type,
  }));
  return `\`\`\`js proof:${btoa(JSON.stringify(meta))}\n${input.code}\n\`\`\``;
}

function markdown(input: Input): string {
  return `Before the code.\n\n${fence(input)}\n`;
}

function tree(input: Input): DocumentJSON {
  const content: DocumentJSON[] = [];
  let at = 0;
  for (const { attrs, quote, type } of input.marks) {
    const { from, to } = rangeOf(input, quote);
    if (from > at) content.push({ text: input.code.slice(at, from), type: "text" });
    content.push({ marks: [{ attrs, type }], text: quote, type: "text" });
    at = to;
  }
  if (at < input.code.length) content.push({ text: input.code.slice(at), type: "text" });
  return {
    content: [{ attrs: { language: "js" }, content, type: "code_block" }],
    type: "doc",
  };
}

function joined(runs: readonly Run[]): Run[] {
  const out: Run[] = [];
  for (const [text, marks] of runs) {
    const kept = marks.filter(([type]) => type !== "proofAuthored");
    const last = out.at(-1);
    if (last !== undefined && JSON.stringify(last[1]) === JSON.stringify(kept)) {
      out[out.length - 1] = [last[0] + text, kept];
    } else {
      out.push([text, kept]);
    }
  }
  return out;
}

function readDocument(doc: ProseMirrorNode): Run[] {
  const runs: Run[] = [];
  doc.descendants((node, _position, parent) => {
    if (node.isText && parent?.type.name === "code_block") {
      runs.push([node.text ?? "", node.marks.map((mark) => [mark.type.name, mark.attrs] as const)]);
    }
    return true;
  });
  return joined(runs);
}

type Delta = { insert: unknown; attributes?: Record<string, unknown> };

function readShared(ydoc: Y.Doc): Run[] {
  const runs: Run[] = [];
  const walk = (parent: Y.XmlFragment | Y.XmlElement) => {
    for (const child of parent.toArray()) {
      if (child instanceof Y.XmlElement) walk(child);
      if (!(child instanceof Y.XmlText)) continue;
      if (!(parent instanceof Y.XmlElement && parent.nodeName === "code_block")) continue;
      for (const { attributes = {}, insert } of child.toDelta() as Delta[]) {
        if (typeof insert === "string") runs.push([insert, Object.entries(attributes)]);
      }
    }
  };
  walk(ydoc.getXmlFragment("prosemirror"));
  return joined(runs);
}

async function readEditor(
  seed: string,
  act: (editor: MarksEditor) => void
): Promise<[where: string, runs: Run[]][]> {
  const readings: [string, Run[]][] = [];
  await withMarksEditor(seed, (editor) => {
    act(editor);
    readings.push(
      ["the editor's document", readDocument(editor.view.state.doc)],
      ["the Yjs document", readShared(editor.ydoc)]
    );
  });
  return readings;
}

const SEAMS: readonly {
  readonly name: string;
  readonly read: (input: Input) => Promise<[where: string, runs: Run[]][]>;
}[] = [
  {
    name: "seam 1 (headless parseMarkdown)",
    read: async (input) => {
      const { parseMarkdown } = await createHeadlessProof();
      return [["the parsed document", readDocument(parseMarkdown(markdown(input)))]];
    },
  },
  {
    name: "seam 2 (shared parserCtx, a suggestion's accept)",
    read: (input) =>
      readEditor("old\n", ({ view }) => {
        const suggestion = suggestReplace(view, "old", "human:bob", fence(input), {
          from: 1,
          to: 4,
        });
        if (suggestion === null) throw new Error("the suggestion was not written");
        expect(accept(view, suggestion.id), "the accept").toBe(true);
      }),
  },
  {
    name: "seam 3 (ProofEditorHandle.setMarkdown)",
    read: (input) => readEditor("Seed.", ({ handle }) => handle.setMarkdown(markdown(input))),
  },
  {
    name: "seam 4 (ProofEditorHandle.setDocumentJSON)",
    read: (input) => readEditor("Seed.", ({ handle }) => handle.setDocumentJSON(tree(input))),
  },
];

test("each import seam that reads no DOM drops a mark whose attribute nests 100 deep and a mark its textblock does not allow, keeping their text, and keeps a mark whose attribute nests 99 deep", async () => {
  for (const seam of SEAMS) {
    for (const input of INPUTS) {
      const where = `${seam.name}, ${input.name}`;
      const readings = await seam.read(input).catch((error: unknown) => {
        throw new Error(`${where}: threw`, { cause: error });
      });
      for (const [what, runs] of readings) {
        expect(runs, `${where}: ${what}`).toEqual([...input.expected]);
      }
    }
  }
});
