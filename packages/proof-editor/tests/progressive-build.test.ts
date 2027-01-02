import { describe, expect, spyOn, test } from "bun:test";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { Plugin, TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import type { Window as HappyWindow } from "happy-dom";
import { prosemirrorToYXmlFragment, ySyncPluginKey } from "y-prosemirror";
import * as Y from "yjs";

import { constructProofEditor, type ProofEditorConstruction } from "../src/lib";
import { createHeadlessProof } from "../src/lib-headless.js";
import { withDomWindow } from "./dom-window";
import { pastePlainText, withHTMLElementGlobal } from "./paste";
import {
  type Batch,
  BLOCKS,
  blocksBuilt,
  buildInBatches,
  everyBlockText,
  type MidBuild,
  paragraph,
  paragraphs,
  textOf,
} from "./progressive-build-fixture";

function openingWith(opening: string): string {
  const rest = Array.from({ length: BLOCKS - 1 }, (_, index) => paragraph(index + 1));
  return `${opening}\n\n${rest.join("\n\n")}\n`;
}

function sections(count: number): string {
  return `${Array.from(
    { length: count },
    (_, index) => `## Section ${index}\n\n${paragraph(index)}`
  ).join("\n\n")}\n`;
}

function headingsAt(at: readonly number[], words: string): string {
  return `${Array.from({ length: BLOCKS }, (_, index) =>
    at.includes(index) ? `## ${words}` : paragraph(index)
  ).join("\n\n")}\n`;
}

interface Look {
  readonly blocks: number;
  readonly shown: boolean;
}

function watchTheBuild(
  root: HTMLElement,
  act: () => void
): { readonly looks: Look[]; stop: () => void } {
  const looks: Look[] = [];
  let acted = false;
  let watching = true;
  const look = () => {
    if (!watching) return;
    const blocks = blocksBuilt(root);
    looks.push({ blocks, shown: root.style.display !== "none" });
    if (!acted && blocks > 0 && blocks < BLOCKS) {
      acted = true;
      act();
    }
    setTimeout(look, 0);
  };
  setTimeout(look, 0);
  return {
    looks,
    stop: () => {
      watching = false;
    },
  };
}

function peerOf(ydoc: Y.Doc): Y.Doc {
  const peer = new Y.Doc();
  Y.applyUpdate(peer, Y.encodeStateAsUpdate(ydoc));
  return peer;
}

function sendToTheEditor(peer: Y.Doc, ydoc: Y.Doc): void {
  Y.applyUpdate(ydoc, Y.encodeStateAsUpdate(peer, Y.encodeStateVector(ydoc)));
}

function paragraphBlock(id: string, text: string): Y.XmlElement {
  const block = new Y.XmlElement("paragraph");
  block.setAttribute("blockId", id);
  const content = new Y.XmlText();
  content.insert(0, text);
  block.insert(0, [content]);
  return block;
}

function headingBlock(id: string, text: string): Y.XmlElement {
  const block = new Y.XmlElement("heading");
  block.setAttribute("blockId", id);
  (block as Y.XmlElement<Record<string, string | number>>).setAttribute("level", 2);
  const content = new Y.XmlText();
  content.insert(0, text);
  block.insert(0, [content]);
  return block;
}

function refusedBlock(id: string): Y.XmlElement {
  const block = new Y.XmlElement("quokka_block");
  block.setAttribute("blockId", id);
  const content = new Y.XmlText();
  content.insert(0, "Quokka.");
  block.insert(0, [content]);
  return block;
}

function textAt(block: Y.XmlElement, path: readonly number[]): Y.XmlText {
  let at: Y.XmlElement | Y.XmlText | undefined = block;
  for (const step of path) {
    if (!(at instanceof Y.XmlElement)) throw new Error(`no element at ${path.join(".")}`);
    at = at.get(step) as Y.XmlElement | Y.XmlText | undefined;
  }
  if (!(at instanceof Y.XmlText)) throw new Error(`no text at ${path.join(".")}`);
  return at;
}

function startOf(doc: ProseMirrorNode, index: number): number {
  return doc.resolve(0).posAtIndex(index);
}

function caretIn(view: EditorView, index: number, offset: number): void {
  const at = startOf(view.state.doc, index) + 1 + offset;
  view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, at)));
}

function shapeOf(node: Y.XmlFragment | Y.XmlText | Y.XmlHook): string {
  if (node instanceof Y.XmlText) return JSON.stringify(textOf(node));
  if (node instanceof Y.XmlElement) {
    return `${node.nodeName}(${node.toArray().map(shapeOf).join(", ")})`;
  }
  return node instanceof Y.XmlFragment ? node.toArray().map(shapeOf).join(", ") : "";
}

function blockText(fragment: Y.XmlFragment, index: number): string {
  const block = fragment.get(index);
  return block === undefined ? "" : textOf(block);
}

function everyBlock(fragment: Y.XmlFragment): string[] {
  return fragment
    .toArray()
    .map(
      (block, index) =>
        `${block instanceof Y.XmlElement ? (block.getAttribute("blockId") ?? "-") : "-"}:` +
        blockText(fragment, index)
    );
}

interface Built {
  readonly batches: Batch[];
  readonly blocks: number;
  readonly displayWhenHandled: string;
  readonly displayWhenRevealed: string;
  readonly documentAfter: string[];
  readonly documentBefore: string[];
  readonly looks: Look[];
  readonly markdown: string;
  readonly text: string;
  readonly writePath: string | undefined;
}

interface Hooks {
  readonly afterwards?: (what: MidBuild) => void;
  readonly heldAfterTheFirstBatch?: (what: MidBuild) => void;
  readonly inTheGap?: (what: MidBuild) => void;
}

async function build(
  markdown: string,
  act: (what: MidBuild) => void = () => {},
  hooks: Hooks = {}
): Promise<Built> {
  const batches: Batch[] = [];
  let documentBefore: string[] = [];
  let watch: { readonly looks: Look[]; stop: () => void } | undefined;
  let gap = hooks.inTheGap;
  return buildInBatches(
    markdown,
    {
      heldAfterTheFirstBatch: hooks.heldAfterTheFirstBatch,
      onBatch: ({ fragment, root, view, ydoc }, ids) => {
        const before = blocksBuilt(root);
        return () => {
          batches.push({ after: blocksBuilt(root), before, ids });
          if (gap === undefined) return;
          if (view.state.doc.childCount !== fragment.length) return;
          const inTheGap = gap;
          gap = undefined;
          setTimeout(() => inTheGap({ fragment, root, view, ydoc }), 0);
        };
      },
      seed: (fragment) => {
        documentBefore = everyBlock(fragment);
      },
      watching: (root, building) => {
        watch = watchTheBuild(root, () => act(building()));
      },
    },
    ({ fragment, handle, root, view, ydoc }) => {
      watch?.stop();
      const displayWhenHandled = root.style.display;
      const writePath = root.dataset.writePath;
      handle.reveal();
      const displayWhenRevealed = root.style.display;
      hooks.afterwards?.({ fragment, root, view, ydoc });
      return {
        batches,
        blocks: blocksBuilt(root),
        displayWhenHandled,
        displayWhenRevealed,
        documentAfter: everyBlock(fragment),
        documentBefore,
        looks: watch?.looks ?? [],
        markdown: handle.getMarkdown(),
        text: view.dom.textContent ?? "",
        writePath,
      };
    }
  );
}

function partway(built: Built): Look[] {
  return built.looks.filter((look) => look.blocks > 0 && look.blocks < BLOCKS);
}

async function sizesOfTheBatches(
  markdown: string,
  costOf: (blocks: number, batch: number) => number
): Promise<number[]> {
  const sizes: number[] = [];
  let clock = 0;
  const now = spyOn(performance, "now").mockImplementation(() => clock);
  try {
    await buildInBatches(
      markdown,
      {
        onBatch: (_, { length }) => {
          clock += costOf(length, sizes.length);
          sizes.push(length);
          return undefined;
        },
      },
      () => undefined
    );
  } finally {
    now.mockRestore();
  }
  return sizes;
}

describe("the size of each batch", () => {
  test("is a share of the document at least, however slow the computer is", async () => {
    const sizes = await sizesOfTheBatches(paragraphs(BLOCKS), () => 10_000);

    let built = 0;
    for (const size of sizes.slice(0, -1)) {
      expect(size).toBeGreaterThanOrEqual(Math.floor(built * (1 / 16)));
      built += size;
    }
    expect(sizes.slice(0, -1).at(-1)).toBeGreaterThan(1);
  });

  test("is the same again after one slow batch", async () => {
    const even = await sizesOfTheBatches(paragraphs(BLOCKS), (blocks) => 20 * blocks);
    const slowOnce = await sizesOfTheBatches(paragraphs(BLOCKS), (blocks, batch) =>
      batch === 3 ? 10_000 : 20 * blocks
    );

    expect(even.slice(0, 8)).toEqual([8, 6, 6, 6, 6, 6, 6, 6]);
    expect(slowOnce.slice(0, 8)).toEqual([8, 6, 6, 6, 2, 6, 6, 6]);
  });

  test("counts a large block for what it holds", async () => {
    const short = Array.from({ length: 80 }, (_, at) => `Short ${at}`);
    const long = Array.from({ length: 40 }, (_, at) => `Long ${at} ${"word ".repeat(200)}`);
    const sizes = await sizesOfTheBatches([...short, ...long].join("\n\n"), () => 10_000);

    let built = 0;
    const amongLong = sizes.filter((size) => {
      built += size;
      return built - size >= short.length && built - size < short.length + 10;
    });
    expect(new Set(amongLong)).toEqual(new Set([1]));
  });

  test("grows up to four times where the computer is fast", async () => {
    expect((await sizesOfTheBatches(paragraphs(BLOCKS), () => 1)).slice(0, 2)).toEqual([8, 32]);
  });

  test("takes a tail of a quarter of the next batch or less with that batch, and leaves a longer one", async () => {
    const words = (count: number) =>
      Array.from({ length: count }, (_, at) => `Block ${at}`).join("\n\n");
    const slowFirst = (blocks: number, batch: number) => (batch === 0 ? 33 : 4 * blocks);

    expect(await sizesOfTheBatches(words(40), slowFirst)).toEqual([8, 32]);
    expect(await sizesOfTheBatches(words(44), slowFirst)).toEqual([8, 36]);
    expect(await sizesOfTheBatches(words(45), slowFirst)).toEqual([8, 29, 8]);
  });
});

describe("a document built in batches", () => {
  test("ends with every one of its blocks in the DOM, having held part of it on the way", async () => {
    const built = await build(paragraphs(BLOCKS));

    expect(built.blocks).toBe(BLOCKS);
    expect(partway(built).length).toBeGreaterThan(0);
    expect(built.text).toContain(paragraph(0));
    expect(built.text).toContain(paragraph(BLOCKS - 1));
  });

  test("shows the reader the editor with part of the document in it", async () => {
    const built = await build(paragraphs(BLOCKS));

    expect(partway(built).length, "the whole document was built in one batch").toBeGreaterThan(0);
    expect(
      partway(built).filter((look) => !look.shown),
      "the editor was built out of sight again: the reader waits for the last batch to see any " +
        "of it"
    ).toEqual([]);
    expect(built.displayWhenHandled).toBe("");
    expect(built.displayWhenRevealed).toBe("");
    expect(built.writePath).toBe("live");
  });

  test("hands the host each batch's blocks, before and after they are in the editor", async () => {
    const built = await build(paragraphs(BLOCKS));

    expect(built.batches.length).toBeGreaterThan(1);
    expect(built.batches[0]?.ids.length).toBe(8);
    expect(built.batches.flatMap((batch) => batch.ids).length).toBe(BLOCKS);
    expect(new Set(built.batches.flatMap((batch) => batch.ids)).size).toBe(BLOCKS);
    let standing = 0;
    for (const batch of built.batches) {
      expect({ after: batch.after, before: batch.before }).toEqual({
        after: standing + batch.ids.length,
        before: standing,
      });
      standing = batch.after;
    }
  });

  test("leaves the Yjs document's blocks as it found them, under the ids it was given", async () => {
    const built = await build(sections(BLOCKS / 2));

    expect(built.documentBefore.length).toBe(BLOCKS);
    expect(built.documentAfter).toEqual(built.documentBefore);
    expect(built.blocks).toBe(BLOCKS);
    expect(partway(built).length).toBeGreaterThan(0);
  });
});

describe("an editor constructed before its document arrives", () => {
  async function construct(
    window: HappyWindow,
    markdown: string,
    into?: HTMLElement
  ): Promise<{ construction: ProofEditorConstruction; root: HTMLElement; view: EditorView }> {
    const { parseMarkdown } = await createHeadlessProof({});
    const ydoc = new Y.Doc();
    prosemirrorToYXmlFragment(parseMarkdown(markdown), ydoc.getXmlFragment("prosemirror"));
    const root =
      into ??
      (window.document.body.appendChild(
        window.document.createElement("div")
      ) as unknown as HTMLElement);
    let view: EditorView | undefined;
    const construction = await constructProofEditor(root, {
      beforeBuild: (built) => {
        view = built;
      },
      heatMapMode: "hidden",
      onMarkClick: () => {},
      onMarkHover: () => {},
      user: { color: "#0369a1", name: "alice" },
      ydoc,
    });
    if (view === undefined) throw new Error("the construction never handed its view over");
    return { construction, root, view };
  }

  test("stands hidden and empty until it is bound, and holds the document after", async () => {
    await withDomWindow(async (window) => {
      const { construction, root } = await construct(window, paragraphs(BLOCKS));

      expect(root.classList.contains("proof-editor")).toBe(true);
      expect(root.style.display).toBe("none");
      expect(blocksBuilt(root)).toBe(0);
      expect(root.dataset.writePath).toBeUndefined();

      const handle = await construction.bind();
      try {
        expect(blocksBuilt(root)).toBe(BLOCKS);
        expect(root.style.display).toBe("");
        expect(root.dataset.writePath).toBe("live");
      } finally {
        await handle.destroy();
      }
    });
  });

  test("takes a read-only decision made before it was bound", async () => {
    await withDomWindow(async (window) => {
      const { construction, root } = await construct(window, paragraphs(8));

      construction.setAccess("read");
      const handle = await construction.bind();
      try {
        expect(handle.view.editable).toBe(false);
        expect(blocksBuilt(root)).toBe(8);
      } finally {
        await handle.destroy();
      }
    });
  });

  test("keeps a plugin its host put on the view before the binding, through the adoption", async () => {
    await withDomWindow(async (window) => {
      const { construction, view } = await construct(window, paragraphs(BLOCKS));
      expect(construction.view).toBe(view);
      const host = new Plugin({ filterTransaction: () => true });
      view.updateState(view.state.reconfigure({ plugins: [...view.state.plugins, host] }));

      const handle = await construction.bind();
      try {
        expect(handle.view).toBe(view);
        expect(handle.view.state.plugins).toContain(host);
      } finally {
        await handle.destroy();
      }
    });
  });

  test("gives the root back when it is destroyed unbound", async () => {
    await withDomWindow(async (window) => {
      const { construction, root } = await construct(window, paragraphs(8));

      void construction.destroy();
      expect(root.style.display).toBe("");
      expect(blocksBuilt(root)).toBe(0);
      await construction.destroy();
    });
  });

  test("is shown when it was built into a root a construction before it had hidden", async () => {
    await withDomWindow(async (window) => {
      const first = await construct(window, paragraphs(8));
      const second = await constructProofEditor(first.root, {
        heatMapMode: "hidden",
        onMarkClick: () => {},
        onMarkHover: () => {},
        user: { color: "#0369a1", name: "alice" },
        ydoc: new Y.Doc(),
      });
      const handle = await second.bind();
      try {
        handle.reveal();
        expect(first.root.style.display).toBe("");
      } finally {
        await Promise.all([handle.destroy(), first.construction.destroy()]);
      }
    });
  });

  test("leaves the root to a construction that took it before it was destroyed", async () => {
    await withDomWindow(async (window) => {
      const first = await construct(window, paragraphs(8));
      const second = await construct(window, paragraphs(8), first.root);
      const handle = await second.construction.bind();
      try {
        expect(first.root.dataset.writePath).toBe("live");

        await first.construction.destroy();
        expect(first.root.dataset.writePath).toBe("live");
        expect(first.root.style.display).toBe("");
        expect(blocksBuilt(first.root)).toBe(8);
      } finally {
        await handle.destroy();
      }
    });
  });

  test("leaves hidden a root a later construction took when it is bound", async () => {
    await withDomWindow(async (window) => {
      const first = await construct(window, paragraphs(8));
      const second = await construct(window, paragraphs(8), first.root);
      const handle = await first.construction.bind();
      try {
        expect(first.root.style.display).toBe("none");
        expect(first.root.dataset.writePath).toBeUndefined();
      } finally {
        await Promise.all([handle.destroy(), second.construction.destroy()]);
      }
    });
  });
});

describe("a reader's edit in a block the batches have built", () => {
  test("is in the Yjs document before the last batch lands", async () => {
    let written = "";
    let untouched: string[] = [];
    const built = await build(paragraphs(BLOCKS), ({ fragment, view }) => {
      caretIn(view, 0, 0);
      view.dispatch(view.state.tr.insertText("Pangolin. "));
      written = blockText(fragment, 0);
      untouched = everyBlockText(fragment).slice(1);
    });

    expect(written).toBe(`Pangolin. ${paragraph(0)}`);
    expect(untouched).toEqual(
      Array.from({ length: BLOCKS - 1 }, (_, index) => paragraph(index + 1))
    );
    expect(built.markdown).toContain(`Pangolin. ${paragraph(0)}`);
    expect(built.text).toContain(paragraph(BLOCKS - 1));
  });

  test("splits a block at Enter and joins two at Backspace, in the Yjs document", async () => {
    let afterSplit: string[] = [];
    let afterJoin: string[] = [];
    const built = await build(paragraphs(BLOCKS), ({ fragment, view }) => {
      caretIn(view, 0, "Paragraph 0".length);
      view.dispatch(view.state.tr.split(view.state.selection.head));
      afterSplit = everyBlockText(fragment).slice(0, 3);
      caretIn(view, 1, 0);
      view.dispatch(view.state.tr.join(startOf(view.state.doc, 1)));
      afterJoin = everyBlockText(fragment).slice(0, 2);
    });

    expect(afterSplit).toEqual(["Paragraph 0", " of the ledger.", paragraph(1)]);
    expect(afterJoin).toEqual([paragraph(0), paragraph(1)]);
    expect(built.markdown).toContain(paragraph(0));
    expect(built.markdown).toContain(paragraph(BLOCKS - 1));
  });

  test("writes a paste that spans several blocks to the Yjs document", async () => {
    let pasted: string[] = [];
    const built = await build(paragraphs(BLOCKS), ({ fragment, view }) => {
      const from = startOf(view.state.doc, 0) + 1;
      const to = startOf(view.state.doc, 2) + 1 + "Paragraph 2".length;
      view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, from, to)));
      withHTMLElementGlobal(() => pastePlainText(view, "Otter one\n\nOtter two\n\nOtter three"));
      pasted = everyBlockText(fragment).slice(0, 4);
    });

    expect(pasted).toEqual(["Otter one", "Otter two", "Otter three of the ledger.", paragraph(3)]);
    expect(built.markdown).toContain("Otter two");
    expect(built.markdown).toContain(paragraph(BLOCKS - 1));
  });

  test("is written with the editor transaction's addToHistory as its Yjs meta", async () => {
    const metas: unknown[] = [];
    await build(paragraphs(BLOCKS), ({ view, ydoc }) => {
      const read = (transaction: Y.Transaction): void => {
        if (transaction.origin === ySyncPluginKey) metas.push(transaction.meta.get("addToHistory"));
      };
      ydoc.on("afterTransaction", read);
      try {
        caretIn(view, 0, 0);
        view.dispatch(view.state.tr.insertText("Pangolin. "));
        view.dispatch(view.state.tr.insertText("Otter. ").setMeta("addToHistory", false));
      } finally {
        ydoc.off("afterTransaction", read);
      }
    });

    expect(metas).toEqual([true, false]);
  });
});

describe("another person's change while the batches run", () => {
  test("is in the editor in the task it arrives in, for the block it touched", async () => {
    let atOnce = "";
    const built = await build(paragraphs(BLOCKS), ({ root, ydoc }) => {
      const peer = peerOf(ydoc);
      const first = peer.getXmlFragment("prosemirror").get(0) as Y.XmlElement;
      (first.get(0) as Y.XmlText).insert(0, "Pangolin. ");
      sendToTheEditor(peer, ydoc);
      atOnce = root.textContent ?? "";
    });

    expect(atOnce).toContain(`Pangolin. ${paragraph(0)}`);
    expect(built.blocks).toBe(BLOCKS);
    expect(built.markdown).toContain(`Pangolin. ${paragraph(0)}`);
    expect(built.text).toContain(paragraph(BLOCKS - 1));
  });

  test("keeps the reader's cursor in the block they are writing in", async () => {
    let where = -1;
    let inside = "";
    const built = await build(paragraphs(BLOCKS), ({ view, ydoc }) => {
      caretIn(view, 1, "Paragraph 1".length);
      const peer = peerOf(ydoc);
      const second = peer.getXmlFragment("prosemirror").get(1) as Y.XmlElement;
      (second.get(0) as Y.XmlText).insert(0, "Pangolin. ");
      sendToTheEditor(peer, ydoc);
      where = view.state.selection.head - startOf(view.state.doc, 1) - 1;
      view.dispatch(view.state.tr.insertText("!"));
      inside = blockText(ydoc.getXmlFragment("prosemirror"), 1);
    });

    expect(where).toBe("Pangolin. Paragraph 1".length);
    expect(inside).toBe("Pangolin. Paragraph 1! of the ledger.");
    expect(built.markdown).toContain("Pangolin. Paragraph 1! of the ledger.");
  });

  test("keeps a block they add inside the built run, at the index they added it", async () => {
    let around: string[] = [];
    const built = await build(paragraphs(BLOCKS), ({ root, ydoc }) => {
      const peer = peerOf(ydoc);
      peer
        .getXmlFragment("prosemirror")
        .insert(1, [paragraphBlock("written-while-building", "Pangolin.")]);
      sendToTheEditor(peer, ydoc);
      around = Array.from(
        root.querySelectorAll('[data-block-id="written-while-building"]'),
        (block) => block.textContent ?? ""
      );
    });

    expect(around).toEqual(["Pangolin."]);
    expect(built.blocks).toBe(BLOCKS + 1);
    expect(built.markdown).toContain("Pangolin.");
    expect(built.text).toContain(paragraph(BLOCKS - 1));
  });

  test("keeps a block whose words are tag-shaped, as the characters they are", async () => {
    let written = "";
    const built = await build(paragraphs(BLOCKS), ({ fragment, ydoc }) => {
      const peer = peerOf(ydoc);
      peer.getXmlFragment("prosemirror").insert(1, [paragraphBlock("tag-shaped", "<script>")]);
      sendToTheEditor(peer, ydoc);
      written = blockText(fragment, 1);
    });

    expect(written).toBe("<script>");
    expect(built.documentAfter[1]).toBe("tag-shaped:<script>");
    expect(built.blocks).toBe(BLOCKS + 1);
  });

  test("takes a block they remove from the built run out of the editor", async () => {
    let afterwards = "";
    const built = await build(paragraphs(BLOCKS), ({ root, ydoc }) => {
      const peer = peerOf(ydoc);
      peer.getXmlFragment("prosemirror").delete(1, 1);
      sendToTheEditor(peer, ydoc);
      afterwards = root.textContent ?? "";
    });

    expect(afterwards).not.toContain(paragraph(1));
    expect(built.blocks).toBe(BLOCKS - 1);
    expect(built.markdown).not.toContain(paragraph(1));
    expect(built.text).toContain(paragraph(BLOCKS - 1));
  });

  test("leaves the reader's own edit of a built block standing beside it", async () => {
    let both: string[] = [];
    const built = await build(paragraphs(BLOCKS), ({ fragment, view, ydoc }) => {
      const peer = peerOf(ydoc);
      const first = peer.getXmlFragment("prosemirror").get(0) as Y.XmlElement;
      (first.get(0) as Y.XmlText).insert(0, "Pangolin. ");
      peer
        .getXmlFragment("prosemirror")
        .insert(1, [paragraphBlock("written-while-building", "Otter.")]);
      peer.getXmlFragment("prosemirror").delete(3, 1);
      sendToTheEditor(peer, ydoc);
      caretIn(view, 2, 0);
      view.dispatch(view.state.tr.insertText("Beaver. "));
      both = everyBlockText(fragment).slice(0, 4);
    });

    expect(both).toEqual([
      `Pangolin. ${paragraph(0)}`,
      "Otter.",
      `Beaver. ${paragraph(1)}`,
      paragraph(3),
    ]);
    expect(built.markdown).toContain(`Beaver. ${paragraph(1)}`);
    expect(built.markdown).toContain(paragraph(BLOCKS - 1));
  });

  test("keeps a block they append in the gap between the last batch and the adoption", async () => {
    let afterwards: string[] = [];
    const built = await build(paragraphs(BLOCKS), () => {}, {
      afterwards: ({ fragment, view }) => {
        caretIn(view, 0, 0);
        view.dispatch(view.state.tr.insertText("!"));
        afterwards = everyBlockText(fragment);
      },
      inTheGap: ({ ydoc }) => {
        const peer = peerOf(ydoc);
        peer
          .getXmlFragment("prosemirror")
          .insert(BLOCKS, [paragraphBlock("written-in-the-gap", "Pangolin.")]);
        sendToTheEditor(peer, ydoc);
      },
    });

    expect(afterwards.length).toBe(BLOCKS + 1);
    expect(afterwards[BLOCKS]).toBe("Pangolin.");
    expect(built.documentAfter[BLOCKS]).toBe("written-in-the-gap:Pangolin.");
    expect(built.blocks).toBe(BLOCKS + 1);
    expect(built.text).toContain("Pangolin.");
  });

  test("loses no block of its own to one of theirs the schema refuses", async () => {
    let afterwards: string[] = [];
    const built = await build(
      paragraphs(BLOCKS),
      ({ ydoc }) => {
        const peer = peerOf(ydoc);
        peer.getXmlFragment("prosemirror").insert(1, [refusedBlock("refused-while-building")]);
        sendToTheEditor(peer, ydoc);
      },
      {
        afterwards: ({ fragment, view }) => {
          caretIn(view, 0, 0);
          view.dispatch(view.state.tr.insertText("!"));
          afterwards = everyBlockText(fragment);
        },
      }
    );

    expect(afterwards.length).toBe(BLOCKS);
    expect(afterwards[0]).toBe(`!${paragraph(0)}`);
    expect(afterwards.slice(1)).toEqual(
      Array.from({ length: BLOCKS - 1 }, (_, index) => paragraph(index + 1))
    );
    expect(built.blocks).toBe(BLOCKS);
    expect(built.text).toContain(paragraph(8));
    expect(built.text).not.toContain("Quokka.");
  });

  test("reads the ops after a refused one of theirs at the indices the fragment holds", async () => {
    let afterwards: string[] = [];
    const built = await build(
      paragraphs(BLOCKS),
      ({ ydoc }) => {
        const peer = peerOf(ydoc);
        const theirs = peer.getXmlFragment("prosemirror");
        peer.transact(() => {
          theirs.insert(1, [refusedBlock("refused-while-building")]);
          theirs.insert(4, [paragraphBlock("written-while-building", "Otter.")]);
          theirs.delete(6, 1);
        });
        sendToTheEditor(peer, ydoc);
      },
      {
        afterwards: ({ fragment, view }) => {
          caretIn(view, 0, 0);
          view.dispatch(view.state.tr.insertText("!"));
          afterwards = everyBlockText(fragment);
        },
      }
    );

    expect(afterwards.slice(0, 6)).toEqual([
      `!${paragraph(0)}`,
      paragraph(1),
      paragraph(2),
      "Otter.",
      paragraph(3),
      paragraph(5),
    ]);
    expect(afterwards.length).toBe(BLOCKS);
    expect(afterwards[BLOCKS - 1]).toBe(paragraph(BLOCKS - 1));
    expect(built.documentAfter[3]).toBe("written-while-building:Otter.");
    expect(built.blocks).toBe(BLOCKS);
    expect(built.text).not.toContain("Quokka.");
  });

  test("takes a built block out of the editor when their edit makes the schema refuse it", async () => {
    let afterwards: string[] = [];
    const built = await build(
      paragraphs(BLOCKS),
      ({ ydoc }) => {
        const peer = peerOf(ydoc);
        const first = peer.getXmlFragment("prosemirror").get(0) as Y.XmlElement;
        first.insert(1, [paragraphBlock("nested-while-building", "Quokka.")]);
        sendToTheEditor(peer, ydoc);
      },
      {
        afterwards: ({ fragment, view }) => {
          caretIn(view, 0, 0);
          view.dispatch(view.state.tr.insertText("!"));
          afterwards = everyBlockText(fragment);
        },
      }
    );

    expect(afterwards.length).toBe(BLOCKS - 1);
    expect(afterwards[0]).toBe(`!${paragraph(1)}`);
    expect(afterwards.slice(1)).toEqual(
      Array.from({ length: BLOCKS - 2 }, (_, index) => paragraph(index + 2))
    );
    expect(built.blocks).toBe(BLOCKS - 1);
    expect(built.text).not.toContain(paragraph(0));
    expect(built.text).toContain(paragraph(BLOCKS - 1));
  });

  async function afterTheirChangeAtTheHold(
    markdown: string,
    change: (theirs: Y.XmlFragment, peer: Y.Doc) => void
  ): Promise<{ readonly built: Built; readonly ours: string[]; readonly room: string[] }> {
    let ours: string[] = [];
    let room: string[] = [];
    const built = await build(markdown, () => {}, {
      afterwards: ({ fragment }) => {
        ours = everyBlockText(fragment);
      },
      heldAfterTheFirstBatch: ({ ydoc }) => {
        const peer = peerOf(ydoc);
        const theirs = peer.getXmlFragment("prosemirror");
        change(theirs, peer);
        sendToTheEditor(peer, ydoc);
        room = everyBlockText(theirs);
      },
    });
    return { built, ours, room };
  }

  test("keeps a heading they add inside the built run, and no block twice", async () => {
    const { built, ours, room } = await afterTheirChangeAtTheHold(paragraphs(BLOCKS), (theirs) => {
      theirs.insert(1, [headingBlock("added-while-building", "Pangolin.")]);
    });

    expect(ours).toEqual(room);
    expect(ours.length).toBe(BLOCKS + 1);
    expect(built.blocks).toBe(BLOCKS + 1);
  });

  test("loses no block to a heading they remove from the built run", async () => {
    const { built, ours, room } = await afterTheirChangeAtTheHold(
      headingsAt([1, 2], "Same"),
      (theirs) => {
        theirs.delete(1, 1);
      }
    );

    expect(ours).toEqual(room);
    expect(ours.length).toBe(BLOCKS - 1);
    expect(built.blocks).toBe(BLOCKS - 1);
  });

  test("keeps a paragraph they make a heading once, as the heading", async () => {
    const { built, ours, room } = await afterTheirChangeAtTheHold(
      paragraphs(BLOCKS),
      (theirs, peer) => {
        peer.transact(() => {
          theirs.delete(1, 1);
          theirs.insert(1, [headingBlock("retyped-while-building", paragraph(1))]);
        });
      }
    );

    expect(ours).toEqual(room);
    expect(ours.length).toBe(BLOCKS);
    expect(built.blocks).toBe(BLOCKS);
  });
});

describe("another person's edit inside a nested block", () => {
  async function afterTypingInside(
    markdown: string,
    path: readonly number[]
  ): Promise<{ readonly built: Built; readonly shape: string }> {
    let shape = "";
    const built = await build(
      markdown,
      ({ ydoc }) => {
        const peer = peerOf(ydoc);
        textAt(peer.getXmlFragment("prosemirror").get(0) as Y.XmlElement, path).insert(2, "X");
        sendToTheEditor(peer, ydoc);
      },
      {
        afterwards: ({ fragment, view }) => {
          caretIn(view, BLOCKS - 1, 0);
          view.dispatch(view.state.tr.insertText("!"));
          shape = shapeOf(fragment.get(0) as Y.XmlElement);
        },
      }
    );
    return { built, shape };
  }

  test("leaves a list item the one list item it is", async () => {
    const { built, shape } = await afterTypingInside(
      openingWith("- item zero\n- item one"),
      [0, 0, 0]
    );

    expect(shape).toBe(
      'bullet_list(list_item(paragraph("itXem zero")), list_item(paragraph("item one")))'
    );
    expect(built.documentAfter.length).toBe(BLOCKS);
  });

  test("leaves a blockquote's paragraph the one paragraph it is", async () => {
    const { built, shape } = await afterTypingInside(openingWith("> quote zero"), [0, 0]);

    expect(shape).toBe('blockquote(paragraph("quXote zero"))');
    expect(built.documentAfter.length).toBe(BLOCKS);
  });

  test("leaves a table cell's paragraph the one paragraph it is", async () => {
    const { built, shape } = await afterTypingInside(
      openingWith("| head a | head b |\n| --- | --- |\n| cell zero | cell one |"),
      [1, 0, 0, 0]
    );

    expect(shape).toBe(
      "table(" +
        'table_header_row(table_header(paragraph("head a")), table_header(paragraph("head b"))), ' +
        'table_row(table_cell(paragraph("ceXll zero")), table_cell(paragraph("cell one")))' +
        ")"
    );
    expect(built.documentAfter.length).toBe(BLOCKS);
  });
});
