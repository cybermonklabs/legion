import { expect, spyOn, test } from "bun:test";
import { until } from "@legion/test-fixtures/wait";
import { joinBackward } from "@milkdown/kit/prose/commands";
import { redoDepth, undoDepth } from "@milkdown/kit/prose/history";
import type { Node } from "@milkdown/kit/prose/model";
import { NodeSelection, Plugin, TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { fromMarkdown } from "mdast-util-from-markdown";
import {
  prosemirrorToYXmlFragment,
  yUndoPluginKey,
  yXmlFragmentToProseMirrorRootNode,
} from "y-prosemirror";
import * as Y from "yjs";
import { BLOCK_ID_ATTR } from "../src/editor/schema/block-ids";
import { constructProofEditor, type ProofEditorHandle } from "../src/lib";
import { createHeadlessProof } from "../src/lib-headless";
import { domObserverOf, endOfTask } from "../src/progressive-build";
import { separateUndoStep } from "../src/shared-undo";
import { withDomWindow } from "./dom-window";
import { press as pressInEditor, pressKey, typeText, withMarksEditor } from "./marks-editor";
import { drag, endOfText, pasteHtml, pastePlainText, withDomGlobals } from "./paste";
import { paragraphs } from "./progressive-build-fixture";
import { LOCAL_UNDO, type Room, SHARED_UNDO, withTwoEditors } from "./two-editors";

interface HtmlAt {
  node: Node;
  pos: number;
  paragraph: Node;
  paragraphPos: number;
}

function htmlAt(doc: Node): HtmlAt {
  let found: HtmlAt | undefined;
  doc.descendants((node, pos) => {
    if (found || node.type.name !== "html") return;
    const $pos = doc.resolve(pos);
    found = { node, pos, paragraph: $pos.parent, paragraphPos: $pos.before() };
  });
  if (!found) throw new Error("The HTML atom was deleted");
  return found;
}

function select(view: EditorView, from: number, to = from): void {
  view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, from, to)));
}

function itemBlocks(markdown: string) {
  const list = fromMarkdown(markdown).children[0]!;
  if (list.type !== "list") throw new Error("The HTML left its list");
  return list.children.map((item) => item.children);
}

function withBlockGeometry(view: EditorView): () => void {
  type Rectangle = { pos: number; top: number; bottom: number; right: number };
  const rectangles: Rectangle[] = [];
  let top = 40;
  const visit = (node: Node, pos: number, depth: number): Rectangle => {
    if (node.isTextblock || node.isLeaf) {
      const rectangle = { pos, top, bottom: top + 20, right: 600 - depth * 24 };
      top += 60;
      if (node.isBlock) rectangles.push(rectangle);
      return rectangle;
    }
    const children: Rectangle[] = [];
    let offset = pos + 1;
    node.forEach((child) => {
      children.push(visit(child, offset, depth + 1));
      offset += child.nodeSize;
    });
    const rectangle = {
      pos,
      top: children[0]!.top - 8,
      bottom: children.at(-1)!.bottom + 8,
      right: 600 - depth * 24,
    };
    if (pos >= 0) rectangles.push(rectangle);
    return rectangle;
  };
  const root = visit(view.state.doc, -1, -1);
  const restore: (() => void)[] = [];
  const assign = (element: HTMLElement, rectangle: Rectangle) => {
    const previous = Object.getOwnPropertyDescriptor(element, "getBoundingClientRect");
    element.getBoundingClientRect = () =>
      new window.DOMRect(0, rectangle.top, rectangle.right, rectangle.bottom - rectangle.top);
    restore.push(() => {
      if (previous) Object.defineProperty(element, "getBoundingClientRect", previous);
      else Reflect.deleteProperty(element, "getBoundingClientRect");
    });
  };
  for (const rectangle of rectangles) {
    const dom = view.nodeDOM(rectangle.pos);
    if (dom?.nodeType === 1) assign(dom as HTMLElement, rectangle);
  }
  assign(view.dom, { pos: -1, top: 0, bottom: root.bottom + 16, right: 640 });
  return () => {
    for (const putBack of restore.reverse()) putBack();
  };
}

for (const undo of ["local", "shared"] as const) {
  test(`words typed before a flow HTML block become their own paragraph in the same item (${undo})`, async () => {
    const engine = await createHeadlessProof();
    await withMarksEditor(
      "",
      ({ handle, view, press }) => {
        handle.setMarkdown("- <pre>\n  code\n  </pre>");
        separateUndoStep(view);
        const before = view.state.doc;
        const original = before.firstChild!.firstChild!.firstChild!;
        const html = original.firstChild!;
        expect(html.type.name).toBe("html");
        expect(html.attrs.value).toBe("<pre>\ncode\n</pre>");
        view.dispatch(view.state.tr.setSelection(TextSelection.create(before, 3)));

        typeText(view, "Zed");

        const item = view.state.doc.firstChild!.firstChild!;
        expect(item.childCount).toBe(2);
        expect(item.child(0).type.name).toBe("paragraph");
        expect(item.child(0).textContent).toBe("Zed");
        expect(item.child(0).childCount).toBe(1);
        expect(item.child(1).toJSON()).toEqual(original.toJSON());
        expect(item.child(0).attrs.blockId).not.toBe(original.attrs.blockId);
        expect(view.state.selection.$from.parent).toBe(item.child(0));
        expect(view.state.selection.$from.parentOffset).toBe(3);

        for (const markdown of [handle.getMarkdown(), engine.serializeMarkdown(view.state.doc)]) {
          const read = fromMarkdown(markdown);
          expect(read.children).toHaveLength(1);
          const list = read.children[0];
          expect(list.type).toBe("list");
          if (list.type !== "list") throw new Error("The item left its list");
          expect(list.children).toHaveLength(1);
          const blocks = list.children[0]!.children;
          expect(blocks.map((block) => block.type)).toEqual(["paragraph", "html"]);
          const words = blocks[0]!;
          expect(words.type === "paragraph" && words.children).toMatchObject([
            { type: "text", value: "Zed" },
          ]);
          expect(blocks[1]).toMatchObject({ type: "html", value: "<pre>\ncode\n</pre>" });
        }

        press("Mod-z");
        expect(view.state.doc.toJSON()).toEqual(before.toJSON());
        press("Mod-Shift-z");
        const restored = view.state.doc.firstChild!.firstChild!;
        expect(restored.childCount).toBe(2);
        expect(restored.child(0).textContent).toBe("Zed");
        expect(restored.child(1).toJSON()).toEqual(original.toJSON());
      },
      { proofMarks: false, undo }
    );
  });
}

const WORDS_HTML = '<p data-pm-slice="1 1 []"><strong>First</strong></p><p><em>Last</em></p>';

for (const undo of ["local", "shared"] as const) {
  for (const input of ["programmatic", "plain paste", "editor HTML paste", "drop"] as const) {
    test(`words inserted before nested flow HTML retain every paragraph and mark: ${input} (${undo})`, async () => {
      const engine = await createHeadlessProof();
      await withMarksEditor(
        "",
        ({ handle, view, press }) => {
          handle.setMarkdown("- Parent\n  - <pre>\n    code\n    </pre>\n\n    - Child\n- Other");
          separateUndoStep(view);
          const before = view.state.doc;
          const original = htmlAt(before);
          const outer = before.firstChild!;
          const parent = outer.firstChild!;
          const sublist = parent.child(1);
          const child = sublist.firstChild!;
          const following = child.child(1);
          select(view, original.pos);
          withDomGlobals(["HTMLElement", "CSSStyleRule", "DragEvent"], () => {
            if (input === "programmatic") {
              view.dispatch(view.state.tr.insertText("First"));
            } else if (input === "plain paste") {
              pastePlainText(view, "First\n\nLast");
            } else if (input === "editor HTML paste") {
              pasteHtml(view, WORDS_HTML, "First\n\nLast");
            } else {
              const transfer = new window.DataTransfer();
              transfer.setData("text/html", WORDS_HTML);
              transfer.setData("text/plain", "First\n\nLast");
              const restore = withBlockGeometry(view);
              const target = view.nodeDOM(original.paragraphPos) as HTMLElement;
              try {
                drag(
                  view,
                  "drop",
                  transfer,
                  { inside: original.paragraphPos, pos: original.pos },
                  target.getBoundingClientRect().top
                );
              } finally {
                restore();
                Reflect.deleteProperty(view, "posAtCoords");
              }
            }
          });
          const atom = htmlAt(view.state.doc);
          const item = view.state.doc.resolve(atom.pos).node(-1);
          const words = input === "programmatic" ? ["First"] : ["First", "Last"];
          expect(item.children.map((node) => node.type.name)).toEqual([
            ...words.map(() => "paragraph"),
            "paragraph",
            "bullet_list",
          ]);
          expect(item.children.slice(0, words.length).map((node) => node.textContent)).toEqual(
            words
          );
          expect(item.child(words.length).toJSON()).toEqual(original.paragraph.toJSON());
          expect(item.lastChild!.toJSON()).toEqual(following.toJSON());
          expect(view.state.doc.firstChild!.lastChild!.toJSON()).toEqual(outer.lastChild!.toJSON());
          expect(view.state.doc.firstChild!.firstChild!.firstChild!.toJSON()).toEqual(
            parent.firstChild!.toJSON()
          );
          for (const paragraph of item.children.slice(0, words.length)) {
            expect(paragraph.attrs.blockId).not.toBe(original.paragraph.attrs.blockId);
          }
          if (input === "editor HTML paste" || input === "drop") {
            expect(item.child(0).firstChild!.marks.map((mark) => mark.type.name)).toEqual([
              "strong",
            ]);
            expect(item.child(1).firstChild!.marks.map((mark) => mark.type.name)).toEqual([
              "emphasis",
            ]);
          }
          // The configured drop indicator selects the inserted range; typing and paste leave a caret.
          expect(view.state.selection.$from.parent).toBe(
            item.child(input === "drop" ? 0 : words.length - 1)
          );
          expect(view.state.selection.$from.parentOffset).toBe(
            input === "drop" ? 0 : words.at(-1)!.length
          );
          expect(view.state.selection.$to.parent).toBe(item.child(words.length - 1));
          expect(view.state.selection.$to.parentOffset).toBe(words.at(-1)!.length);
          for (const markdown of [handle.getMarkdown(), engine.serializeMarkdown(view.state.doc)]) {
            const outerBlocks = itemBlocks(markdown);
            expect(outerBlocks).toHaveLength(2);
            expect(outerBlocks[1]).toMatchObject([
              { type: "paragraph", children: [{ type: "text", value: "Other" }] },
            ]);
            const nested = outerBlocks[0]![1]!;
            if (nested.type !== "list") throw new Error("The nested item left its parent");
            const blocks = nested.children[0]!.children;
            expect(blocks.map((block): string => block.type)).toEqual([
              ...words.map(() => "paragraph"),
              "html",
              "list",
            ]);
            if (input === "programmatic" || input === "plain paste") {
              expect(blocks[0]).toMatchObject({
                type: "paragraph",
                children: [{ type: "text", value: "First" }],
              });
              if (input === "plain paste") {
                expect(blocks[1]).toMatchObject({
                  type: "paragraph",
                  children: [{ type: "text", value: "Last" }],
                });
              }
            } else {
              expect(blocks[0]).toMatchObject({
                type: "paragraph",
                children: [{ type: "strong", children: [{ type: "text", value: "First" }] }],
              });
              expect(blocks[1]).toMatchObject({
                type: "paragraph",
                children: [{ type: "emphasis", children: [{ type: "text", value: "Last" }] }],
              });
            }
            expect(blocks[words.length]).toMatchObject({
              type: "html",
              value: original.node.attrs.value,
            });
            expect(blocks.at(-1)).toMatchObject({
              type: "list",
              children: [
                { children: [{ type: "paragraph", children: [{ type: "text", value: "Child" }] }] },
              ],
            });
          }
          press("Mod-z");
          expect(view.state.doc.toJSON()).toEqual(before.toJSON());
          press("Mod-Shift-z");
          expect(htmlAt(view.state.doc).paragraph.toJSON()).toEqual(original.paragraph.toJSON());
        },
        { proofMarks: false, undo }
      );
    });
  }

  for (const [name, value, tail] of [
    ["kind 6 with sublist", "<div>\nblock\n</div>", "\n\n  - Child"],
    ["kind 7 with sublist", "<custom>\nblock\n</custom>", "\n\n  - Child"],
    ["kind 7 last", "<custom>\nblock\n</custom>", ""],
  ] as const) {
    test(`flow input sets only the affected item separator: ${name} (${undo})`, async () => {
      const engine = await createHeadlessProof();
      await withMarksEditor(
        "",
        ({ handle, view }) => {
          handle.setMarkdown(`- ${value.replaceAll("\n", "\n  ")}${tail}\n- Other`);
          view.dispatch(view.state.tr.setNodeAttribute(1, "spread", false));
          const before = view.state.doc;
          const original = htmlAt(before);
          select(view, original.pos);
          typeText(view, "Zed");
          const item = view.state.doc.firstChild!.firstChild!;
          expect(item.child(0).textContent).toBe("Zed");
          expect(item.child(1).toJSON()).toEqual(original.paragraph.toJSON());
          expect(view.state.doc.firstChild!.attrs).toEqual(before.firstChild!.attrs);
          expect(view.state.doc.firstChild!.lastChild!.toJSON()).toEqual(
            before.firstChild!.lastChild!.toJSON()
          );
          for (const markdown of [handle.getMarkdown(), engine.serializeMarkdown(view.state.doc)]) {
            const canonicalList = fromMarkdown(markdown).children[0]!;
            if (canonicalList.type !== "list") throw new Error("The item left its list");
            expect(item.attrs.spread).toBe(canonicalList.children[0]!.spread);
            const blocks = itemBlocks(markdown);
            expect(blocks).toHaveLength(2);
            expect(blocks[0]!.map((block) => block.type)).toEqual(
              tail ? ["paragraph", "html", "list"] : ["paragraph", "html"]
            );
            expect(blocks[0]![1]).toMatchObject({ type: "html", value });
          }
        },
        { proofMarks: false, undo }
      );
    });
  }

  for (const [name, value, sublist, source] of [
    ["kind 6 with sublist", "<div>\nblock\n</div>", true, "flow"],
    ["kind 7 with sublist", "<custom>\nblock\n</custom>", true, "flow"],
    ["kind 7 last", "<custom>\nblock\n</custom>", false, "flow"],
    ["no words control", "<div>\nblock\n</div>", true, "empty"],
    ["genuine inline control", "<!--\nline\n-->", true, "inline"],
  ] as const) {
    for (const input of source === "flow" ? (["text", "HTML"] as const) : (["HTML"] as const)) {
      test(`whole-paragraph boundary drop preserves the required item spread: ${name}, ${input} (${undo})`, async () => {
        const engine = await createHeadlessProof();
        await withMarksEditor(
          "",
          ({ handle, view, press }) => {
            const prefix = source === "inline" ? "Words " : "";
            handle.setMarkdown(
              `- Before\n- ${prefix}${value.replaceAll("\n", "\n  ")}${sublist ? "\n\n  - Child" : ""}\n- **Other**\n\nOutside _kept_`
            );
            const loaded = htmlAt(view.state.doc);
            if (prefix) {
              view.dispatch(view.state.tr.delete(loaded.paragraphPos + 1, loaded.pos));
            }
            const itemPos = view.state.doc.resolve(htmlAt(view.state.doc).pos).before(-1);
            view.dispatch(view.state.tr.setNodeAttribute(itemPos, "spread", false));
            separateUndoStep(view);
            const before = view.state.doc;
            const original = htmlAt(before);
            const list = before.firstChild!;
            const originalItem = list.child(1);
            expect(original.paragraph.childCount).toBe(1);
            expect(original.node.attrs.value).toBe(value);
            expect(originalItem.childCount).toBe(sublist ? 2 : 1);
            expect(originalItem.attrs.spread).toBe(false);
            const beforeMarkdown = [handle.getMarkdown(), engine.serializeMarkdown(before)];
            select(view, original.pos);
            const transfer = new window.DataTransfer();
            transfer.setData(
              "text/plain",
              source === "empty" ? "\n" : "**First words**\n\n_Second words_\n"
            );
            if (input === "HTML") {
              transfer.setData(
                "text/html",
                source === "empty"
                  ? '<p data-pm-slice="1 1 []"></p><p></p>'
                  : '<p data-pm-slice="1 1 []"><strong>First words</strong></p><p><em>Second words</em></p>'
              );
            }
            const restore = withBlockGeometry(view);
            const target = view.nodeDOM(original.paragraphPos) as HTMLElement;
            try {
              withDomGlobals(["HTMLElement", "CSSStyleRule", "DragEvent"], () => {
                drag(
                  view,
                  "drop",
                  transfer,
                  { inside: original.paragraphPos, pos: original.pos },
                  target.getBoundingClientRect().top
                );
              });
            } finally {
              restore();
              Reflect.deleteProperty(view, "posAtCoords");
            }
            const after = view.state.doc;
            const item = after.firstChild!.child(1);
            const words =
              source === "empty"
                ? ["", ""]
                : input === "text"
                  ? ["**First words**", "_Second words_", ""]
                  : ["First words", "Second words"];
            expect(item.childCount).toBe(words.length + originalItem.childCount);
            const inserted = item.children.slice(0, words.length);
            const ids = new Set<string>();
            before.descendants((node) => {
              if (node.attrs[BLOCK_ID_ATTR]) ids.add(node.attrs[BLOCK_ID_ATTR]);
            });
            for (const [index, paragraph] of inserted.entries()) {
              const id = paragraph.attrs[BLOCK_ID_ATTR];
              expect(id).toEqual(expect.any(String));
              expect(ids.has(id)).toBe(false);
              ids.add(id);
              const marks =
                input === "HTML" && source !== "empty"
                  ? [expect.objectContaining({ type: index === 0 ? "strong" : "emphasis" })]
                  : [];
              expect(paragraph.toJSON()).toEqual({
                type: "paragraph",
                attrs: { ...original.paragraph.attrs, [BLOCK_ID_ATTR]: id },
                ...(words[index]
                  ? {
                      content: [
                        {
                          type: "text",
                          text: words[index],
                          ...(marks.length ? { marks } : {}),
                        },
                      ],
                    }
                  : {}),
              });
            }
            expect(item.child(words.length).toJSON()).toEqual(original.paragraph.toJSON());
            expect(item.attrs.spread).toBe(source === "flow");
            expect(after.toJSON()).toEqual({
              ...before.toJSON(),
              content: [
                {
                  ...list.toJSON(),
                  content: [
                    list.child(0).toJSON(),
                    {
                      ...originalItem.toJSON(),
                      attrs: { ...originalItem.attrs, spread: source === "flow" },
                      content: [
                        ...inserted.map((paragraph) => paragraph.toJSON()),
                        ...originalItem.children.map((node) => node.toJSON()),
                      ],
                    },
                    list.child(2).toJSON(),
                  ],
                },
                before.child(1).toJSON(),
              ],
            });
            expect(view.state.selection.toJSON()).toEqual({
              type: "text",
              anchor: 13,
              head: source === "empty" ? 15 : input === "text" ? 46 : 38,
            });
            expect(view.state.storedMarks).toBeNull();
            expect(view.state.selection.$from.marks().map((mark) => mark.type.name)).toEqual(
              input === "HTML" && source !== "empty" ? ["strong"] : []
            );
            const assertWriters = () => {
              const markdowns = [handle.getMarkdown(), engine.serializeMarkdown(view.state.doc)];
              if (source === "empty") return markdowns;
              const wordBlocks = words.filter(Boolean).map((text, index) => ({
                type: "paragraph",
                children: [
                  input === "HTML"
                    ? {
                        type: index === 0 ? "strong" : "emphasis",
                        children: [{ type: "text", value: text }],
                      }
                    : { type: "text", value: text },
                ],
              }));
              for (const markdown of markdowns) {
                expect(fromMarkdown(markdown).children).toMatchObject([
                  {
                    type: "list",
                    children: [
                      {
                        type: "listItem",
                        children: [
                          { type: "paragraph", children: [{ type: "text", value: "Before" }] },
                        ],
                      },
                      {
                        type: "listItem",
                        ...(source === "flow" ? { spread: true } : {}),
                        children: [
                          ...wordBlocks,
                          { type: "html", value },
                          ...(sublist
                            ? [
                                {
                                  type: "list",
                                  children: [
                                    {
                                      type: "listItem",
                                      children: [
                                        {
                                          type: "paragraph",
                                          children: [{ type: "text", value: "Child" }],
                                        },
                                      ],
                                    },
                                  ],
                                },
                              ]
                            : []),
                        ],
                      },
                      {
                        type: "listItem",
                        children: [
                          {
                            type: "paragraph",
                            children: [
                              { type: "strong", children: [{ type: "text", value: "Other" }] },
                            ],
                          },
                        ],
                      },
                    ],
                  },
                  {
                    type: "paragraph",
                    children: [
                      { type: "text", value: "Outside " },
                      { type: "emphasis", children: [{ type: "text", value: "kept" }] },
                    ],
                  },
                ]);
              }
              return markdowns;
            };
            const written = assertWriters();
            expect(view.state.doc.toJSON()).toEqual(after.toJSON());
            press("Mod-z");
            expect(view.state.doc.toJSON()).toEqual(before.toJSON());
            expect([handle.getMarkdown(), engine.serializeMarkdown(view.state.doc)]).toEqual(
              beforeMarkdown
            );
            press("Mod-Shift-z");
            expect(view.state.doc.toJSON()).toEqual(after.toJSON());
            expect(view.state.storedMarks).toBeNull();
            expect(assertWriters()).toEqual(written);
          },
          { proofMarks: false, undo }
        );
      });
    }
  }

  test(`emptying words before flow HTML keeps the block in its item (${undo})`, async () => {
    const engine = await createHeadlessProof();
    await withMarksEditor(
      "",
      ({ handle, view, press }) => {
        handle.setMarkdown("- Zed\n\n  <pre>\n  code\n  </pre>\n- Other");
        separateUndoStep(view);
        const original = htmlAt(view.state.doc);
        view.dispatch(view.state.tr.insertText("!", endOfText(view.state.doc, "Other")));
        separateUndoStep(view);
        const before = view.state.doc;
        const first = view.state.doc.firstChild!.firstChild!.firstChild!;
        select(view, 3, 3 + first.content.size);
        view.dispatch(view.state.tr.deleteSelection());
        const item = view.state.doc.firstChild!.firstChild!;
        expect(item.childCount).toBe(1);
        expect(item.firstChild!.toJSON()).toEqual(original.paragraph.toJSON());
        expect(view.state.selection.from).toBe(htmlAt(view.state.doc).pos);
        for (const markdown of [handle.getMarkdown(), engine.serializeMarkdown(view.state.doc)]) {
          expect(itemBlocks(markdown)[0]).toMatchObject([
            { type: "html", value: "<pre>\ncode\n</pre>" },
          ]);
        }
        press("Mod-z");
        expect(view.state.doc.toJSON()).toEqual(before.toJSON());
        press("Mod-Shift-z");
        expect(view.state.doc.firstChild!.firstChild!.childCount).toBe(1);
        press("Mod-z");
        press("Mod-z");
        expect(view.state.doc.firstChild!.lastChild!.textContent).toBe("Other");
      },
      { proofMarks: false, undo }
    );
  });

  test(`Enter after words before flow HTML removes only the new item filler (${undo})`, async () => {
    const engine = await createHeadlessProof();
    await withMarksEditor(
      "",
      ({ handle, view, press }) => {
        handle.setMarkdown("- Zed\n\n  <pre>\n  code\n  </pre>\n- Other");
        separateUndoStep(view);
        const before = view.state.doc;
        const original = htmlAt(before);
        select(view, 6);
        press("Enter");
        const list = view.state.doc.firstChild!;
        expect(list.childCount).toBe(3);
        expect(list.child(0).childCount).toBe(1);
        expect(list.child(0).textContent).toBe("Zed");
        expect(list.child(1).childCount).toBe(1);
        expect(list.child(1).firstChild!.toJSON()).toEqual(original.paragraph.toJSON());
        expect(list.child(2).toJSON()).toEqual(before.firstChild!.child(1).toJSON());
        expect(view.state.selection.from).toBe(htmlAt(view.state.doc).pos);
        for (const markdown of [handle.getMarkdown(), engine.serializeMarkdown(view.state.doc)]) {
          expect(itemBlocks(markdown).map((blocks) => blocks.map((block) => block.type))).toEqual([
            ["paragraph"],
            ["html"],
            ["paragraph"],
          ]);
        }
        press("Mod-z");
        expect(view.state.doc.toJSON()).toEqual(before.toJSON());
        press("Mod-Shift-z");
        expect(view.state.doc.firstChild!.child(1).childCount).toBe(1);
      },
      { proofMarks: false, undo }
    );
  });
}

test("emptying words before flow HTML works in another tab after an unrelated peer update", async () => {
  const engine = await createHeadlessProof();
  await withTwoEditors(
    "- Zed\n\n  <pre>\n  code\n  </pre>\n- Other",
    ({ alice, bob, sync, aliceHandle, bobHandle }) => {
      bob.dispatch(bob.state.tr.insertText("Peer", endOfText(bob.state.doc, "Other")));
      sync();
      const html = htmlAt(alice.state.doc);
      select(alice, 3, 6);
      alice.dispatch(alice.state.tr.deleteSelection());
      sync();
      expect(alice.state.doc.firstChild!.firstChild!.childCount).toBe(1);
      expect(htmlAt(alice.state.doc).paragraph.toJSON()).toEqual(html.paragraph.toJSON());
      expect(bob.state.doc.toJSON()).toEqual(alice.state.doc.toJSON());
      for (const markdown of [
        aliceHandle.getMarkdown(),
        bobHandle.getMarkdown(),
        engine.serializeMarkdown(alice.state.doc),
      ]) {
        expect(itemBlocks(markdown)[0]).toMatchObject([
          { type: "html", value: "<pre>\ncode\n</pre>" },
        ]);
      }
    },
    { proofMarks: false, undo: "shared" }
  );
});

test("authored blanks and already mixed HTML are not normalized by selection or unrelated edits", async () => {
  await withMarksEditor(
    "",
    ({ handle, view }) => {
      handle.setMarkdown("- Zed\n\n  <pre>\n  code\n  </pre>\n- Other");
      const json = view.state.doc.toJSON();
      json.content[0].content[0].content[0].content = [];
      handle.setDocumentJSON(json);
      const item = view.state.doc.firstChild!.firstChild!;
      select(view, 3);
      view.dispatch(view.state.tr.insertText("!", endOfText(view.state.doc, "Other")));
      expect(view.state.doc.firstChild!.firstChild!.toJSON()).toEqual(item.toJSON());
      handle.setMarkdown("Words <!--\nline\n-->\n\nOther");
      const mixed = view.state.doc.firstChild!;
      select(view, 1);
      view.dispatch(view.state.tr.insertText("!", view.state.doc.content.size - 1));
      expect(view.state.doc.firstChild!.toJSON()).toEqual(mixed.toJSON());
    },
    { proofMarks: false }
  );
});

test("joins around flow HTML retain the ordinary merged paragraph", async () => {
  for (const direction of ["Backspace", "Delete"] as const) {
    await withMarksEditor(
      "",
      ({ handle, view, press }) => {
        handle.setMarkdown("- Zed\n\n  <pre>\n  code\n  </pre>");
        separateUndoStep(view);
        const before = view.state.doc;
        select(view, direction === "Backspace" ? htmlAt(before).pos : 6);
        if (direction === "Backspace") press("Backspace");
        else {
          pressInEditor(view, "Delete", { keyCode: 46 });
        }
        const item = view.state.doc.firstChild!.firstChild!;
        expect(item.childCount).toBe(1);
        expect(item.firstChild!.textContent).toBe("Zed");
        expect(item.firstChild!.lastChild!.attrs.value).toBe("<pre>\ncode\n</pre>");
        press("Mod-z");
        expect(view.state.doc.toJSON()).toEqual(before.toJSON());
      },
      { proofMarks: false }
    );
  }
});

for (const undo of ["local", "shared"] as const) {
  test(`marked flow prefix keeps the effective marks for the next input (${undo})`, async () => {
    const engine = await createHeadlessProof();
    await withMarksEditor(
      "",
      ({ handle, view }) => {
        handle.setMarkdown("- <pre>\n  code\n  </pre>");
        const original = htmlAt(view.state.doc);
        select(view, original.pos);
        const strong = view.state.schema.marks.strong!.create();
        view.dispatch(view.state.tr.setStoredMarks([strong]));
        typeText(view, "Zed");
        expect(view.state.storedMarks).toEqual([strong]);
        typeText(view, "more");
        const item = view.state.doc.firstChild!.firstChild!;
        expect(item.child(0).textContent).toBe("Zedmore");
        expect(item.child(0).firstChild!.marks).toEqual([strong]);
        expect(item.child(1).toJSON()).toEqual(original.paragraph.toJSON());
        for (const markdown of [handle.getMarkdown(), engine.serializeMarkdown(view.state.doc)]) {
          expect(itemBlocks(markdown)[0]).toMatchObject([
            {
              type: "paragraph",
              children: [{ type: "strong", children: [{ type: "text", value: "Zedmore" }] }],
            },
            { type: "html", value: "<pre>\ncode\n</pre>" },
          ]);
        }
      },
      { proofMarks: false, undo }
    );
  });

  test(`reloaded flow words can be emptied without a preparation identity (${undo})`, async () => {
    await withMarksEditor(
      "",
      ({ handle, view, press }) => {
        handle.setMarkdown("- <pre>\n  code\n  </pre>");
        select(view, htmlAt(view.state.doc).pos);
        typeText(view, "Zed");
        handle.setMarkdown(handle.getMarkdown());
        separateUndoStep(view);
        const original = htmlAt(view.state.doc);
        const before = view.state.doc;
        select(view, 3, 6);
        view.dispatch(view.state.tr.deleteSelection());
        expect(
          view.state.doc.firstChild!.firstChild!.children.map((node) => node.toJSON())
        ).toEqual([original.paragraph.toJSON()]);
        press("Mod-z");
        expect(view.state.doc.toJSON()).toEqual(before.toJSON());
      },
      { proofMarks: false, undo }
    );
  });

  test(`typing after a flow atom does not split its paragraph (${undo})`, async () => {
    await withMarksEditor(
      "",
      ({ handle, view }) => {
        handle.setMarkdown("- <pre>\n  code\n  </pre>");
        const original = htmlAt(view.state.doc);
        select(view, original.pos + 1);
        typeText(view, "Zed");
        const item = view.state.doc.firstChild!.firstChild!;
        expect(item.childCount).toBe(1);
        expect(item.firstChild!.childCount).toBe(2);
        expect(item.firstChild!.firstChild!.toJSON()).toEqual(original.node.toJSON());
        expect(item.firstChild!.lastChild!.text).toBe("Zed");
      },
      { proofMarks: false, undo }
    );
  });
}

test("multiline inline HTML in headings and table cells keeps its phrasing holder", async () => {
  for (const seed of ["# <!--x-->", "| H |\n| - |\n| <!--x--> |"]) {
    await withMarksEditor(
      "",
      ({ handle, view }) => {
        handle.setMarkdown(seed);
        const original = htmlAt(view.state.doc);
        view.dispatch(view.state.tr.setNodeAttribute(original.pos, "value", "<!--\nline\n-->"));
        const atom = htmlAt(view.state.doc);
        const holder = view.state.doc.resolve(atom.pos).node(-1);
        select(view, atom.pos);
        typeText(view, "Zed");
        const after = htmlAt(view.state.doc);
        expect(view.state.doc.resolve(after.pos).node(-1).childCount).toBe(holder.childCount);
        expect(view.state.doc.resolve(after.pos).parent.type.name).toBe(atom.paragraph.type.name);
        expect(view.state.doc.resolve(after.pos).parent.firstChild!.text).toBe("Zed");
        expect(after.node.attrs.value).toBe("<!--\nline\n-->");
      },
      { proofMarks: false }
    );
  }
});

test("a deliberate HTML deletion is not recreated by later input or serialization", async () => {
  await withMarksEditor(
    "",
    ({ handle, view }) => {
      handle.setMarkdown("- <pre>\n  code\n  </pre>\n- Other");
      const atom = htmlAt(view.state.doc);
      view.dispatch(view.state.tr.delete(atom.pos, atom.pos + 1));
      select(view, atom.pos);
      typeText(view, "Zed");
      handle.getMarkdown();
      let html = 0;
      view.state.doc.descendants((node) => {
        if (node.type.name === "html") html += 1;
      });
      expect(html).toBe(0);
      expect(view.state.doc.firstChild!.firstChild!.textContent).toBe("Zed");
    },
    { proofMarks: false }
  );
});

for (const undo of ["local", "shared"] as const) {
  for (const [role, seed, value, live, headless] of [
    [
      "flow",
      "- <pre>\n  code\n  </pre>\n- **Target**",
      "<pre>\ncode\n</pre>",
      "*\n* <pre>\n  code\n  </pre>\n\n  **Target**\n",
      "*\n* <pre>\n  code\n  </pre>\n\n  **Target**\n",
    ],
    [
      "inline",
      "- Words <!--\n  line\n  -->\n- **Target**",
      "<!--\nline\n-->",
      "* Words \n* <!--\n  line\n  -->\n\n  **Target**\n",
      "* Words&#x20;\n* <!--\n  line\n  -->\n\n  **Target**\n",
    ],
  ] as const) {
    test(`atom block drops keep main's structure, caret and Undo before restored-role input: ${role} (${undo})`, async () => {
      const engine = await createHeadlessProof();
      await withMarksEditor(
        seed,
        ({ handle, view }) => {
          const before = view.state.doc;
          const atom = htmlAt(before);
          const targetPos = endOfText(before, "Target") - "Target".length - 1;
          view.dispatch(view.state.tr.setSelection(NodeSelection.create(before, atom.pos)));
          const transfer = new window.DataTransfer();
          const restore = withBlockGeometry(view);
          const target = view.nodeDOM(targetPos) as HTMLElement;
          try {
            withDomGlobals(["HTMLElement", "CSSStyleRule", "DragEvent"], () => {
              drag(view, "dragstart", transfer, { inside: atom.paragraphPos, pos: atom.pos });
              drag(
                view,
                "drop",
                transfer,
                { inside: targetPos, pos: targetPos + 1 },
                target.getBoundingClientRect().top
              );
            });
            const list = view.state.doc.firstChild!;
            expect(view.state.doc.childCount).toBe(1);
            expect(list.childCount).toBe(2);
            expect(list.attrs).toEqual(before.firstChild!.attrs);
            expect(list.child(0).attrs).toEqual(before.firstChild!.child(0).attrs);
            expect(list.child(0).childCount).toBe(1);
            expect(list.child(0).textContent).toBe(role === "flow" ? "" : "Words ");
            expect(list.child(0).firstChild!.attrs).toEqual(atom.paragraph.attrs);
            expect(list.child(1).attrs).toEqual(before.firstChild!.child(1).attrs);
            expect(list.child(1).childCount).toBe(2);
            expect(list.child(1).firstChild!.childCount).toBe(1);
            expect(list.child(1).firstChild!.firstChild!.toJSON()).toEqual(atom.node.toJSON());
            expect(list.child(1).lastChild!.toJSON()).toEqual(
              before.firstChild!.child(1).firstChild!.toJSON()
            );
            expect(view.state.selection.toJSON()).toEqual({
              type: "text",
              anchor: role === "flow" ? 7 : 13,
              head: role === "flow" ? 8 : 14,
            });
            expect(handle.getMarkdown()).toBe(live);
            expect(engine.serializeMarkdown(view.state.doc)).toBe(headless);
            pressKey(view, "Mod-z");
            expect(view.state.doc.toJSON()).toEqual(before.toJSON());
            expect(view.state.storedMarks).toBeNull();
            expect(view.state.selection.toJSON()).toEqual(
              undo === "local"
                ? { type: "node", anchor: atom.pos }
                : {
                    type: "text",
                    anchor: endOfText(before, "Target"),
                    head: endOfText(before, "Target"),
                  }
            );
          } finally {
            restore();
            Reflect.deleteProperty(view, "posAtCoords");
          }
          const restored = htmlAt(view.state.doc);
          if (role === "inline") {
            select(view, view.state.doc.resolve(restored.pos).start(), restored.pos);
            view.dispatch(view.state.tr.deleteSelection());
          }
          select(view, htmlAt(view.state.doc).pos);
          typeText(view, "Zed");
          const item = view.state.doc.firstChild!.firstChild!;
          if (role === "flow") {
            expect(item.children.map((node) => node.textContent)).toEqual(["Zed", ""]);
            expect(item.child(1).toJSON()).toEqual(atom.paragraph.toJSON());
          } else {
            expect(item.childCount).toBe(1);
            expect(item.firstChild!.textContent).toBe("Zed");
            expect(item.firstChild!.lastChild!.attrs.value).toBe(value);
          }
          expect(view.state.doc.firstChild!.child(1).toJSON()).toEqual(
            before.firstChild!.child(1).toJSON()
          );
          for (const markdown of [handle.getMarkdown(), engine.serializeMarkdown(view.state.doc)]) {
            expect(itemBlocks(markdown)[0]!.map((block) => block.type)).toEqual(
              role === "flow" ? ["paragraph", "html"] : ["paragraph"]
            );
          }
        },
        { proofMarks: false, undo }
      );
    });
  }

  test(`a block pasted into words and a boundary crossing replacement stay mixed (${undo})`, async () => {
    await withMarksEditor(
      "",
      ({ handle, view }) => {
        handle.setMarkdown("- Words");
        select(view, 8);
        withDomGlobals(["HTMLElement", "CSSStyleRule"], () => {
          pastePlainText(view, "<pre>\ncode\n</pre>");
        });
        let item = view.state.doc.firstChild!.firstChild!;
        expect(item.childCount).toBe(1);
        expect(item.firstChild!.firstChild!.text).toBe("Words");
        expect(item.firstChild!.lastChild!.attrs.value).toBe("<pre>\ncode\n</pre>");
        handle.setMarkdown("- Words\n\n  <pre>\n  code\n  </pre>");
        const atom = htmlAt(view.state.doc);
        select(view, 5, atom.pos);
        view.dispatch(view.state.tr.insertText("Zed"));
        item = view.state.doc.firstChild!.firstChild!;
        expect(item.childCount).toBe(1);
        expect(item.firstChild!.firstChild!.text).toBe("WoZed");
        expect(item.firstChild!.lastChild!.attrs.value).toBe("<pre>\ncode\n</pre>");
      },
      { proofMarks: false, undo }
    );
  });

  test(`Enter after the atom retains the command's empty following item (${undo})`, async () => {
    await withMarksEditor(
      "",
      ({ handle, view, press }) => {
        handle.setMarkdown("- <pre>\n  code\n  </pre>\n- Other");
        const before = view.state.doc;
        const atom = htmlAt(before);
        select(view, atom.pos + 1);
        press("Enter");
        const list = view.state.doc.firstChild!;
        expect(list.childCount).toBe(3);
        expect(list.child(0).toJSON()).toEqual(before.firstChild!.child(0).toJSON());
        expect(list.child(1).childCount).toBe(1);
        expect(list.child(1).firstChild!.content.size).toBe(0);
        expect(list.child(2).toJSON()).toEqual(before.firstChild!.child(1).toJSON());
      },
      { proofMarks: false, undo }
    );
  });
}

for (const undo of ["local", "shared"] as const) {
  test(`a whitespace character before flow HTML preserves the next typed words (${undo})`, async () => {
    const engine = await createHeadlessProof();
    await withMarksEditor(
      "- <pre>\n  code\n  </pre>",
      ({ handle, view }) => {
        const original = htmlAt(view.state.doc);
        select(view, original.pos);
        const strong = view.state.schema.marks.strong!.create();
        view.dispatch(view.state.tr.setStoredMarks([strong]));
        for (const character of " Zed") typeText(view, character);
        const item = view.state.doc.firstChild!.firstChild!;
        expect(item.childCount).toBe(2);
        expect(item.firstChild!.textContent).toBe(" Zed");
        expect(item.firstChild!.firstChild!.marks).toEqual([strong]);
        expect(item.lastChild!.toJSON()).toEqual(original.paragraph.toJSON());
        expect(view.state.selection.$from.parent).toBe(item.firstChild!);
        expect(view.state.selection.$from.parentOffset).toBe(4);
        for (const markdown of [handle.getMarkdown(), engine.serializeMarkdown(view.state.doc)]) {
          expect(itemBlocks(markdown)[0]).toMatchObject([
            { type: "paragraph" },
            { type: "html", value: "<pre>\ncode\n</pre>" },
          ]);
        }
      },
      { undo, proofMarks: false }
    );
  });
}

function historyKey(view: EditorView, redo = false): void {
  pressInEditor(view, redo ? "Z" : "z", {
    keyCode: 90,
    ctrlKey: true,
    shiftKey: redo,
  });
}

function theReaderComposes(view: EditorView): void {
  view.focus();
  view.dom.dispatchEvent(new window.CompositionEvent("compositionstart", { bubbles: true }));
  view.dom.dispatchEvent(
    new window.InputEvent("beforeinput", {
      bubbles: true,
      cancelable: true,
      inputType: "insertCompositionText",
      data: "Words",
      isComposing: true,
    })
  );
}

function compositionWords(view: EditorView, words: string): void {
  const { $from } = view.state.selection;
  withDomGlobals(["getComputedStyle"], () => {
    globalThis.getComputedStyle = window.getComputedStyle.bind(window);
    const paragraph = view.nodeDOM($from.before()) as HTMLElement;
    const text = paragraph.ownerDocument.createTextNode(words);
    paragraph.replaceChildren(text);
    paragraph.ownerDocument.getSelection()?.collapse(text, words.length);
    domObserverOf(view).flush();
  });
}

async function endComposition(view: EditorView): Promise<void> {
  view.dom.dispatchEvent(new window.CompositionEvent("compositionend", { bubbles: true }));
  await until("native composition and its empty preparation settle", () => {
    const item = view.state.doc.firstChild!.firstChild!;
    return !view.composing && item.firstChild!.content.size !== 0;
  });
}

const COMPOSITION_HTML = "<custom>\nblock\n</custom>";
const COMPOSITION_SEED = "- <custom>\n  block\n  </custom>\n\n- Other\n- Later";

for (const mode of [SHARED_UNDO, LOCAL_UNDO]) {
  for (const intervening of [false, true]) {
    test(`cancel keeps spacing required by peer words before the same block (${mode.undo}, G=${intervening})`, async () => {
      const engine = await createHeadlessProof();
      await withTwoEditors(
        COMPOSITION_SEED,
        async ({ alice, bob, aliceHandle, bobHandle, server, sync }) => {
          const original = htmlAt(alice.state.doc);
          alice.dispatch(
            alice.state.tr.setNodeAttribute(1, "spread", true).setMeta("addToHistory", false)
          );
          sync();
          expect(alice.state.doc.firstChild!.firstChild!.attrs.spread).toBe(true);
          const reconfigure = () =>
            alice.updateState(
              alice.state.reconfigure({ plugins: [...alice.state.plugins, new Plugin({})] })
            );
          if (mode.undo === "shared") reconfigure();
          alice.dispatch(alice.state.tr.insertText("F", endOfText(alice.state.doc, "Other")));
          separateUndoStep(alice);
          alice.dispatch(alice.state.tr.setNodeAttribute(1, "spread", false));
          separateUndoStep(alice);
          const manager = yUndoPluginKey.getState(alice.state)!.undoManager;
          const e = manager.undoStack.at(-1);
          if (mode.undo === "shared") reconfigure();
          if (intervening) {
            alice.dispatch(alice.state.tr.insertText("G", endOfText(alice.state.doc, "Later")));
            separateUndoStep(alice);
          }
          alice.dispatch(alice.state.tr.setNodeAttribute(1, "spread", true));
          separateUndoStep(alice);
          historyKey(alice);
          expect(alice.state.doc.firstChild!.firstChild!.attrs.spread).toBe(false);
          sync();
          select(alice, htmlAt(alice.state.doc).pos);
          const strong = alice.state.schema.marks.strong!.create();
          alice.dispatch(alice.state.tr.setStoredMarks([strong]));
          theReaderComposes(alice);
          const prepared = alice.state.doc.firstChild!.firstChild!;
          expect(prepared.children.map((node) => node.type.name)).toEqual([
            "paragraph",
            "paragraph",
          ]);
          expect(prepared.firstChild!.content.size).toBe(0);
          expect(prepared.attrs.spread).toBe(true);
          sync();
          const peerHtml = htmlAt(bob.state.doc);
          bob.dispatch(
            bob.state.tr.insert(
              peerHtml.paragraphPos,
              bob.state.schema.nodes.paragraph!.create(
                null,
                bob.state.schema.text("Peer", [bob.state.schema.marks.strong!.create()])
              )
            )
          );
          sync();
          await endComposition(alice);
          sync();
          const assertBoundary = () => {
            const item = alice.state.doc.firstChild!.firstChild!;
            expect(item.childCount).toBe(2);
            expect(item.firstChild!.textContent).toBe("Peer");
            expect(item.firstChild!.firstChild!.marks.map((mark) => mark.type.name)).toEqual([
              "strong",
            ]);
            expect(item.lastChild!.toJSON()).toEqual(original.paragraph.toJSON());
            expect(item.attrs.spread).toBe(true);
            expect(bob.state.doc.toJSON()).toEqual(alice.state.doc.toJSON());
            for (const markdown of [
              aliceHandle.getMarkdown(),
              bobHandle.getMarkdown(),
              engine.serializeMarkdown(alice.state.doc),
              engine.serializeMarkdown(
                yXmlFragmentToProseMirrorRootNode(
                  server.getXmlFragment("prosemirror"),
                  alice.state.schema
                )
              ),
            ]) {
              expect(itemBlocks(markdown)[0]).toMatchObject([
                {
                  type: "paragraph",
                  children: [{ type: "strong", children: [{ type: "text", value: "Peer" }] }],
                },
                { type: "html", value: COMPOSITION_HTML },
              ]);
            }
          };
          assertBoundary();
          expect(alice.state.storedMarks?.map((mark) => mark.toJSON())).toEqual([strong.toJSON()]);
          expect(alice.state.doc.firstChild!.child(1).textContent).toBe("OtherF");
          expect(alice.state.doc.firstChild!.child(2).textContent).toBe(
            intervening ? "LaterG" : "Later"
          );
          expect(alice.state.selection.from).toBe(htmlAt(alice.state.doc).pos);
          if (mode.undo === "local") {
            const commands = intervening
              ? [false, false, true, false, false, false, false, false, false, false]
              : [false, true, false, false, false, false, false, false, false, false];
            let first = true;
            for (const redo of commands) {
              historyKey(alice, redo);
              sync();
              assertBoundary();
              expect(alice.state.doc.firstChild!.child(1).textContent).toBe("OtherF");
              expect(alice.state.doc.firstChild!.child(2).textContent).toBe(
                intervening ? "LaterG" : "Later"
              );
              expect(alice.state.selection.$from.parent.inlineContent).toBe(true);
              if (first) {
                expect(alice.state.selection.from).toBe(
                  endOfText(alice.state.doc, intervening ? "LaterG" : "Later")
                );
                first = false;
              }
            }
            expect(alice.state.selection.from).toBe(
              endOfText(alice.state.doc, intervening ? "LaterG" : "Later")
            );
            return;
          }
          let reachedG = !intervening;
          let reachedF = false;
          let reachedE = false;
          for (let action = 0; action < 4 && !reachedF; action++) {
            const other = alice.state.doc.firstChild!.child(1).textContent;
            const later = alice.state.doc.firstChild!.child(2).textContent;
            const atE = manager.undoStack.at(-1) === e;
            historyKey(alice);
            sync();
            assertBoundary();
            const nowLater = alice.state.doc.firstChild!.child(2).textContent;
            const nowOther = alice.state.doc.firstChild!.child(1).textContent;
            if (atE) {
              expect(nowOther).toBe("OtherF");
              expect(reachedG).toBe(true);
              reachedE = true;
              historyKey(alice, true);
              sync();
              assertBoundary();
              historyKey(alice);
              sync();
              assertBoundary();
            }
            if (nowLater !== later) {
              expect(reachedG).toBe(false);
              expect(nowLater).toBe("Later");
              expect(nowOther).toBe(other);
              reachedG = true;
            } else if (nowOther !== other) {
              expect(reachedG).toBe(true);
              expect(reachedE).toBe(true);
              expect(nowOther).toBe("Other");
              reachedF = true;
            }
          }
          expect(reachedF).toBe(true);
          historyKey(alice, true);
          sync();
          assertBoundary();
          expect(alice.state.doc.firstChild!.child(1).textContent).toBe("OtherF");
        },
        { ...mode, proofMarks: false }
      );
    });
  }
}

type Engine = Awaited<ReturnType<typeof createHeadlessProof>>;
type ItemBlocks = ReturnType<typeof itemBlocks>[number];

const KIND6_HTML = "<div>\nblock\n</div>";

const COMPOSITION_SHAPES = [
  ["kind 6 with sublist", KIND6_HTML, true],
  ["kind 7 with sublist", COMPOSITION_HTML, true],
  ["kind 7 last", COMPOSITION_HTML, false],
] as const;

function compositionSeed(html: string, sublist: boolean): string {
  return `- ${html.replaceAll("\n", "\n  ")}${sublist ? "\n\n  - Child" : ""}\n\n- Other\n- Later`;
}

function itemText(view: EditorView, index: number): string {
  return view.state.doc.firstChild!.child(index).textContent;
}

function tighten(room: Room): void {
  room.alice.dispatch(
    room.alice.state.tr.setNodeAttribute(1, "spread", false).setMeta("addToHistory", false)
  );
  room.sync();
}

async function finishComposition(handle: ProofEditorHandle): Promise<void> {
  const ending = handle.whenCompositionEnds();
  expect(ending).toBeDefined();
  handle.view.dom.dispatchEvent(new window.CompositionEvent("compositionend", { bubbles: true }));
  await ending;
  expect(handle.whenCompositionEnds()).toBeUndefined();
  expect(handle.whenEmptyPreparationEnds()).toBeUndefined();
}

function readingTheDom(read: () => void): void {
  withDomGlobals(["getComputedStyle"], () => {
    globalThis.getComputedStyle = window.getComputedStyle.bind(window);
    read();
  });
}

function compositionBeforeAtom(view: EditorView, words: string): void {
  readingTheDom(() => {
    const paragraph = view.nodeDOM(view.state.selection.$from.before()) as HTMLElement;
    const text = paragraph.ownerDocument.createTextNode(words);
    paragraph.insertBefore(text, paragraph.firstChild);
    paragraph.ownerDocument.getSelection()?.collapse(text, words.length);
    domObserverOf(view).flush();
  });
}

/** Runs `input` with each clock read two seconds after the last, beyond ProseMirror history's
 *  grouping delay. */
function laterInput(input: () => void): void {
  let time = Date.now();
  const clock = spyOn(Date, "now").mockImplementation(() => {
    time += 2000;
    return time;
  });
  try {
    input();
  } finally {
    clock.mockRestore();
  }
}

/** Yjs reads the clock it captured at load, so a zero timeout puts each later write beyond it. */
function zeroCaptureTimeout(view: EditorView): Y.UndoManager {
  const manager = yUndoPluginKey.getState(view.state)!.undoManager as Y.UndoManager;
  manager.captureTimeout = 0;
  return manager;
}

function writersOf(room: Room, engine: Engine): string[] {
  const { alice, aliceHandle, bobHandle, server } = room;
  const stored = yXmlFragmentToProseMirrorRootNode(
    server.getXmlFragment("prosemirror"),
    alice.state.schema
  );
  return [
    aliceHandle.getMarkdown(),
    bobHandle.getMarkdown(),
    engine.serializeMarkdown(alice.state.doc),
    engine.serializeMarkdown(stored),
  ];
}

interface ItemShape {
  readonly words?: string;
  readonly strong?: boolean;
  readonly spread: boolean;
  readonly sublist?: boolean;
  /** Each writer's reading of the item before the composition: a tight state the item already
   *  had is restored as it was, even where its reading absorbs a following sublist. */
  readonly earlier?: readonly ItemBlocks[];
}

function assertComposedItem(room: Room, engine: Engine, original: HtmlAt, shape: ItemShape): void {
  const { alice, bob } = room;
  const { words, strong = false, spread, sublist = false, earlier } = shape;
  const item = alice.state.doc.firstChild!.firstChild!;
  expect(item.attrs.spread).toBe(spread);
  expect(item.children.map((node) => node.type.name)).toEqual([
    ...(words === undefined ? [] : ["paragraph"]),
    "paragraph",
    ...(sublist ? ["bullet_list"] : []),
  ]);
  if (words !== undefined) {
    expect(item.firstChild!.textContent).toBe(words);
    item.firstChild!.forEach((text) => {
      expect(text.marks.map((mark) => mark.type.name)).toEqual(strong ? ["strong"] : []);
    });
  }
  expect(item.child(words === undefined ? 0 : 1).toJSON()).toEqual(original.paragraph.toJSON());
  if (sublist) expect(item.lastChild!.textContent).toBe("Child");
  expect(bob.state.doc.toJSON()).toEqual(alice.state.doc.toJSON());
  for (const [index, markdown] of writersOf(room, engine).entries()) {
    const blocks = itemBlocks(markdown)[0]!;
    if (earlier) {
      expect(blocks).toEqual(earlier[index]!);
      continue;
    }
    expect(blocks.map((block): string => block.type)).toEqual([
      ...(words === undefined ? [] : ["paragraph"]),
      "html",
      ...(sublist ? ["list"] : []),
    ]);
    if (words !== undefined) {
      const text = { type: "text", value: words };
      expect(blocks[0]).toMatchObject({
        type: "paragraph",
        children: [strong ? { type: "strong", children: [text] } : text],
      });
    }
    expect(blocks[words === undefined ? 0 : 1]).toMatchObject({
      type: "html",
      value: original.node.attrs.value,
    });
    if (sublist) {
      expect(blocks.at(-1)).toMatchObject({
        type: "list",
        children: [
          {
            type: "listItem",
            children: [{ type: "paragraph", children: [{ type: "text", value: "Child" }] }],
          },
        ],
      });
    }
  }
}

for (const mode of [SHARED_UNDO, LOCAL_UNDO]) {
  for (const [shape, html, sublist] of COMPOSITION_SHAPES) {
    test(`first nonempty composition save includes the required item spread (${mode.undo}, ${shape})`, async () => {
      const engine = await createHeadlessProof();
      await withTwoEditors(
        compositionSeed(html, sublist),
        async (room) => {
          const { alice, aliceHandle, sync } = room;
          tighten(room);
          const original = htmlAt(alice.state.doc);
          expect(original.paragraphPos).toBe(2);
          select(alice, original.pos);
          const strong = alice.state.schema.marks.strong!.create();
          alice.dispatch(alice.state.tr.setStoredMarks([strong]));
          theReaderComposes(alice);
          const ending = aliceHandle.whenCompositionEnds();
          const empty = aliceHandle.whenEmptyPreparationEnds();
          expect(ending).toBeDefined();
          expect(empty).toBeDefined();
          const prepared = alice.state.doc.firstChild!.firstChild!;
          expect(prepared.firstChild!.content.size).toBe(0);
          expect(prepared.child(1).toJSON()).toEqual(original.paragraph.toJSON());
          expect(prepared.attrs.spread).toBe(true);
          compositionWords(alice, "Words");
          await empty;
          expect(alice.composing).toBe(true);
          expect(aliceHandle.whenCompositionEnds()).toBe(ending);
          expect(aliceHandle.whenEmptyPreparationEnds()).toBeUndefined();
          expect(alice.state.selection.$from.parentOffset).toBe("Words".length);
          sync();
          // What a host's timer saves while the reader is still composing.
          assertComposedItem(room, engine, original, {
            words: "Words",
            strong: true,
            spread: true,
            sublist,
          });
          await finishComposition(aliceHandle);
          sync();
          assertComposedItem(room, engine, original, {
            words: "Words",
            strong: true,
            spread: true,
            sublist,
          });
          expect(alice.state.storedMarks ?? alice.state.selection.$from.marks()).toEqual([strong]);
        },
        { ...mode, proofMarks: false }
      );
    });
  }

  test(`composition commit beyond capture timeout is one local/shared Undo event (${mode.undo})`, async () => {
    const engine = await createHeadlessProof();
    await withTwoEditors(
      COMPOSITION_SEED,
      async (room) => {
        const { alice, aliceHandle, sync } = room;
        tighten(room);
        const original = htmlAt(alice.state.doc);
        const manager = zeroCaptureTimeout(alice);
        alice.dispatch(alice.state.tr.insertText("F", endOfText(alice.state.doc, "Other")));
        separateUndoStep(alice);
        sync();
        const before = alice.state.doc;
        select(alice, original.pos);
        theReaderComposes(alice);
        laterInput(() => compositionWords(alice, "W"));
        laterInput(() => compositionWords(alice, "Words"));
        await finishComposition(aliceHandle);
        expect(manager.captureTimeout).toBe(0);
        sync();
        assertComposedItem(room, engine, original, { words: "Words", spread: true });
        historyKey(alice);
        sync();
        expect(alice.state.doc.toJSON()).toEqual(before.toJSON());
        assertComposedItem(room, engine, original, { spread: false });
        expect(itemText(alice, 1)).toBe("OtherF");
        historyKey(alice, true);
        sync();
        assertComposedItem(room, engine, original, { words: "Words", spread: true });
        expect(itemText(alice, 1)).toBe("OtherF");
      },
      { ...mode, proofMarks: false }
    );
  });

  for (const ending of ["cancel", "empty-commit"] as const) {
    test(`cancellation adds no Undo action beyond main (${mode.undo}, ${ending}, timeout)`, async () => {
      const engine = await createHeadlessProof();
      await withTwoEditors(
        COMPOSITION_SEED,
        async (room) => {
          const { alice, bob, aliceHandle, sync } = room;
          tighten(room);
          const original = htmlAt(alice.state.doc);
          const manager = zeroCaptureTimeout(alice);
          alice.dispatch(alice.state.tr.insertText("F", endOfText(alice.state.doc, "Other")));
          separateUndoStep(alice);
          sync();
          select(alice, original.pos);
          const strong = alice.state.schema.marks.strong!.create();
          alice.dispatch(alice.state.tr.setStoredMarks([strong]));
          theReaderComposes(alice);
          if (ending === "empty-commit") {
            laterInput(() => compositionWords(alice, "Words"));
            laterInput(() => compositionWords(alice, ""));
          }
          sync();
          bob.dispatch(bob.state.tr.insertText("Peer", endOfText(bob.state.doc, "Later")));
          sync();
          await finishComposition(aliceHandle);
          expect(manager.captureTimeout).toBe(0);
          sync();
          const settled = (other: string) => {
            assertComposedItem(room, engine, original, { spread: false });
            expect(itemText(alice, 1)).toBe(other);
            expect(itemText(alice, 2)).toBe("LaterPeer");
          };
          settled("OtherF");
          expect(alice.state.selection.from).toBe(htmlAt(alice.state.doc).pos);
          expect(alice.state.storedMarks?.map((mark) => mark.toJSON())).toEqual([strong.toJSON()]);
          if (mode.undo === "local") {
            // Main's whole-document redraw of the peer edit leaves the older local events
            // unreachable; what the cancellation left is a no-op at most.
            for (const redo of [false, true, false, false, true]) {
              historyKey(alice, redo);
              sync();
              settled("OtherF");
            }
            return;
          }
          for (const [redo, other] of [
            [false, "Other"],
            [false, "Other"],
            [true, "OtherF"],
            [true, "OtherF"],
          ] as const) {
            historyKey(alice, redo);
            sync();
            settled(other);
          }
        },
        { ...mode, proofMarks: false }
      );
    });
  }

  for (const later of ["emphasis", "no marks", "plain selection"] as const) {
    test(`a later local caret and stored-mark choice outside an emptied preparation survive settling now (${mode.undo}, ${later})`, async () => {
      await withTwoEditors(
        COMPOSITION_SEED,
        async (room) => {
          const { alice, aliceHandle } = room;
          tighten(room);
          const before = alice.state.doc;
          const original = htmlAt(before);
          const { emphasis, strong } = alice.state.schema.marks;
          select(alice, original.pos);
          alice.dispatch(alice.state.tr.setStoredMarks([strong!.create()]));
          theReaderComposes(alice);
          laterInput(() => compositionWords(alice, "Words"));
          laterInput(() => compositionWords(alice, ""));
          expect(alice.state.storedMarks?.map((mark) => mark.type.name)).toEqual(["strong"]);

          const chosen = later === "emphasis" ? [emphasis!.create()] : null;
          const choice = alice.state.tr.setSelection(
            TextSelection.create(alice.state.doc, endOfText(alice.state.doc, "Other"))
          );
          if (later !== "plain selection") choice.setStoredMarks(chosen);
          alice.dispatch(choice);
          const otherBlock = alice.state.selection.$from.parent.attrs.blockId;
          readingTheDom(() => aliceHandle.settleCompositionNow());

          expect(aliceHandle.whenCompositionEnds()).toBeUndefined();
          expect(aliceHandle.whenEmptyPreparationEnds()).toBeUndefined();
          expect(alice.state.doc.firstChild!.firstChild!.toJSON()).toEqual(
            before.firstChild!.firstChild!.toJSON()
          );
          expect(alice.state.storedMarks?.map((mark) => mark.toJSON()) ?? null).toEqual(
            chosen?.map((mark) => mark.toJSON()) ?? null
          );
          const { selection } = alice.state;
          expect(selection.empty).toBe(true);
          expect(selection.from).toBe(endOfText(alice.state.doc, "Other"));
          expect(selection.$from.parent.attrs.blockId).toBe(otherBlock);
          expect(selection.$from.parentOffset).toBe("Other".length);
        },
        { ...mode, proofMarks: false }
      );
    });
  }
}

const EARLIER_SPREAD_TIMINGS = [
  "cancel",
  "empty-commit",
  "cancel-peer",
  "empty-peer-cancel",
  "words-peer-empty",
  "empty-peer-words",
] as const;

for (const mode of [SHARED_UNDO, LOCAL_UNDO]) {
  for (const [shape, html, sublist] of [COMPOSITION_SHAPES[0], COMPOSITION_SHAPES[2]]) {
    for (const timing of EARLIER_SPREAD_TIMINGS) {
      test(`cancel preserves Undo/Redo of an earlier spread change on the same item (${mode.undo}, ${shape}, ${timing})`, async () => {
        const engine = await createHeadlessProof();
        await withTwoEditors(
          compositionSeed(html, sublist),
          async (room) => {
            const { alice, bob, aliceHandle, sync } = room;
            const peer = timing.includes("peer");
            const original = htmlAt(alice.state.doc);
            alice.dispatch(
              alice.state.tr.setNodeAttribute(1, "spread", true).setMeta("addToHistory", false)
            );
            sync();
            alice.dispatch(alice.state.tr.insertText("F", endOfText(alice.state.doc, "Other")));
            separateUndoStep(alice);
            alice.dispatch(alice.state.tr.setNodeAttribute(1, "spread", false));
            separateUndoStep(alice);
            sync();
            const earlier = writersOf(room, engine).map((markdown) => itemBlocks(markdown)[0]!);
            const check = (words: string | undefined, spread: boolean, other = "OtherF") => {
              assertComposedItem(room, engine, original, {
                words,
                spread,
                sublist,
                earlier: spread || words !== undefined ? undefined : earlier,
              });
              expect(itemText(alice, 1)).toBe(other);
              expect(itemText(alice, 2)).toBe(peer ? "LaterPeer" : "Later");
            };
            const peerEdit = () => {
              sync();
              bob.dispatch(bob.state.tr.insertText("Peer", endOfText(bob.state.doc, "Later")));
              sync();
            };
            select(alice, original.pos);
            theReaderComposes(alice);
            expect(alice.state.doc.firstChild!.firstChild!.attrs.spread).toBe(true);
            if (timing === "cancel-peer") peerEdit();
            if (
              timing === "empty-commit" ||
              timing === "empty-peer-cancel" ||
              timing === "empty-peer-words"
            ) {
              compositionWords(alice, "Words");
              compositionWords(alice, "");
            }
            if (timing === "empty-peer-cancel" || timing === "empty-peer-words") peerEdit();
            if (timing === "words-peer-empty") {
              compositionWords(alice, "Words");
              peerEdit();
              select(alice, 3 + "Words".length);
              compositionWords(alice, "");
            }
            const committed = timing === "empty-peer-words";
            if (committed) {
              select(alice, 3);
              compositionWords(alice, "New");
            }
            await finishComposition(aliceHandle);
            sync();
            if (committed) {
              check("New", true);
              historyKey(alice);
              sync();
              check(undefined, false);
              historyKey(alice, true);
              sync();
              check("New", true);
              historyKey(alice);
              sync();
            }
            check(undefined, false);
            if (mode.undo === "local" && peer) {
              // Main's whole-document redraw of the peer edit leaves E and F unreachable in local
              // history.
              for (const redo of committed ? [false, false] : [false, true, false, false, true]) {
                historyKey(alice, redo);
                sync();
                const item = alice.state.doc.firstChild!.firstChild!;
                if (timing === "words-peer-empty" && item.firstChild!.textContent === "Words") {
                  check("Words", true);
                } else {
                  check(undefined, false);
                }
              }
              return;
            }
            for (let action = 0; action < 3; action++) {
              historyKey(alice);
              sync();
              if (alice.state.doc.firstChild!.firstChild!.attrs.spread === true) break;
              // Main's native cancelled or no-op local entry.
              check(undefined, false);
            }
            check(undefined, true);
            historyKey(alice, true);
            sync();
            check(undefined, false);
            historyKey(alice);
            sync();
            check(undefined, true);
            historyKey(alice);
            sync();
            check(undefined, true, "Other");
            historyKey(alice, true);
            sync();
            check(undefined, true);
          },
          { ...mode, proofMarks: false }
        );
      });
    }
  }

  test(`cancel keeps spacing required by newly dependent following content (${mode.undo}, kind 6 with sublist)`, async () => {
    const engine = await createHeadlessProof();
    await withTwoEditors(
      compositionSeed(KIND6_HTML, true),
      async (room) => {
        const { alice, bob, aliceHandle, sync } = room;
        const original = htmlAt(alice.state.doc);
        alice.dispatch(
          alice.state.tr.setNodeAttribute(1, "spread", true).setMeta("addToHistory", false)
        );
        sync();
        const reconfigure = () =>
          alice.updateState(
            alice.state.reconfigure({ plugins: [...alice.state.plugins, new Plugin({})] })
          );
        if (mode.undo === "shared") reconfigure();
        alice.dispatch(alice.state.tr.insertText("F", endOfText(alice.state.doc, "Other")));
        separateUndoStep(alice);
        alice.dispatch(alice.state.tr.setNodeAttribute(1, "spread", false));
        separateUndoStep(alice);
        const manager = yUndoPluginKey.getState(alice.state)!.undoManager;
        const e = manager.undoStack.at(-1);
        if (mode.undo === "shared") reconfigure();
        alice.dispatch(alice.state.tr.setNodeAttribute(1, "spread", true));
        separateUndoStep(alice);
        historyKey(alice);
        expect(alice.state.doc.firstChild!.firstChild!.attrs.spread).toBe(false);
        sync();
        select(alice, htmlAt(alice.state.doc).pos);
        theReaderComposes(alice);
        expect(alice.state.doc.firstChild!.firstChild!.attrs.spread).toBe(true);
        sync();
        const peerHtml = htmlAt(bob.state.doc);
        bob.dispatch(
          bob.state.tr.insert(
            peerHtml.paragraphPos + peerHtml.paragraph.nodeSize,
            bob.state.schema.nodes.paragraph!.create(null, bob.state.schema.text("Peer"))
          )
        );
        sync();
        await finishComposition(aliceHandle);
        sync();
        const assertBoundary = () => {
          const item = alice.state.doc.firstChild!.firstChild!;
          expect(item.attrs.spread).toBe(true);
          expect(item.childCount).toBe(3);
          expect(item.firstChild!.toJSON()).toEqual(original.paragraph.toJSON());
          expect(item.child(1).textContent).toBe("Peer");
          expect(item.lastChild!.textContent).toBe("Child");
          expect(bob.state.doc.toJSON()).toEqual(alice.state.doc.toJSON());
          for (const markdown of writersOf(room, engine)) {
            expect(itemBlocks(markdown)[0]).toMatchObject([
              { type: "html", value: KIND6_HTML },
              { type: "paragraph", children: [{ type: "text", value: "Peer" }] },
              {
                type: "list",
                children: [
                  {
                    type: "listItem",
                    children: [{ type: "paragraph", children: [{ type: "text", value: "Child" }] }],
                  },
                ],
              },
            ]);
          }
        };
        assertBoundary();
        expect(itemText(alice, 1)).toBe("OtherF");
        if (mode.undo === "local") {
          for (const redo of [false, true, false, false, true, false]) {
            historyKey(alice, redo);
            sync();
            assertBoundary();
            expect(itemText(alice, 1)).toBe("OtherF");
          }
          return;
        }
        let reachedE = false;
        let reachedF = false;
        for (let action = 0; action < 3 && !reachedF; action++) {
          const atE = manager.undoStack.at(-1) === e;
          historyKey(alice);
          sync();
          assertBoundary();
          if (atE) {
            expect(itemText(alice, 1)).toBe("OtherF");
            reachedE = true;
            historyKey(alice, true);
            sync();
            assertBoundary();
            historyKey(alice);
            sync();
            assertBoundary();
          } else if (itemText(alice, 1) === "Other") {
            expect(reachedE).toBe(true);
            reachedF = true;
          }
        }
        expect(reachedF).toBe(true);
        historyKey(alice, true);
        sync();
        assertBoundary();
        expect(itemText(alice, 1)).toBe("OtherF");
        historyKey(alice);
        sync();
        assertBoundary();
        expect(itemText(alice, 1)).toBe("Other");
      },
      { ...mode, proofMarks: false }
    );
  });
}

for (const intervening of [false, true]) {
  test(`cancel keeps spacing required by peer words through a narrow progressive update (local, G=${intervening})`, async () => {
    const engine = await createHeadlessProof();
    const ydoc = new Y.Doc();
    const peer = new Y.Doc();
    prosemirrorToYXmlFragment(
      engine.parseMarkdown(`${COMPOSITION_SEED}\n\n${paragraphs(16)}`),
      ydoc.getXmlFragment("prosemirror")
    );
    const relay = () => {
      Y.applyUpdate(peer, Y.encodeStateAsUpdate(ydoc));
      Y.applyUpdate(ydoc, Y.encodeStateAsUpdate(peer));
    };
    try {
      await withDomWindow(async () => {
        const root = document.body.appendChild(document.createElement("div"));
        const held = Promise.withResolvers<"held">();
        const released = Promise.withResolvers<void>();
        const construction = await constructProofEditor(root, {
          betweenBatches: (batchesDone) => {
            if (batchesDone !== 1) return endOfTask();
            held.resolve("held");
            return released.promise;
          },
          heatMapMode: "hidden",
          onMarkClick: () => {},
          onMarkHover: () => {},
          proofMarks: false,
          undo: "local",
          user: { color: "#0369a1", name: "alice" },
          ydoc,
        });
        const { view } = construction;
        const building = construction.bind();
        try {
          expect(await Promise.race([held.promise, building.then(() => "ended" as const)])).toBe(
            "held"
          );
          expect(view.state.doc.childCount).toBeLessThan(ydoc.getXmlFragment("prosemirror").length);
          const original = htmlAt(view.state.doc);
          view.dispatch(
            view.state.tr.setNodeAttribute(1, "spread", true).setMeta("addToHistory", false)
          );
          view.dispatch(view.state.tr.insertText("F", endOfText(view.state.doc, "Other")));
          separateUndoStep(view);
          view.dispatch(view.state.tr.setNodeAttribute(1, "spread", false));
          separateUndoStep(view);
          if (intervening) {
            view.dispatch(view.state.tr.insertText("G", endOfText(view.state.doc, "Later")));
            separateUndoStep(view);
          }
          view.dispatch(view.state.tr.setNodeAttribute(1, "spread", true));
          separateUndoStep(view);
          historyKey(view);
          expect(view.state.doc.firstChild!.firstChild!.attrs.spread).toBe(false);
          select(view, htmlAt(view.state.doc).pos);
          theReaderComposes(view);
          expect(view.state.doc.firstChild!.firstChild!.attrs.spread).toBe(true);
          relay();
          const peerList = peer.getXmlFragment("prosemirror").get(0) as Y.XmlElement;
          const peerItem = peerList.get(0) as Y.XmlElement;
          peer.transact(() => {
            const words = new Y.XmlElement("paragraph");
            peerItem.insert(1, [words]);
            words.setAttribute(BLOCK_ID_ATTR, "peer-words");
            const text = new Y.XmlText();
            words.insert(0, [text]);
            text.insert(0, "Peer");
          });
          relay();
          const arrived = view.state.doc.firstChild!.firstChild!;
          expect(arrived.childCount).toBe(3);
          expect(arrived.child(1).textContent).toBe("Peer");
          await endComposition(view);
          relay();
          const list = () => view.state.doc.firstChild!;
          const assertBoundary = () => {
            const item = list().firstChild!;
            expect(item.attrs.spread).toBe(true);
            expect(item.childCount).toBe(2);
            expect(item.firstChild!.textContent).toBe("Peer");
            expect(item.lastChild!.toJSON()).toEqual(original.paragraph.toJSON());
            const stored = yXmlFragmentToProseMirrorRootNode(
              peer.getXmlFragment("prosemirror"),
              view.state.schema
            );
            for (const doc of [view.state.doc, stored]) {
              expect(itemBlocks(engine.serializeMarkdown(doc))[0]).toMatchObject([
                { type: "paragraph", children: [{ type: "text", value: "Peer" }] },
                { type: "html", value: COMPOSITION_HTML },
              ]);
            }
          };
          assertBoundary();
          expect(list().child(1).textContent).toBe("OtherF");
          released.resolve();
          const handle = await building;
          historyKey(view);
          relay();
          assertBoundary();
          expect(list().child(1).textContent).toBe("OtherF");
          expect(list().child(2).textContent).toBe(intervening ? "LaterG" : "Later");
          // A new edit drops the cancelled composition's Redo, but E still needs its boundary
          // witness when it is replayed later.
          view.dispatch(
            view.state.tr.insertText(
              "X",
              endOfText(view.state.doc, intervening ? "LaterG" : "Later")
            )
          );
          relay();
          expect(list().child(2).textContent).toBe(intervening ? "LaterGX" : "LaterX");
          historyKey(view);
          relay();
          assertBoundary();
          expect(list().child(2).textContent).toBe(intervening ? "LaterG" : "Later");
          let reachedG = !intervening;
          let reachedF = false;
          for (let action = 0; action < 5 && !reachedF; action++) {
            const other = list().child(1).textContent;
            const later = list().child(2).textContent;
            historyKey(view);
            relay();
            assertBoundary();
            const nowOther = list().child(1).textContent;
            const nowLater = list().child(2).textContent;
            if (nowLater !== later) {
              expect(reachedG).toBe(false);
              expect(nowLater).toBe("Later");
              expect(nowOther).toBe(other);
              reachedG = true;
            } else if (nowOther !== other) {
              expect(reachedG).toBe(true);
              expect(nowOther).toBe("Other");
              reachedF = true;
            }
          }
          expect(reachedF).toBe(true);
          historyKey(view, true);
          relay();
          assertBoundary();
          expect(list().child(1).textContent).toBe("OtherF");
          historyKey(view, true);
          relay();
          assertBoundary();
          expect(list().child(1).textContent).toBe("OtherF");
          expect(list().child(2).textContent).toBe("Later");
          historyKey(view);
          relay();
          assertBoundary();
          historyKey(view);
          relay();
          assertBoundary();
          expect(list().child(1).textContent).toBe("Other");
          expect(list().child(2).textContent).toBe("Later");
          expect(itemBlocks(handle.getMarkdown())[0]).toMatchObject([
            { type: "paragraph", children: [{ type: "text", value: "Peer" }] },
            { type: "html", value: COMPOSITION_HTML },
          ]);
        } finally {
          await construction.destroy();
          released.resolve();
          await building;
        }
      });
    } finally {
      peer.destroy();
      ydoc.destroy();
    }
  });
}

for (const mode of [SHARED_UNDO, LOCAL_UNDO]) {
  test(`composition dependency control: a peer's equal spread revision stands after cancel (${mode.undo})`, async () => {
    const engine = await createHeadlessProof();
    await withTwoEditors(
      COMPOSITION_SEED,
      async (room) => {
        const { alice, bobDoc, aliceHandle, sync } = room;
        const original = htmlAt(alice.state.doc);
        alice.dispatch(
          alice.state.tr.setNodeAttribute(1, "spread", true).setMeta("addToHistory", false)
        );
        sync();
        alice.dispatch(alice.state.tr.insertText("F", endOfText(alice.state.doc, "Other")));
        separateUndoStep(alice);
        alice.dispatch(alice.state.tr.setNodeAttribute(1, "spread", false));
        separateUndoStep(alice);
        sync();
        select(alice, original.pos);
        theReaderComposes(alice);
        expect(alice.state.doc.firstChild!.firstChild!.attrs.spread).toBe(true);
        sync();
        // y-prosemirror writes no attribute whose value is unchanged, so the peer's equal
        // revision is written to its replica's Yjs type directly.
        const peerList = bobDoc.getXmlFragment("prosemirror").get(0) as Y.XmlElement;
        const peerItem = peerList.get(0) as Y.XmlElement<Record<string, string | boolean>>;
        bobDoc.transact(() => peerItem.setAttribute("spread", true));
        sync();
        await finishComposition(aliceHandle);
        sync();
        const check = (other: string) => {
          assertComposedItem(room, engine, original, { spread: true });
          expect(itemText(alice, 1)).toBe(other);
        };
        check("OtherF");
        if (mode.undo === "local") {
          for (const redo of [false, true, false]) {
            historyKey(alice, redo);
            sync();
            check("OtherF");
          }
          return;
        }
        // E conflicts with the peer's newer revision, so Yjs passes over it to F, as it does
        // without the composition.
        historyKey(alice);
        sync();
        check("Other");
        historyKey(alice, true);
        sync();
        check("OtherF");
      },
      { ...mode, proofMarks: false }
    );
  });

  test(`composition dependency control: a later explicit spread change keeps its own Undo/Redo (${mode.undo})`, async () => {
    const engine = await createHeadlessProof();
    await withTwoEditors(
      COMPOSITION_SEED,
      async (room) => {
        const { alice, bob, aliceHandle, sync } = room;
        tighten(room);
        const original = htmlAt(alice.state.doc);
        select(alice, original.pos);
        theReaderComposes(alice);
        compositionWords(alice, "Words");
        await finishComposition(aliceHandle);
        sync();
        assertComposedItem(room, engine, original, { words: "Words", spread: true });
        alice.dispatch(alice.state.tr.setNodeAttribute(1, "spread", false));
        separateUndoStep(alice);
        sync();
        const explicit = () => {
          const item = alice.state.doc.firstChild!.firstChild!;
          expect(item.attrs.spread).toBe(false);
          expect(item.childCount).toBe(2);
          expect(item.firstChild!.textContent).toBe("Words");
          expect(item.lastChild!.toJSON()).toEqual(original.paragraph.toJSON());
          expect(bob.state.doc.toJSON()).toEqual(alice.state.doc.toJSON());
        };
        explicit();
        historyKey(alice);
        sync();
        assertComposedItem(room, engine, original, { words: "Words", spread: true });
        historyKey(alice, true);
        sync();
        explicit();
      },
      { ...mode, proofMarks: false }
    );
  });

  test(`composition dependency control: an earlier content-changing spread event replays alone (${mode.undo})`, async () => {
    const engine = await createHeadlessProof();
    await withTwoEditors(
      COMPOSITION_SEED,
      async (room) => {
        const { alice, aliceHandle, sync } = room;
        const original = htmlAt(alice.state.doc);
        alice.dispatch(
          alice.state.tr.setNodeAttribute(1, "spread", true).setMeta("addToHistory", false)
        );
        sync();
        alice.dispatch(alice.state.tr.insertText("F", endOfText(alice.state.doc, "Other")));
        separateUndoStep(alice);
        alice.dispatch(
          alice.state.tr
            .setNodeAttribute(1, "spread", false)
            .insertText("C", endOfText(alice.state.doc, "OtherF"))
        );
        separateUndoStep(alice);
        sync();
        select(alice, original.pos);
        theReaderComposes(alice);
        expect(alice.state.doc.firstChild!.firstChild!.attrs.spread).toBe(true);
        await finishComposition(aliceHandle);
        sync();
        const check = (spread: boolean, other: string) => {
          assertComposedItem(room, engine, original, { spread });
          expect(itemText(alice, 1)).toBe(other);
        };
        check(false, "OtherFC");
        for (let action = 0; action < 3; action++) {
          historyKey(alice);
          sync();
          if (alice.state.doc.firstChild!.firstChild!.attrs.spread === true) break;
          // Main's native cancelled or no-op local entry.
          check(false, "OtherFC");
        }
        check(true, "OtherF");
        historyKey(alice, true);
        sync();
        check(false, "OtherFC");
      },
      { ...mode, proofMarks: false }
    );
  });

  test(`composition dependency control: a deliberate join and an HTML deletion stay as made (${mode.undo})`, async () => {
    const engine = await createHeadlessProof();
    await withTwoEditors(
      COMPOSITION_SEED,
      async (room) => {
        const { alice, bob, aliceHandle, sync } = room;
        tighten(room);
        const original = htmlAt(alice.state.doc);
        select(alice, original.pos);
        theReaderComposes(alice);
        compositionWords(alice, "Words");
        await finishComposition(aliceHandle);
        sync();
        const committed = alice.state.doc;
        const composed = () => {
          expect(alice.state.doc.toJSON()).toEqual(committed.toJSON());
          assertComposedItem(room, engine, original, { words: "Words", spread: true });
        };
        select(alice, htmlAt(alice.state.doc).pos);
        expect(joinBackward(alice.state, alice.dispatch)).toBe(true);
        separateUndoStep(alice);
        sync();
        const joined = () => {
          const item = alice.state.doc.firstChild!.firstChild!;
          expect(item.attrs.spread).toBe(true);
          expect(item.childCount).toBe(1);
          expect(item.firstChild!.textContent).toBe("Words");
          expect(item.firstChild!.lastChild!.toJSON()).toEqual(original.node.toJSON());
          expect(bob.state.doc.toJSON()).toEqual(alice.state.doc.toJSON());
        };
        joined();
        historyKey(alice);
        sync();
        composed();
        historyKey(alice, true);
        sync();
        joined();
        historyKey(alice);
        sync();
        composed();
        const atom = htmlAt(alice.state.doc);
        alice.dispatch(
          alice.state.tr
            .setSelection(NodeSelection.create(alice.state.doc, atom.pos))
            .deleteSelection()
        );
        separateUndoStep(alice);
        sync();
        const deleted = () => {
          expect(() => htmlAt(alice.state.doc)).toThrow("The HTML atom was deleted");
          expect(alice.state.doc.firstChild!.firstChild!.firstChild!.textContent).toBe("Words");
          expect(bob.state.doc.toJSON()).toEqual(alice.state.doc.toJSON());
        };
        deleted();
        historyKey(alice);
        sync();
        composed();
        historyKey(alice, true);
        sync();
        deleted();
      },
      { ...mode, proofMarks: false }
    );
  });

  for (const [kind, seed, prefix] of [
    ["known inline", "- Words <!--\n  line\n  -->\n\n- Other\n- Later", "Words "],
    ["excluded single-line", "- <div>x</div>\n\n- Other\n- Later", ""],
  ] as const) {
    test(`composition dependency control: ${kind} HTML gets no preparation or spacing (${mode.undo})`, async () => {
      await withTwoEditors(
        seed,
        async ({ alice, bob, aliceHandle, sync }) => {
          if (prefix) {
            alice.dispatch(alice.state.tr.delete(3, 3 + prefix.length));
            separateUndoStep(alice);
          }
          sync();
          const before = alice.state.doc;
          const atom = htmlAt(before);
          expect(atom.paragraph.childCount).toBe(1);
          select(alice, atom.pos);
          theReaderComposes(alice);
          expect(alice.state.doc.toJSON()).toEqual(before.toJSON());
          expect(aliceHandle.whenCompositionEnds()).toBeDefined();
          expect(aliceHandle.whenEmptyPreparationEnds()).toBeUndefined();
          compositionBeforeAtom(alice, "New");
          expect(alice.state.doc.firstChild!.firstChild!.firstChild!.textContent).toBe("New");
          await finishComposition(aliceHandle);
          sync();
          const item = alice.state.doc.firstChild!.firstChild!;
          expect(item.attrs).toEqual(before.firstChild!.firstChild!.attrs);
          expect(item.childCount).toBe(1);
          expect(item.firstChild!.textContent).toBe("New");
          expect(item.firstChild!.lastChild!.toJSON()).toEqual(atom.node.toJSON());
          expect(bob.state.doc.toJSON()).toEqual(alice.state.doc.toJSON());
          historyKey(alice);
          sync();
          expect(alice.state.doc.toJSON()).toEqual(before.toJSON());
        },
        { ...mode, proofMarks: false }
      );
    });
  }

  test(`composition lifecycle: controlled empty events before text add no paragraph, spacing or Undo (${mode.undo})`, async () => {
    const engine = await createHeadlessProof();
    await withTwoEditors(
      COMPOSITION_SEED,
      async (room) => {
        const { alice, aliceHandle, sync } = room;
        tighten(room);
        const original = htmlAt(alice.state.doc);
        alice.dispatch(alice.state.tr.insertText("F", endOfText(alice.state.doc, "Other")));
        separateUndoStep(alice);
        sync();
        const before = alice.state.doc;
        select(alice, original.pos);
        alice.focus();
        alice.dom.dispatchEvent(new window.CompositionEvent("compositionstart", { bubbles: true }));
        expect(aliceHandle.whenCompositionEnds()).toBeDefined();
        alice.dom.dispatchEvent(
          new window.InputEvent("beforeinput", {
            bubbles: true,
            cancelable: true,
            inputType: "insertCompositionText",
            data: "",
            isComposing: true,
          })
        );
        expect(alice.state.doc).toBe(before);
        expect(aliceHandle.whenEmptyPreparationEnds()).toBeUndefined();
        await finishComposition(aliceHandle);
        sync();
        expect(alice.state.doc.toJSON()).toEqual(before.toJSON());
        historyKey(alice);
        sync();
        assertComposedItem(room, engine, original, { spread: false });
        expect(itemText(alice, 1)).toBe("Other");
      },
      { ...mode, proofMarks: false }
    );
  });

  test(`composition lifecycle: settling now reads composing DOM text before cleanup (${mode.undo})`, async () => {
    const engine = await createHeadlessProof();
    await withTwoEditors(
      COMPOSITION_SEED,
      async (room) => {
        const { alice, aliceHandle, sync } = room;
        tighten(room);
        const original = htmlAt(alice.state.doc);
        alice.dispatch(alice.state.tr.insertText("F", endOfText(alice.state.doc, "Other")));
        separateUndoStep(alice);
        sync();
        select(alice, original.pos);
        theReaderComposes(alice);
        const paragraph = alice.nodeDOM(alice.state.selection.$from.before()) as HTMLElement;
        // happy-dom fires selectionchange synchronously, which flushes the DOM observer. Leave
        // the selection alone here so settlement, not that event, reads the pending text.
        paragraph.replaceChildren(paragraph.ownerDocument.createTextNode("Words"));
        expect(paragraph.textContent).toBe("Words");
        expect(alice.state.doc.firstChild!.firstChild!.firstChild!.content.size).toBe(0);
        readingTheDom(() => aliceHandle.settleCompositionNow());
        expect(aliceHandle.whenCompositionEnds()).toBeUndefined();
        expect(aliceHandle.whenEmptyPreparationEnds()).toBeUndefined();
        expect(alice.composing).toBe(false);
        sync();
        assertComposedItem(room, engine, original, { words: "Words", spread: true });
        const settled = alice.state.doc;
        alice.dom.dispatchEvent(new window.CompositionEvent("compositionend", { bubbles: true }));
        await endOfTask();
        sync();
        expect(alice.state.doc.toJSON()).toEqual(settled.toJSON());
        expect(aliceHandle.whenCompositionEnds()).toBeUndefined();
        historyKey(alice);
        sync();
        assertComposedItem(room, engine, original, { spread: false });
        expect(itemText(alice, 1)).toBe("OtherF");
      },
      { ...mode, proofMarks: false }
    );
  });

  test(`composition lifecycle: stale handles and a late compositionend change nothing (${mode.undo})`, async () => {
    const engine = await createHeadlessProof();
    await withTwoEditors(
      COMPOSITION_SEED,
      async (room) => {
        const { alice, aliceHandle, sync } = room;
        tighten(room);
        const original = htmlAt(alice.state.doc);
        select(alice, original.pos);
        theReaderComposes(alice);
        const first = aliceHandle.whenCompositionEnds();
        compositionWords(alice, "Words");
        await finishComposition(aliceHandle);
        await first;
        sync();
        const committed = alice.state.doc;
        alice.dom.dispatchEvent(new window.CompositionEvent("compositionend", { bubbles: true }));
        await endOfTask();
        expect(alice.state.doc.toJSON()).toEqual(committed.toJSON());
        expect(aliceHandle.whenCompositionEnds()).toBeUndefined();
        theReaderComposes(alice);
        const second = aliceHandle.whenCompositionEnds();
        expect(second).toBeDefined();
        expect(second).not.toBe(first);
        expect(aliceHandle.whenEmptyPreparationEnds()).toBeUndefined();
        aliceHandle.settleCompositionNow();
        expect(aliceHandle.whenCompositionEnds()).toBeUndefined();
        await second;
        sync();
        expect(alice.state.doc.toJSON()).toEqual(committed.toJSON());
        assertComposedItem(room, engine, original, { words: "Words", spread: true });
        await aliceHandle.destroy();
        expect(aliceHandle.whenCompositionEnds()).toBeUndefined();
        expect(aliceHandle.whenEmptyPreparationEnds()).toBeUndefined();
        aliceHandle.settleCompositionNow();
      },
      { ...mode, proofMarks: false }
    );
  });

  test(`composition lifecycle: a non-first HTML child keeps its item's existing spacing (${mode.undo})`, async () => {
    await withTwoEditors(
      "- Zed\n\n  <custom>\n  block\n  </custom>\n- Other\n- Later",
      async ({ alice, bob, aliceHandle, sync }) => {
        alice.dispatch(alice.state.tr.insertText("F", endOfText(alice.state.doc, "Other")));
        separateUndoStep(alice);
        sync();
        const before = alice.state.doc;
        const original = htmlAt(before);
        expect(original.paragraphPos).toBeGreaterThan(2);
        select(alice, original.pos);
        theReaderComposes(alice);
        const prepared = alice.state.doc.firstChild!.firstChild!;
        expect(prepared.childCount).toBe(3);
        expect(prepared.child(1).content.size).toBe(0);
        expect(prepared.attrs).toEqual(before.firstChild!.firstChild!.attrs);
        await finishComposition(aliceHandle);
        sync();
        expect(alice.state.doc.toJSON()).toEqual(before.toJSON());
        expect(bob.state.doc.toJSON()).toEqual(alice.state.doc.toJSON());
        for (let action = 0; action < 2 && itemText(alice, 1) === "OtherF"; action++) {
          historyKey(alice);
          sync();
          const item = alice.state.doc.firstChild!.firstChild!;
          expect(item.toJSON()).toEqual(before.firstChild!.firstChild!.toJSON());
        }
        expect(itemText(alice, 1)).toBe("Other");
      },
      { ...mode, proofMarks: false }
    );
  });

  test(`composition guard: peer text in the empty preparation stays with its spacing (${mode.undo})`, async () => {
    const engine = await createHeadlessProof();
    await withTwoEditors(
      COMPOSITION_SEED,
      async (room) => {
        const { alice, bob, aliceHandle, sync } = room;
        tighten(room);
        const original = htmlAt(alice.state.doc);
        alice.dispatch(alice.state.tr.insertText("F", endOfText(alice.state.doc, "Other")));
        separateUndoStep(alice);
        sync();
        select(alice, original.pos);
        theReaderComposes(alice);
        sync();
        expect(bob.state.doc.firstChild!.firstChild!.firstChild!.content.size).toBe(0);
        bob.dispatch(bob.state.tr.insertText("Peer", 3));
        sync();
        expect(alice.state.doc.firstChild!.firstChild!.firstChild!.textContent).toBe("Peer");
        expect(aliceHandle.whenEmptyPreparationEnds()).toBeUndefined();
        await finishComposition(aliceHandle);
        sync();
        const kept = () => {
          assertComposedItem(room, engine, original, { words: "Peer", spread: true });
          expect(itemText(alice, 1)).toBe("OtherF");
        };
        kept();
        historyKey(alice);
        sync();
        kept();
        historyKey(alice, true);
        sync();
        kept();
      },
      { ...mode, proofMarks: false }
    );
  });

  for (const change of ["changed", "deleted"] as const) {
    test(`composition guard: a peer-${change} HTML block authorizes no cleanup write (${mode.undo})`, async () => {
      await withTwoEditors(
        COMPOSITION_SEED,
        async (room) => {
          const { alice, bob, aliceHandle, server, sync } = room;
          tighten(room);
          const original = htmlAt(alice.state.doc);
          select(alice, original.pos);
          theReaderComposes(alice);
          expect(aliceHandle.whenEmptyPreparationEnds()).toBeDefined();
          sync();
          const peerHtml = htmlAt(bob.state.doc);
          bob.dispatch(
            change === "changed"
              ? bob.state.tr.setNodeAttribute(peerHtml.pos, "value", "<custom>\nchanged\n</custom>")
              : bob.state.tr.delete(
                  peerHtml.paragraphPos,
                  peerHtml.paragraphPos + peerHtml.paragraph.nodeSize
                )
          );
          sync();
          const arrived = alice.state.doc;
          const item = arrived.firstChild!.firstChild!;
          expect(item.attrs.spread).toBe(true);
          expect(item.firstChild!.content.size).toBe(0);
          expect(item.childCount).toBe(change === "changed" ? 2 : 1);
          if (change === "changed") {
            expect(item.lastChild!.firstChild!.attrs.value).toBe("<custom>\nchanged\n</custom>");
          }
          // The repair no longer owns an empty preparation before the block it was made for.
          expect(aliceHandle.whenEmptyPreparationEnds()).toBeUndefined();
          await finishComposition(aliceHandle);
          sync();
          expect(alice.state.doc.toJSON()).toEqual(arrived.toJSON());
          expect(bob.state.doc.toJSON()).toEqual(alice.state.doc.toJSON());
          expect(
            yXmlFragmentToProseMirrorRootNode(
              server.getXmlFragment("prosemirror"),
              alice.state.schema
            ).toJSON()
          ).toEqual(alice.state.doc.toJSON());
        },
        { ...mode, proofMarks: false }
      );
    });
  }

  test(`composition guard: a dependency the peer removes again keeps no spacing (${mode.undo})`, async () => {
    const engine = await createHeadlessProof();
    await withTwoEditors(
      COMPOSITION_SEED,
      async (room) => {
        const { alice, bob, aliceHandle, sync } = room;
        tighten(room);
        const original = htmlAt(alice.state.doc);
        alice.dispatch(alice.state.tr.insertText("F", endOfText(alice.state.doc, "Other")));
        separateUndoStep(alice);
        sync();
        select(alice, original.pos);
        theReaderComposes(alice);
        sync();
        bob.dispatch(
          bob.state.tr.insert(
            htmlAt(bob.state.doc).paragraphPos,
            bob.state.schema.nodes.paragraph!.create(null, bob.state.schema.text("Peer"))
          )
        );
        sync();
        expect(alice.state.doc.firstChild!.firstChild!.child(1).textContent).toBe("Peer");
        const words = bob.state.doc.firstChild!.firstChild!.child(1);
        const before = htmlAt(bob.state.doc).paragraphPos;
        bob.dispatch(bob.state.tr.delete(before - words.nodeSize, before));
        sync();
        expect(alice.state.doc.firstChild!.firstChild!.childCount).toBe(2);
        await finishComposition(aliceHandle);
        sync();
        assertComposedItem(room, engine, original, { spread: false });
        expect(itemText(alice, 1)).toBe("OtherF");
        historyKey(alice);
        sync();
        assertComposedItem(room, engine, original, { spread: false });
        // Main's whole-document redraw of the peer edits leaves F unreachable in local history.
        expect(itemText(alice, 1)).toBe(mode.undo === "shared" ? "Other" : "OtherF");
      },
      { ...mode, proofMarks: false }
    );
  });

  test(`composition guard: a kept separator with no earlier owner joins no other Undo event (${mode.undo})`, async () => {
    const engine = await createHeadlessProof();
    await withTwoEditors(
      compositionSeed(KIND6_HTML, true),
      async (room) => {
        const { alice, bob, aliceHandle, sync } = room;
        tighten(room);
        const original = htmlAt(alice.state.doc);
        alice.dispatch(alice.state.tr.insertText("F", endOfText(alice.state.doc, "Other")));
        separateUndoStep(alice);
        sync();
        select(alice, original.pos);
        theReaderComposes(alice);
        expect(alice.state.doc.firstChild!.firstChild!.attrs.spread).toBe(true);
        sync();
        const peerHtml = htmlAt(bob.state.doc);
        bob.dispatch(
          bob.state.tr.insert(
            peerHtml.paragraphPos + peerHtml.paragraph.nodeSize,
            bob.state.schema.nodes.paragraph!.create(null, bob.state.schema.text("Peer"))
          )
        );
        sync();
        await finishComposition(aliceHandle);
        sync();
        const kept = (other: string) => {
          const item = alice.state.doc.firstChild!.firstChild!;
          expect(item.attrs.spread).toBe(true);
          expect(item.childCount).toBe(3);
          expect(item.firstChild!.toJSON()).toEqual(original.paragraph.toJSON());
          expect(item.child(1).textContent).toBe("Peer");
          expect(item.lastChild!.textContent).toBe("Child");
          expect(bob.state.doc.toJSON()).toEqual(alice.state.doc.toJSON());
          for (const markdown of writersOf(room, engine)) {
            expect(itemBlocks(markdown)[0]).toMatchObject([
              { type: "html", value: KIND6_HTML },
              { type: "paragraph", children: [{ type: "text", value: "Peer" }] },
              { type: "list" },
            ]);
          }
          expect(itemText(alice, 1)).toBe(other);
        };
        kept("OtherF");
        historyKey(alice);
        sync();
        // Main's whole-document redraw of the peer edit leaves F unreachable in local history.
        kept(mode.undo === "shared" ? "Other" : "OtherF");
        historyKey(alice, true);
        sync();
        kept("OtherF");
      },
      { ...mode, proofMarks: false }
    );
  });

  test(`composition guard: an explicit Undo while composing undoes the held entry as one event (${mode.undo})`, async () => {
    const engine = await createHeadlessProof();
    await withTwoEditors(
      COMPOSITION_SEED,
      async (room) => {
        const { alice, aliceHandle, sync } = room;
        tighten(room);
        const original = htmlAt(alice.state.doc);
        zeroCaptureTimeout(alice);
        alice.dispatch(alice.state.tr.insertText("F", endOfText(alice.state.doc, "Other")));
        separateUndoStep(alice);
        sync();
        const before = alice.state.doc;
        select(alice, original.pos);
        theReaderComposes(alice);
        laterInput(() => compositionWords(alice, "Words"));
        expect(alice.composing).toBe(true);
        historyKey(alice);
        sync();
        expect(alice.state.doc.toJSON()).toEqual(before.toJSON());
        assertComposedItem(room, engine, original, { spread: false });
        expect(itemText(alice, 1)).toBe("OtherF");
        expect(aliceHandle.whenEmptyPreparationEnds()).toBeUndefined();
        await finishComposition(aliceHandle);
        sync();
        expect(alice.state.doc.toJSON()).toEqual(before.toJSON());
        historyKey(alice, true);
        sync();
        assertComposedItem(room, engine, original, { words: "Words", spread: true });
        expect(itemText(alice, 1)).toBe("OtherF");
      },
      { ...mode, proofMarks: false }
    );
  });

  test(`composition guard: unrelated local work while composing is its own Undo event (${mode.undo})`, async () => {
    const engine = await createHeadlessProof();
    await withTwoEditors(
      COMPOSITION_SEED,
      async (room) => {
        const { alice, aliceHandle, sync } = room;
        tighten(room);
        const original = htmlAt(alice.state.doc);
        alice.dispatch(alice.state.tr.insertText("F", endOfText(alice.state.doc, "Other")));
        separateUndoStep(alice);
        sync();
        select(alice, original.pos);
        theReaderComposes(alice);
        compositionWords(alice, "Words");
        alice.dispatch(alice.state.tr.insertText("X", endOfText(alice.state.doc, "Later")));
        await finishComposition(aliceHandle);
        sync();
        const check = (words: string | undefined, later: string) => {
          assertComposedItem(
            room,
            engine,
            original,
            words === undefined ? { spread: false } : { words, spread: true }
          );
          expect(itemText(alice, 1)).toBe("OtherF");
          expect(itemText(alice, 2)).toBe(later);
        };
        check("Words", "LaterX");
        for (const [redo, words, later] of [
          [false, "Words", "Later"],
          [false, undefined, "Later"],
          [true, "Words", "Later"],
          [true, "Words", "LaterX"],
        ] as const) {
          historyKey(alice, redo);
          sync();
          check(words, later);
        }
      },
      { ...mode, proofMarks: false }
    );
  });

  test(`composition lifecycle: destroying the editor settles an empty preparation first (${mode.undo})`, async () => {
    const engine = await createHeadlessProof();
    await withTwoEditors(
      COMPOSITION_SEED,
      async (room) => {
        const { alice, bob, aliceHandle, bobHandle, server, sync } = room;
        tighten(room);
        const original = htmlAt(alice.state.doc);
        select(alice, original.pos);
        theReaderComposes(alice);
        const ending = aliceHandle.whenCompositionEnds();
        const empty = aliceHandle.whenEmptyPreparationEnds();
        expect(ending).toBeDefined();
        expect(empty).toBeDefined();
        sync();
        expect(bob.state.doc.firstChild!.firstChild!.childCount).toBe(2);
        await aliceHandle.destroy();
        await Promise.all([ending, empty]);
        expect(aliceHandle.whenCompositionEnds()).toBeUndefined();
        expect(aliceHandle.whenEmptyPreparationEnds()).toBeUndefined();
        sync();
        const item = bob.state.doc.firstChild!.firstChild!;
        expect(item.attrs.spread).toBe(false);
        expect(item.childCount).toBe(1);
        expect(item.firstChild!.toJSON()).toEqual(original.paragraph.toJSON());
        const stored = yXmlFragmentToProseMirrorRootNode(
          server.getXmlFragment("prosemirror"),
          bob.state.schema
        );
        expect(stored.toJSON()).toEqual(bob.state.doc.toJSON());
        for (const markdown of [bobHandle.getMarkdown(), engine.serializeMarkdown(stored)]) {
          expect(itemBlocks(markdown)[0]).toMatchObject([
            { type: "html", value: COMPOSITION_HTML },
          ]);
        }
      },
      { ...mode, proofMarks: false }
    );
  });

  test(`composition lifecycle: the empty-preparation promise returns when the text empties again (${mode.undo})`, async () => {
    const engine = await createHeadlessProof();
    await withTwoEditors(
      COMPOSITION_SEED,
      async (room) => {
        const { alice, aliceHandle, sync } = room;
        tighten(room);
        const original = htmlAt(alice.state.doc);
        select(alice, original.pos);
        theReaderComposes(alice);
        const first = aliceHandle.whenEmptyPreparationEnds();
        expect(first).toBeDefined();
        compositionWords(alice, "Words");
        await first;
        expect(aliceHandle.whenEmptyPreparationEnds()).toBeUndefined();
        compositionWords(alice, "");
        expect(alice.state.doc.firstChild!.firstChild!.firstChild!.content.size).toBe(0);
        const again = aliceHandle.whenEmptyPreparationEnds();
        expect(again).toBeDefined();
        expect(again).not.toBe(first);
        let released = false;
        const watched = again!.then(() => {
          released = true;
        });
        await endOfTask();
        expect(released).toBe(false);
        compositionWords(alice, "New");
        await watched;
        expect(aliceHandle.whenEmptyPreparationEnds()).toBeUndefined();
        await finishComposition(aliceHandle);
        sync();
        assertComposedItem(room, engine, original, { words: "New", spread: true });
      },
      { ...mode, proofMarks: false }
    );
  });

  for (const initial of ["unset", "empty", "strong"] as const) {
    for (const ending of ["compositionend", "settle-now"] as const) {
      test(`composition lifecycle: an unused preparation restores raw stored formatting (${mode.undo}, ${initial}, ${ending})`, async () => {
        await withMarksEditor(
          COMPOSITION_SEED,
          async ({ handle, view }) => {
            const before = view.state.doc;
            const original = htmlAt(before);
            select(view, original.pos);
            const strong = view.state.schema.marks.strong!.create({ marker: "*" });
            view.dispatch(
              view.state.tr.setStoredMarks(
                initial === "unset" ? null : initial === "empty" ? [] : [strong]
              )
            );
            theReaderComposes(view);
            expect(handle.whenEmptyPreparationEnds()).toBeDefined();
            expect(view.state.selection.$from.parent.content.size).toBe(0);
            if (ending === "compositionend") await finishComposition(handle);
            else handle.settleCompositionNow();
            expect(handle.whenCompositionEnds()).toBeUndefined();
            expect(handle.whenEmptyPreparationEnds()).toBeUndefined();
            expect(view.state.doc.toJSON()).toEqual(before.toJSON());
            expect(view.state.selection.from).toBe(original.pos);
            expect(view.state.selection.$from.parentOffset).toBe(0);
            expect(
              view.state.storedMarks === null
                ? null
                : view.state.storedMarks.map((mark) => mark.toJSON())
            ).toEqual(
              initial === "unset"
                ? null
                : initial === "empty"
                  ? []
                  : [{ type: "strong", attrs: { marker: "*" } }]
            );
          },
          { undo: mode.undo, proofMarks: true }
        );
      });
    }
  }

  for (const context of ["ordinary", "prepared HTML"] as const) {
    for (const ending of ["compositionend", "settle-now"] as const) {
      test(`composition lifecycle: ${context} composition keeps authorship on following inserted text (${mode.undo}, ${ending})`, async () => {
        await withMarksEditor(
          context === "ordinary" ? "" : COMPOSITION_SEED,
          async ({ handle, view, ydoc }) => {
            const before = view.state.doc;
            const original = context === "prepared HTML" ? htmlAt(before) : undefined;
            if (original) select(view, original.pos);
            const strong = view.state.schema.marks.strong!.create({ marker: "*" });
            const marks = [
              { type: "strong", attrs: { marker: "*" } },
              { type: "proofAuthored", attrs: { by: "human:alice", id: null } },
            ];
            view.dispatch(view.state.tr.setStoredMarks([strong]));
            theReaderComposes(view);
            const pending = handle.whenCompositionEnds();
            expect(pending).toBeDefined();
            if (original) expect(handle.whenEmptyPreparationEnds()).toBeDefined();
            else expect(handle.whenEmptyPreparationEnds()).toBeUndefined();
            typeText(view, "Zed");
            expect(handle.whenEmptyPreparationEnds()).toBeUndefined();
            expect(
              (view.state.storedMarks ?? view.state.selection.$from.marks()).map((mark) =>
                mark.toJSON()
              )
            ).toEqual(marks);
            if (ending === "compositionend") await finishComposition(handle);
            else handle.settleCompositionNow();
            await pending;
            expect(handle.whenCompositionEnds()).toBeUndefined();
            expect(view.composing).toBe(false);
            expect(view.state.selection.$from.parentOffset).toBe(3);
            expect(
              (view.state.storedMarks ?? view.state.selection.$from.marks()).map((mark) =>
                mark.toJSON()
              )
            ).toEqual(marks);

            view.dispatch(view.state.tr.insertText("!"));
            const paragraph = original
              ? view.state.doc.firstChild!.firstChild!.firstChild!
              : view.state.doc.firstChild!;
            expect(paragraph.textContent).toBe("Zed!");
            expect(paragraph.childCount).toBe(1);
            expect(paragraph.firstChild!.marks.map((mark) => mark.toJSON())).toEqual(marks);
            if (original) {
              const list = view.state.doc.firstChild!;
              const item = list.firstChild!;
              expect(list.attrs).toEqual(before.firstChild!.attrs);
              expect(item.attrs).toEqual({
                ...before.firstChild!.firstChild!.attrs,
                spread: true,
              });
              expect(item.childCount).toBe(2);
              expect(item.child(1).toJSON()).toEqual(original.paragraph.toJSON());
              expect(list.children.slice(1).map((node) => node.toJSON())).toEqual(
                before.firstChild!.children.slice(1).map((node) => node.toJSON())
              );
            }
            expect(
              yXmlFragmentToProseMirrorRootNode(
                ydoc.getXmlFragment("prosemirror"),
                view.state.schema
              ).toJSON()
            ).toEqual(view.state.doc.toJSON());
          },
          { undo: mode.undo, proofMarks: true }
        );
      });

      test(`composition lifecycle: ${context} empty composition keeps native stored authorship on following inserted text (${mode.undo}, ${ending})`, async () => {
        await withMarksEditor(
          context === "ordinary" ? "" : COMPOSITION_SEED,
          async ({ handle, view, ydoc }) => {
            const before = view.state.doc;
            const original = context === "prepared HTML" ? htmlAt(before) : undefined;
            if (original) select(view, original.pos);
            const strong = view.state.schema.marks.strong!.create({ marker: "*" });
            const marks = [
              { type: "strong", attrs: { marker: "*" } },
              { type: "proofAuthored", attrs: { by: "human:alice", id: null } },
            ];
            view.dispatch(view.state.tr.setStoredMarks([strong]));
            theReaderComposes(view);
            const pending = handle.whenCompositionEnds();
            expect(pending).toBeDefined();
            if (original) expect(handle.whenEmptyPreparationEnds()).toBeDefined();
            else expect(handle.whenEmptyPreparationEnds()).toBeUndefined();
            typeText(view, "Zed");
            expect(handle.whenEmptyPreparationEnds()).toBeUndefined();
            expect(
              view.state.selection.$from.parent.firstChild!.marks.map((mark) => mark.toJSON())
            ).toEqual(marks);
            compositionWords(view, "");
            expect(view.state.selection.$from.parent.content.size).toBe(0);
            expect(view.state.selection.$from.parentOffset).toBe(0);
            expect(view.state.storedMarks?.map((mark) => mark.toJSON())).toEqual(marks);
            if (original) expect(handle.whenEmptyPreparationEnds()).toBeDefined();
            else expect(handle.whenEmptyPreparationEnds()).toBeUndefined();
            if (ending === "compositionend") await finishComposition(handle);
            else handle.settleCompositionNow();
            await pending;
            expect(handle.whenCompositionEnds()).toBeUndefined();
            expect(handle.whenEmptyPreparationEnds()).toBeUndefined();
            expect(view.composing).toBe(false);
            expect(view.state.doc.toJSON()).toEqual(before.toJSON());
            expect(view.state.selection.from).toBe(original?.pos ?? 1);
            expect(view.state.selection.$from.parentOffset).toBe(0);
            expect(view.state.storedMarks?.map((mark) => mark.toJSON())).toEqual(marks);
            expect(
              (view.state.storedMarks ?? view.state.selection.$from.marks()).map((mark) =>
                mark.toJSON()
              )
            ).toEqual(marks);

            view.dispatch(view.state.tr.insertText("!"));
            const paragraph = original
              ? view.state.doc.firstChild!.firstChild!.firstChild!
              : view.state.doc.firstChild!;
            expect(paragraph.textContent).toBe("!");
            expect(paragraph.childCount).toBe(1);
            expect(paragraph.firstChild!.marks.map((mark) => mark.toJSON())).toEqual(marks);
            if (original) {
              const list = view.state.doc.firstChild!;
              const item = list.firstChild!;
              expect(list.attrs).toEqual(before.firstChild!.attrs);
              expect(item.attrs).toEqual({
                ...before.firstChild!.firstChild!.attrs,
                spread: true,
              });
              expect(item.childCount).toBe(2);
              expect(item.child(1).toJSON()).toEqual(original.paragraph.toJSON());
              expect(list.children.slice(1).map((node) => node.toJSON())).toEqual(
                before.firstChild!.children.slice(1).map((node) => node.toJSON())
              );
            }
            expect(
              yXmlFragmentToProseMirrorRootNode(
                ydoc.getXmlFragment("prosemirror"),
                view.state.schema
              ).toJSON()
            ).toEqual(view.state.doc.toJSON());
          },
          { undo: mode.undo, proofMarks: true }
        );
      });
    }
  }

  test(`composition lifecycle: a composition in another item is tracked until it ends (${mode.undo})`, async () => {
    await withTwoEditors(
      COMPOSITION_SEED,
      async (room) => {
        const { alice, bob, aliceHandle, sync } = room;
        tighten(room);
        const before = alice.state.doc;
        select(alice, endOfText(alice.state.doc, "Other"));
        theReaderComposes(alice);
        expect(alice.state.doc.toJSON()).toEqual(before.toJSON());
        const ending = aliceHandle.whenCompositionEnds();
        expect(ending).toBeDefined();
        expect(aliceHandle.whenEmptyPreparationEnds()).toBeUndefined();
        compositionWords(alice, "OtherWords");
        expect(aliceHandle.whenCompositionEnds()).toBe(ending);
        await finishComposition(aliceHandle);
        sync();
        expect(itemText(alice, 1)).toBe("OtherWords");
        expect(alice.state.doc.firstChild!.firstChild!.toJSON()).toEqual(
          before.firstChild!.firstChild!.toJSON()
        );
        expect(bob.state.doc.toJSON()).toEqual(alice.state.doc.toJSON());
      },
      { ...mode, proofMarks: false }
    );
  });

  test(`composition lifecycle: its promise stays pending after composing ends until cleanup (${mode.undo})`, async () => {
    const engine = await createHeadlessProof();
    await withTwoEditors(
      COMPOSITION_SEED,
      async (room) => {
        const { alice, aliceHandle, sync } = room;
        tighten(room);
        const original = htmlAt(alice.state.doc);
        select(alice, original.pos);
        theReaderComposes(alice);
        const ending = aliceHandle.whenCompositionEnds();
        let ended = false;
        const watched = ending!.then(() => {
          ended = true;
        });
        alice.dom.dispatchEvent(new window.CompositionEvent("compositionend", { bubbles: true }));
        expect(alice.composing).toBe(false);
        expect(aliceHandle.whenCompositionEnds()).toBe(ending);
        expect(ended).toBe(false);
        const item = alice.state.doc.firstChild!.firstChild!;
        expect(item.childCount).toBe(2);
        expect(item.firstChild!.content.size).toBe(0);
        await watched;
        expect(aliceHandle.whenCompositionEnds()).toBeUndefined();
        sync();
        assertComposedItem(room, engine, original, { spread: false });
      },
      { ...mode, proofMarks: false }
    );
  });
}

const AUTHORED_PREFIX_HTML = "<pre>\nsame\n</pre>";
const AUTHORED_PREFIX_SEED = "- <pre>\n  same\n  </pre>\n- Other\n- Later";

function storeAuthoredPrefix(server: Y.Doc, prefix: "" | "x"): void {
  const list = server.getXmlFragment("prosemirror").get(0) as Y.XmlElement;
  const item = list.get(0) as Y.XmlElement<Record<string, string | boolean>>;
  item.setAttribute("spread", false);
  const paragraph = new Y.XmlElement("paragraph");
  item.insert(0, [paragraph]);
  paragraph.setAttribute(BLOCK_ID_ATTR, "authored-prefix");
  if (prefix) {
    const text = new Y.XmlText();
    paragraph.insert(0, [text]);
    text.insert(0, prefix);
  }
}

function assertAuthoredFlowItem(
  room: Room,
  engine: Engine,
  originalItem: Node,
  prefix: "" | "x",
  expectedSpread: boolean,
  words?: string
): void {
  for (const markdown of writersOf(room, engine)) {
    const read = fromMarkdown(markdown);
    expect(read.children.map((node) => node.type)).toEqual(["list"]);
    const list = read.children[0]!;
    if (list.type !== "list") throw new Error("The authored-prefix item left its list");
    expect(list.children).toHaveLength(3);
    const blocks = list.children[0]!.children;
    expect(blocks.map((block) => block.type)).toEqual([
      ...(prefix ? ["paragraph" as const] : []),
      ...(words === undefined ? [] : ["paragraph" as const]),
      "html" as const,
    ]);
    if (prefix) {
      expect(blocks[0]).toMatchObject({
        type: "paragraph",
        children: [{ type: "text", value: "x" }],
      });
    }
    if (words !== undefined) {
      expect(blocks[prefix ? 1 : 0]).toMatchObject({
        type: "paragraph",
        children: [{ type: "strong", children: [{ type: "text", value: words }] }],
      });
    }
    expect(blocks.at(-1)).toMatchObject({ type: "html", value: AUTHORED_PREFIX_HTML });
    const reread = engine.parseMarkdown(markdown);
    const html = htmlAt(reread);
    expect(html.node.attrs.value).toBe(AUTHORED_PREFIX_HTML);
    expect(reread.resolve(html.pos).node(-1)).toBe(reread.firstChild!.firstChild!);
  }
  const { alice, bob, server } = room;
  const item = alice.state.doc.firstChild!.firstChild!;
  const html = htmlAt(alice.state.doc);
  expect(item.attrs).toEqual({ ...originalItem.attrs, spread: expectedSpread });
  expect(item.firstChild!.toJSON()).toEqual(originalItem.firstChild!.toJSON());
  expect(item.lastChild!.toJSON()).toEqual(originalItem.lastChild!.toJSON());
  expect(alice.state.doc.resolve(html.pos).node(-1)).toBe(item);
  const middle = item.children.slice(1, -1);
  if (words === undefined) {
    for (const paragraph of middle) {
      expect(paragraph.type.name).toBe("paragraph");
      expect(paragraph.content.size).toBe(0);
    }
  } else {
    expect(middle).toHaveLength(1);
    expect(middle[0]!.type.name).toBe("paragraph");
    expect(middle[0]!.textContent).toBe(words);
    expect(middle[0]!.firstChild!.marks.map((mark) => mark.toJSON())).toEqual([
      { type: "strong", attrs: { marker: "*" } },
    ]);
  }
  expect(bob.state.doc.toJSON()).toEqual(alice.state.doc.toJSON());
  expect(
    yXmlFragmentToProseMirrorRootNode(
      server.getXmlFragment("prosemirror"),
      alice.state.schema
    ).toJSON()
  ).toEqual(alice.state.doc.toJSON());
}

for (const mode of [SHARED_UNDO, LOCAL_UNDO]) {
  for (const prefix of ["", "x"] as const) {
    for (const input of ["typing", "composition"] as const) {
      test(`holder9 lifecycle: delete-to-empty keeps the authored ${prefix ? "x control" : "blank"} and exact HTML holder (${mode.undo}, ${input})`, async () => {
        const engine = await createHeadlessProof();
        await withTwoEditors(
          AUTHORED_PREFIX_SEED,
          async (room) => {
            const { alice, aliceHandle, sync } = room;
            sync();
            const originalItem = alice.state.doc.firstChild!.firstChild!;
            expect(originalItem.attrs.spread).toBe(false);
            expect(originalItem.firstChild!.textContent).toBe(prefix);
            expect(originalItem.childCount).toBe(2);
            assertAuthoredFlowItem(room, engine, originalItem, prefix, false);
            select(alice, htmlAt(alice.state.doc).pos);
            sync();
            expect(alice.state.doc.firstChild!.firstChild!.toJSON()).toEqual(originalItem.toJSON());
            alice.dispatch(alice.state.tr.insertText("F", endOfText(alice.state.doc, "Other")));
            separateUndoStep(alice);
            sync();
            const beforeInput = alice.state.doc;
            assertAuthoredFlowItem(room, engine, originalItem, prefix, false);
            select(alice, htmlAt(alice.state.doc).pos);
            const strong = alice.state.schema.marks.strong!.create({ marker: "*" });
            alice.dispatch(alice.state.tr.setStoredMarks([strong]));
            if (input === "composition") {
              theReaderComposes(alice);
              compositionWords(alice, "Words");
              await finishComposition(aliceHandle);
            } else {
              typeText(alice, "Words");
            }
            separateUndoStep(alice);
            sync();
            const committed = alice.state.doc;
            assertAuthoredFlowItem(room, engine, originalItem, prefix, true, "Words");
            const words = committed.firstChild!.firstChild!.child(1);
            const from = htmlAt(committed).paragraphPos - words.nodeSize + 1;
            expect(alice.state.selection.toJSON()).toEqual({
              type: "text",
              anchor: from + "Words".length,
              head: from + "Words".length,
            });
            expect(alice.state.storedMarks ?? alice.state.selection.$from.marks()).toEqual([
              strong,
            ]);
            select(alice, from, from + "Words".length);
            alice.dispatch(alice.state.tr.deleteSelection());
            separateUndoStep(alice);
            sync();
            const emptied = alice.state.doc;
            assertAuthoredFlowItem(room, engine, originalItem, prefix, true);
            const item = emptied.firstChild!.firstChild!;
            if (prefix) {
              expect(item.children.map((node) => node.toJSON())).toEqual([
                originalItem.firstChild!.toJSON(),
                words.copy().toJSON(),
                originalItem.lastChild!.toJSON(),
              ]);
            }
            const caret = item.childCount === 2 ? htmlAt(emptied).pos : from;
            expect(alice.state.selection.toJSON()).toEqual({
              type: "text",
              anchor: caret,
              head: caret,
            });
            for (const [redo, expected, text] of [
              [false, committed, "Words"],
              [true, emptied, undefined],
              [false, committed, "Words"],
              [false, beforeInput, undefined],
              [true, committed, "Words"],
              [true, emptied, undefined],
            ] as const) {
              historyKey(alice, redo);
              sync();
              assertAuthoredFlowItem(
                room,
                engine,
                originalItem,
                prefix,
                expected.firstChild!.firstChild!.attrs.spread,
                text
              );
              expect(alice.state.doc.toJSON()).toEqual(expected.toJSON());
              expect(itemText(alice, 1)).toBe("OtherF");
              expect(itemText(alice, 2)).toBe("Later");
            }
          },
          { ...mode, proofMarks: false, store: (server) => storeAuthoredPrefix(server, prefix) }
        );
      });
    }
  }

  for (const ending of ["cancel", "empty-commit", "cancel-peer", "empty-commit-peer"] as const) {
    test(`holder9 lifecycle: ${ending} retains the authored blank through existing history entries (${mode.undo})`, async () => {
      const engine = await createHeadlessProof();
      await withTwoEditors(
        AUTHORED_PREFIX_SEED,
        async (room) => {
          const { alice, bob, aliceHandle, sync } = room;
          sync();
          const originalItem = alice.state.doc.firstChild!.firstChild!;
          const manager = zeroCaptureTimeout(alice);
          const peer = ending.endsWith("-peer");
          const depth = (redo = false) =>
            mode.undo === "local"
              ? redo
                ? redoDepth(alice.state)
                : undoDepth(alice.state)
              : redo
                ? manager.redoStack.length
                : manager.undoStack.length;
          alice.dispatch(alice.state.tr.insertText("F", endOfText(alice.state.doc, "Other")));
          separateUndoStep(alice);
          sync();
          const expected = alice.state.doc.toJSON();
          if (peer) expected.content[0].content[2].content[0].content[0].text = "LaterPeer";
          select(alice, htmlAt(alice.state.doc).pos);
          alice.dispatch(
            alice.state.tr.setStoredMarks([
              alice.state.schema.marks.strong!.create({ marker: "*" }),
            ])
          );
          theReaderComposes(alice);
          expect(alice.state.doc.firstChild!.firstChild!.firstChild!.toJSON()).toEqual(
            originalItem.firstChild!.toJSON()
          );
          if (ending.startsWith("empty-commit")) {
            laterInput(() => compositionWords(alice, "Words"));
            laterInput(() => compositionWords(alice, ""));
          }
          if (peer) {
            sync();
            bob.dispatch(bob.state.tr.insertText("Peer", endOfText(bob.state.doc, "Later")));
            sync();
          }
          await finishComposition(aliceHandle);
          sync();
          assertAuthoredFlowItem(room, engine, originalItem, "", false);
          expect(alice.state.doc.toJSON()).toEqual(expected);
          expect(alice.state.selection.$from.parent.inlineContent).toBe(true);
          if (peer && mode.undo === "local") {
            for (const redo of [false, true, false, false, true]) {
              historyKey(alice, redo);
              sync();
              assertAuthoredFlowItem(room, engine, originalItem, "", false);
              expect(alice.state.doc.toJSON()).toEqual(expected);
            }
            return;
          }
          const undos = depth();
          expect(undos).toBeGreaterThan(0);
          for (let action = 0; action < undos; action++) {
            historyKey(alice);
            sync();
            assertAuthoredFlowItem(room, engine, originalItem, "", false);
            expect(itemText(alice, 2)).toBe(peer ? "LaterPeer" : "Later");
          }
          expect(depth()).toBe(0);
          expect(itemText(alice, 1)).toBe("Other");
          const redos = depth(true);
          expect(redos).toBeGreaterThan(0);
          for (let action = 0; action < redos; action++) {
            historyKey(alice, true);
            sync();
            assertAuthoredFlowItem(room, engine, originalItem, "", false);
          }
          expect(alice.state.doc.toJSON()).toEqual(expected);
        },
        { ...mode, proofMarks: false, store: (server) => storeAuthoredPrefix(server, "") }
      );
    });
  }
}
