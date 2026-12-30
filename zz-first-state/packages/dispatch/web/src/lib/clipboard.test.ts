import { expect, spyOn, test } from "bun:test";
import userEvent from "@testing-library/user-event";

import { copyText } from "./clipboard";

test("a reader who moves to a field before the clipboard refuses keeps the focus, the caret and the words typed there", async () => {
  const user = userEvent.setup();
  const originalClipboard = navigator.clipboard;
  const originalExecCommand = document.execCommand;
  const refused = Promise.withResolvers<void>();
  const commands: string[] = [];
  Object.defineProperty(navigator, "clipboard", {
    configurable: true,
    value: { writeText: () => refused.promise },
  });
  Object.defineProperty(document, "execCommand", {
    configurable: true,
    value: (command: string) => {
      commands.push(command);
      return true;
    },
  });
  const select = spyOn(HTMLTextAreaElement.prototype, "select").mockImplementation(function (
    this: HTMLTextAreaElement
  ) {
    this.focus();
  });
  const field = document.createElement("input");
  field.setAttribute("aria-label", "Elsewhere");
  document.body.append(field);
  try {
    const copying = copyText("CORE-1");
    await user.click(field);
    await user.keyboard("ab");
    refused.reject(new Error("denied"));
    const copied = await copying;
    expect(document.activeElement, "the copy's fallback took the focus from the field").toBe(field);
    expect(field.value).toBe("ab");
    expect([field.selectionStart, field.selectionEnd]).toEqual([2, 2]);
    expect(commands).toEqual([]);
    expect(copied).toBe(false);
  } finally {
    field.remove();
    select.mockRestore();
    Object.defineProperty(navigator, "clipboard", { configurable: true, value: originalClipboard });
    Object.defineProperty(document, "execCommand", {
      configurable: true,
      value: originalExecCommand,
    });
  }
});

test("a copy through the fallback gives the focus back to the control that asked for it and the selection back to the reader", async () => {
  const originalClipboard = navigator.clipboard;
  const originalExecCommand = document.execCommand;
  Object.defineProperty(navigator, "clipboard", {
    configurable: true,
    value: { writeText: () => Promise.reject(new Error("denied")) },
  });
  Object.defineProperty(document, "execCommand", { configurable: true, value: () => true });
  const select = spyOn(HTMLTextAreaElement.prototype, "select").mockImplementation(function (
    this: HTMLTextAreaElement
  ) {
    this.focus();
    const range = document.createRange();
    range.selectNodeContents(this);
    const selection = window.getSelection();
    selection?.removeAllRanges();
    selection?.addRange(range);
  });
  const words = document.createElement("p");
  words.textContent = "Some words the reader selected.";
  const button = document.createElement("button");
  button.textContent = "Copy";
  document.body.append(words, button);
  try {
    const range = document.createRange();
    range.selectNodeContents(words);
    window.getSelection()?.removeAllRanges();
    window.getSelection()?.addRange(range);
    button.focus();
    const copied = await copyText("CORE-1");
    expect(copied).toBe(true);
    expect(document.activeElement, "the copy's fallback left the focus on the page's body").toBe(
      button
    );
    expect(
      String(window.getSelection()),
      "the copy's fallback dropped the reader's selection"
    ).toBe("Some words the reader selected.");
  } finally {
    words.remove();
    button.remove();
    select.mockRestore();
    Object.defineProperty(navigator, "clipboard", { configurable: true, value: originalClipboard });
    Object.defineProperty(document, "execCommand", {
      configurable: true,
      value: originalExecCommand,
    });
  }
});

test("a copy through the fallback gives a field that held the focus its focus and its caret back", async () => {
  const originalClipboard = navigator.clipboard;
  const originalExecCommand = document.execCommand;
  Object.defineProperty(navigator, "clipboard", {
    configurable: true,
    value: { writeText: () => Promise.reject(new Error("denied")) },
  });
  Object.defineProperty(document, "execCommand", { configurable: true, value: () => true });
  const select = spyOn(HTMLTextAreaElement.prototype, "select").mockImplementation(function (
    this: HTMLTextAreaElement
  ) {
    this.focus();
    const range = document.createRange();
    range.selectNodeContents(this);
    const selection = window.getSelection();
    selection?.removeAllRanges();
    selection?.addRange(range);
  });
  const field = document.createElement("input");
  field.setAttribute("aria-label", "Elsewhere");
  field.value = "abcd";
  document.body.append(field);
  try {
    field.focus();
    field.setSelectionRange(2, 2);
    const copied = await copyText("CORE-1");
    expect(copied).toBe(true);
    expect(document.activeElement, "the copy's fallback took the focus from the field").toBe(field);
    expect([field.selectionStart, field.selectionEnd]).toEqual([2, 2]);
  } finally {
    field.remove();
    select.mockRestore();
    Object.defineProperty(navigator, "clipboard", { configurable: true, value: originalClipboard });
    Object.defineProperty(document, "execCommand", {
      configurable: true,
      value: originalExecCommand,
    });
  }
});

test("the legacy copy leaves the keyboard focus on the control that had it", async () => {
  const button = document.createElement("button");
  button.textContent = "Copy";
  document.body.append(button);
  button.focus();
  const originalClipboard = navigator.clipboard;
  const originalExecCommand = document.execCommand;
  Object.defineProperty(navigator, "clipboard", { configurable: true, value: undefined });
  Object.defineProperty(document, "execCommand", { configurable: true, value: () => true });
  const select = spyOn(HTMLTextAreaElement.prototype, "select").mockImplementation(function (
    this: HTMLTextAreaElement
  ) {
    this.focus();
  });
  try {
    expect(await copyText("dev:4.7")).toBe(true);
    expect(select).toHaveBeenCalledTimes(1);
    expect(button).toHaveFocus();
  } finally {
    select.mockRestore();
    Object.defineProperty(document, "execCommand", {
      configurable: true,
      value: originalExecCommand,
    });
    Object.defineProperty(navigator, "clipboard", { configurable: true, value: originalClipboard });
    button.remove();
  }
});
