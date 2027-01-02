import { expect, test } from "bun:test";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { NodeSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import * as Y from "yjs";
import { holdersOf, selectItem } from "../tests/block-id-paste-fixture";
import { pressKey, typeText } from "../tests/marks-editor";
import { drag, endOfText, placeCaret, pointerBelow, withHTMLElementGlobal } from "../tests/paste";
import { RELAY, SHARED_UNDO, withTwoEditors } from "../tests/two-editors";
import { blockIdOf } from "./editor/schema/block-ids";
import {
  collectOutlineMoveUpdate,
  type OutlineMoveRecord,
  registerOutlineMoveCapture,
} from "./move-capture";
import { readMovedElements } from "./move-snapshot";

const MARKDOWN = [
  "1. m1",
  "2. m2",
  "",
  "   ---",
  "",
  "   > q1",
  "3. m3",
  "",
  "- [ ] t1",
  "- [x] t2",
  "",
  "```",
  "code",
  "```",
  "",
  "> q2",
  ">",
  "> - z1",
  "> - z2",
  "",
  "---",
  "",
  "see ![p](https://example.com/p.png)![q](https://example.com/q.png) end",
  "",
].join("\n");

const TASKS = [
  { text: "t1", checked: false, checkboxLabel: "Mark task as complete" },
  { text: "t2", checked: true, checkboxLabel: "Mark task as incomplete" },
] as const;

function useServerListAttributes(server: Y.Doc): void {
  for (const list of server.getXmlFragment("prosemirror").toArray()) {
    if (!(list instanceof Y.XmlElement) || list.nodeName !== "ordered_list") continue;
    for (const item of list.toArray()) {
      if (!(item instanceof Y.XmlElement) || item.nodeName !== "list_item") continue;
      item.setAttribute("label", "•");
      item.setAttribute("listType", "bullet");
    }
  }
}

function idOf(node: ProseMirrorNode): string {
  const id = blockIdOf(node);
  if (id === null) throw new Error(`${node.type.name} has no block ID`);
  return id;
}

interface Task {
  text: string;
  checked: boolean;
  checkboxLabel: string;
  rowId: string;
  paragraphId: string;
}

function taskWithIds(list: ProseMirrorNode, index: number): Task {
  const item = list.child(index);
  return { ...TASKS[index], rowId: idOf(item), paragraphId: idOf(item.child(0)) };
}

type TaskList = { id: string; tasks: readonly Task[] };

function expectTaskLayout(
  view: EditorView,
  lists: readonly TaskList[],
  stage: string,
  surroundedByParagraphs = false
): void {
  const { doc } = view.state;
  expect(
    doc.children.map((node) => node.type.name),
    `${stage}: top-level blocks`
  ).toEqual([
    surroundedByParagraphs ? "paragraph" : "ordered_list",
    ...lists.map(() => "bullet_list"),
    ...(surroundedByParagraphs ? [] : ["code_block", "blockquote", "hr"]),
    "paragraph",
  ]);
  for (const [index, { id, tasks }] of lists.entries()) {
    const list = doc.child(index + 1);
    expect(list.attrs.blockId, `${stage}: list wrapper ID`).toBe(id);
    expect(holdersOf(doc, id), `${stage}: list wrapper ID occurs once`).toHaveLength(1);
    expect(list.childCount, `${stage}: rows in list`).toBe(tasks.length);
    for (const [rowIndex, task] of tasks.entries()) {
      const row = list.child(rowIndex);
      expect(row.type.name, `${stage}: ${task.text} is a list item`).toBe("list_item");
      expect(row.attrs, `${stage}: ${task.text} identity and task attributes`).toMatchObject({
        blockId: task.rowId,
        checked: task.checked,
        label: "•",
        listType: "bullet",
      });
      expect(holdersOf(doc, task.rowId), `${stage}: ${task.text} row ID occurs once`).toHaveLength(
        1
      );
      expect(
        row.children.map((node) => node.type.name),
        `${stage}: ${task.text} children`
      ).toEqual(["paragraph"]);
      expect(row.child(0).attrs.blockId, `${stage}: ${task.text} paragraph ID`).toBe(
        task.paragraphId
      );
      expect(
        holdersOf(doc, task.paragraphId),
        `${stage}: ${task.text} paragraph ID occurs once`
      ).toHaveLength(1);
    }
  }
  const checkboxes = Array.from(
    view.dom.querySelectorAll<HTMLInputElement>("input[data-task-checkbox]")
  );
  expect(
    checkboxes.map((checkbox) => [checkbox.checked, checkbox.getAttribute("aria-label")]),
    `${stage}: task checkbox order and labels`
  ).toEqual(lists.flatMap(({ tasks }) => tasks.map((task) => [task.checked, task.checkboxLabel])));
}

function expectText(doc: ProseMirrorNode, lists: readonly TaskList[], stage: string): void {
  expect(
    lists.map((_, index) => doc.child(index + 1).children.map((row) => row.textContent)),
    `${stage}: exact task text in order`
  ).toEqual(lists.map(({ tasks }) => tasks.map(({ text }) => text)));
}

function dragAboveTaskList(view: EditorView, task: Task): void {
  view.focus();
  selectItem(view, task.text);
  const { doc, selection } = view.state;
  const { clientY } = pointerBelow(view, 0);
  const dataTransfer = new window.DataTransfer();
  const originalHitTest = view.posAtCoords;
  try {
    withHTMLElementGlobal(() => {
      drag(view, "dragstart", dataTransfer, { inside: selection.from, pos: selection.from + 1 });
      expect(view.dragging?.move, "the selected task started an in-editor move").toBe(true);
      const drop = drag(
        view,
        "drop",
        dataTransfer,
        { inside: -1, pos: doc.child(0).nodeSize },
        clientY
      );
      expect(drop.defaultPrevented, "the editor consumed the drop above the task list").toBe(true);
    });
  } finally {
    view.posAtCoords = originalHitTest;
  }
}

function dropAtFirstItem(view: EditorView, task: Task): void {
  const originalDrop = view.props.handleDrop;
  view.setProps({
    handleDrop(active, _event, slice, moved) {
      expect(moved).toBe(true);
      expect(slice.content.firstChild?.attrs.blockId).toBe(task.rowId);
      const { doc, tr } = active.state;
      const at = doc.child(0).nodeSize + 1;
      tr.deleteSelection();
      tr.insert(at, slice.content);
      active.dispatch(tr.setSelection(NodeSelection.create(tr.doc, at)).setMeta("uiEvent", "drop"));
      return true;
    },
  });
  try {
    dragAboveTaskList(view, task);
  } finally {
    view.setProps({ handleDrop: originalDrop });
  }
}

function captureOperation(doc: Y.Doc, stage: string, perform: () => void) {
  const captured: { update: Uint8Array; record: OutlineMoveRecord | undefined }[] = [];
  const leaked: Uint8Array[] = [];
  const observe = (update: Uint8Array) => {
    if (!collectOutlineMoveUpdate(doc, update)) leaked.push(update);
  };
  const stop = registerOutlineMoveCapture(doc, (update, record) =>
    captured.push({ update, record })
  );
  doc.on("update", observe);
  try {
    perform();
  } finally {
    doc.off("update", observe);
    stop();
  }
  expect(leaked, `${stage} released no individual update`).toEqual([]);
  expect(captured, `${stage} made one captured operation`).toHaveLength(1);
  return captured[0];
}

for (const movedIndex of [0, 1]) {
  test(`native drag out of the list captures both XML owners for task ${movedIndex + 1}`, async () => {
    await withTwoEditors(
      MARKDOWN,
      ({ alice: mover, aliceDoc: moverDoc, bob: reader, bobDoc: readerDoc, server, sync }) => {
        sync();
        const baseline = Y.encodeStateAsUpdate(server);
        expect(mover.state.doc.toJSON()).toEqual(reader.state.doc.toJSON());
        const sourceList = mover.state.doc.child(1);
        const sourceId = idOf(sourceList);
        const tasks = [taskWithIds(sourceList, 0), taskWithIds(sourceList, 1)];
        const moved = tasks[movedIndex];
        const stayed = tasks[1 - movedIndex];
        const before = [{ id: sourceId, tasks }];
        expectTaskLayout(mover, before, "before the drag");
        expectText(mover.state.doc, before, "before the drag");

        const { update, record } = captureOperation(moverDoc, "the native drag", () => {
          dragAboveTaskList(mover, moved);
        });
        expect(record?.source.map(({ blockId }) => blockId)).toContain(moved.rowId);
        expect(record?.source.map(({ blockId }) => blockId)).toContain(moved.paragraphId);
        const oldText = record?.source.find(({ blockId }) => blockId === moved.paragraphId);
        const newText = record?.destination.find(({ blockId }) => blockId === moved.paragraphId);
        expect(oldText?.kind).toBe("paragraph");
        expect(oldText?.textSlots).toHaveLength(1);
        expect(newText?.textSlots).toHaveLength(1);
        expect(oldText?.textSlots[0].runs).toHaveLength(1);
        expect(newText?.textSlots[0].runs).toHaveLength(1);
        expect(newText?.textSlots[0].owner).not.toEqual(oldText?.textSlots[0].owner);

        const newListId = idOf(mover.state.doc.child(1));
        expect(newListId, "the dragged item gets its own list wrapper").not.toBe(sourceId);
        const after = [
          { id: newListId, tasks: [moved] },
          { id: sourceId, tasks: [stayed] },
        ];
        expectTaskLayout(mover, after, "mover after the drag");
        expectText(mover.state.doc, after, "mover after the drag");
        expectTaskLayout(reader, before, "reader with the update held");
        expect(Y.encodeStateAsUpdate(server)).toEqual(baseline);

        Y.applyUpdate(server, update, RELAY);
        Y.applyUpdate(readerDoc, Y.encodeStateAsUpdate(server), RELAY);
        expectTaskLayout(reader, after, "reader after the captured update");
        expectText(reader.state.doc, after, "reader after the captured update");
        expect(mover.state.doc.toJSON()).toEqual(reader.state.doc.toJSON());

        const peerText = `${moved.text} pear`;
        placeCaret(reader, endOfText(reader.state.doc, moved.text));
        typeText(reader, " pear");
        const peerEdit = Y.encodeStateAsUpdate(readerDoc, Y.encodeStateVector(server));
        Y.applyUpdate(server, peerEdit, RELAY);
        Y.applyUpdate(moverDoc, peerEdit, RELAY);
        expect(mover.state.doc.child(1).textContent).toBe(peerText);

        const inverse = captureOperation(moverDoc, "the native drag's Undo", () => {
          mover.focus();
          expect(pressKey(mover, "Mod-z").defaultPrevented).toBe(true);
        });
        expect(inverse.record?.source.map(({ blockId }) => blockId)).toContain(moved.paragraphId);
        Y.applyUpdate(server, inverse.update, RELAY);
        Y.applyUpdate(readerDoc, Y.encodeStateAsUpdate(server), RELAY);
        expectTaskLayout(mover, before, "mover after Undo");
        expectTaskLayout(reader, before, "reader after Undo");
        expect(mover.state.doc.child(1).child(movedIndex).textContent).toBe(peerText);
        expect(mover.state.doc.toJSON()).toEqual(reader.state.doc.toJSON());
      },
      { ...SHARED_UNDO, store: useServerListAttributes }
    );
  });
}

test("native drag of the second task ahead of the first retires only the dragged XML owners", async () => {
  await withTwoEditors(
    "Intro words\n\n- [ ] t1\n- [x] t2\n\nLast words",
    ({ alice: mover, aliceDoc: moverDoc, bob: reader, bobDoc: readerDoc, server, sync }) => {
      sync();
      const list = mover.state.doc.child(1);
      const id = idOf(list);
      const first = taskWithIds(list, 0);
      const second = taskWithIds(list, 1);
      const original = [{ id, tasks: [first, second] }];
      const reordered = [{ id, tasks: [second, first] }];
      const root = moverDoc.getXmlFragment("prosemirror");
      const old = readMovedElements(root);
      const stateBefore = Y.decodeStateVector(Y.encodeStateVector(server));
      selectItem(reader, second.text);
      expect(reader.state.selection).toBeInstanceOf(NodeSelection);
      const { update, record } = captureOperation(moverDoc, "adjacent native drop", () => {
        dropAtFirstItem(mover, second);
      });
      expectTaskLayout(mover, reordered, "after dropping the second task before the first", true);
      expectText(mover.state.doc, reordered, "after dropping the second task before the first");
      const selected = mover.state.selection;
      expect(selected.from).toBe(mover.state.doc.child(0).nodeSize + 1);
      expect(selected.content().content.textBetween(0, selected.content().content.size)).toBe(
        second.text
      );
      if (record === undefined) throw new Error("Native reorder produced no move record");
      expect(
        record.destination
          .filter(({ owner }) => owner.clock < (stateBefore.get(owner.client) ?? 0))
          .map(({ owner }) => owner),
        "each recorded destination owner is freshly allocated by the drag"
      ).toEqual([]);
      const deleted = Y.decodeUpdate(update).ds;
      expect(record.source.map(({ blockId }) => blockId)).toEqual([
        second.rowId,
        second.paragraphId,
      ]);
      for (const { owner } of record.source) {
        expect(Y.isDeleted(deleted, Y.createID(owner.client, owner.clock))).toBe(true);
      }
      const next = readMovedElements(root);
      expect(next.find(({ blockId }) => blockId === id)?.owner).toEqual(
        old.find(({ blockId }) => blockId === id)?.owner
      );
      for (const unchanged of [first.rowId, first.paragraphId]) {
        expect(next.find(({ blockId }) => blockId === unchanged)).toEqual(
          old.find(({ blockId }) => blockId === unchanged)
        );
      }
      expectTaskLayout(reader, original, "reader while the reorder is held", true);
      Y.applyUpdate(server, update, RELAY);
      Y.applyUpdate(readerDoc, Y.encodeStateAsUpdate(server), RELAY);
      expectTaskLayout(reader, reordered, "reader after the reorder", true);
      expect(reader.state.selection.empty).toBe(true);
      expect(reader.state.selection.$head.parent.textContent).toBe("Last words");
      expect(reader.state.selection.$head.parentOffset).toBe(0);
      typeText(reader, "X");
      sync();
      for (const view of [mover, reader]) {
        expect(view.state.doc.lastChild?.textContent).toBe("XLast words");
        expectText(view.state.doc, reordered, "the receiver's next key keeps both tasks");
      }

      for (const task of [first, second]) {
        placeCaret(reader, endOfText(reader.state.doc, task.text));
        typeText(reader, " pear");
      }
      sync();
      const undo = captureOperation(moverDoc, "adjacent native drop Undo", () => {
        mover.focus();
        expect(pressKey(mover, "Mod-z").defaultPrevented).toBe(true);
      });
      expect(undo.record?.source.map(({ blockId }) => blockId)).toEqual([
        second.rowId,
        second.paragraphId,
      ]);
      Y.applyUpdate(server, undo.update, RELAY);
      Y.applyUpdate(readerDoc, Y.encodeStateAsUpdate(server), RELAY);
      const withPeerTyping = [
        { id, tasks: [first, second].map((task) => ({ ...task, text: `${task.text} pear` })) },
      ];
      for (const view of [mover, reader]) {
        expectTaskLayout(view, withPeerTyping, "after one structural Undo", true);
        expectText(view.state.doc, withPeerTyping, "after one structural Undo");
      }
    },
    SHARED_UNDO
  );
});
