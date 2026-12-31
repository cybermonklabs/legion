import { expect, test } from "bun:test";

import {
  armListTabExit,
  armsListTabExit,
  cancelListTabExit,
  isListTabExit,
} from "../src/list-tab-exit";
import { withDomWindow } from "./dom-window";

test("the next Tab exits only once, through modifier keys", async () => {
  await withDomWindow(async (window) => {
    const document = window.document as unknown as Document;
    const field = document.body.appendChild(document.createElement("textarea"));
    field.focus();
    const key = (key: string, shiftKey = false) => {
      const event = new window.KeyboardEvent("keydown", {
        bubbles: true,
        cancelable: true,
        key,
        shiftKey,
      }) as unknown as KeyboardEvent;
      field.dispatchEvent(event);
      return event;
    };
    armListTabExit(field);
    expect(isListTabExit(key("Control"))).toBe(false);
    expect(isListTabExit(key("Shift", true))).toBe(false);
    const tab = key("Tab", true);
    expect(isListTabExit(tab)).toBe(true);
    expect(tab.defaultPrevented).toBe(false);
    expect(isListTabExit(key("Tab"))).toBe(false);
  });
});

test("a handled key cancels the exit before later key handlers", async () => {
  await withDomWindow(async (window) => {
    const document = window.document as unknown as Document;
    const field = document.body.appendChild(document.createElement("textarea"));
    field.focus();
    field.addEventListener("keydown", (event) => {
      if (event.key !== "ArrowLeft") return;
      event.preventDefault();
      event.stopPropagation();
    });
    armListTabExit(field);
    const intervening = new window.KeyboardEvent("keydown", {
      bubbles: true,
      cancelable: true,
      key: "ArrowLeft",
    }) as unknown as KeyboardEvent;
    field.dispatchEvent(intervening);
    const tab = new window.KeyboardEvent("keydown", {
      bubbles: true,
      key: "Tab",
    }) as unknown as KeyboardEvent;
    field.dispatchEvent(tab);
    expect(isListTabExit(tab)).toBe(false);
  });
});

for (const loss of ["field blur", "window blur", "destroy"] as const) {
  test(`${loss} cancels the exit rather than leaving a later Tab armed`, async () => {
    await withDomWindow(async (window) => {
      const document = window.document as unknown as Document;
      const field = document.body.appendChild(document.createElement("textarea"));
      const other = document.body.appendChild(document.createElement("button"));
      field.focus();
      armListTabExit(field);
      if (loss === "field blur") {
        other.focus();
        field.focus();
      } else if (loss === "window blur") {
        window.dispatchEvent(new window.Event("blur"));
      } else {
        cancelListTabExit(field);
      }
      const tab = new window.KeyboardEvent("keydown", {
        bubbles: true,
        key: "Tab",
      }) as unknown as KeyboardEvent;
      field.dispatchEvent(tab);
      expect(isListTabExit(tab)).toBe(false);
      armListTabExit(field);
      const next = new window.KeyboardEvent("keydown", {
        bubbles: true,
        key: "Tab",
      }) as unknown as KeyboardEvent;
      field.dispatchEvent(next);
      expect(isListTabExit(next)).toBe(true);
    });
  });
}

for (const input of [{ isComposing: true }, { keyCode: 229 }]) {
  test(`an input-method Tab cancels without becoming a native exit: ${JSON.stringify(input)}`, async () => {
    await withDomWindow(async (window) => {
      const document = window.document as unknown as Document;
      const field = document.body.appendChild(document.createElement("textarea"));
      field.focus();
      armListTabExit(field);
      const tab = new window.KeyboardEvent("keydown", {
        bubbles: true,
        key: "Tab",
        ...input,
      }) as unknown as KeyboardEvent;
      field.dispatchEvent(tab);
      expect(isListTabExit(tab)).toBe(false);
      const next = new window.KeyboardEvent("keydown", {
        bubbles: true,
        key: "Tab",
      }) as unknown as KeyboardEvent;
      field.dispatchEvent(next);
      expect(isListTabExit(next)).toBe(false);
    });
  });
}

const CONTROL_M = {
  altKey: false,
  code: "KeyM",
  ctrlKey: true,
  key: "m",
  metaKey: false,
  shiftKey: false,
};
for (const [other, arms] of [
  [{}, true],
  [{ key: "M" }, true],
  [{ ctrlKey: false }, false],
  [{ altKey: true }, false],
  [{ metaKey: true }, false],
  [{ key: "M", shiftKey: true }, false],
  [{ key: "\u044c" }, true],
  [{ key: "\u03bc" }, true],
  [{ ctrlKey: false, key: "\u044c" }, false],
  [{ code: "KeyN", key: "\u0442" }, false],
  [{ code: "Semicolon" }, true],
  [{ code: "KeyM", key: "w" }, false],
  [{ code: "KeyM", key: "," }, false],
] as const) {
  test(`only Control+M arms the exit, by its place where the layout has no Latin letters: ${JSON.stringify(other)}`, () => {
    expect(armsListTabExit({ ...CONTROL_M, ...other })).toBe(arms);
  });
}
