import { expect, test } from "bun:test";
import { createProofSchema } from "../src/proof-schema";
import { documentQuoteRange } from "../src/quote-selection";
import { AnchoredBlockView, portalSlot } from "../src/typed-block-views";
import { withDomWindow } from "./dom-window";
import { withMarksEditor } from "./marks-editor";
import { withDomGlobals } from "./paste";

const schema = createProofSchema();

function paragraph(words: string): HTMLElement {
  const block = document.createElement("p");
  block.textContent = words;
  return block;
}

function quotedBetween(editor: HTMLElement, first: Element, last: Element): string | undefined {
  const selection = document.getSelection();
  selection?.removeAllRanges();
  const range = document.createRange();
  range.setStart(first.firstChild ?? first, 0);
  range.setEnd(last.firstChild ?? last, last.textContent?.length ?? 0);
  selection?.addRange(range);
  return withDomGlobals(["Element"], () => documentQuoteRange(editor)?.toString());
}

function editorHolding(...blocks: HTMLElement[]): HTMLElement {
  const editor = document.createElement("div");
  editor.className = "ProseMirror";
  editor.contentEditable = "false";
  editor.append(...blocks);
  document.body.append(editor);
  return editor;
}

test("a change of the selection writes the bar's buttons only where what the bar offers changes", async () => {
  await withMarksEditor(
    "The ledger waits.",
    ({ view }) => {
      const bar = view.dom.parentElement?.querySelector(".dispatch-action-bar");
      const block = view.dom.querySelector("p");
      if (bar == null || block === null) throw new Error("the editor drew no bar or no words");
      const observer = new window.MutationObserver(() => {});
      observer.observe(bar, {
        attributeFilter: ["aria-keyshortcuts", "hidden"],
        attributes: true,
        subtree: true,
      });
      const written = (select: () => void = () => {}) => {
        withDomGlobals(["Element"], () => {
          select();
          document.dispatchEvent(new window.Event("selectionchange"));
        });
        return observer.takeRecords().map(({ attributeName }) => attributeName);
      };
      const offersQuote = () =>
        [...bar.querySelectorAll("button")].some(
          (button) => !button.hidden && button.getAttribute("aria-keyshortcuts") === "q"
        );

      written();
      expect(offersQuote()).toBe(false);
      expect(written()).toEqual([]);

      const selectTheWords = () => {
        const range = document.createRange();
        range.selectNodeContents(block);
        document.getSelection()?.addRange(range);
      };
      expect(written(selectTheWords)).toEqual(["hidden"]);
      expect(offersQuote()).toBe(true);
      expect(written()).toEqual([]);
      observer.disconnect();
    },
    { access: "read", onQuoteReply: () => {} }
  );
});

test("the words of a thread drawn under a block are no quote of the document", async () => {
  await withDomWindow(() => {
    const node = schema.node("paragraph", { blockId: "order" }, [schema.text("The ledger waits.")]);
    const view = new AnchoredBlockView(node, document, "order", new Map(), () => {});
    const { contentDOM: own, dom } = view;
    const slot = dom.querySelector("[data-dispatch-thread-slot]");
    if (own === undefined || slot === null) throw new Error("the block has no text or no slot");
    own.textContent = node.textContent;
    const reply = paragraph("One hour.");
    slot.append(reply);
    const before = paragraph("Before.");
    const after = paragraph("After.");
    const editor = editorHolding(before, dom, after);

    expect(quotedBetween(editor, own, own)).toBe("The ledger waits.");
    expect(quotedBetween(editor, reply, reply)).toBeUndefined();
    expect(quotedBetween(editor, before, after)).toBeUndefined();
  });
});

test("the issues a host lists under a query are no quote of the document", async () => {
  const query = "dispatch://issues?label=triage";
  await withMarksEditor(`Before.\n\n${query}\n\nAfter.`, ({ handle, view }) => {
    const [before, , after] = view.dom.querySelectorAll("p");
    const lists: HTMLElement[] = [];
    handle.setLineHosts({
      accepts: (source) => source === query,
      changed: (hosts) => lists.push(...hosts.map(({ element }) => element)),
    });
    const [list] = lists;
    if (before === undefined || after === undefined || list === undefined)
      throw new Error("the document drew no paragraphs or no list");
    const issue = paragraph("CORE-1 Review the spec");
    list.append(issue);

    expect(quotedBetween(view.dom, before, before)).toBe("Before.");
    expect(quotedBetween(view.dom, issue, issue)).toBeUndefined();
    expect(quotedBetween(view.dom, before, after)).toBeUndefined();
  });
});

test("the words a host draws beside a requirement are no quote of the document, and a quote may run past them", async () => {
  await withDomWindow(() => {
    const references = portalSlot(document, "requirementSlot", "references");
    const citing = paragraph("Two tasks serve this.");
    references.append(citing);
    const first = paragraph("The first requirement.");
    const second = paragraph("The second requirement.");
    const editor = editorHolding(first, references, second);

    expect(quotedBetween(editor, citing, citing)).toBeUndefined();
    expect(quotedBetween(editor, first, second)).toStartWith("The first requirement.");
  });
});

test("a selection is a quote exactly when its words hold more than white space", async () => {
  await withDomWindow(() => {
    const spaced = paragraph("  ");
    const marked = document.createElement("p");
    marked.append("  ", Object.assign(document.createElement("em"), { textContent: " a " }), " b");
    const empty = document.createElement("p");
    const last = paragraph(" c ");
    const editor = editorHolding(spaced, marked, empty, paragraph("\n"), last);
    const points: [Node, number][] = [];
    const walk = (node: Node): void => {
      const size = node.nodeType === 3 ? (node.nodeValue ?? "").length : node.childNodes.length;
      for (let offset = 0; offset <= size; offset += 1) points.push([node, offset]);
      for (const child of node.childNodes) walk(child);
    };
    walk(editor);
    let quotes = 0;
    let blanks = 0;
    for (const [startNode, startOffset] of points) {
      for (const [endNode, endOffset] of points) {
        const range = document.createRange();
        range.setStart(startNode, startOffset);
        range.setEnd(endNode, endOffset);
        if (range.collapsed) continue;
        const selection = document.getSelection();
        selection?.removeAllRanges();
        selection?.addRange(range);
        const words = range.toString().trim() !== "";
        const quote = withDomGlobals(["Element"], () => documentQuoteRange(editor)) !== undefined;
        expect(quote, `${range.toString()} from ${startOffset} to ${endOffset}`).toBe(words);
        if (words) quotes += 1;
        else blanks += 1;
      }
    }
    expect(quotes).toBeGreaterThan(100);
    expect(blanks).toBeGreaterThan(20);
  });
});
