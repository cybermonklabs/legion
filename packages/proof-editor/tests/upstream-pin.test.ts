import { beforeAll, expect, spyOn, test } from "bun:test";
import { spawnSync } from "node:child_process";
import { existsSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import type { Ctx } from "@milkdown/kit/ctx";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { EditorState, Plugin } from "@milkdown/kit/prose/state";
import { Transform } from "@milkdown/kit/prose/transform";
import { EditorView } from "@milkdown/kit/prose/view";
import {
  applyRemoteMarks,
  comment,
  deleteMark,
  getMarks,
  marksPlugin,
  marksPluginKey,
  reject,
} from "proof-sdk-upstream/src/editor/plugins/marks";
import { renderProofMermaidSvg } from "proof-sdk-upstream/src/editor/plugins/mermaid-diagrams";
import type { StoredMark } from "proof-sdk-upstream/src/formats/marks";
import { prosemirrorToYXmlFragment } from "y-prosemirror";
import * as Y from "yjs";
import { createHeadlessProof } from "../src/lib-headless.js";
import { withDomWindow } from "./dom-window";
import { markedText } from "./mark-text";
import { typeText, withMarksEditor } from "./marks-editor";
import { viewDouble } from "./view-double";

const packageDir = join(import.meta.dir, "..");

const manifest = JSON.parse(readFileSync(join(packageDir, "package.json"), "utf8")) as {
  dependencies: Record<string, string>;
};
const tarball = join(packageDir, manifest.dependencies["proof-sdk-upstream"].replace(/^file:/, ""));

const extracted = temporaryDirectory("proof-sdk-pin");
const packed = join(extracted, "package");

beforeAll(() => {
  const result = spawnSync("tar", ["--extract", "-z", `--file=${tarball}`, "-C", extracted], {
    encoding: "utf8",
  });
  if (result.status !== 0) throw new Error(`tar could not extract ${tarball}: ${result.stderr}`);
});

test("the pinned dependency renders every proof mark with its data attributes only", async () => {
  const { schema } = await createHeadlessProof();
  const samples: Array<[string, Record<string, string>, Record<string, string>]> = [
    [
      "proofSuggestion",
      { by: "ai:tester", id: "m-1", kind: "replace" },
      { "data-kind": "replace" },
    ],
    ["proofComment", { by: "human:tester", id: "m-2" }, {}],
    ["proofFlagged", { by: "human:tester", id: "m-3" }, {}],
    ["proofApproved", { by: "human:tester", id: "m-4" }, {}],
  ];
  for (const [name, attrs, extra] of samples) {
    const type = schema.marks[name];
    if (type === undefined) throw new Error(`the editor schema has no ${name} mark`);
    const rendered: unknown = type.spec.toDOM?.(type.create(attrs), true);
    if (!Array.isArray(rendered)) throw new Error(`${name} renders no DOM output spec`);
    const proof = name.slice("proof".length).toLowerCase();
    expect({ mark: name, attrs: rendered[1] }).toEqual({
      mark: name,
      attrs: { "data-by": attrs.by, "data-id": attrs.id, "data-proof": proof, ...extra },
    });
  }
  const authored = schema.marks.proofAuthored;
  if (authored === undefined) throw new Error("the editor schema has no proofAuthored mark");
  const rendered: unknown = authored.spec.toDOM?.(
    authored.create({ by: "human:tester", id: "m-5" }),
    true
  );
  if (!Array.isArray(rendered)) throw new Error("proofAuthored renders no DOM output spec");
  expect(rendered[1]).toEqual({
    "data-by": "human:tester",
    "data-proof": "authored",
    "data-proof-id": "m-5",
  });
});

test("the pinned dependency redraws a replacement revised on a viewer's page", async () => {
  const { schema } = await createHeadlessProof();
  const suggestion = schema.marks.proofSuggestion;
  if (suggestion === undefined) throw new Error("the editor schema has no proofSuggestion mark");
  await withDomWindow(async (window) => {
    const proseContext = {
      update: (_slice: unknown, updater: (plugins: unknown[]) => unknown[]) => void updater([]),
      wait: async () => undefined,
    } as unknown as Ctx;
    await marksPlugin(proseContext)();
    const doc = schema.node("doc", null, [
      schema.node("paragraph", null, [
        schema.text("The "),
        schema.text("quick brown", [
          suggestion.create({ by: "ai:tester", id: "replace-1", kind: "replace" }),
        ]),
        schema.text(" fox"),
      ]),
    ]);
    const mount = window.document.body.appendChild(window.document.createElement("div"));
    const view = new EditorView(mount as unknown as HTMLElement, {
      state: EditorState.create({ doc, plugins: [marksPlugin.plugin()], schema }),
    });
    const createdAt = new Date(Date.now() - 60_000).toISOString();
    const replacement = (content: string): Record<string, StoredMark> => ({
      "replace-1": {
        by: "ai:tester",
        content,
        createdAt,
        kind: "replace",
        quote: "quick brown",
        status: "pending",
      },
    });

    applyRemoteMarks(view, replacement("slow red"), { hydrateAnchors: false });
    expect(view.dom.querySelector(".mark-replace-insert")?.textContent).toBe("slow red");
    applyRemoteMarks(view, replacement("slow blue"), { hydrateAnchors: false });
    expect(view.dom.querySelector(".mark-replace-insert")?.textContent).toBe("slow blue");
    view.destroy();
  });
});

function headlessMarksView(doc: ProseMirrorNode, metadata: Record<string, StoredMark>): EditorView {
  const plugin = new Plugin({
    key: marksPluginKey,
    state: {
      init: () => ({ metadata, activeMarkId: null }),
      apply: (tr, value) => {
        const meta = tr.getMeta(marksPluginKey);
        return meta?.type === "SET_METADATA" ? { ...value, metadata: meta.metadata } : value;
      },
    },
  });
  return viewDouble(EditorState.create({ doc, plugins: [plugin] })).view;
}

test("the pinned dependency acts on a split insert's own runs", async () => {
  const { schema } = await createHeadlessProof();
  const suggestion = schema.marks.proofSuggestion;
  if (suggestion === undefined) throw new Error("the editor schema has no proofSuggestion mark");
  const insert = (id: string, by: string) => suggestion.create({ by, id, kind: "insert" });
  const createdAt = new Date(Date.now() - 60_000).toISOString();
  const stored = (by: string, content: string) =>
    ({ by, content, createdAt, kind: "insert", status: "pending" }) as StoredMark;
  const doc = schema.node("doc", null, [
    schema.node("paragraph", null, [
      schema.text("The "),
      schema.text("quick ", [insert("a", "human:alice")]),
      schema.text("lazy ", [insert("b", "human:bob")]),
      schema.text("brown", [insert("a", "human:alice")]),
      schema.text(" fox"),
    ]),
  ]);
  const view = headlessMarksView(doc, {
    a: stored("human:alice", "quick brown"),
    b: stored("human:bob", "lazy "),
  });
  expect(reject(view, "a")).toBe(true);
  expect(view.state.doc.textContent).toBe("The lazy  fox");
  expect(markedText(view.state.doc, "b")).toBe("lazy ");
});

test("the pinned dependency lets two people's comments and suggestions cover the same text", async () => {
  const { schema, parseMarkdown, serializeMarkdown } = await createHeadlessProof();
  const { proofComment, proofSuggestion, proofFlagged, proofApproved, proofAuthored } =
    schema.marks;
  if (!proofComment || !proofSuggestion || !proofFlagged || !proofApproved || !proofAuthored) {
    throw new Error("the editor schema is missing a proof mark");
  }
  expect({
    proofComment: proofComment.excludes(proofComment),
    proofSuggestion: proofSuggestion.excludes(proofSuggestion),
    proofFlagged: proofFlagged.excludes(proofFlagged),
    proofApproved: proofApproved.excludes(proofApproved),
    proofAuthored: proofAuthored.excludes(proofAuthored),
  }).toEqual({
    proofComment: false,
    proofSuggestion: false,
    proofFlagged: true,
    proofApproved: true,
    proofAuthored: true,
  });

  const doc = schema.node("doc", null, [
    schema.node("paragraph", null, [schema.text("The quick brown fox")]),
  ]);
  const view = headlessMarksView(doc, {});
  const bob = comment(view, "quick brown", "human:bob", "Bob", { from: 5, to: 16 });
  const alice = comment(view, "brown", "human:alice", "Alice", { from: 11, to: 16 });
  expect(markedText(view.state.doc, bob.id)).toBe("quick brown");
  expect(markedText(view.state.doc, alice.id)).toBe("brown");

  const reparsed = parseMarkdown(serializeMarkdown(view.state.doc));
  expect(markedText(reparsed, bob.id)).toBe("quick brown");
  expect(markedText(reparsed, alice.id)).toBe("brown");

  expect(deleteMark(view, alice.id)).toBe(true);
  expect(markedText(view.state.doc, alice.id)).toBe("");
  expect(markedText(view.state.doc, bob.id)).toBe("quick brown");
});

test("the pinned dependency renders every Mermaid diagram type with its own renderer", () => {
  const diagrams = {
    sequence: [
      "sequenceDiagram",
      "  participant A as Machine A",
      "  participant B as Bucket",
      "  A->>B: create builds/M if absent",
      "  B-->>A: created",
      "  Note over A: build module M",
    ],
    class: ["classDiagram", "  Animal <|-- Duck"],
    er: ["erDiagram", "  CUSTOMER ||--o{ ORDER : places"],
    xychart: ["xychart-beta", "  x-axis [a, b, c]", "  bar [1, 2, 3]"],
    state: ["stateDiagram-v2", "  [*] --> Idle", "  Idle --> [*]"],
    flowchart: ["flowchart TD", "  A --> B"],
  };
  for (const lines of Object.values(diagrams)) {
    expect(renderProofMermaidSvg(lines.join("\n"))).toStartWith("<svg");
  }
  expect(() => renderProofMermaidSvg(["flowchart TD", "  A --> B", "  B -->"].join("\n"))).toThrow(
    "Dangling Mermaid edge"
  );
});

test("every exports entry in the committed tarball resolves to existing types (.d.ts) and runtime (.ts) members inside the archive", () => {
  const packedManifest = JSON.parse(readFileSync(join(packed, "package.json"), "utf8")) as {
    exports?: Record<string, Partial<Record<"types" | "bun" | "default", string>>>;
  };
  const entries = Object.entries(packedManifest.exports ?? {});
  expect(entries.length).toBeGreaterThan(0);
  const unresolved = entries.flatMap(([key, entry]) =>
    (["types", "bun", "default"] as const).flatMap((condition) => {
      const target = entry[condition];
      const shape = condition === "types" ? /^\.\/types\/.+\.d\.ts$/ : /^\.\/src\/.+(?<!\.d)\.ts$/;
      return target !== undefined && shape.test(target) && existsSync(join(packed, target))
        ? []
        : [`${key} ${condition}: ${target ?? "none"}`];
    })
  );
  expect(unresolved).toEqual([]);
});

test("the pinned dependency reads the document as often for many authored texts as for few", async () => {
  const { parseMarkdown, schema } = await createHeadlessProof();
  const authored = schema.marks.proofAuthored;
  if (authored === undefined) throw new Error("the editor schema has no proofAuthored mark");
  const readsOfAKey = async (paragraphs: number): Promise<number> => {
    const text = Array.from({ length: paragraphs }, (_, index) => `Entry ${index}.`).join("\n\n");
    const parsed = parseMarkdown(`${text}\n`);
    const { doc } = new Transform(parsed).addMark(
      0,
      parsed.content.size,
      authored.create({ by: "human:alice" })
    );
    const ydoc = new Y.Doc();
    prosemirrorToYXmlFragment(doc, ydoc.getXmlFragment("prosemirror"));
    let reads = 0;
    await withMarksEditor(ydoc, ({ view }) => {
      expect(view.state.doc.childCount).toBe(paragraphs);
      expect(getMarks(view.state)).toHaveLength(paragraphs);
      const textBetween = spyOn(Object.getPrototypeOf(view.state.doc), "textBetween");
      try {
        typeText(view, "x");
        reads = textBetween.mock.calls.length;
      } finally {
        textBetween.mockRestore();
      }
    });
    return reads;
  };

  expect(await readsOfAKey(60)).toBe(await readsOfAKey(3));
});
