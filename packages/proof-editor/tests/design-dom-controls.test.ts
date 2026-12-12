import { expect, test } from "bun:test";
import { PICTURE_ACCEPT } from "@legion/contracts/dispatch-text-rules";
import {
  createButton,
  createDialogFrame,
  createField,
  createMenuItem,
  createMenuList,
} from "@legion/design/dom";
import { TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { EditorMenu, insertControl } from "../src/editor-menu";
import { openLinkBox } from "../src/link-box";
import { withDomWindow } from "./dom-window";
import { typeText, withMarksEditor } from "./marks-editor";
import { control, emptyLine, HOST, items, key, LINE, labels, menu } from "./menu-dom";

function expectFactoryClasses(actual: Element, factory: Element): void {
  for (const name of factory.classList) {
    expect(actual.classList.contains(name)).toBe(true);
  }
}

test("dispatch-action-bar keeps all factory buttons named, exposed and ordered when hosted", async () => {
  await withMarksEditor(
    "Selected words",
    ({ handle, view }) => {
      view.focus();
      view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, 1, 9)));
      const bar = document.querySelector<HTMLElement>(".dispatch-action-bar");
      if (!bar) throw new Error("Missing selection action bar");
      const host = document.body.appendChild(document.createElement("div"));
      handle.setActionBarHost(host);
      expect(bar.parentElement === host).toBe(true);
      const buttons = [...bar.querySelectorAll("button")];
      expect(buttons.map((button) => button.textContent)).toEqual([
        "Comment",
        "Suggest",
        "Ask",
        "Define",
      ]);
      const factory = createButton(document, { label: "Comment" });
      for (const button of buttons) {
        expectFactoryClasses(button, factory);
        expect(button.type).toBe("button");
        expect(button.dataset.control).toBe("button");
        // Text supplies the native button's accessible name; these actions are not toggles.
        expect(button.getAttribute("aria-label")).toBeNull();
        expect(button.getAttribute("aria-pressed")).toBeNull();
        expect(button.getAttribute("aria-disabled")).toBeNull();
        expect(button.closest('[hidden], [inert], [aria-hidden="true"]') === null).toBe(true);
        expect(button.tabIndex).toBe(0);
      }
      handle.setActionBarHost(null);
      expect(bar.parentElement === view.dom.parentElement).toBe(true);
    },
    { onDefine: () => {} }
  );
});

test("editor-menu uses factory trigger, list and items without moving focus out of the editable", async () => {
  await withDomWindow(() => {
    const box = document.body.appendChild(document.createElement("div"));
    const editable = box.appendChild(document.createElement("div"));
    editable.contentEditable = "true";
    editable.tabIndex = 0;
    editable.focus();
    const view = { focus: () => editable.focus() } as unknown as EditorView;
    const trigger = insertControl(box, "Insert", "M10 4v12M4 10h12");
    trigger.hidden = false;
    expectFactoryClasses(trigger, createButton(document, { ariaLabel: "Insert", iconOnly: true }));
    expect(trigger.getAttribute("aria-label")).toBe("Insert");
    expect(trigger.getAttribute("aria-haspopup")).toBe("menu");
    expect(trigger.getAttribute("aria-expanded")).toBe("false");
    expect(trigger.tabIndex).toBe(-1);
    expect(trigger.querySelector("svg")?.getAttribute("aria-hidden")).toBe("true");
    const picked: string[] = [];
    const controller = new EditorMenu(view, box, trigger);
    try {
      controller.update(
        ["First", "Second"].map((label) => ({ label, pick: () => picked.push(label) })),
        0,
        0
      );
      const list = box.querySelector<HTMLElement>(".proof-editor-menu");
      if (!list) throw new Error("Missing editor menu");
      expectFactoryClasses(list, createMenuList(document));
      expect(list.getAttribute("role")).toBe("menu");
      expect(list.getAttribute("aria-label")).toBe("Insert");
      expect(list.hasAttribute("data-anchored-panel")).toBe(true);
      expect(trigger.getAttribute("aria-expanded")).toBe("true");
      const buttons = [...list.querySelectorAll("button")];
      expect(buttons).toHaveLength(2);
      for (const button of buttons) {
        expectFactoryClasses(button, createMenuItem(document, { label: "" }));
        expect(button.getAttribute("role")).toBe("menuitem");
        expect(button.tabIndex).toBe(-1);
        for (const type of ["pointerdown", "mousedown"]) {
          const event = new window.MouseEvent(type, { bubbles: true, cancelable: true });
          button.dispatchEvent(event);
          expect(event.defaultPrevented).toBe(true);
          expect(document.activeElement === editable).toBe(true);
        }
      }
      expect(controller.keyDown("ArrowDown")).toBe(true);
      expect(buttons[1]?.hasAttribute("data-active")).toBe(true);
      expect(controller.keyDown("Enter")).toBe(true);
      expect(picked).toEqual(["Second"]);
      expect(trigger.getAttribute("aria-expanded")).toBe("false");
      expect(document.activeElement === editable).toBe(true);
    } finally {
      controller.close();
    }
  });
});

test("insert-menu keeps factory image field hidden and factory menu ARIA through filtering and keys", async () => {
  await withMarksEditor(LINE, ({ handle, view }) => {
    emptyLine(view);
    view.focus();
    handle.setInsertHost(HOST);
    const trigger = control(view, "Insert");
    const chooser = view.dom.parentElement?.querySelector<HTMLInputElement>('input[type="file"]');
    if (!trigger || !chooser) throw new Error("Missing insert controls");
    expectFactoryClasses(trigger, createButton(document, { ariaLabel: "Insert", iconOnly: true }));
    expectFactoryClasses(chooser, createField(document, {}).input);
    expect(chooser.hidden).toBe(true);
    expect(chooser.accept).toBe(PICTURE_ACCEPT);
    expect(chooser.getAttribute("aria-label")).toBe("Choose image");
    expect(chooser.getAttribute("aria-invalid")).toBe("false");
    trigger.click();
    const list = menu(view);
    if (!list) throw new Error("Missing insert menu");
    expectFactoryClasses(list, createMenuList(document));
    expect(list.getAttribute("aria-label")).toBe("Insert");
    expect(trigger.getAttribute("aria-haspopup")).toBe("menu");
    expect(trigger.getAttribute("aria-expanded")).toBe("true");
    typeText(view, "ta");
    expect(labels(view)).toEqual(["Table", "Task list"]);
    for (const item of items(view)) {
      expectFactoryClasses(item, createMenuItem(document, { label: "" }));
      expect(item.getAttribute("role")).toBe("menuitem");
    }
    expect(key(view, "ArrowDown")).toBe(true);
    expect(items(view)[1]?.hasAttribute("data-active")).toBe(true);
    expect(key(view, "Escape")).toBe(true);
    expect(trigger.getAttribute("aria-expanded")).toBe("false");
    expect(view.hasFocus()).toBe(true);
  });
});

test("link-box uses a factory modal frame, labelled field and actions while retaining native submission", async () => {
  await withMarksEditor("Words", ({ view }) => {
    view.focus();
    expect(openLinkBox(view, { from: 1, to: 1 })).toBe(true);
    const dialog = document.querySelector<HTMLElement>(".proof-link-box");
    const input = dialog?.querySelector("input");
    const form = dialog?.querySelector("form");
    const label = dialog?.querySelector("label");
    if (!dialog || !input || !form || !label) throw new Error("Missing link dialog parts");
    expectFactoryClasses(dialog, createDialogFrame(document, {}).root);
    expect(dialog.getAttribute("role")).toBe("dialog");
    expect(dialog.getAttribute("aria-modal")).toBe("true");
    expect(dialog.getAttribute("aria-label")).toBe("Link address");
    expect(dialog.hasAttribute("data-anchored-panel")).toBe(true);
    const field = createField(document, { label: "Address" });
    expectFactoryClasses(input, field.input);
    if (!field.label) throw new Error("Missing factory field label");
    expectFactoryClasses(label, field.label);
    expect(label.textContent).toBe("Address");
    expect(label.htmlFor).toBe(input.id);
    expect(input.getAttribute("aria-invalid")).toBe("false");
    expect(input.inputMode).toBe("url");
    expect(input.required).toBe(true);
    expect(document.activeElement === input).toBe(true);
    const buttons = [...dialog.querySelectorAll("button")];
    expect(buttons.map((button) => [button.textContent, button.type])).toEqual([
      ["Apply", "submit"],
      ["Cancel", "button"],
    ]);
    for (const button of buttons) {
      expectFactoryClasses(button, createButton(document, { variant: "secondary" }));
      expect(button.form === form).toBe(true);
    }
    input.value = "javascript:alert(1)";
    form.dispatchEvent(new window.Event("submit", { bubbles: true, cancelable: true }));
    expect(input.getAttribute("aria-invalid")).toBe("true");
    expect(input.validationMessage).toBe("Enter a valid link address.");
    input.value = "https://example.com/page";
    input.dispatchEvent(new window.Event("input", { bubbles: true }));
    expect(input.getAttribute("aria-invalid")).toBe("false");
    form.dispatchEvent(new window.Event("submit", { bubbles: true, cancelable: true }));
    expect(document.querySelector(".proof-link-box")).toBeNull();
    expect(view.hasFocus()).toBe(true);
    expect(view.state.doc.firstChild?.textContent).toBe("https://example.com/pageWords");
  });
});

test("outliner-controls keeps factory handle classes and drag and expansion ARIA across access changes", async () => {
  await withMarksEditor("# Heading\n\nBody\n", ({ handle, view }) => {
    view.focus();
    view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, 1)));
    const button = document.querySelector<HTMLButtonElement>(".proof-outline-controls button");
    if (!button) throw new Error("Missing outline handle");
    expectFactoryClasses(
      button,
      createButton(document, { ariaLabel: "Move block", iconOnly: true })
    );
    expect(button.dataset.control).toBe("button");
    expect(button.getAttribute("aria-label")).toBe("Fold block");
    expect(button.getAttribute("aria-expanded")).toBe("true");
    expect(button.getAttribute("aria-description")).toBe("Drag to move block");
    expect(button.draggable).toBe(true);
    button.click();
    expect(button.getAttribute("aria-label")).toBe("Unfold block");
    expect(button.getAttribute("aria-expanded")).toBe("false");
    expect(view.dom.querySelector('[hidden="until-found"]')?.textContent).toBe("Body");
    handle.setAccess("read");
    expect(button.draggable).toBe(false);
    expect(button.getAttribute("aria-description")).toBeNull();
    expect(button.getAttribute("aria-expanded")).toBe("false");
    button.click();
    expect(button.getAttribute("aria-expanded")).toBe("true");
    expect(view.dom.querySelector('[hidden="until-found"]')).toBeNull();
  });
});
