import type { EditorView } from "@milkdown/kit/prose/view";
import { prosemirrorToYXmlFragment } from "y-prosemirror";
import * as Y from "yjs";
import {
  type CreateProofEditorOptions,
  createProofEditor,
  type ProofEditorHandle,
} from "../src/lib";
import { createHeadlessProof } from "../src/lib-headless.js";
import { endOfTask } from "../src/progressive-build";
import { withDomWindow } from "./dom-window";

export const BLOCKS = 160;

export const HELD_BLOCKS = 12;

export const UNDRAWN = 9;

export function paragraph(index: number): string {
  return `Paragraph ${index} of the ledger.`;
}

export function paragraphs(blocks: number): string {
  return `${Array.from({ length: blocks }, (_, index) => paragraph(index)).join("\n\n")}\n`;
}

export function blocksBuilt(root: HTMLElement): number {
  return root.querySelectorAll("[data-block-id]").length;
}

export function textOf(node: Y.XmlFragment | Y.XmlText | Y.XmlHook): string {
  if (node instanceof Y.XmlText) {
    const delta = node.toDelta() as { insert?: unknown }[];
    return delta.map(({ insert }) => (typeof insert === "string" ? insert : "")).join("");
  }
  return node instanceof Y.XmlFragment ? node.toArray().map(textOf).join("") : "";
}

export function everyBlockText(fragment: Y.XmlFragment): string[] {
  return fragment.toArray().map(textOf);
}

export interface Batch {
  readonly after: number;
  readonly before: number;
  readonly ids: readonly string[];
}

export interface StoredBlock {
  readonly comments: string[];
  readonly id: string;
  readonly text: string;
}

export function storedBlocks(fragment: Y.XmlFragment): StoredBlock[] {
  return fragment.toArray().map((block) => {
    const comments = new Set<string>();
    const element = block instanceof Y.XmlElement ? block : null;
    for (const child of element?.toArray() ?? []) {
      if (!(child instanceof Y.XmlText)) continue;
      for (const op of child.toDelta() as { attributes?: Record<string, { id?: unknown }> }[]) {
        for (const [key, mark] of Object.entries(op.attributes ?? {})) {
          if (key.split("--")[0] === "proofComment" && typeof mark.id === "string") {
            comments.add(mark.id);
          }
        }
      }
    }
    const id = element?.getAttribute("blockId");
    return { comments: [...comments], id: typeof id === "string" ? id : "", text: textOf(block) };
  });
}

export function storedId(fragment: Y.XmlFragment, index: number): string {
  const block = fragment.get(index);
  const id = block instanceof Y.XmlElement ? block.getAttribute("blockId") : undefined;
  if (typeof id !== "string" || id === "") throw new Error(`the block ${index} carries no id`);
  return id;
}

export function storedIndex(fragment: Y.XmlFragment, text: string): number {
  const index = fragment.toArray().findIndex((block) => textOf(block) === text);
  if (index < 0) throw new Error(`no stored block reads ${JSON.stringify(text)}`);
  return index;
}

export interface MidBuild {
  readonly fragment: Y.XmlFragment;
  readonly root: HTMLElement;
  readonly view: EditorView;
  readonly ydoc: Y.Doc;
}

export interface BuiltEditor extends MidBuild {
  readonly handle: ProofEditorHandle;
}

export interface BuildHooks {
  readonly blockSchema?: CreateProofEditorOptions["blockSchema"];
  readonly heldAfterTheFirstBatch?: (build: MidBuild) => void;
  readonly onBatch?: (build: MidBuild, ids: readonly string[]) => (() => void) | undefined;
  readonly seed?: (fragment: Y.XmlFragment) => void;
  readonly undo?: CreateProofEditorOptions["undo"];
  readonly watching?: (root: HTMLElement, building: () => MidBuild) => void;
}

export async function buildInBatches<T>(
  markdown: string,
  hooks: BuildHooks,
  afterwards: (built: BuiltEditor) => T
): Promise<Awaited<T>> {
  const { parseMarkdown } = await createHeadlessProof({ blockSchema: hooks.blockSchema });
  const ydoc = new Y.Doc();
  const fragment = ydoc.getXmlFragment("prosemirror");
  prosemirrorToYXmlFragment(parseMarkdown(markdown), fragment);
  hooks.seed?.(fragment);
  try {
    return await withDomWindow(async (window) => {
      const root = window.document.body.appendChild(
        window.document.createElement("div")
      ) as unknown as HTMLElement;
      let view: EditorView | undefined;
      const building = (): MidBuild => {
        if (view === undefined) throw new Error("the build never handed its view over");
        return { fragment, root, view, ydoc };
      };
      hooks.watching?.(root, building);
      const { heldAfterTheFirstBatch: held, onBatch } = hooks;
      let holding: { failed: unknown } | undefined;
      const handle = await createProofEditor(root, {
        beforeBuild: (built) => {
          view = built;
        },
        betweenBatches:
          held === undefined
            ? undefined
            : async (batchesDone) => {
                await endOfTask();
                if (batchesDone !== 1) return;
                try {
                  const build = building();
                  if (build.view.state.doc.childCount >= fragment.length) {
                    throw new Error("the build had drawn the whole document when the row acted");
                  }
                  held(build);
                  holding = { failed: null };
                } catch (failed) {
                  holding = { failed };
                }
              },
        blockSchema: hooks.blockSchema,
        heatMapMode: "hidden",
        onBatch: onBatch === undefined ? undefined : (ids) => onBatch(building(), ids),
        onMarkClick: () => {},
        onMarkHover: () => {},
        undo: hooks.undo,
        user: { color: "#0369a1", name: "alice" },
        ydoc,
      });
      try {
        if (held !== undefined) {
          if (holding === undefined)
            throw new Error("the build drew the document without holding it");
          if (holding.failed !== null) throw holding.failed;
        }
        return await afterwards({ fragment, handle, root, view: handle.view, ydoc });
      } finally {
        await handle.destroy();
      }
    });
  } finally {
    ydoc.destroy();
  }
}
