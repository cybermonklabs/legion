import { expect, test } from "bun:test";
import { PICTURE_ACCEPT } from "@legion/contracts/dispatch-text-rules";
import { TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import type { MarkAction } from "../src/lib";
import { press, withMarksEditor } from "./marks-editor";
import { control, emptyLine, HOST, items, key, LINE, menu } from "./menu-dom";
import { placeInCell } from "./table-actions";

const TABLE = "Before\n\n| H |\n| --- |\n| One |";

function pressKept(target: Element, type: "pointerdown" | "mousedown"): boolean {
  const event = new window.MouseEvent(type, { bubbles: true, cancelable: true, button: 0 });
  target.dispatchEvent(event);
  return event.defaultPrevented;
}

function keyOn(target: Element, key: string, shiftKey = false): boolean {
  const event = new window.KeyboardEvent("keydown", {
    key,
    shiftKey,
    bubbles: true,
    cancelable: true,
  });
  target.dispatchEvent(event);
  return event.defaultPrevented;
}

function highlighted(view: EditorView): string | null | undefined {
  return menu(view)?.querySelector("[data-highlighted]")?.textContent;
}

function selectText(view: EditorView, text: string): void {
  let from = -1;
  view.state.doc.descendants((node, pos) => {
    const at = node.isText ? (node.text ?? "").indexOf(text) : -1;
    if (from < 0 && at >= 0) from = pos + at;
    return from < 0;
  });
  if (from < 0) throw new Error(`no text ${text}`);
  view.dispatch(
    view.state.tr.setSelection(TextSelection.create(view.state.doc, from, from + text.length))
  );
}

test("the Insert button and its menu keep the caret in the text and take the menu's keys", async () => {
  await withMarksEditor(
    LINE,
    ({ handle, view }) => {
      emptyLine(view);
      view.focus();
      handle.setInsertHost(HOST);
      const button = control(view, "Insert");
      if (!button) throw new Error("no Insert button beside the empty line");
      expect([button.type, button.tabIndex, button.getAttribute("aria-haspopup")]).toEqual([
        "button",
        -1,
        "menu",
      ]);
      expect(button.querySelector("svg")?.getAttribute("data-icon")).toBe("plus");
      expect([pressKept(button, "pointerdown"), pressKept(button, "mousedown")]).toEqual([
        true,
        true,
      ]);
      button.click();
      expect(menu(view)?.getAttribute("aria-label")).toBe("Insert");
      expect(button.getAttribute("aria-expanded")).toBe("true");
      expect(view.dom.ownerDocument.activeElement === view.dom).toBe(true);
      const rows = items(view);
      expect(rows.length).toBeGreaterThan(1);
      for (const row of rows) {
        expect([row.getAttribute("role"), row.tabIndex, row.type]).toEqual([
          "menuitem",
          -1,
          "button",
        ]);
        expect([pressKept(row, "pointerdown"), pressKept(row, "mousedown")]).toEqual([true, true]);
      }
      expect(highlighted(view)).toBe(rows[0]?.textContent);
      expect(key(view, "ArrowDown")).toBe(true);
      expect(highlighted(view)).toBe(rows[1]?.textContent);
      expect(rows[0]?.hasAttribute("data-highlighted")).toBe(false);
      expect(key(view, "Escape")).toBe(true);
      expect(menu(view) === null).toBe(true);
      expect(button.getAttribute("aria-expanded")).toBe("false");

      expect(key(view, "/", true)).toBe(true);
      expect(menu(view)?.getAttribute("aria-label")).toBe("Insert");
      for (const _ of items(view)) {
        if (highlighted(view) === "Bullet list") break;
        expect(key(view, "ArrowDown")).toBe(true);
      }
      expect(highlighted(view)).toBe("Bullet list");
      expect(key(view, "Enter")).toBe(true);
      expect(menu(view) === null).toBe(true);
      expect(view.state.doc.child(1).type.name).toBe("bullet_list");
    },
    { undo: "shared" }
  );
});

test("the Image file input stays hidden and takes the picture types", async () => {
  await withMarksEditor(LINE, ({ view }) => {
    const input = view.dom.parentElement?.querySelector<HTMLInputElement>('input[type="file"]');
    expect(input?.hidden).toBe(true);
    expect(input?.accept).toBe(PICTURE_ACCEPT);
  });
});

test("the Edit table button and its menu keep the caret in the text and take the menu's keys", async () => {
  await withMarksEditor(TABLE, ({ handle, view }) => {
    placeInCell(view, 1, 0);
    view.focus();
    handle.setInsertHost(HOST);
    const button = control(view, "Edit table");
    if (!button) throw new Error("no Edit table button beside the table");
    expect([button.type, button.tabIndex, button.getAttribute("aria-haspopup")]).toEqual([
      "button",
      -1,
      "menu",
    ]);
    expect(button.querySelector("svg")?.getAttribute("data-icon")).toBe("table");
    expect([pressKept(button, "pointerdown"), pressKept(button, "mousedown")]).toEqual([
      true,
      true,
    ]);
    button.click();
    expect(menu(view)?.getAttribute("aria-label")).toBe("Edit table");
    expect(view.dom.ownerDocument.activeElement === view.dom).toBe(true);
    const first = highlighted(view);
    expect(key(view, "ArrowUp")).toBe(true);
    expect(highlighted(view)).not.toBe(first);
    expect(key(view, "Escape")).toBe(true);
    expect(menu(view) === null).toBe(true);
    expect(key(view, "/", true)).toBe(true);
    expect(menu(view)?.getAttribute("aria-label")).toBe("Edit table");
  });
});

test("the link box names its field, applies an address and gives the text back on Cancel or Escape", async () => {
  await withMarksEditor("Words to link\n", ({ view }) => {
    selectText(view, "link");
    view.focus();
    expect(press(view, "k", { ctrlKey: true })).toBe(true);
    const form = document.querySelector<HTMLFormElement>(".proof-link-box");
    const input = form?.querySelector("input");
    const label = form?.querySelector("label");
    const [apply, cancel] = Array.from(form?.querySelectorAll("button") ?? []);
    if (!form || !input || !label || !apply || !cancel) throw new Error("no link address box");
    expect([form.getAttribute("role"), form.getAttribute("aria-label")]).toEqual([
      "dialog",
      "Link address",
    ]);
    expect([label.textContent, label.htmlFor]).toEqual(["Address", input.id]);
    expect(input.id).not.toBe("");
    expect([input.inputMode, input.getAttribute("autocomplete"), input.required]).toEqual([
      "url",
      "url",
      true,
    ]);
    expect([apply.textContent, apply.type, cancel.textContent, cancel.type]).toEqual([
      "Apply",
      "submit",
      "Cancel",
      "button",
    ]);
    expect(document.activeElement === input).toBe(true);
    expect(keyOn(input, "Tab", true)).toBe(true);
    expect(document.activeElement === cancel).toBe(true);
    expect(keyOn(cancel, "Tab")).toBe(true);
    expect(document.activeElement === input).toBe(true);

    input.value = "https://example.com/linked";
    apply.click();
    expect(document.querySelector(".proof-link-box") === null).toBe(true);
    const linked = view.state.doc.child(0).child(1);
    expect(linked.text).toBe("link");
    expect(linked.marks.find((mark) => mark.type.name === "link")?.attrs.href).toBe(
      "https://example.com/linked"
    );
    expect(document.activeElement === view.dom).toBe(true);

    selectText(view, "Words");
    expect(press(view, "k", { ctrlKey: true })).toBe(true);
    document.querySelectorAll<HTMLButtonElement>(".proof-link-box button")[1]?.click();
    expect(document.querySelector(".proof-link-box") === null).toBe(true);
    expect(document.activeElement === view.dom).toBe(true);

    expect(press(view, "k", { ctrlKey: true })).toBe(true);
    const again = document.querySelector(".proof-link-box input");
    if (!again) throw new Error("no link address box the third time");
    expect(keyOn(again, "Escape")).toBe(true);
    expect(document.querySelector(".proof-link-box") === null).toBe(true);
    expect(document.activeElement === view.dom).toBe(true);
    expect(view.state.doc.child(0).child(0).marks).toHaveLength(0);
  });
});

test("Mod-K in the link box closes it with no change, gives the selection back and lets the page take the key", async () => {
  await withMarksEditor("Words to link\n", ({ view }) => {
    selectText(view, "link");
    view.focus();
    const before = view.state.doc;
    expect(press(view, "k", { ctrlKey: true })).toBe(true);
    const input = document.querySelector(".proof-link-box input");
    if (!input) throw new Error("no link address box");
    let reached = false;
    const page = () => {
      reached = true;
    };
    window.addEventListener("keydown", page);
    const event = new window.KeyboardEvent("keydown", {
      key: "k",
      ctrlKey: true,
      bubbles: true,
      cancelable: true,
    });
    try {
      input.dispatchEvent(event);
    } finally {
      window.removeEventListener("keydown", page);
    }
    expect([reached, event.defaultPrevented]).toEqual([true, false]);
    expect(document.querySelector(".proof-link-box") === null).toBe(true);
    expect(document.activeElement === view.dom).toBe(true);
    const { from, to } = view.state.selection;
    expect(view.state.doc.textBetween(from, to)).toBe("link");
    expect(view.state.doc.eq(before)).toBe(true);
  });
});

test("the selection bar's buttons keep the selection on press and act on a click", async () => {
  const actions: MarkAction[] = [];
  await withMarksEditor(
    "The quick brown fox",
    ({ view }) => {
      const bar = view.dom.parentElement?.querySelector(".dispatch-action-bar");
      const buttons = Array.from(bar?.querySelectorAll("button") ?? []);
      expect(buttons.map((button) => [button.textContent, button.type])).toEqual([
        ["Comment", "button"],
        ["Suggest", "button"],
        ["Ask", "button"],
      ]);
      for (const button of buttons) expect(pressKept(button, "pointerdown")).toBe(true);
      selectText(view, "quick");
      buttons[0]?.click();
      expect(actions.map((action) => action.kind)).toEqual(["comment"]);
    },
    { onMarkAction: (action) => void actions.push(action) }
  );
});

test("the outline handle folds its block on a click and gives the text back the focus", async () => {
  await withMarksEditor("# Heading\n\nBody\n", ({ view }) => {
    selectText(view, "Heading");
    view.focus();
    const handle = document.querySelector<HTMLButtonElement>(".proof-outline-controls button");
    if (!handle) throw new Error("no outline handle");
    expect([handle.type, handle.getAttribute("aria-label"), handle.draggable]).toEqual([
      "button",
      "Fold block",
      true,
    ]);
    expect(handle.getAttribute("aria-expanded")).toBe("true");
    expect(handle.getAttribute("aria-description")).toBe("Drag to move block");
    expect(pressKept(handle, "pointerdown")).toBe(false);
    expect(pressKept(handle, "mousedown")).toBe(false);
    handle.focus();
    expect(document.activeElement === handle).toBe(true);
    handle.click();
    expect(handle.getAttribute("aria-expanded")).toBe("false");
    expect(handle.getAttribute("aria-label")).toBe("Unfold block");
    expect(document.activeElement === view.dom).toBe(true);
    view.setProps({ editable: () => false });
    expect(pressKept(handle, "mousedown")).toBe(true);
  });
});

test("the Insert button stands its touch area clear of the line it serves", async () => {
  await withMarksEditor(
    LINE,
    ({ handle, view }) => {
      emptyLine(view);
      view.focus();
      handle.setInsertHost(HOST);
      const button = control(view, "Insert");
      const box = view.dom.parentElement;
      const editorWindow = box?.ownerDocument.defaultView;
      if (!button || !box || !editorWindow) throw new Error("no Insert button or editor box");
      Object.defineProperty(button, "offsetWidth", { value: 28 });
      box.getBoundingClientRect = () => new window.DOMRect(40, 0, 300, 100);
      view.coordsAtPos = () => ({ left: 100, right: 100, top: 10, bottom: 30 });
      const computed = editorWindow.getComputedStyle.bind(editorWindow);
      editorWindow.getComputedStyle = (element, pseudo) =>
        element === button && pseudo === "::before"
          ? ({ width: "44px" } as CSSStyleDeclaration)
          : computed(element, pseudo);
      view.dispatch(view.state.tr);
      const left = Number.parseFloat(button.style.left) + 40;
      expect(left + 28 + 8).toBe(100 - 4);
    },
    { undo: "shared" }
  );
});
