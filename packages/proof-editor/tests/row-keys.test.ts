import { expect, test } from "bun:test";
import type { Node } from "@milkdown/kit/prose/model";
import { TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { applyUpdate, Doc, encodeStateAsUpdate } from "yjs";
import { blockIdOf } from "../src/editor/schema/block-ids";
import { OUTLINE_HIDDEN_ATTR } from "../src/fold-anchor";
import { attachReaderFolds, toggleFold } from "../src/outliner-folds";
import { splitOutlineRow } from "../src/row-transactions";
import { serverBlockSchema } from "./block-schema-fixture";
import { markedText } from "./mark-text";
import { press, withMarksEditor } from "./marks-editor";
import { withTwoEditors } from "./two-editors";

function textBlock(doc: Node, text: string): { node: Node; pos: number } {
  let found: { node: Node; pos: number } | undefined;
  doc.descendants((node, pos) => {
    if (node.isTextblock && node.textContent === text) found = { node, pos };
  });
  if (!found) throw new Error(`Expected a text block with ${text}`);
  return found;
}

function caret(view: EditorView, text: string, offset = 0): void {
  const { doc } = view.state;
  view.dispatch(
    view.state.tr.setSelection(TextSelection.create(doc, textBlock(doc, text).pos + 1 + offset))
  );
  view.focus();
}

function selected(view: EditorView): string[] {
  return Array.from(
    view.dom.querySelectorAll("[data-outline-selected]"),
    (row) => row.textContent ?? ""
  );
}

function hiddenRows(view: EditorView): string[] {
  return Array.from(
    view.dom.querySelectorAll(`[${OUTLINE_HIDDEN_ATTR}]`),
    (row) => row.textContent ?? ""
  );
}

const outline = { outlineRows: true, undo: "shared" } as const;

test("row keys select visible rows, keep the anchor while extending, and return to the words", async () => {
  await withMarksEditor(
    "# Pines\n\nSaplings\n\n# Oaks\n\nLeaves\n",
    ({ view }) => {
      caret(view, "Pines", 2);
      expect(press(view, "Escape", {})).toBe(true);
      expect(selected(view)).toEqual(["Pines"]);
      press(view, "ArrowLeft", {});
      press(view, "j", {});
      expect(selected(view)).toEqual(["Oaks"]);
      press(view, "ArrowDown", { shiftKey: true });
      expect(selected(view)).toEqual(["Oaks", "Leaves"]);
      press(view, "ArrowUp", { shiftKey: true });
      expect(selected(view)).toEqual(["Oaks"]);
      press(view, "ArrowDown", { shiftKey: true });
      press(view, "Escape", {});
      expect(selected(view)).toEqual(["Oaks"]);
      press(view, "e", {});
      expect(selected(view)).toEqual([]);
      expect(view.state.selection.$from.parentOffset).toBe(4);
    },
    outline
  );
});

test("Tab in the words of a heading changes its level and keeps its ID and caret", async () => {
  await withMarksEditor(
    "# Rain\n\nClouds\n",
    ({ view, depths }) => {
      caret(view, "Rain", 2);
      const initial = textBlock(view.state.doc, "Rain").node;
      const history = depths().yjs;
      press(view, "Tab", {});
      expect(textBlock(view.state.doc, "Rain").node.attrs).toMatchObject({
        ...initial.attrs,
        level: 2,
      });
      expect(view.state.selection.$from.parentOffset).toBe(2);
      expect(depths().yjs).toBe(history + 1);
      press(view, "Tab", { shiftKey: true });
      expect(textBlock(view.state.doc, "Rain").node.attrs).toEqual(initial.attrs);
    },
    outline
  );
});

const foldedHeading = "# Parent\n\n### A\n\nA body\n\n### B\n\nB body\n\n# Outside\n";

test("outdenting a folded heading hides its new descendants and undo reveals them", async () => {
  await withMarksEditor(
    foldedHeading,
    ({ view, depths }) => {
      caret(view, "A");
      press(view, "Escape", {});
      press(view, "o", {});
      expect(hiddenRows(view)).toEqual(["A body"]);
      const before = view.state.doc;
      const history = depths().yjs;

      expect(press(view, "Tab", { shiftKey: true })).toBe(true);

      expect(textBlock(view.state.doc, "A").node.attrs).toEqual({
        ...textBlock(before, "A").node.attrs,
        level: 2,
      });
      expect(hiddenRows(view)).toEqual(["A body", "B", "B body"]);
      expect(depths().yjs).toBe(history + 1);
      press(view, "ArrowDown", {});
      expect(selected(view)).toEqual(["Outside"]);

      press(view, "u", {});

      expect(view.state.doc.toJSON()).toEqual(before.toJSON());
      expect(hiddenRows(view)).toEqual(["A body"]);
    },
    outline
  );
});

test.each([
  {
    change: "the folded heading’s level",
    heading: "A",
    level: 2,
    addsRow: false,
    hidden: ["A body", "B", "B body"],
  },
  {
    change: "its next heading’s level",
    heading: "B",
    level: 4,
    addsRow: false,
    hidden: ["A body", "B", "B body"],
  },
  {
    change: "the folded heading’s level and a new row",
    heading: "A",
    level: 2,
    addsRow: true,
    hidden: [],
  },
])(
  "remote changes to $change update the reader's fold",
  async ({ heading, level, addsRow, hidden }) => {
    await withTwoEditors(
      foldedHeading,
      ({ alice, bob, sync }) => {
        expect(toggleFold(alice, textBlock(alice.state.doc, "A").pos)).toBe(true);
        expect(hiddenRows(alice)).toEqual(["A body"]);
        const { doc, schema } = bob.state;
        const tr = bob.state.tr.setNodeAttribute(textBlock(doc, heading).pos, "level", level);
        if (addsRow) {
          tr.insert(
            textBlock(doc, "A body").pos,
            schema.nodes.paragraph.create(null, schema.text("New"))
          );
        }
        bob.dispatch(tr);
        sync();

        expect(textBlock(alice.state.doc, heading).node.attrs.level).toBe(level);
        if (addsRow) expect(textBlock(alice.state.doc, "New").node.textContent).toBe("New");
        expect(hiddenRows(alice)).toEqual([...hidden]);
      },
      outline
    );
  }
);

test("a local heading edit that also inserts a row does not expand its fold", async () => {
  await withMarksEditor(
    foldedHeading,
    ({ view }) => {
      const { doc, schema } = view.state;
      const heading = textBlock(doc, "A").pos;
      expect(toggleFold(view, heading)).toBe(true);
      expect(hiddenRows(view)).toEqual(["A body"]);

      view.dispatch(
        view.state.tr
          .setNodeAttribute(heading, "level", 2)
          .insert(
            textBlock(doc, "B body").pos,
            schema.nodes.paragraph.create(null, schema.text("New"))
          )
      );

      expect(textBlock(view.state.doc, "A").node.attrs.level).toBe(2);
      expect(hiddenRows(view)).toEqual(["A body"]);
    },
    outline
  );
});

function savedFolds() {
  const ids = new Set<string>();
  return {
    read: () => ids,
    keep(folded: readonly string[], opened: readonly string[]) {
      for (const id of folded) ids.add(id);
      for (const id of opened) ids.delete(id);
    },
  };
}

function listItem(doc: Node, title: string) {
  const position = doc.resolve(textBlock(doc, title).pos);
  return { node: position.parent, pos: position.before() };
}

function requiredBlockId(node: Node): string {
  const id = blockIdOf(node);
  if (id === null) throw new Error(`Expected a block ID on ${node.type.name}`);
  return id;
}

const foldedList = "- Parent words\n  - Child words\n- Sibling\n";

test.each([
  {
    edge: "start",
    offset: 0,
    original: "Parent words",
    sibling: "",
    order: ["", "Parent words", "Sibling"],
  },
  {
    edge: "middle",
    offset: 6,
    original: "Parent",
    sibling: " words",
    order: ["Parent", " words", "Sibling"],
  },
  {
    edge: "end",
    offset: 12,
    original: "Parent words",
    sibling: "",
    order: ["Parent words", "", "Sibling"],
  },
])(
  "Enter at a folded list item's $edge keeps its identity and children after a reopen",
  async ({ offset, original, sibling, order }) => {
    const document = new Doc();
    const store = savedFolds();
    const options = { ...outline, outlineFoldStore: store };
    try {
      let originalId: string;
      await withMarksEditor(
        document,
        ({ handle, view }) => {
          handle.setMarkdown(foldedList);
          const before = listItem(view.state.doc, "Parent words");
          originalId = requiredBlockId(before.node);
          expect(toggleFold(view, before.pos)).toBe(true);

          caret(view, "Parent words", offset);
          expect(press(view, "Enter", {})).toBe(true);
          expect(view.state.selection.$from.parent.textContent).toBe(
            offset === 0 ? original : sibling
          );
          expect(view.state.selection.$from.parentOffset).toBe(0);
          expect(hiddenRows(view)).toEqual(["Child words"]);
          expect([...store.read()]).toEqual([originalId]);

          const list = view.state.doc.firstChild;
          expect(
            Array.from(
              { length: list?.childCount ?? 0 },
              (_, i) => list?.child(i).firstChild?.textContent
            )
          ).toEqual([...order]);
          expect(listItem(view.state.doc, sibling).node.childCount).toBe(1);
          caret(view, "Sibling");
          expect(press(view, "Tab", {})).toBe(true);
        },
        options
      );
      await withMarksEditor(
        document,
        ({ view }) => {
          const parent = listItem(view.state.doc, original).node;
          expect(blockIdOf(parent)).toBe(originalId);
          expect(parent.textContent).toContain("Child words");
          expect(hiddenRows(view).join("")).toContain("Child words");
          expect([...store.read()]).toEqual([originalId]);
        },
        options
      );
    } finally {
      document.destroy();
    }
  }
);

test("Enter splits a list item's continuation without taking its children or saved fold", async () => {
  const document = new Doc();
  const store = savedFolds();
  const options = { ...outline, outlineFoldStore: store };
  const words = "- Parent words\n\n  More words\n\n  - Child words\n- Sibling\n";
  try {
    let originalId: string;
    await withMarksEditor(
      document,
      ({ handle, view }) => {
        handle.setMarkdown(words);
        const item = listItem(view.state.doc, "Parent words");
        originalId = requiredBlockId(item.node);
        expect(toggleFold(view, item.pos)).toBe(true);
      },
      options
    );
    await withMarksEditor(
      document,
      ({ view }) => {
        const paragraphId = requiredBlockId(textBlock(view.state.doc, "More words").node);
        caret(view, "More words", 4);
        expect(press(view, "Enter", {})).toBe(true);
        expect(view.state.doc.firstChild?.childCount).toBe(2);
        expect(blockIdOf(textBlock(view.state.doc, "More").node)).toBe(paragraphId);
        expect(view.state.selection.$from.parent.textContent).toBe(" words");
        expect(view.state.selection.$from.parentOffset).toBe(0);
      },
      outline
    );
    await withMarksEditor(
      document,
      ({ view }) => {
        const item = listItem(view.state.doc, "Parent words").node;
        expect(blockIdOf(item)).toBe(originalId);
        expect(item.textContent).toBe("Parent wordsMore wordsChild words");
        expect(hiddenRows(view).join("")).toContain("Child words");
        expect([...store.read()]).toEqual([originalId]);
      },
      options
    );
  } finally {
    document.destroy();
  }
});

test.each([
  {
    kind: "item",
    markdown: foldedList,
    title: "Parent words",
    offset: 6,
    child: "Child words",
    row: listItem,
  },
  {
    kind: "heading",
    markdown: "# Orchard\n\nShade\n\n## Moss\n\nGround\n\n# Shore\n",
    title: "Orchard",
    offset: 3,
    child: "Ground",
    row: textBlock,
  },
])(
  "Backspace after splitting a folded $kind joins its words before the hidden rows",
  async ({ markdown, title, offset, child, row }) => {
    const document = new Doc();
    const store = savedFolds();
    const options = { ...outline, outlineFoldStore: store };
    try {
      let originalId: string;
      await withMarksEditor(
        document,
        ({ handle, view }) => {
          handle.setMarkdown(markdown);
          const original = row(view.state.doc, title);
          originalId = requiredBlockId(original.node);
          expect(toggleFold(view, original.pos)).toBe(true);
          caret(view, title, offset);
          const before = view.state.doc.toJSON();
          expect(press(view, "Enter", {})).toBe(true);
          expect(press(view, "Backspace", {})).toBe(true);
          expect(view.state.doc.toJSON()).toEqual(before);
          expect(view.state.selection.$from.parent.textContent).toBe(title);
          expect(view.state.selection.$from.parentOffset).toBe(offset);
          expect(hiddenRows(view).join("")).toContain(child);
        },
        options
      );
      await withMarksEditor(
        document,
        ({ view }) => {
          expect(blockIdOf(row(view.state.doc, title).node)).toBe(originalId);
          expect(hiddenRows(view).join("")).toContain(child);
          expect([...store.read()]).toEqual([originalId]);
        },
        options
      );
    } finally {
      document.destroy();
    }
  }
);

test.each([
  { edge: "start", offset: 0, original: "Parent words", next: "Sibling" },
  { edge: "middle", offset: 6, original: "Parent", next: " words" },
])(
  "a peer split at a list item's $edge preserves an absent reader's fold",
  async ({ offset, original, next }) => {
    const document = new Doc();
    const store = savedFolds();
    const options = { ...outline, outlineFoldStore: store };
    try {
      let originalId: string;
      await withMarksEditor(
        document,
        ({ handle, view }) => {
          handle.setMarkdown(foldedList);
          const parent = listItem(view.state.doc, "Parent words");
          originalId = requiredBlockId(parent.node);
          expect(toggleFold(view, parent.pos)).toBe(true);
        },
        options
      );
      await withMarksEditor(
        document,
        ({ view }) => {
          caret(view, "Parent words", offset);
          expect(press(view, "Enter", {})).toBe(true);
        },
        outline
      );
      await withMarksEditor(
        document,
        ({ view }) => {
          caret(view, next);
          expect(press(view, "Tab", {})).toBe(true);
        },
        options
      );
      await withMarksEditor(
        document,
        ({ view }) => {
          const parent = listItem(view.state.doc, original).node;
          expect(blockIdOf(parent)).toBe(originalId);
          expect(parent.textContent).toBe(`${original}Child words${next}`);
          expect(hiddenRows(view)).toEqual([`Child words${next}`]);
          expect([...store.read()]).toEqual([originalId]);
        },
        options
      );
    } finally {
      document.destroy();
    }
  }
);

test("a peer removing one child leaves the reader's saved heading fold on reopen", async () => {
  const document = new Doc();
  const store = savedFolds();
  const options = { ...outline, outlineFoldStore: store };
  try {
    let originalId: string;
    await withTwoEditors(
      "Intro\n\n# Orchard\n\nShade\n\nBark\n\n# Shore\n",
      ({ alice, bob, server, sync }) => {
        sync();
        attachReaderFolds(alice, store, store.read());
        const heading = textBlock(alice.state.doc, "Orchard");
        originalId = requiredBlockId(heading.node);
        expect(toggleFold(alice, heading.pos)).toBe(true);
        const bark = textBlock(bob.state.doc, "Bark");
        bob.dispatch(bob.state.tr.delete(bark.pos, bark.pos + bark.node.nodeSize));
        sync();
        applyUpdate(document, encodeStateAsUpdate(server));
      },
      outline
    );
    await withMarksEditor(
      document,
      ({ view }) => {
        expect([...store.read()]).toEqual([originalId]);
        expect(hiddenRows(view)).toEqual(["Shade"]);
      },
      options
    );
  } finally {
    document.destroy();
  }
});

test("Enter in a folded heading puts the suffix after its section and keeps the original fold", async () => {
  const document = new Doc();
  const store = savedFolds();
  const options = { ...outline, outlineFoldStore: store };
  try {
    let originalId: string;
    await withMarksEditor(
      document,
      ({ handle, view }) => {
        handle.setMarkdown("# Orchard\n\nShade\n\n## Moss\n\nGround\n\n# Shore\n");
        const heading = textBlock(view.state.doc, "Orchard");
        originalId = requiredBlockId(heading.node);
        expect(toggleFold(view, heading.pos)).toBe(true);
        caret(view, "Orchard", 3);
        expect(press(view, "Enter", {})).toBe(true);
        const { doc, selection, schema } = view.state;
        expect(Array.from({ length: doc.childCount }, (_, i) => doc.child(i).textContent)).toEqual([
          "Orc",
          "Shade",
          "Moss",
          "Ground",
          "hard",
          "Shore",
        ]);
        expect(doc.child(4).type.name).toBe("heading");
        expect(doc.child(4).attrs.level).toBe(1);
        expect(selection.$from.parent).toBe(doc.child(4));
        expect(selection.$from.parentOffset).toBe(0);
        view.dispatch(
          view.state.tr.insert(
            doc.child(0).nodeSize,
            schema.nodes.paragraph.create(null, schema.text("Added under"))
          )
        );
      },
      options
    );
    await withMarksEditor(
      document,
      ({ view }) => {
        expect(blockIdOf(textBlock(view.state.doc, "Orc").node)).toBe(originalId);
        expect(hiddenRows(view)).toEqual(["Added under", "Shade", "Moss", "Ground"]);
        expect([...store.read()]).toEqual([originalId]);
      },
      options
    );
  } finally {
    document.destroy();
  }
});

test("indent drops a selected row that becomes hidden by a folded neighbor", async () => {
  await withMarksEditor(
    "# Parent\n\n### A\n\nA body\n\n### B\n\n# Outside\n",
    ({ view }) => {
      caret(view, "A");
      press(view, "Escape", {});
      press(view, "o", {});
      press(view, "End", {});
      press(view, "ArrowUp", { shiftKey: true });
      expect(selected(view)).toEqual(["B", "Outside"]);
      press(view, "Tab", {});
      expect(hiddenRows(view)).toContain("B");
      expect(selected(view)).toEqual(["Outside"]);
      press(view, "ArrowUp", { shiftKey: true });
      expect(selected(view)).toEqual(["A", "Outside"]);
    },
    outline
  );
});

test("a reader drops selected rows hidden after a peer indents a heading", async () => {
  await withTwoEditors(
    "# Parent\n\n### A\n\nA body\n\n### B\n\n# Outside\n",
    ({ alice, bob, sync }) => {
      expect(toggleFold(alice, textBlock(alice.state.doc, "A").pos)).toBe(true);
      caret(alice, "Outside");
      press(alice, "Escape", {});
      press(alice, "ArrowUp", { shiftKey: true });
      expect(selected(alice)).toEqual(["B", "Outside"]);

      bob.dispatch(bob.state.tr.setNodeAttribute(textBlock(bob.state.doc, "B").pos, "level", 4));
      sync();

      expect(hiddenRows(alice)).toEqual(["A body", "B"]);
      expect(selected(alice)).toEqual(["Outside"]);
      alice.focus();
      press(alice, "ArrowUp", { shiftKey: true });
      expect(selected(alice)).toEqual(["A", "Outside"]);
    },
    outline
  );
});

test("Tab wraps selected plain paragraphs and their predecessor while keeping their IDs and one undo step", async () => {
  await withMarksEditor(
    "Conifers\n\nPines\n\nLarches\n",
    ({ handle, view, depths }) => {
      caret(view, "Pines");
      press(view, "Escape", {});
      press(view, "ArrowDown", { shiftKey: true });
      const before = view.state.doc.toJSON();
      const initial = ["Conifers", "Pines", "Larches"].map(
        (name) => textBlock(view.state.doc, name).node.attrs
      );
      const history = depths().yjs;
      press(view, "Tab", {});
      expect(handle.getMarkdown()).toMatch(/^[*-] Conifers\n+( +)[*-] Pines\n\1[*-] Larches\n$/);
      expect(
        ["Conifers", "Pines", "Larches"].map((name) => textBlock(view.state.doc, name).node.attrs)
      ).toEqual(initial);
      expect(depths().yjs).toBe(history + 1);
      press(view, "z", { ctrlKey: true });
      expect(view.state.doc.toJSON()).toEqual(before);
    },
    outline
  );
});

test("Enter at the start inserts above the words without taking their ID", async () => {
  await withMarksEditor(
    "First\n\nSecond\n",
    ({ view, depths }) => {
      caret(view, "Second");
      const initial = textBlock(view.state.doc, "Second").node;
      const history = depths().yjs;
      press(view, "Enter", {});
      expect(view.state.doc.childCount).toBe(3);
      expect(view.state.doc.child(1).textContent).toBe("");
      expect(view.state.doc.child(2).attrs).toEqual(initial.attrs);
      expect(view.state.selection.$from.parent.textContent).toBe("Second");
      expect(view.state.selection.$from.parentOffset).toBe(0);
      expect(depths().yjs).toBe(history + 1);
    },
    outline
  );
});

test.each(["Delete", "Backspace"])("%s removes selected rows with one undo step", async (key) => {
  await withMarksEditor(
    "Root\n\nMoss\n\nFern\n\nSpores\n",
    ({ view, depths }) => {
      caret(view, "Moss");
      press(view, "Escape", {});
      press(view, "ArrowDown", { shiftKey: true });
      const before = view.state.doc.toJSON();
      const history = depths().yjs;
      press(view, key, {});
      expect(view.state.doc.textContent).toBe("RootSpores");
      expect(depths().yjs).toBe(history + 1);
      press(view, "z", { ctrlKey: true });
      expect(view.state.doc.toJSON()).toEqual(before);
    },
    outline
  );
});

test("the move key carries selected rows and their children with their IDs", async () => {
  await withMarksEditor(
    "- Grove\n  - Pine\n  - Cedar\n- Marsh\n- Dune\n",
    ({ view, depths }) => {
      caret(view, "Grove");
      press(view, "Escape", {});
      press(view, "ArrowLeft", {});
      press(view, "ArrowDown", { shiftKey: true });
      const list = view.state.doc.child(0);
      const history = depths().yjs;
      press(view, "ArrowDown", { altKey: true, shiftKey: true });
      const moved = view.state.doc.child(0);
      expect(moved.child(0).toJSON()).toEqual(list.child(2).toJSON());
      expect(moved.child(1).toJSON()).toEqual(list.child(0).toJSON());
      expect(moved.child(2).toJSON()).toEqual(list.child(1).toJSON());
      expect(depths().yjs).toBe(history + 1);
    },
    outline
  );
});

test("move down stops at the last row under a heading", async () => {
  await withMarksEditor(
    "# Highlands\n\n## Pines\n\nForest floor\n\n# Lowlands\n\nMarsh\n",
    ({ view, depths }) => {
      caret(view, "Pines", 2);
      press(view, "Escape", {});
      const before = view.state.doc;
      const history = depths().yjs;
      press(view, "ArrowDown", { altKey: true, shiftKey: true });
      expect(view.state.doc).toBe(before);
      expect(depths().yjs).toBe(history);
      press(view, "Enter", {});
      expect(view.state.selection.$from.parent.textContent).toBe("Pines");
    },
    outline
  );
});

test("indent applies to paragraphs and headings together in one undo step", async () => {
  await withMarksEditor(
    "Grove\n\nPines\n\n# Marsh\n\nReeds\n",
    ({ view, depths }) => {
      caret(view, "Pines");
      press(view, "Escape", {});
      press(view, "ArrowDown", { shiftKey: true });
      const before = view.state.doc.toJSON();
      const history = depths().yjs;
      press(view, "Tab", {});
      expect(view.state.doc.firstChild?.type.name).toBe("bullet_list");
      expect(textBlock(view.state.doc, "Marsh").node.attrs.level).toBe(2);
      expect(depths().yjs).toBe(history + 1);
      press(view, "z", { ctrlKey: true });
      expect(view.state.doc.toJSON()).toEqual(before);
    },
    outline
  );
});

test("moving a heading refuses to absorb an unselected sibling into its section", async () => {
  await withMarksEditor(
    "Intro\n\n# Garden\n\nPaths\n\n# Farm\n",
    ({ view, depths }) => {
      caret(view, "Garden");
      press(view, "Escape", {});
      const before = view.state.doc;
      const history = depths().yjs;
      press(view, "ArrowUp", { altKey: true, shiftKey: true });
      expect(view.state.doc).toBe(before);
      expect(depths().yjs).toBe(history);
    },
    outline
  );
});

test("Enter at the start of a typed row inserts above its block without replacing its title", async () => {
  await withMarksEditor(
    ":::requirement{#leaf}\nShow the leaves\n\nUse green ink\n:::\n",
    ({ view }) => {
      caret(view, "Show the leaves");
      const requirement = view.state.doc.firstChild;
      expect(requirement?.type.name).toBe("requirement");
      press(view, "Enter", {});
      expect(view.state.doc.firstChild?.type.name).toBe("paragraph");
      expect(view.state.doc.firstChild?.textContent).toBe("");
      expect(view.state.doc.child(1).toJSON()).toEqual(requirement?.toJSON());
      expect(view.state.selection.$from.parent.textContent).toBe("Show the leaves");
      expect(view.state.selection.$from.parentOffset).toBe(0);
    },
    { ...outline, blockSchema: serverBlockSchema }
  );
});

test.each([
  { where: "in the middle", from: 10, to: 10, prefix: "Show skip ", suffix: "leaves" },
  { where: "over selected words", from: 4, to: 10, prefix: "Show", suffix: "leaves" },
  { where: "at the end", from: 16, to: 16, prefix: "Show skip leaves", suffix: "" },
  { where: "over the entire title", from: 0, to: 16, prefix: "", suffix: "" },
])("Enter $where in a typed title opens a plain sibling", async ({ from, to, prefix, suffix }) => {
  await withMarksEditor(
    '::::callout{#outer}\nIntro\n\n:::requirement{#leaf}\nShow skip <span data-proof="comment" data-id="c1" data-by="user:alice">leaves</span>\n\nUse green ink\n:::\n\nAfter\n::::\n',
    ({ view, depths }) => {
      const { doc } = view.state;
      const callout = doc.child(0);
      const requirement = callout.child(1);
      const title = textBlock(doc, "Show skip leaves");
      expect(requirement.type.name).toBe("requirement");
      expect(markedText(title.node, "c1")).toBe("leaves");
      const start = title.pos + 1;
      view.dispatch(
        view.state.tr.setSelection(TextSelection.create(doc, start + from, start + to))
      );
      view.focus();
      const history = depths().yjs;

      expect(press(view, "Enter", {})).toBe(true);

      const next = view.state.doc.child(0);
      const host = next.child(from === 0 ? 2 : 1);
      expect(next.attrs).toEqual(callout.attrs);
      expect(next.childCount).toBe(4);
      expect(host.attrs).toEqual(requirement.attrs);
      expect(host.childCount).toBe(2);
      expect(host.child(0).attrs).toEqual(title.node.attrs);
      expect(host.child(0).textContent).toBe(prefix);
      expect(host.child(1).toJSON()).toEqual(requirement.child(1).toJSON());
      const added = next.child(from === 0 ? 1 : 2);
      expect(added.type.name).toBe("paragraph");
      expect(added.textContent).toBe(suffix);
      expect(markedText(added, "c1")).toBe(suffix);
      expect(markedText(host.child(0), "c1")).toBe(to === from && !suffix ? "leaves" : "");
      expect(blockIdOf(added)).toBeTruthy();
      expect(blockIdOf(added)).not.toBe(blockIdOf(title.node));
      expect(next.child(3).toJSON()).toEqual(callout.child(2).toJSON());
      expect(view.state.selection.$from.parent).toBe(added);
      expect(view.state.selection.$from.parentOffset).toBe(0);
      expect(depths().yjs).toBe(history + 1);
      press(view, "z", { ctrlKey: true });
      expect(view.state.doc.toJSON()).toEqual(doc.toJSON());
    },
    { ...outline, blockSchema: serverBlockSchema }
  );
});

test("Enter in a Reading title opens a sibling Reading inside the Decision", async () => {
  await withMarksEditor(
    "::::decision{#d1}\nWe chose.\n\n:::reading{#r1}\nFirst.\n\nRetain these notes.\n:::\n\n:::reading{#r2}\nSecond.\n:::\n::::\n",
    ({ view, depths }) => {
      caret(view, "First.", 3);
      const before = view.state.doc.toJSON();
      const history = depths().yjs;
      press(view, "Enter", {});
      const decision = view.state.doc.child(0);
      expect(decision.childCount).toBe(4);
      expect(blockIdOf(decision.child(1))).toBe("r1");
      expect(decision.child(1).child(0).textContent).toBe("Fir");
      expect(decision.child(1).child(1).textContent).toBe("Retain these notes.");
      expect(decision.child(2).type.name).toBe("reading");
      expect(decision.child(2).child(0).textContent).toBe("st.");
      expect(view.state.selection.$from.parent.textContent).toBe("st.");
      expect(view.state.selection.$from.parentOffset).toBe(0);
      expect(blockIdOf(decision.child(2))).toBeTruthy();
      expect(blockIdOf(decision.child(2))).not.toBe("r1");
      expect(blockIdOf(decision.child(3))).toBe("r2");
      expect(depths().yjs).toBe(history + 1);
      press(view, "z", { ctrlKey: true });
      expect(view.state.doc.toJSON()).toEqual(before);
    },
    { ...outline, blockSchema: serverBlockSchema }
  );
});

test("the typed title split leaves open question titles with their existing Enter behavior", async () => {
  await withMarksEditor(
    ":::ask{#a1}\nWhich option?\n\n- Option A\n- Option B\n:::\n",
    ({ view }) => {
      caret(view, "Which option?", 6);
      expect(splitOutlineRow(view.state)).toBeUndefined();
    },
    { ...outline, blockSchema: serverBlockSchema }
  );
});

test("Enter removes selected leading words and puts the blank row above the original ID", async () => {
  await withMarksEditor(
    "Young birch\n",
    ({ view }) => {
      const { doc } = view.state;
      const words = textBlock(doc, "Young birch");
      view.dispatch(
        view.state.tr.setSelection(TextSelection.create(doc, words.pos + 1, words.pos + 7))
      );
      view.focus();
      press(view, "Enter", {});
      expect(view.state.doc.child(0).textContent).toBe("");
      expect(view.state.doc.child(1).textContent).toBe("birch");
      expect(view.state.doc.child(1).attrs).toEqual(words.node.attrs);
    },
    outline
  );
});

test("deleting the last visible row lands on the preceding folded heading", async () => {
  await withMarksEditor(
    "# Garden\n\nPaths\n\n# Farm\n",
    ({ view }) => {
      caret(view, "Garden");
      press(view, "Escape", {});
      press(view, "o", {});
      press(view, "End", {});
      press(view, "Delete", {});
      expect(selected(view)).toEqual(["Garden"]);
      expect(view.dom.querySelector("h1")?.hasAttribute("data-outline-folded")).toBe(true);
    },
    outline
  );
});

test("moving a child within a typed row preserves the title and can be undone", async () => {
  await withMarksEditor(
    ":::requirement{#leaf}\nLeaves\n\nOak\n\nPine\n:::\n",
    ({ view, depths, ydoc }) => {
      caret(view, "Pine");
      press(view, "Escape", {});
      const before = view.state.doc.toJSON();
      const history = depths().yjs;
      let updates = 0;
      ydoc.on("update", () => updates++);
      press(view, "ArrowUp", { altKey: true, shiftKey: true });
      expect(view.state.doc.firstChild?.textContent).toBe("LeavesPineOak");
      expect(depths().yjs).toBe(history + 1);
      expect(updates).toBe(1);
      press(view, "u", {});
      expect(view.state.doc.toJSON()).toEqual(before);
      expect(selected(view)).toEqual(["Pine"]);
      expect(updates).toBe(2);
    },
    { ...outline, blockSchema: serverBlockSchema }
  );
});

test("folding a range skips its hidden rows when extending again", async () => {
  await withMarksEditor(
    "# Pines\n\nSaplings\n\n# Oaks\n",
    ({ view }) => {
      caret(view, "Pines");
      press(view, "Escape", {});
      press(view, "ArrowDown", { shiftKey: true });
      expect(selected(view)).toEqual(["Pines", "Saplings"]);
      press(view, "o", {});
      expect(selected(view)).toEqual(["Pines"]);
      press(view, "ArrowDown", { shiftKey: true });
      expect(selected(view)).toEqual(["Pines", "Oaks"]);
    },
    outline
  );
});

test("a writing-mode move stops at its section boundary and keeps the caret on a move", async () => {
  await withMarksEditor(
    "# Pines\n\nSaplings\n\nNeedles\n\n# Oaks\n",
    ({ view }) => {
      caret(view, "Saplings", 2);
      const before = view.state.doc;
      expect(press(view, "ArrowUp", { altKey: true, shiftKey: true })).toBe(false);
      expect(view.state.doc).toBe(before);
      expect(press(view, "ArrowDown", { altKey: true, shiftKey: true })).toBe(true);
      expect(view.state.doc.child(1).textContent).toBe("Needles");
      expect(view.state.selection.$from.parent.textContent).toBe("Saplings");
      expect(view.state.selection.$from.parentOffset).toBe(2);
    },
    outline
  );
});

test("moving a text range stops at its heading section boundary", async () => {
  await withMarksEditor(
    "# Pines\n\nSaplings\n\nNeedles\n\n# Oaks\n",
    ({ view }) => {
      const { doc } = view.state;
      const from = textBlock(doc, "Saplings").pos + 2;
      const to = textBlock(doc, "Needles").pos + 3;
      view.dispatch(view.state.tr.setSelection(TextSelection.create(doc, from, to)));
      view.focus();
      expect(press(view, "ArrowUp", { altKey: true, shiftKey: true })).toBe(false);
      expect(view.state.doc).toBe(doc);
      expect(view.state.selection).toMatchObject({ from, to });
    },
    outline
  );
});

test("Enter at the start of a heading opens a blank heading at its level", async () => {
  await withMarksEditor(
    "# Pines\n\n# Oaks\n",
    ({ view }) => {
      caret(view, "Oaks");
      const attrs = textBlock(view.state.doc, "Oaks").node.attrs;
      press(view, "Enter", {});
      expect(view.state.doc.child(1).type.name).toBe("heading");
      expect(view.state.doc.child(1).attrs.level).toBe(1);
      expect(view.state.doc.child(1).textContent).toBe("");
      expect(view.state.doc.child(2).attrs).toEqual(attrs);
      expect(view.state.selection.$from.parent).toBe(view.state.doc.child(2));
      expect(view.state.selection.$from.parentOffset).toBe(0);
    },
    outline
  );
});

test("indent keeps a folded heading's child heading inside its section", async () => {
  await withMarksEditor(
    "# Farm\n\n# Garden\n\n## Seedlings\n\nNeedles\n",
    ({ view }) => {
      caret(view, "Garden");
      press(view, "Escape", {});
      press(view, "o", {});
      press(view, "Tab", {});
      expect(textBlock(view.state.doc, "Garden").node.attrs.level).toBe(2);
      expect(textBlock(view.state.doc, "Seedlings").node.attrs.level).toBe(3);
      press(view, "j", {});
      expect(selected(view)).toEqual(["Garden"]);
    },
    outline
  );
});
