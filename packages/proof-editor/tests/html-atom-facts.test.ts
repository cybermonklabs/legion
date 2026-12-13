import { expect, test } from "bun:test";
import type { Node } from "@milkdown/kit/prose/model";
import { NodeSelection, Plugin, TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { suggestReplace } from "proof-sdk-upstream/src/editor/plugins/marks";
import { prosemirrorToYXmlFragment, ySyncPluginKey, yUndoPluginKey } from "y-prosemirror";
import * as Y from "yjs";
import { factAt, recordAtomTransfer, roleAt } from "../src/html-atom-facts";
import { createHeadlessProof } from "../src/lib-headless";
import { moveSelectedOutline } from "../src/outliner-structure";
import { domObserverOf } from "../src/progressive-build";
import { dispatchAsOwnUndoStep, separateUndoStep } from "../src/shared-undo";
import { runTableAction } from "../src/table-commands";
import { pressKey, typeText, withMarksEditor } from "./marks-editor";
import { drag, pastePlainText, withDomGlobals } from "./paste";
import { tableContext } from "./table-actions";
import { withTwoEditors } from "./two-editors";

const VALUES = ["<!--\nline\n-->", '<div\nclass="example">'] as const;

function atoms(doc: Node): { node: Node; pos: number }[] {
  const found: { node: Node; pos: number }[] = [];
  doc.descendants((node, pos) => {
    if (node.type.name === "html") found.push({ node, pos });
  });
  return found;
}

function select(view: EditorView, from: number, to = from): void {
  view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, from, to)));
  view.focus();
}

function removeWords(view: EditorView, index = 0): void {
  const { pos } = atoms(view.state.doc)[index]!;
  const $pos = view.state.doc.resolve(pos);
  view.dispatch(view.state.tr.delete($pos.start(), pos));
}

function expectInlineInput(view: EditorView, index = 0): void {
  const { node, pos } = atoms(view.state.doc)[index]!;
  expect(roleAt(view.state, pos)).toBe("inline");
  const value = node.attrs.value;
  const paragraph = view.state.doc.resolve(pos).parent;
  const holder = view.state.doc.resolve(pos).node(-1);
  const children = holder.childCount;
  select(view, pos);
  typeText(view, "Zed");
  const atom = atoms(view.state.doc)[index]!;
  expect(atom.node.attrs.value).toBe(value);
  expect(view.state.doc.resolve(atom.pos).parent.textContent).toBe(`Zed${paragraph.textContent}`);
  expect(view.state.doc.resolve(atom.pos).node(-1).childCount).toBe(children);
}

function expectFlowInput(view: EditorView, index = 0): void {
  const before = view.state.doc;
  const atom = atoms(before)[index]!;
  const $atom = before.resolve(atom.pos);
  const paragraph = $atom.parent;
  const paragraphIndex = $atom.index(0);
  expect($atom.depth).toBe(1);
  expect(paragraph.type.name).toBe("paragraph");
  expect(paragraph.childCount).toBe(1);
  expect(atom.node.attrs.value).toBe(VALUES[0]);
  const preceding = before.children.slice(0, paragraphIndex).map((node) => node.toJSON());
  const following = before.children.slice(paragraphIndex + 1).map((node) => node.toJSON());
  select(view, atom.pos);
  view.dispatch(view.state.tr.setStoredMarks([view.state.schema.marks.strong!.create()]));
  typeText(view, "Fallback");
  const after = view.state.doc;
  const words = after.child(paragraphIndex);
  expect(after.childCount).toBe(before.childCount + 1);
  expect(words.type.name).toBe("paragraph");
  expect(words.childCount).toBe(1);
  expect(words.textContent).toBe("Fallback");
  expect(words.firstChild!.marks.map((mark) => mark.type.name)).toEqual(["strong"]);
  expect(after.child(paragraphIndex + 1).toJSON()).toEqual(paragraph.toJSON());
  expect(after.children.slice(0, paragraphIndex).map((node) => node.toJSON())).toEqual(preceding);
  expect(after.children.slice(paragraphIndex + 2).map((node) => node.toJSON())).toEqual(following);
  expect(view.state.selection.$from.parent).toBe(words);
  expect(view.state.selection.$from.parentOffset).toBe("Fallback".length);
}

function reconfigure(view: EditorView): void {
  view.updateState(view.state.reconfigure({ plugins: [...view.state.plugins, new Plugin({})] }));
}

type ClipboardPayload = ReadonlyMap<string, string>;
const SOURCE_MIME = "application/x-legion-html-source";

function copyOperation(view: EditorView, kind: "copy" | "cut" = "copy") {
  const clipboardData = new window.DataTransfer();
  const event = new window.ClipboardEvent(kind, {
    clipboardData,
    bubbles: true,
    cancelable: true,
  });
  view.dispatchEvent(event);
  return {
    prevented: event.defaultPrevented,
    payload: new Map<string, string>(
      Array.from(clipboardData.types, (type): [string, string] => [
        type,
        clipboardData.getData(type),
      ])
    ),
  };
}

function pasteOperation(view: EditorView, payload: ClipboardPayload): void {
  const clipboardData = new window.DataTransfer();
  for (const [type, value] of payload) clipboardData.setData(type, value);
  const event = new window.ClipboardEvent("paste", { clipboardData, cancelable: true });
  withDomGlobals(["HTMLElement", "CSSStyleRule"], () => view.dispatchEvent(event));
  expect(event.defaultPrevented).toBe(true);
}

function selectTarget(view: EditorView): void {
  let target: { node: Node; pos: number } | undefined;
  view.state.doc.descendants((node, pos) => {
    if (node.isTextblock && node.textContent === "Target") target = { node, pos };
  });
  if (!target) throw new Error("Missing clipboard target paragraph");
  select(view, target.pos + 1, target.pos + 1 + target.node.content.size);
}

async function withPopoverGlobals(run: () => Promise<void>): Promise<void> {
  const names = ["cancelAnimationFrame", "getComputedStyle", "requestAnimationFrame"] as const;
  const previous = names.map(
    (key) => [key, Object.getOwnPropertyDescriptor(globalThis, key)] as const
  );
  for (const key of names) {
    Object.defineProperty(globalThis, key, {
      configurable: true,
      writable: true,
      value: (...args: unknown[]) => {
        const method = Reflect.get(globalThis.window, key) as (...args: unknown[]) => unknown;
        return method.apply(globalThis.window, args);
      },
    });
  }
  try {
    await run();
  } finally {
    for (const [key, descriptor] of previous) {
      if (descriptor === undefined) Reflect.deleteProperty(globalThis, key);
      else Object.defineProperty(globalThis, key, descriptor);
    }
  }
}

for (const undo of ["local", "shared"] as const) {
  test(`HTML roles follow their exact occurrences (${undo})`, async () => {
    for (const value of VALUES) {
      await withMarksEditor(
        "",
        ({ handle, view }) => {
          handle.setMarkdown(
            `- Parent\n  - Words ${value.replaceAll("\n", "\n    ")}\n\n    Tail\n- Other`
          );
          separateUndoStep(view);
          const initial = atoms(view.state.doc)[0]!;
          const words = view.state.doc.resolve(initial.pos).start();
          view.dispatch(
            view.state.tr.addMark(
              words,
              initial.pos + initial.node.nodeSize,
              view.state.schema.marks.strong!.create()
            )
          );
          removeWords(view);
          separateUndoStep(view);
          select(view, atoms(view.state.doc)[0]!.pos);
          pressKey(view, "Shift-Tab");
          expectInlineInput(view);
          pressKey(view, "Mod-z");
          pressKey(view, "Mod-z");
          pressKey(view, "Mod-Shift-z");
          expectInlineInput(view);
        },
        { proofMarks: false, undo }
      );

      await withMarksEditor(
        "",
        ({ handle, view }) => {
          handle.setMarkdown(`Words ${value}\n\nOther`);
          removeWords(view);
          separateUndoStep(view);
          select(view, atoms(view.state.doc)[0]!.pos);
          const moved = moveSelectedOutline(view.state, 1);
          expect(moved).toBeDefined();
          dispatchAsOwnUndoStep(view, moved!);
          pressKey(view, "Mod-z");
          pressKey(view, "Mod-Shift-z");
          expectInlineInput(view);
        },
        { proofMarks: false, undo }
      );

      await withMarksEditor(
        "",
        ({ handle, view }) => {
          handle.setMarkdown(`Words ${value}\n\nTarget`);
          removeWords(view);
          separateUndoStep(view);
          const atom = atoms(view.state.doc)[0]!;
          view.dispatch(view.state.tr.setSelection(NodeSelection.create(view.state.doc, atom.pos)));
          const transfer = new window.DataTransfer();
          withDomGlobals(["HTMLElement", "DragEvent"], () => {
            drag(view, "dragstart", transfer, { inside: atom.pos, pos: atom.pos });
            drag(view, "drop", transfer, { inside: -1, pos: view.state.doc.content.size - 1 });
          });
          Reflect.deleteProperty(view, "posAtCoords");
          pressKey(view, "Mod-z");
          expectInlineInput(view);
        },
        { proofMarks: false, undo }
      );
    }
    await withMarksEditor(
      "",
      ({ handle, view }) => {
        handle.setMarkdown(`Words ${VALUES[0]}\n\nOther`);
        select(view, atoms(view.state.doc)[0]!.pos);
        pressKey(view, "Enter");
        expectInlineInput(view);
      },
      { proofMarks: false, undo }
    );
    await withMarksEditor(
      "",
      ({ handle, view }) => {
        handle.setMarkdown(`Words\n\n${VALUES[0]}\n\nOther`);
        separateUndoStep(view);
        select(view, atoms(view.state.doc)[0]!.pos);
        pressKey(view, "Backspace");
        expect(roleAt(view.state, atoms(view.state.doc)[0]!.pos)).toBe("flow");
        pressKey(view, "Mod-z");
        const restored = atoms(view.state.doc)[0]!;
        expect(roleAt(view.state, restored.pos)).toBe("flow");
        select(view, restored.pos);
        typeText(view, "Flow");
        expect(view.state.doc.child(1).textContent).toBe("Flow");
        expect(view.state.doc.child(2).firstChild?.attrs.value).toBe(VALUES[0]);
      },
      { proofMarks: false, undo }
    );
  });

  test(`equal HTML values keep distinct roles (${undo})`, async () => {
    await withMarksEditor(
      "",
      ({ handle, view }) => {
        const value = VALUES[0];
        handle.setMarkdown(`${value}\n\nWords ${value}\n\nOther`);
        expect(atoms(view.state.doc).map(({ pos }) => roleAt(view.state, pos))).toEqual([
          "flow",
          "inline",
        ]);
        removeWords(view, 1);
        separateUndoStep(view);
        const inline = atoms(view.state.doc)[1]!;
        view.dispatch(view.state.tr.delete(inline.pos, inline.pos + inline.node.nodeSize));
        separateUndoStep(view);
        view.dispatch(view.state.tr.insertText("!", view.state.doc.content.size - 1));
        pressKey(view, "Mod-z");
        pressKey(view, "Mod-z");
        expectInlineInput(view, 1);
        pressKey(view, "Mod-z");
        pressKey(view, "Mod-Shift-z");
        expect(atoms(view.state.doc).map(({ node }) => node.attrs.value)).toEqual([value, value]);
        select(view, atoms(view.state.doc)[0]!.pos);
        typeText(view, "Flow");
        expect(view.state.doc.child(0).textContent).toBe("Flow");
        expect(view.state.doc.child(1).firstChild?.attrs.value).toBe(value);
        const changed = atoms(view.state.doc)[1]!;
        view.dispatch(view.state.tr.setNodeAttribute(changed.pos, "value", "<span>changed</span>"));
        expect(atoms(view.state.doc)[0]!.node.attrs.value).toBe(value);
        expect(roleAt(view.state, atoms(view.state.doc)[1]!.pos)).toBe("unknown");
      },
      { proofMarks: false, undo }
    );
  });
}

test("HTML source roles survive clipboard fitting and reconstruction", async () => {
  await withMarksEditor(
    "",
    ({ handle, view }) => {
      const value = VALUES[0];
      withDomGlobals(["HTMLElement", "CSSStyleRule"], () => {
        pastePlainText(view, `Words ${value}`);
      });
      removeWords(view);
      expectInlineInput(view);
      handle.setMarkdown(`Words ${value}`);
      const atom = atoms(view.state.doc)[0]!;
      select(view, atom.pos, atom.pos + 1);
      const copied = copyOperation(view);
      expect(copied.prevented).toBe(true);
      select(view, view.state.doc.content.size - 1);
      pasteOperation(view, copied.payload);
      expect(atoms(view.state.doc)).toHaveLength(2);
      expect(roleAt(view.state, atoms(view.state.doc)[1]!.pos)).toBe("inline");
      removeWords(view);
      expectInlineInput(view);
    },
    { proofMarks: false }
  );
});

test("shared history restores occurrence roles after plugin view recreation", async () => {
  await withTwoEditors(
    `Words ${VALUES[0]}\n\nOther`,
    async ({ alice, aliceDoc, aliceHandle, sync }) => {
      removeWords(alice);
      separateUndoStep(alice);
      reconfigure(alice);
      const atom = atoms(alice.state.doc)[0]!;
      alice.dispatch(alice.state.tr.delete(atom.pos, atom.pos + 1));
      reconfigure(alice);
      pressKey(alice, "Mod-z");
      expectInlineInput(alice);
      pressKey(alice, "Mod-z");
      pressKey(alice, "Mod-Shift-z");
      sync();
      expect(atoms(alice.state.doc)[0]!.node.attrs.value).toBe(VALUES[0]);
      const manager = yUndoPluginKey.getState(alice.state)?.undoManager as Y.UndoManager;
      await aliceHandle.destroy();
      const depth = manager.undoStack.length;
      const first = aliceDoc.getXmlFragment("prosemirror").get(0) as Y.XmlElement;
      aliceDoc.transact(() => first.setAttribute("blockId", "after-destroy"), ySyncPluginKey);
      expect(manager.undoStack).toHaveLength(depth);
    },
    { proofMarks: false, undo: "shared" }
  );
});

test("remote redraw keeps established roles and classifies only arriving occurrences", async () => {
  await withTwoEditors(
    `${VALUES[0]}\n\nWords ${VALUES[0]}\n\nOther`,
    ({ alice, bob, aliceDoc, sync, aliceHandle }) => {
      removeWords(alice, 1);
      sync();
      let updates = 0;
      let correctiveWrites = 0;
      const onUpdate = (_update: Uint8Array, origin: unknown) => {
        updates += 1;
        if (origin === ySyncPluginKey) correctiveWrites += 1;
      };
      aliceDoc.on("update", onUpdate);
      bob.dispatch(bob.state.tr.insertText("Peer", bob.state.doc.content.size - 1));
      sync();
      expect(correctiveWrites).toBe(0);
      const afterArrival = updates;
      aliceHandle.getMarkdown();
      select(alice, atoms(alice.state.doc)[1]!.pos);
      expect(updates).toBe(afterArrival);
      expectInlineInput(alice, 1);
      select(alice, atoms(alice.state.doc)[0]!.pos);
      typeText(alice, "Flow");
      expect(alice.state.doc.child(0).textContent).toBe("Flow");
      expect(alice.state.doc.child(1).firstChild?.attrs.value).toBe(VALUES[0]);
      aliceDoc.off("update", onUpdate);
    },
    { proofMarks: false, undo: "shared" }
  );
});

test("local reconstruction preserves only explicit occurrence transfers", async () => {
  await withMarksEditor(
    "",
    ({ handle, view }) => {
      handle.setMarkdown(`Words ${VALUES[0]}\n\nOther`);
      removeWords(view);
      const original = atoms(view.state.doc)[0]!;
      const fact = factAt(view.state, original.pos)!;
      const paragraph = view.state.doc.resolve(original.pos).parent;
      const start = view.state.doc.resolve(original.pos).before();
      const end = start + paragraph.nodeSize;
      const tr = view.state.tr.insert(
        view.state.doc.content.size,
        paragraph.copy(paragraph.content)
      );
      recordAtomTransfer(tr, {
        source: { step: 0, from: start, to: end },
        destination: {
          step: 0,
          from: view.state.doc.content.size,
          to: view.state.doc.content.size + paragraph.nodeSize,
        },
        copy: true,
      });
      view.dispatch(tr);
      const copied = atoms(view.state.doc)[1]!;
      expect(roleAt(view.state, copied.pos)).toBe("inline");
      expect(factAt(view.state, copied.pos)?.token).not.toBe(fact.token);
      expectInlineInput(view, 1);
      const first = atoms(view.state.doc)[0]!;
      view.dispatch(view.state.tr.replaceWith(first.pos, first.pos + 1, first.node));
      expect(roleAt(view.state, first.pos)).toBe("unknown");
    },
    { proofMarks: false }
  );
});

test("standalone suggestion acceptance preserves parsed source roles", async () => {
  await withPopoverGlobals(async () => {
    await withMarksEditor(
      "Replace\n\nOther",
      ({ view }) => {
        const suggestion = suggestReplace(view, "Replace", "alice", `Words ${VALUES[0]}`, {
          from: 1,
          to: 8,
        });
        expect(suggestion).not.toBeNull();
        const browser = window as unknown as { proof: { markAccept(id: string): boolean } };
        const proof = browser.proof;
        expect(proof.markAccept(suggestion!.id)).toBe(true);
        removeWords(view);
        expectInlineInput(view);
      },
      { onMarkClick: undefined, onMarkHover: undefined }
    );
    const actions: string[] = [];
    await withMarksEditor(
      "Replace\n\nOther",
      ({ view }) => {
        const suggestion = suggestReplace(view, "Replace", "alice", `Words ${VALUES[0]}`, {
          from: 1,
          to: 8,
        });
        const before = view.state.doc;
        const browser = window as unknown as { proof: { markAccept(id: string): boolean } };
        const proof = browser.proof;
        expect(proof.markAccept(suggestion!.id)).toBe(true);
        expect(actions).toEqual(["accept"]);
        expect(view.state.doc).toBe(before);
      },
      {
        onMarkClick: undefined,
        onMarkHover: undefined,
        onMarkAction: (action) => {
          actions.push(action.kind);
        },
      }
    );
  });
});

test("DOM read-back replacement keeps the live HTML occurrence and its history", async () => {
  await withMarksEditor(
    "",
    ({ handle, view }) => {
      handle.setMarkdown(`Words ${VALUES[0]} Tail`);
      separateUndoStep(view);
      const paragraph = view.dom.firstChild!;
      withDomGlobals(["getComputedStyle"], () => {
        globalThis.getComputedStyle = window.getComputedStyle.bind(window);
        paragraph.firstChild!.nodeValue = "New ";
        paragraph.lastChild!.nodeValue = " End";
        domObserverOf(view).flush();
      });
      expect(view.state.doc.textContent).toBe("New  End");
      expect(roleAt(view.state, atoms(view.state.doc)[0]!.pos)).toBe("inline");
      pressKey(view, "Mod-z");
      pressKey(view, "Mod-Shift-z");
      removeWords(view);
      expectInlineInput(view);
    },
    { proofMarks: false }
  );
});

test("table header reconstruction keeps each inline role through Undo and Redo", async () => {
  const engine = await createHeadlessProof();
  const parsed = engine.parseMarkdown("Peer\n\n| Header |\n| --- |\n| Body |\n| Last |");
  const table = parsed.child(1);
  const row = table.child(1);
  const cell = row.child(0);
  const paragraph = cell.child(0);
  const inline = parsed.type.schema.nodes.html!.create({ value: VALUES[0] });
  const body = row.copy(
    row.content.replaceChild(
      0,
      cell.copy(cell.content.replaceChild(0, paragraph.copy(paragraph.content.addToStart(inline))))
    )
  );
  const doc = parsed.copy(
    parsed.content.replaceChild(1, table.copy(table.content.replaceChild(1, body)))
  );
  const ydoc = new Y.Doc();
  prosemirrorToYXmlFragment(doc, ydoc.getXmlFragment("prosemirror"));
  try {
    await withMarksEditor(
      ydoc,
      ({ view }) => {
        select(view, view.state.doc.child(0).nodeSize + 4);
        expect(runTableAction(view, tableContext(view), "delete-row")).toBe(true);
        expect(roleAt(view.state, atoms(view.state.doc)[0]!.pos)).toBe("inline");
        pressKey(view, "Mod-z");
        pressKey(view, "Mod-Shift-z");
        expect(roleAt(view.state, atoms(view.state.doc)[0]!.pos)).toBe("inline");
      },
      { proofMarks: false }
    );
  } finally {
    ydoc.destroy();
  }
});

test("new remote atoms use arriving holders without a corrective write", async () => {
  await withTwoEditors(
    "Words\n\nOther",
    ({ alice, bob, aliceDoc, sync }) => {
      let corrections = 0;
      const onUpdate = (_update: Uint8Array, origin: unknown) => {
        if (origin === ySyncPluginKey) corrections += 1;
      };
      aliceDoc.on("update", onUpdate);
      const html = bob.state.schema.nodes.html!;
      const paragraph = bob.state.schema.nodes.paragraph!;
      bob.dispatch(bob.state.tr.insert(3, html.create({ value: VALUES[0] })));
      sync();
      expect(roleAt(alice.state, atoms(alice.state.doc)[0]!.pos)).toBe("inline");
      bob.dispatch(
        bob.state.tr.insert(
          bob.state.doc.content.size,
          paragraph.create(null, html.create({ value: VALUES[0] }))
        )
      );
      sync();
      expect(atoms(alice.state.doc).map(({ pos }) => roleAt(alice.state, pos))).toEqual([
        "inline",
        "flow",
      ]);
      expect(corrections).toBe(0);
      aliceDoc.off("update", onUpdate);
    },
    { proofMarks: false, undo: "shared" }
  );
});

for (const undo of ["local", "shared"] as const) {
  for (const operation of ["copy", "cut"] as const) {
    test(`clipboard ${operation} restores inline source roles with fresh tokens on repeated paste (${undo})`, async () => {
      await withMarksEditor(
        "",
        ({ handle, view }) => {
          handle.setMarkdown(`Words ${VALUES[0]}\n\nTarget`);
          separateUndoStep(view);
          const source = atoms(view.state.doc)[0]!;
          const sourceToken = factAt(view.state, source.pos)!.token;
          select(view, source.pos, source.pos + source.node.nodeSize);
          const native = view.serializeForClipboard(view.state.selection.content());
          const copied = copyOperation(view, operation);
          expect(copied.prevented).toBe(true);
          expect(copied.payload.get("text/html")).toBe(native.dom.innerHTML);
          expect(copied.payload.get("text/plain")).toBe(native.text);
          if (operation === "cut") {
            expect(atoms(view.state.doc)).toHaveLength(0);
            pressKey(view, "Mod-z");
            expect(roleAt(view.state, atoms(view.state.doc)[0]!.pos)).toBe("inline");
          }
          const tokens = new Set([sourceToken]);
          for (let repeat = 0; repeat < 2; repeat++) {
            if (repeat) {
              view.dispatch(
                view.state.tr.insert(
                  view.state.doc.content.size,
                  view.state.schema.nodes.paragraph!.create(null, view.state.schema.text("Target"))
                )
              );
            }
            selectTarget(view);
            separateUndoStep(view);
            pasteOperation(view, copied.payload);
            const pasted = atoms(view.state.doc).at(-1)!;
            expect(pasted.node.attrs.value).toBe(VALUES[0]);
            expect(roleAt(view.state, pasted.pos)).toBe("inline");
            const token = factAt(view.state, pasted.pos)!.token;
            expect(tokens.has(token)).toBe(false);
            tokens.add(token);
            separateUndoStep(view);
            expectInlineInput(view, atoms(view.state.doc).length - 1);
            pressKey(view, "Mod-z");
            pressKey(view, "Mod-z");
            pressKey(view, "Mod-Shift-z");
            expect(roleAt(view.state, atoms(view.state.doc).at(-1)!.pos)).toBe("inline");
          }
        },
        { proofMarks: false, undo }
      );
    });
  }
}

test("clipboard snapshots do not follow source value edits or plugin view recreation", async () => {
  await withMarksEditor(
    "",
    ({ handle, view }) => {
      handle.setMarkdown(`Words ${VALUES[0]}\n\nTarget`);
      const source = atoms(view.state.doc)[0]!;
      select(view, source.pos, source.pos + 1);
      const copied = copyOperation(view);
      view.dispatch(view.state.tr.setNodeAttribute(source.pos, "value", "<span>changed</span>"));
      reconfigure(view);
      selectTarget(view);
      pasteOperation(view, copied.payload);
      const pasted = atoms(view.state.doc).at(-1)!;
      expect(pasted.node.attrs.value).toBe(VALUES[0]);
      expectInlineInput(view, atoms(view.state.doc).length - 1);
    },
    { proofMarks: false }
  );
});

for (const invalid of ["absent", "foreign", "mismatched", "stale"] as const) {
  test(`clipboard ${invalid} source metadata uses the arriving holder`, async () => {
    await withMarksEditor(
      "",
      ({ handle, view }) => {
        handle.setMarkdown(`Words ${VALUES[0]}\n\nTarget`);
        const source = atoms(view.state.doc)[0]!;
        select(view, source.pos, source.pos + 1);
        const payload = new Map(copyOperation(view).payload);
        if (invalid === "absent") payload.delete(SOURCE_MIME);
        else if (invalid === "foreign") payload.set(SOURCE_MIME, "foreign-source-handle");
        else if (invalid === "mismatched") payload.set("text/plain", "different clipboard text");
        else {
          const start = view.state.doc.resolve(source.pos).start();
          select(view, start, source.pos);
          copyOperation(view);
        }
        selectTarget(view);
        pasteOperation(view, payload);
        const pasted = atoms(view.state.doc).at(-1)!;
        expect(pasted.node.attrs.value).toBe(VALUES[0]);
        expectFlowInput(view, atoms(view.state.doc).length - 1);
      },
      { proofMarks: false }
    );
  });
}

test("read-only cut leaves both the document and the previous copy operation intact", async () => {
  await withMarksEditor(
    "",
    ({ handle, view }) => {
      handle.setMarkdown(`Words ${VALUES[0]}\n\nTarget`);
      const source = atoms(view.state.doc)[0]!;
      select(view, source.pos, source.pos + 1);
      const copied = copyOperation(view);
      const before = view.state.doc;
      handle.setAccess("read");
      const cut = copyOperation(view, "cut");
      expect(cut.prevented).toBe(false);
      expect(view.state.doc).toBe(before);
      handle.setAccess("edit");
      selectTarget(view);
      pasteOperation(view, copied.payload);
      expectInlineInput(view, atoms(view.state.doc).length - 1);
    },
    { proofMarks: false }
  );
});

test("clipboard handles become inert when their owning editor is destroyed", async () => {
  let payload: ClipboardPayload = new Map();
  await withMarksEditor(
    "",
    ({ handle, view }) => {
      handle.setMarkdown(`Words ${VALUES[0]}`);
      const source = atoms(view.state.doc)[0]!;
      select(view, source.pos, source.pos + 1);
      payload = copyOperation(view).payload;
    },
    { proofMarks: false }
  );
  await withMarksEditor(
    "Target",
    ({ view }) => {
      selectTarget(view);
      pasteOperation(view, payload);
      expectFlowInput(view);
    },
    { proofMarks: false }
  );
});

test("clipboard equal-valued occurrences keep different captured roles", async () => {
  await withMarksEditor(
    "",
    ({ handle, view }) => {
      handle.setMarkdown(`${VALUES[0]}\n\nWords ${VALUES[0]}\n\nTarget`);
      removeWords(view, 1);
      const source = atoms(view.state.doc);
      select(view, source[0]!.pos, source[1]!.pos + source[1]!.node.nodeSize);
      const copied = copyOperation(view);
      selectTarget(view);
      pasteOperation(view, copied.payload);
      expect(atoms(view.state.doc).map(({ pos }) => roleAt(view.state, pos))).toEqual([
        "flow",
        "inline",
        "flow",
        "inline",
      ]);
      expectInlineInput(view, 3);
    },
    { proofMarks: false }
  );
});

test("clipboard source roles rebind to a second editor's newly parsed nodes", async () => {
  await withTwoEditors(
    `Words ${VALUES[0]}\n\nTarget`,
    ({ alice, bob }) => {
      const source = atoms(alice.state.doc)[0]!;
      select(alice, source.pos, source.pos + source.node.nodeSize);
      const copied = copyOperation(alice);
      selectTarget(bob);
      pasteOperation(bob, copied.payload);
      expectInlineInput(bob, atoms(bob.state.doc).length - 1);
    },
    { proofMarks: false }
  );
});
