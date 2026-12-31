import { expect, test } from "bun:test";
import { createProofSchema } from "../src/proof-schema";
import { documentQuoteRange } from "../src/quote-selection";
import { AnchoredBlockView, portalSlot } from "../src/typed-block-views";
import { withDomWindow } from "./dom-window";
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
