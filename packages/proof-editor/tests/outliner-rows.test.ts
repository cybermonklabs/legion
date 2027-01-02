import { expect, test } from "bun:test";
import { Fragment } from "@milkdown/kit/prose/model";
import { EditorState } from "@milkdown/kit/prose/state";
import { type Decoration, DecorationSet, type EditorView } from "@milkdown/kit/prose/view";
import { toggleFold } from "../src/outliner-folds";
import { outlinerRowsPlugin } from "../src/outliner-rows";
import { BUILD_BATCH_META } from "../src/progressive-build";
import { serverBlockSchema } from "./block-schema-fixture";
import { withMarksEditor } from "./marks-editor";

const outline = { outlineRows: true };
const schema = { ...outline, blockSchema: serverBlockSchema };

interface CachedRow {
  readonly span: Decoration;
  readonly section: readonly number[];
}

function rowDecorations(state: EditorState) {
  const rows: unknown = outlinerRowsPlugin.plugin().getState(state);
  if (!(rows instanceof DecorationSet)) throw new Error("Missing outline row decorations");
  return rows as DecorationSet & { readonly rows: readonly CachedRow[] };
}

function decorationsFor(view: EditorView, type: string) {
  const { doc } = view.state;
  let offset = 0;
  for (let index = 0; index < doc.childCount; index++) {
    const node = doc.child(index);
    if (node.type.name === type) return rowDecorations(view.state).forChild(offset, node);
    offset += node.nodeSize;
  }
  throw new Error(`Missing ${type}`);
}

test("the outline draws headings, blocks, list items and directive children as rows", async () => {
  await withMarksEditor(
    "# Atlas\n\nNotes\n\n### Map\n\n4. Island\n\n   Coral notes\n\n   - Cove\n\n> One quote\n\n| Name |\n| --- |\n| Harbor |\n\n:::requirement\nA compass\n\nAn extra needle\n:::\n\n# Shore\n",
    ({ view }) => {
      const rows = [...view.dom.querySelectorAll("[data-outline-row]")];
      expect(rows.map((row) => row.tagName)).toEqual([
        "H1",
        "P",
        "H3",
        "LI",
        "P",
        "LI",
        "BLOCKQUOTE",
        "DIV",
        "SECTION",
        "P",
        "H1",
      ]);
      const tableRow = rows.find((row) => row.getAttribute("data-outline-row") === "table");
      expect(tableRow?.hasAttribute("data-markdown-table-frame")).toBe(true);
      expect(tableRow?.querySelector("table")?.hasAttribute("data-outline-row")).toBe(false);
      expect(tableRow?.querySelector("td")?.textContent).toBe("Harbor");
      expect(
        rows.filter((row) => row.hasAttribute("data-outline-foldable")).map((row) => row.tagName)
      ).toEqual(["H1", "H3", "LI", "SECTION"]);
      expect(
        rows
          .filter((row) => row.parentElement === view.dom)
          .map((row) => row.getAttribute("data-outline-depth"))
      ).toEqual(["0", "1", "1", "2", "2", "2", "0"]);
      expect(view.dom.querySelector("ol")?.getAttribute("data-outline-depth")).toBe("2");
      expect(
        [...view.dom.querySelectorAll("ol > li > p")].map((row) => [
          row.textContent,
          row.getAttribute("data-outline-row"),
          row.getAttribute("data-outline-depth"),
          row.hasAttribute("data-outline-child"),
        ])
      ).toEqual([
        ["Island", null, null, false],
        ["Coral notes", "paragraph", "0", true],
      ]);
      expect(view.dom.querySelector("ol ul > li")?.getAttribute("data-outline-depth")).toBe("0");
    },
    {
      ...schema,
      tableFrames: {
        allRows: () => false,
        onChange: () => {},
        onPress: () => {},
      },
    }
  );
});

test("folding a typed block keeps its first paragraph and hides only its child rows", async () => {
  await withMarksEditor(
    ":::callout\nA compass\n\nAn extra needle\n\n- Spare case\n:::\n\nShore\n",
    ({ view }) => {
      expect(toggleFold(view, 0)).toBe(true);
      const box = view.dom.querySelector("section");
      expect(box?.hasAttribute("data-outline-folded")).toBe(true);
      expect(box?.querySelector("p")?.hasAttribute("hidden")).toBe(false);
      expect(
        [...view.dom.querySelectorAll('[hidden="until-found"]')].map((child) => child.textContent)
      ).toEqual(["An extra needle", "Spare case"]);
      expect(toggleFold(view, 0)).toBe(true);
      expect(view.dom.querySelector("[data-outline-folded], [hidden='until-found']")).toBeNull();
    },
    schema
  );
});

test("an inline edit maps ranges and reuses an untouched row decoration", async () => {
  await withMarksEditor(
    "First\n\nSecond\n\nThird\n",
    ({ view }) => {
      const before = rowDecorations(view.state);
      expect(before.rows).toHaveLength(3);
      const second = view.state.doc.child(0).nodeSize;
      view.dispatch(view.state.tr.insertText("x", second + 1));
      const after = rowDecorations(view.state);
      expect(after.rows[0]).toBe(before.rows[0]);
      expect(after.find().map(({ from, to }) => [from, to])).toEqual([
        [0, 7],
        [7, 16],
        [16, 23],
      ]);
    },
    outline
  );
});

test("splitting an early row reuses a shifted heading section in a 4,392-block document", async () => {
  await withMarksEditor(
    "Headland\n\n# Shore\n\nCove\n",
    ({ view }) => {
      const seed = view.state.doc;
      const doc = seed.type.create(null, [
        seed.child(0),
        ...Array.from({ length: 4389 }, () => seed.child(2)),
        seed.child(1),
        seed.child(2),
      ]);
      const state = EditorState.create({ doc, plugins: [outlinerRowsPlugin.plugin()] });
      const before = rowDecorations(state).rows;
      const after = rowDecorations(state.apply(state.tr.split(5))).rows;
      expect(before).toHaveLength(4392);
      expect(after).toHaveLength(4393);
      expect(before[4390].section).toEqual([1]);
      expect(after[4391].section).toBe(before[4390].section);
      expect(after[4391].span.from).toBe(before[4390].span.from + 2);
      expect(after[4391].span.to).toBe(before[4390].span.to + 2);
    },
    outline
  );
});

test("a heading level change updates its section through the next heading of equal rank", async () => {
  await withMarksEditor(
    "# First\n\n## Second\n\nThird\n\n# Fourth\n\nFifth\n",
    ({ view }) => {
      const depths = () =>
        [...view.dom.querySelectorAll("[data-outline-row]")].map((row) =>
          row.getAttribute("data-outline-depth")
        );
      expect(depths()).toEqual(["0", "1", "2", "0", "1"]);
      expect(view.dom.querySelector("h1")?.hasAttribute("data-outline-foldable")).toBe(true);
      const second = view.state.doc.child(0).nodeSize;
      view.dispatch(
        view.state.tr.setNodeMarkup(second, undefined, {
          ...view.state.doc.child(1).attrs,
          level: 1,
        })
      );
      expect(depths()).toEqual(["0", "0", "1", "0", "1"]);
      expect(view.dom.querySelector("h1")?.hasAttribute("data-outline-foldable")).toBe(false);
    },
    outline
  );
});

test("mapped list and directive decorations survive a split, a join and a move", async () => {
  await withMarksEditor(
    "Headland\n\n- Island\n\n  Cove\n\n:::callout\nA compass\n\nAn extra needle\n:::\n",
    ({ view }) => {
      const list = view.dom.querySelector("ul > li > p:nth-child(2)");
      const callout = view.dom.querySelector("section p:nth-child(2)");
      if (!list || !callout) throw new Error("Missing child rows");
      view.dispatch(view.state.tr.insertText("x", view.posAtDOM(list, 0)));
      const at = view.posAtDOM(callout, 0);
      view.dispatch(view.state.tr.insertText("y", at, at + 1));
      const mappedList = decorationsFor(view, "bullet_list");
      const mappedCallout = decorationsFor(view, "callout");
      expect(mappedList).not.toBe(DecorationSet.empty);
      expect(mappedCallout).not.toBe(DecorationSet.empty);
      view.dispatch(view.state.tr.split(5));
      expect([...view.dom.children].slice(0, 2).map((row) => row.textContent)).toEqual([
        "Head",
        "land",
      ]);
      expect(decorationsFor(view, "bullet_list")).toBe(mappedList);
      expect(decorationsFor(view, "callout")).toBe(mappedCallout);
      view.dispatch(view.state.tr.join(view.state.doc.child(0).nodeSize));
      expect(view.dom.firstElementChild?.textContent).toBe("Headland");
      expect(decorationsFor(view, "bullet_list")).toBe(mappedList);
      expect(decorationsFor(view, "callout")).toBe(mappedCallout);

      const { doc, tr } = view.state;
      const from = doc.child(0).nodeSize;
      view.dispatch(tr.delete(from, doc.content.size).insert(0, doc.content.cut(from)));
      expect(view.state.doc.child(0).type.name).toBe("bullet_list");
      expect(view.state.doc.child(1).type.name).toBe("callout");
      expect(decorationsFor(view, "bullet_list")).toBe(mappedList);
      expect(decorationsFor(view, "callout")).toBe(mappedCallout);
    },
    schema
  );
});

test("a replaced list container keeps its item and child rows", async () => {
  await withMarksEditor(
    "# Atlas\n\n- Island\n\n  Cove\n",
    ({ view }) => {
      const start = view.state.doc.child(0).nodeSize;
      const list = view.state.doc.child(1);
      const ordered = view.state.schema.nodes.ordered_list;
      if (!ordered) throw new Error("Missing ordered list type");
      const replacement = ordered.create(null, list.content);
      view.dispatch(view.state.tr.replaceWith(start, start + list.nodeSize, replacement));
      expect(view.dom.querySelector("ol")?.getAttribute("data-outline-depth")).toBe("1");
      expect(view.dom.querySelector("ol > li")?.hasAttribute("data-outline-foldable")).toBe(true);
      expect(
        view.dom.querySelector("ol > li > p:nth-child(2)")?.getAttribute("data-outline-row")
      ).toBe("paragraph");
    },
    outline
  );
});

test("moving a block between heading sections and appending a batch updates foldability and depth", async () => {
  await withMarksEditor(
    "# First\n\n## Second\n\nThird\n\n# Fourth\n",
    ({ view }) => {
      const { doc, tr } = view.state;
      const third = doc.child(2);
      const thirdAt = doc.child(0).nodeSize + doc.child(1).nodeSize;
      tr.delete(thirdAt, thirdAt + third.nodeSize);
      tr.insert(doc.child(0).nodeSize, third);
      view.dispatch(tr);
      const rows = () =>
        [...view.dom.querySelectorAll("[data-outline-row]")].map((row) => [
          row.textContent,
          row.getAttribute("data-outline-depth"),
          row.hasAttribute("data-outline-foldable"),
        ]);
      expect(rows()).toEqual([
        ["First", "0", true],
        ["Third", "1", false],
        ["Second", "1", false],
        ["Fourth", "0", false],
      ]);
      const tail = doc.child(3).type.create({ level: 1 }, doc.type.schema.text("Last"));
      const note = third.type.create(null, doc.type.schema.text("A note"));
      view.dispatch(
        view.state.tr
          .insert(view.state.doc.content.size, Fragment.fromArray([note, tail]))
          .setMeta(BUILD_BATCH_META, true)
      );
      expect(rows()).toEqual([
        ["First", "0", true],
        ["Third", "1", false],
        ["Second", "1", false],
        ["Fourth", "0", true],
        ["A note", "1", false],
        ["Last", "0", false],
      ]);
    },
    outline
  );
});

test("a reader's stored IDs restore heading and item folds into a new editor view", async () => {
  const held = new Set(["missing"]);
  const outlineFoldStore = {
    read: () => new Set(held),
    keep(folded: readonly string[], opened: readonly string[]) {
      for (const id of folded) held.add(id);
      for (const id of opened) held.delete(id);
    },
  };
  const options = { ...outline, outlineFoldStore };
  await withMarksEditor(
    "# Orchard\n\nShade\n\n# Pond\n\n- Frogs\n  - Toads\n",
    async ({ view, ydoc }) => {
      const heading = view.state.doc.firstChild;
      const headingId = heading?.attrs.blockId;
      const folded = view.dom.querySelector("ul > li")?.getAttribute("data-block-id");
      if (!headingId || !folded) throw new Error("Missing foldable block IDs");
      expect(toggleFold(view, 0)).toBe(true);
      const item = view.dom.querySelector("ul > li");
      if (!item) throw new Error("Missing list item");
      const itemAt = view.posAtDOM(item, 0) - 1;
      expect(toggleFold(view, itemAt)).toBe(true);
      expect(held).toEqual(new Set(["missing", headingId, folded]));
      await withMarksEditor(
        ydoc,
        ({ view: reopened }) => {
          expect(reopened.dom.querySelector("h1")?.hasAttribute("data-outline-folded")).toBe(true);
          expect(reopened.dom.querySelector("ul > li")?.hasAttribute("data-outline-folded")).toBe(
            true
          );
          expect(toggleFold(reopened, 0)).toBe(true);
          expect(held).toEqual(new Set(["missing", folded]));
        },
        options
      );
    },
    options
  );
});
