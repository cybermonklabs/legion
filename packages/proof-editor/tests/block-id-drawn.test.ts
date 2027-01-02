import { expect, test } from "bun:test";
import { DOMParser, type Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { ySyncPluginKey } from "y-prosemirror";
import { BLOCK_ID_NODES, blockIdOf, isIdentifiedBlock } from "../src/editor/schema/block-ids";
import { blockOf, drawnHolders, selectBlock, withEditor } from "./block-id-paste-fixture";
import { copySelection, withHTMLElementGlobal } from "./paste";

const CODE = "const lantern = 1;\nconst other = 2;";
const DIAGRAM = "graph TD\n  A --> B";
const TWO_CODE_BLOCKS = `Intro.\n\n\`\`\`js\n${CODE}\n\`\`\`\n\n\`\`\`mermaid\n${DIAGRAM}\n\`\`\`\n`;
const TYPED_KINDS = ["callout", "requirement", "ask"];
const EVERY_KIND = `${[
  "---\ntitle: Words\n---",
  "# Heading",
  "A paragraph with ![a picture](https://example.com/a.png).",
  "> A quote.",
  "- One\n- Two",
  "1. First\n2. Second",
  "- [ ] A task",
  "***",
  `\`\`\`js\n${CODE}\n\`\`\``,
  `\`\`\`mermaid\n${DIAGRAM}\n\`\`\``,
  "| Colour | Use |\n| --- | --- |\n| Blue | Practice |",
  ':::callout{#k kind="note" title="T"}\nMine.\n:::',
  ":::requirement{#r1}\nIt holds.\n:::",
  ":::ask{#a1}\nWhich one?\n\n- Option A\n- After\n:::",
  "Words with a note[^1].",
  "[^1]: The note.",
].join("\n\n")}\n`;

test("the editor draws every kind of block with its id, on the block's own element alone", () =>
  withEditor(EVERY_KIND, ({ view }) => {
    const kinds = new Set<string>();
    const held: string[] = [];
    const drawn: string[] = [];
    view.state.doc.descendants((node, pos) => {
      if (!isIdentifiedBlock(node)) return;
      const id = blockIdOf(node);
      if (id === null) throw new Error(`a ${node.type.name} holds no id`);
      const element = view.nodeDOM(pos) as Element;
      kinds.add(node.type.name);
      held.push(`${node.type.name} ${id} on 1`);
      drawn.push(
        `${node.type.name} ${element.getAttribute("data-block-id")} on ${drawnHolders(view, id).length}`
      );
    });
    expect(drawn).toEqual(held);
    expect([...kinds].sort()).toEqual(
      [...BLOCK_ID_NODES.filter((name) => name !== "html"), ...TYPED_KINDS].sort()
    );
  }));

for (const { kind, text } of [
  { kind: "a block of code", text: CODE },
  { kind: "a diagram", text: DIAGRAM },
]) {
  test(`${kind} whose id changes or goes keeps its element, which carries the id it now has alone`, () =>
    withEditor(TWO_CODE_BLOCKS, ({ view }) => {
      const { node, pos } = blockOf(view.state.doc, text);
      const before = blockIdOf(node);
      if (before === null) throw new Error(`${kind} holds no id`);
      const element = view.nodeDOM(pos);
      expect(drawnHolders(view, before)).toEqual(["div"]);

      view.dispatch(view.state.tr.setNodeAttribute(pos, "blockId", "renamed"));

      expect(view.nodeDOM(pos)).toBe(element);
      expect(drawnHolders(view, "renamed")).toEqual(["div"]);
      expect(drawnHolders(view, before)).toEqual([]);

      view.dispatch(
        view.state.tr
          .setNodeAttribute(pos, "blockId", null)
          .setMeta(ySyncPluginKey, { isChangeOrigin: true })
      );

      expect(blockOf(view.state.doc, text).node.attrs.blockId).toBeNull();
      expect(view.nodeDOM(pos)).toBe(element);
      expect((element as Element).hasAttribute("data-block-id")).toBe(false);
    }));

  test(`${kind} is stored and copied as its schema writes it, and the copy reads back as the same block`, () =>
    withEditor(TWO_CODE_BLOCKS, ({ handle, view }) => {
      expect(handle.getMarkdown()).toBe(TWO_CODE_BLOCKS);

      const { node } = blockOf(view.state.doc, text);
      selectBlock(view, text);
      const copied = copySelection(view);
      const markup = view.dom.ownerDocument.createElement("div");
      markup.innerHTML = copied.html;

      expect(markup.children).toHaveLength(1);
      const pre = markup.children[0];
      expect(pre.localName).toBe("pre");
      expect(pre.getAttribute("data-language")).toBe(node.attrs.language);
      expect(pre.getAttribute("data-block-id")).toBe(blockIdOf(node));
      expect(pre.innerHTML).toBe(
        `<code>${text.replaceAll("&", "&amp;").replaceAll(">", "&gt;")}</code>`
      );
      expect(markup.querySelector('[class^="proof-"]')).toBeNull();
      const read: ProseMirrorNode = withHTMLElementGlobal(() =>
        DOMParser.fromSchema(view.state.schema).parse(markup)
      );
      expect(read.childCount).toBe(1);
      expect(read.child(0).toJSON()).toEqual(node.toJSON());
    }));
}
