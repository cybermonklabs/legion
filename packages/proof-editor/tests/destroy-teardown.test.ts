import { expect, test } from "bun:test";
import { prosemirrorToYXmlFragment } from "y-prosemirror";
import * as Y from "yjs";

import {
  type CreateProofEditorOptions,
  createProofEditor,
  type EditorReferences,
  type ProofEditorHandle,
  type ReferenceCandidate,
  type ReferenceTarget,
} from "../src/lib";
import { createHeadlessProof } from "../src/lib-headless.js";
import { serverBlockSchema } from "./block-schema-fixture";
import { withDomWindow } from "./dom-window";

function scan(text: string): ReferenceCandidate[] {
  return Array.from(text.matchAll(/dispatch:\/\/[^\s<`]+|\b[A-Z]+-\d+\b/g), (match) => ({
    end: match.index + match[0].length,
    key: match[0],
    start: match.index,
  }));
}

const CORE_1: ReferenceTarget = {
  href: "dispatch://CORE-1",
  label: "CORE-1, In progress, Fix the thing",
  status: "in_progress",
  title: "CORE-1",
};

function statusMark(document: Document, status: string): Element {
  const mark = document.createElement("i");
  mark.dataset.statusMark = status;
  return mark;
}

function references(targets: Record<string, ReferenceTarget | null>): EditorReferences {
  return {
    mentions: new Map(),
    onKeys: () => {},
    scan,
    statusMark,
    targets: new Map(Object.entries(targets)),
  };
}

const BODY = "Linked: [`dispatch://CORE-1`](dispatch://CORE-1) and `--window` after it.\n";

async function withTornDownEditor(
  run: (editor: ProofEditorHandle) => void | Promise<void>,
  options: Partial<CreateProofEditorOptions> = {}
): Promise<void> {
  const { parseMarkdown } = await createHeadlessProof();
  const ydoc = new Y.Doc();
  prosemirrorToYXmlFragment(parseMarkdown(BODY), ydoc.getXmlFragment("prosemirror"));
  await withDomWindow(async (window) => {
    const root = window.document.body.appendChild(window.document.createElement("div"));
    const handle = await createProofEditor(root as unknown as HTMLElement, {
      heatMapMode: "hidden",
      onMarkClick: () => {},
      onMarkHover: () => {},
      user: { color: "#0369a1", name: "alice" },
      ydoc,
      ...options,
    });
    handle.setReferences(references({ "dispatch://CORE-1": CORE_1 }));
    try {
      await run(handle);
    } finally {
      await handle.destroy();
    }
  });
}

test("destroy takes the view down before the ctx that draws it", async () => {
  await withTornDownEditor((handle) => {
    const { view } = handle;
    const title = view.dom.querySelector("a code > .dispatch-reference");
    expect(title?.textContent).toBe(" CORE-1");

    void handle.destroy();

    const inlineCode = view.state.schema.marks.inlineCode;
    expect(() => inlineCode.spec.toDOM?.(inlineCode.create(), true)).toThrow(
      'Context "inlineCodeAttr" not found, do you forget to inject it?'
    );
    expect(view.isDestroyed).toBe(true);
  });
});

test("a host write that lands after destroy draws nothing and throws nothing", async () => {
  await withTornDownEditor((handle) => {
    const blockId = handle.view.dom.querySelector("p")?.getAttribute("data-block-id") ?? "";
    expect(blockId).not.toBe("");

    void handle.destroy();

    expect(() => handle.setReferences(null)).not.toThrow();
    expect(() => handle.setActiveMarks(["mark-1"])).not.toThrow();
    expect(() => handle.setActiveBlocks([blockId])).not.toThrow();
    expect(() => handle.setBlockMarks([{ blockId, className: "dispatch-unread" }])).not.toThrow();
    expect(() =>
      handle.setChangeDecorations({
        text: [{ blockIndex: 0, className: "dispatch-change", range: { from: 0, to: 6 } }],
        widgets: [],
      })
    ).not.toThrow();
    expect(() => handle.destroy()).not.toThrow();
  });
});

test("every other write on the handle does nothing after destroy, and says so", async () => {
  await withTornDownEditor(
    (handle) => {
      const markId = handle.view.dom.querySelector<HTMLElement>("[data-id]")?.dataset.id;
      const blockId = handle.view.dom.querySelector("p")?.getAttribute("data-block-id") ?? "";
      expect(handle.blockMenuItems().length).toBeGreaterThan(0);
      const staleMenuItem = handle.blockMenuItems()[0];

      void handle.destroy();

      expect(() => handle.setAccess("read")).not.toThrow();
      expect(() => handle.setMarkdown("Something else entirely.\n")).not.toThrow();
      expect(() => handle.applyRemoteMarks({})).not.toThrow();
      expect(() => handle.removeMark(markId ?? "no-such-mark")).not.toThrow();
      expect(handle.retypeMark(markId ?? "no-such-mark", "comment")).toEqual({
        refused: "missing",
      });
      expect(handle.remarkMark(markId ?? "no-such-mark", "comment", "Linked", null)).toEqual({
        refused: "gone",
      });
      expect(handle.commentOnSelection()).toBe(false);
      expect(handle.insertTypedBlock("ask")).toBe(false);
      expect(handle.retypeBlock(blockId, "ask")).toBe(false);
      expect(handle.setBlockAttributes(blockId, {})).toBe(false);
      expect(handle.blockMenuItems()).toEqual([]);
      expect(() => staleMenuItem?.run()).not.toThrow();
    },
    { blockSchema: serverBlockSchema }
  );
});
