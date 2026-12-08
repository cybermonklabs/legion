import { expect, test } from "bun:test";
import type { Ctx } from "@milkdown/kit/ctx";
import { baseKeymap } from "@milkdown/kit/prose/commands";
import { keymap } from "@milkdown/kit/prose/keymap";
import { EditorState, Plugin, TextSelection } from "@milkdown/kit/prose/state";
import { EditorView } from "@milkdown/kit/prose/view";
import { caretBeforeEnterPlugin } from "../src/caret-before-enter";
import { createHeadlessProof } from "../src/lib-headless.js";
import { withDomWindow } from "./dom-window";

// On Android Chrome, Milkdown's input rules plugin handles Enter in its `handleDOMEvents.keydown`
// (`customInputRules`, `@milkdown/prose`), which prosemirror-view runs before its own keydown
// handler and that handler's read of the page's caret. These rows put a plugin that handles Enter
// so in a view, on any platform, and press Enter right after the browser moved the caret.

/** Paragraph 2's start: paragraph 1 spans 8 positions, its six characters and its two ends. */
const SECOND_START = 9;

/** What the view does as a row presses Enter, in order: a read of the page (its DOM observer's
 *  `flush`), and each transaction it dispatches, one that changes the document (`edit`) or one
 *  that moves the selection alone. */
type Act = "read" | "selection" | "edit";

/** Handles Enter as Milkdown's input rules plugin does on Android Chrome: in its
 *  `handleDOMEvents.keydown`, by calling the `handleKeyDown` props itself, the keymap's split
 *  among them, at `view.state.selection`, and preventing the browser's own action, so that
 *  prosemirror-view's `editHandlers.keydown` does not run for the key. */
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

/** The ProseMirror plugin `caretBeforeEnterPlugin` makes. `$prose` hands it back once its
 *  Milkdown wrapper has run; the factory ignores its context, so one that answers `$prose`'s wait
 *  and update is enough. */
async function caretBeforeEnter(): Promise<Plugin> {
  const proseContext = {
    update: (_slice: unknown, updater: (plugins: unknown[]) => unknown[]) => void updater([]),
    wait: async () => undefined,
  } as unknown as Ctx;
  await caretBeforeEnterPlugin(proseContext)();
  return caretBeforeEnterPlugin.plugin();
}

interface EnterRow {
  readonly view: EditorView;
  /** What the view did since the row began to press Enter. */
  readonly acts: readonly Act[];
  /** The browser moves the page's caret to `pos` and reports the move later: a capturing
   *  listener holds each `selectionchange` back from ProseMirror's. */
  moveThePagesCaret(pos: number): void;
  /** Enter, as the browser dispatches it on the focused editable. */
  pressEnter(): void;
}

/** Runs `row` against a focused view of three paragraphs `abcdef` with `enterBeforeTheKeydownRead`,
 *  the base keymap and the plugin under test, its caret at paragraph 2's start. */
async function withAnEnterRow(row: (enter: EnterRow) => void): Promise<void> {
  const { schema } = await createHeadlessProof();
  const abcdef = () => schema.node("paragraph", null, schema.text("abcdef"));
  const plugin = await caretBeforeEnter();
  await withDomWindow((window) => {
    const mount = window.document.body.appendChild(window.document.createElement("div"));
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
    // `EditorView` keeps its DOM observer in a field its declarations leave out.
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
        pressEnter: () => {
          recording = true;
          view.dom.dispatchEvent(
            new window.KeyboardEvent("keydown", {
              bubbles: true,
              cancelable: true,
              key: "Enter",
              keyCode: 13,
            }) as unknown as Event
          );
        },
      });
    } finally {
      view.destroy();
    }
  });
}

/** The text of each paragraph of `view`'s document. */
function paragraphs(view: EditorView): string[] {
  const texts: string[] = [];
  view.state.doc.forEach((block) => {
    texts.push(block.textContent);
  });
  return texts;
}

test("Enter handled before ProseMirror's keydown read splits the paragraph at the caret the page shows, after a move ProseMirror has not read", async () => {
  await withAnEnterRow(({ acts, moveThePagesCaret, pressEnter, view }) => {
    // The browser moves the caret before paragraph 2's `f`, as End and ArrowLeft do.
    moveThePagesCaret(SECOND_START + 5);
    expect(view.state.selection.head, "ProseMirror has not read the move").toBe(SECOND_START);
    pressEnter();

    // Without the plugin the split runs at ProseMirror's caret, paragraph 2's start, and leaves
    // an empty paragraph in front of paragraph 2.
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

// On Android Chrome, prosemirror-view's `readDOMChange` answers a DOM change that looks like
// Backspace by calling the `handleKeyDown` props with Backspace, and then suppresses its DOM
// observer's reads of the page's selection for 50 ms (`suppressSelectionUpdates`): `flush` takes
// no selection off the page while they are suppressed.
test("Enter reads nothing while ProseMirror suppresses its reads of the page's selection", async () => {
  await withAnEnterRow(({ acts, moveThePagesCaret, pressEnter, view }) => {
    // `EditorView` keeps its DOM observer in a field its declarations leave out.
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
