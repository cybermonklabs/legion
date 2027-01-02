import { expect, test } from "bun:test";
import type { Ctx } from "@milkdown/kit/ctx";
import { baseKeymap } from "@milkdown/kit/prose/commands";
import { keymap } from "@milkdown/kit/prose/keymap";
import { EditorState, Plugin, TextSelection } from "@milkdown/kit/prose/state";
import { EditorView } from "@milkdown/kit/prose/view";
import { caretBeforeInputPlugin } from "../src/caret-before-input";
import { createHeadlessProof } from "../src/lib-headless.js";
import { withDomWindow } from "./dom-window";

const SECOND_START = 9;

type Act = "read" | "selection" | "edit";

const enterBeforeTheKeydownRead = new Plugin({
  props: {
    handleDOMEvents: {
      keydown(view, event) {
        if (event.key !== "Enter") return false;
        if (!view.someProp("handleKeyDown", (handleKeyDown) => handleKeyDown(view, event))) {
          return false;
        }
        event.preventDefault();
        return true;
      },
    },
  },
});

async function caretBeforeInput(): Promise<Plugin> {
  const proseContext = {
    update: (_slice: unknown, updater: (plugins: unknown[]) => unknown[]) => void updater([]),
    wait: async () => undefined,
  } as unknown as Ctx;
  await caretBeforeInputPlugin(proseContext)();
  return caretBeforeInputPlugin.plugin();
}

interface EnterRow {
  readonly view: EditorView;
  readonly acts: readonly Act[];
  moveThePagesCaret(pos: number): void;
  pressEnter(keyCode?: number): void;
  nativeEnter(options?: {
    cancelable?: boolean;
    inputType?: string;
    isComposing?: boolean;
  }): boolean;
}

async function withAnEnterRow(row: (enter: EnterRow) => void, outline = false): Promise<void> {
  const { schema } = await createHeadlessProof();
  const abcdef = () => schema.node("paragraph", null, schema.text("abcdef"));
  const plugin = await caretBeforeInput();
  await withDomWindow((window) => {
    const mount = window.document.createElement("div");
    window.document.body.appendChild(mount);
    mount.toggleAttribute("data-outline-rows", outline);
    const acts: Act[] = [];
    let recording = false;
    const view: EditorView = new EditorView(mount as unknown as HTMLElement, {
      state: EditorState.create({
        doc: schema.node("doc", null, [abcdef(), abcdef(), abcdef()]),
        plugins: [enterBeforeTheKeydownRead, keymap(baseKeymap), plugin],
      }),
      dispatchTransaction: (transaction) => {
        if (recording) acts.push(transaction.docChanged ? "edit" : "selection");
        view.updateState(view.state.apply(transaction));
      },
    });
    const internals = view as unknown as { domObserver: { flush(): void } };
    const observer = internals.domObserver;
    const flush = observer.flush.bind(observer);
    observer.flush = () => {
      if (recording) acts.push("read");
      flush();
    };
    window.addEventListener("selectionchange", (event) => event.stopImmediatePropagation(), true);
    try {
      view.focus();
      view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, SECOND_START)));
      row({
        view,
        acts,
        moveThePagesCaret: (pos) => {
          const { node, offset } = view.domAtPos(pos);
          view.dom.ownerDocument.getSelection()?.collapse(node, offset);
        },
        pressEnter: (keyCode = 13) => {
          recording = true;
          view.dom.dispatchEvent(
            new window.KeyboardEvent("keydown", {
              bubbles: true,
              cancelable: true,
              key: "Enter",
              keyCode,
            }) as unknown as Event
          );
        },
        nativeEnter: (options) =>
          view.dom.dispatchEvent(
            new window.InputEvent("beforeinput", {
              bubbles: true,
              cancelable: true,
              inputType: "insertParagraph",
              ...options,
            }) as unknown as Event
          ),
      });
    } finally {
      view.destroy();
    }
  });
}

function paragraphs(view: EditorView): string[] {
  const texts: string[] = [];
  view.state.doc.forEach((block) => {
    texts.push(block.textContent);
  });
  return texts;
}

test("Enter handled before ProseMirror's keydown read splits the paragraph at the caret the page shows, after a move ProseMirror has not read", async () => {
  await withAnEnterRow(({ acts, moveThePagesCaret, pressEnter, view }) => {
    moveThePagesCaret(SECOND_START + 5);
    expect(view.state.selection.head, "ProseMirror has not read the move").toBe(SECOND_START);
    pressEnter();

    expect(paragraphs(view), "the paragraph split at the page's caret").toEqual([
      "abcdef",
      "abcde",
      "f",
      "abcdef",
    ]);
    expect(acts, "the page is read before the key's own edit").toEqual([
      "read",
      "selection",
      "edit",
    ]);
  });
});

test("Enter reads nothing where the page's caret is the one ProseMirror holds", async () => {
  await withAnEnterRow(({ acts, pressEnter, view }) => {
    view.dispatch(
      view.state.tr.setSelection(TextSelection.create(view.state.doc, SECOND_START + 5))
    );
    pressEnter();

    expect(paragraphs(view)).toEqual(["abcdef", "abcde", "f", "abcdef"]);
    expect(acts, "nothing is read or dispatched before the key's own edit").toEqual(["edit"]);
  });
});

test("Enter reads nothing while ProseMirror suppresses its reads of the page's selection", async () => {
  await withAnEnterRow(({ acts, moveThePagesCaret, pressEnter, view }) => {
    const internals = view as unknown as {
      domObserver: { suppressingSelectionUpdates: boolean };
    };
    internals.domObserver.suppressingSelectionUpdates = true;
    moveThePagesCaret(SECOND_START + 5);
    pressEnter();

    expect(paragraphs(view), "the paragraph split at ProseMirror's caret").toEqual([
      "abcdef",
      "",
      "abcdef",
      "abcdef",
    ]);
    expect(acts, "nothing is read before the key's own edit while suppression holds").toEqual([
      "edit",
    ]);
  });
});

test("Enter from an input method keeps the blocks that were selected before a click ProseMirror has not read", async () => {
  await withAnEnterRow(({ acts, moveThePagesCaret, pressEnter, view }) => {
    view.dispatch(
      view.state.tr.setSelection(TextSelection.create(view.state.doc, 3, SECOND_START + 3))
    );
    moveThePagesCaret(SECOND_START + 5);
    pressEnter(229);

    expect(paragraphs(view)).toEqual(["abcdef", "abcde", "f", "abcdef"]);
    expect(acts).toEqual(["read", "selection", "edit"]);
  });
});

test("a pending native Enter in an outlined paragraph is left to the browser", async () => {
  await withAnEnterRow(({ moveThePagesCaret, nativeEnter, view }) => {
    const caret = SECOND_START + 5;
    view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, caret)));
    moveThePagesCaret(caret);
    const input = (view as unknown as { input: { lastIOSEnter: number } }).input;
    const pending = Date.now();
    input.lastIOSEnter = pending;
    expect(nativeEnter()).toBe(true);
    expect(paragraphs(view)).toEqual(["abcdef", "abcdef", "abcdef"]);
    expect(input.lastIOSEnter).toBe(pending);
  }, true);
});

test("native Enter falls through when the outline cannot use the editor command", async () => {
  for (const { outline, pending, event } of [
    { outline: false, pending: true },
    { outline: true, pending: false },
    { outline: true, pending: true, event: { cancelable: false } },
    { outline: true, pending: true, event: { isComposing: true } },
    { outline: true, pending: true, event: { inputType: "insertLineBreak" } },
  ]) {
    await withAnEnterRow(({ nativeEnter, view }) => {
      const input = (view as unknown as { input: { lastIOSEnter: number } }).input;
      input.lastIOSEnter = pending ? Date.now() : 0;
      expect(nativeEnter(event)).toBe(true);
      expect(paragraphs(view)).toEqual(["abcdef", "abcdef", "abcdef"]);
      expect(Boolean(input.lastIOSEnter)).toBe(pending);
    }, outline);
  }
});
