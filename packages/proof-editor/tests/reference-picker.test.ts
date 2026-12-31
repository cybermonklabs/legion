import { expect, test } from "bun:test";
import { Schema } from "@milkdown/kit/prose/model";
import { EditorState, TextSelection, type Transaction } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import type { EditorReferencePicker, ReferencePickerCaret } from "../src/lib";
import { insertReference } from "../src/reference-picker";
import { withMarksEditor } from "./marks-editor";

interface TestHost {
  readonly picker: EditorReferencePicker;
  readonly carets: Array<ReferencePickerCaret | undefined>;
  readonly keys: string[];
}

function hostPicker(takes: readonly string[] = []): TestHost {
  const carets: Array<ReferencePickerCaret | undefined> = [];
  const keys: string[] = [];
  return {
    carets,
    keys,
    picker: {
      onCaret: (caret) => void carets.push(caret),
      pressKey: (key) => {
        keys.push(key);
        return takes.some((taken) => taken === key);
      },
    },
  };
}

function setFocus(view: EditorView, focused: boolean): void {
  const event = new window.FocusEvent(focused ? "focus" : "blur");
  view.someProp("handleDOMEvents", (handlers) => {
    handlers[focused ? "focus" : "blur"]?.(view, event);
  });
}

function select(view: EditorView, from: number, to = from): void {
  view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, from, to)));
}

function press(view: EditorView, key: string): boolean {
  const event = new window.KeyboardEvent("keydown", { key }) as unknown as KeyboardEvent;
  return view.someProp("handleKeyDown", (handleKeyDown) => handleKeyDown(view, event)) === true;
}

function countDispatches(view: EditorView): () => number {
  let count = 0;
  const original = view.dispatch.bind(view);
  view.dispatch = (transaction: Transaction) => {
    count += 1;
    original(transaction);
  };
  return () => count;
}

test("the editor reports the text before the caret, and nothing while it is not focused", async () => {
  const host = hostPicker();
  await withMarksEditor("See the spec", ({ handle, view }) => {
    handle.setReferencePicker(host.picker);
    expect(host.carets).toEqual([undefined]);

    setFocus(view, true);
    select(view, 5);
    expect(host.carets.at(-1)?.text).toBe("See ");

    select(view, 13);
    expect(host.carets.at(-1)?.text).toBe("See the spec");

    select(view, 5, 8);
    expect(host.carets.at(-1)).toBeUndefined();

    select(view, 13);
    expect(host.carets.at(-1)?.text).toBe("See the spec");
    setFocus(view, false);
    expect(host.carets.at(-1)).toBeUndefined();
  });
});

test("a caret in code is no door: its trigger characters are the author's own text", async () => {
  const host = hostPicker();
  await withMarksEditor("    const a = 1;", ({ handle, view }) => {
    handle.setReferencePicker(host.picker);
    setFocus(view, true);
    expect(view.state.doc.child(0).type.name).toBe("code_block");
    select(view, 5);
    expect(host.carets.at(-1)).toBeUndefined();
  });
});

test("a pick is one dispatched transaction, and the stored markdown then holds the reference", async () => {
  const host = hostPicker();
  await withMarksEditor("See the spec", ({ handle, view }) => {
    handle.setReferencePicker(host.picker);
    setFocus(view, true);
    select(view, 13);
    view.dispatch(view.state.tr.insertText(" [[", 13));
    expect(host.carets.at(-1)?.text).toBe("See the spec [[");

    const dispatches = countDispatches(view);
    expect(
      handle.insertReference({ end: 15, start: 13, text: "dispatch://CORE-1", trigger: "[[" })
    ).toBe(true);
    expect(dispatches()).toBe(1);

    expect(handle.getMarkdown().trim()).toBe("See the spec dispatch://CORE-1");
    expect(view.state.selection.head).toBe(31);
    expect(host.carets.at(-1)?.text).toBe("See the spec dispatch://CORE-1");
  });
});

test("an insertion the caret's text no longer fits is refused, and nothing is dispatched", async () => {
  const host = hostPicker();
  await withMarksEditor("See the spec", ({ handle, view }) => {
    handle.setReferencePicker(host.picker);
    setFocus(view, true);
    select(view, 13);
    const stored = handle.getMarkdown();

    const dispatches = countDispatches(view);
    expect(
      handle.insertReference({ end: 40, start: 38, text: "dispatch://CORE-1", trigger: "[[" })
    ).toBe(false);
    expect(
      handle.insertReference({ end: 2, start: 5, text: "dispatch://CORE-1", trigger: "[[" })
    ).toBe(false);
    expect(dispatches()).toBe(0);

    select(view, 5, 8);
    const afterSelect = dispatches();
    expect(
      handle.insertReference({ end: 5, start: 4, text: "dispatch://CORE-1", trigger: "[[" })
    ).toBe(false);
    expect(dispatches()).toBe(afterSelect);
    expect(handle.getMarkdown()).toBe(stored);
  });
});

test("a pick whose stretch is no longer its own trigger is refused", async () => {
  const host = hostPicker();
  await withMarksEditor("See the spec", ({ handle, view }) => {
    handle.setReferencePicker(host.picker);
    setFocus(view, true);
    select(view, 13);
    view.dispatch(view.state.tr.insertText(" [[", 13));

    view.dispatch(view.state.tr.insertText("Now ", 1));
    expect(host.carets.at(-1)?.text).toBe("Now See the spec [[");
    const stored = handle.getMarkdown();

    const dispatches = countDispatches(view);
    expect(
      handle.insertReference({ end: 15, start: 13, text: "dispatch://CORE-1", trigger: "[[" })
    ).toBe(false);
    expect(dispatches()).toBe(0);
    expect(handle.getMarkdown()).toBe(stored);
  });
});

test("typing after deleting a picked date starts a new mention", async () => {
  const host = hostPicker();
  await withMarksEditor("@date", ({ handle, view }) => {
    handle.setReferencePicker({
      ...host.picker,
      clearLinkAfterDeletion: (href) => href === "dispatch-time:2026-03-08",
    });
    setFocus(view, true);
    select(view, 6);
    expect(
      handle.insertReference({
        end: 5,
        href: "dispatch-time:2026-03-08",
        start: 0,
        text: "2026-03-08",
        trigger: "@date",
      })
    ).toBe(true);
    expect(handle.getMarkdown().trim()).toBe("[2026-03-08](dispatch-time:2026-03-08)");

    select(view, 1, 11);
    view.dispatch(view.state.tr.deleteSelection());
    view.dispatch(view.state.tr.insertText("@planner"));
    expect(handle.getMarkdown().trim()).toBe("@planner");
    expect(host.carets.at(-1)?.text).toBe("@planner");
  });
});

test("a pick naming an address is stored as the link that names it", async () => {
  const host = hostPicker();
  await withMarksEditor("Ask now", ({ handle, view }) => {
    handle.setReferencePicker(host.picker);
    setFocus(view, true);
    select(view, 5);
    view.dispatch(view.state.tr.insertText("@plan ", 5));

    const dispatches = countDispatches(view);
    expect(
      handle.insertReference({
        end: 9,
        href: "dispatch://agent/abc",
        start: 4,
        text: "Planner",
        trigger: "@",
      })
    ).toBe(true);
    expect(dispatches()).toBe(1);
    expect(handle.getMarkdown().trim()).toBe("Ask [Planner](dispatch://agent/abc) now");

    view.dispatch(view.state.tr.insertText("!", view.state.selection.head));
    expect(handle.getMarkdown().trim()).toBe("Ask [Planner](dispatch://agent/abc)! now");
  });
});

test("a link's words are masked in the text before the caret, so a mention opens no door", async () => {
  const host = hostPicker();
  await withMarksEditor("Ask now", ({ handle, view }) => {
    handle.setReferencePicker(host.picker);
    setFocus(view, true);
    select(view, 5);
    view.dispatch(view.state.tr.insertText("@plan ", 5));
    expect(
      handle.insertReference({
        end: 9,
        href: "dispatch://agent/abc",
        start: 4,
        text: "@Planner",
        trigger: "@",
      })
    ).toBe(true);
    expect(handle.getMarkdown().trim()).toBe("Ask [@Planner](dispatch://agent/abc) now");
    expect(host.carets.at(-1)?.text).toBe(`Ask ${"\ufffc".repeat("@Planner".length)}`);
  });
});

test("a pick naming an address is refused by a schema with no link mark", () => {
  const schema = new Schema({
    nodes: {
      doc: { content: "block+" },
      paragraph: { content: "inline*", group: "block" },
      text: { group: "inline" },
    },
  });
  const doc = schema.node("doc", null, [schema.node("paragraph", null, schema.text("Ask @plan "))]);
  const state = EditorState.create({ doc, selection: TextSelection.create(doc, 11) });
  const dispatched: Transaction[] = [];
  const dispatch = (transaction: Transaction) => {
    dispatched.push(transaction);
  };

  const pick = { end: 9, start: 4, text: "Planner", trigger: "@" };
  expect(insertReference(state, dispatch, { ...pick, href: "dispatch://agent/abc" })).toBe(false);
  expect(dispatched).toEqual([]);
  expect(insertReference(state, dispatch, pick)).toBe(true);
  expect(dispatched).toHaveLength(1);
});

test("a key the host's list takes never reaches the document, and every other key does", async () => {
  const host = hostPicker(["ArrowDown", "Enter"]);
  await withMarksEditor("See the spec", ({ handle, view }) => {
    handle.setReferencePicker(host.picker);
    setFocus(view, true);
    select(view, 13);

    expect(press(view, "ArrowDown")).toBe(true);
    expect(press(view, "Enter")).toBe(true);
    expect(view.state.doc.childCount).toBe(1);

    expect(press(view, "ArrowLeft")).toBe(false);
    expect(host.keys).toEqual(["ArrowDown", "Enter", "ArrowLeft"]);

    handle.setReferencePicker(null);
    expect(press(view, "ArrowDown")).toBe(false);
    expect(host.keys).toEqual(["ArrowDown", "Enter", "ArrowLeft"]);
  });
});
