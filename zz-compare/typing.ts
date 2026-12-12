// The typing: the word shapes put in after a key, and the textarea's side of each path, words put
// into a real DOM textarea with the checkout's own listener installed, along each path a browser
// puts words into a box. The DOM is happy-dom, the Proof editor harness's own (resolved from
// <root>/packages/proof-editor), with three stand-ins for what it lacks (`openTyping`). The
// editor's side of each path is `Editor.put` (editor.ts).
import type { CaseSpec, ItemPlaces, MdNode } from "./cases.ts";
import { keptBoxAt } from "./named.ts";

export type TypingTarget = "key-caret" | "new-item";

/** Enter on a kept-box line splits off the item above it. Its new first paragraph is at the
 *  original item's index; the textarea's target is the end of the line above its kept caret. */
export function newItemAbove(
  text: string,
  items: readonly ItemPlaces[],
  spec: Pick<CaseSpec, "key" | "scope" | "from" | "to">,
  after: { readonly text: string; readonly caretAfterKey: number | undefined },
  parse: (text: string) => MdNode
): { readonly item: number; readonly caret: number } | undefined {
  const item = items[spec.from.item];
  if (spec.key !== "Enter" || item?.box === undefined || spec.from.name.startsWith("cont-") ||
    !keptBoxAt(text, parse(text), item.markerAt) || after.caretAfterKey === undefined) return undefined;
  const line = after.text.lastIndexOf("\n", after.caretAfterKey - 1) + 1;
  return { item: spec.from.item, caret: line - 1 };
}

/** The words put in where the textarea's typing rule rewrites words (`shapesAt`), each holding
 *  `Zed` once: plain words; words that start or end with a blank; words that hold a line break,
 *  after words or before them; words that start with a list marker, a bullet or a number; words
 *  that start with a mark's delimiters, a whole strong and an emphasis's opener alone; then words
 *  led by two and by three blanks, by a blank line, by a blank and a line break, words that end
 *  with a line break, and words that hold a blank line. */
export const WORD_SHAPES = [
  "Zed",
  " Zed",
  "Zed ",
  "Zed\nMore",
  "\nZed",
  "- Zed",
  "1. Zed",
  "**Zed**",
  "*Zed",
  "  Zed",
  "   Zed",
  "\n\nZed",
  " \nZed",
  "Zed\n",
  "Zed\n\nMore",
] as const;

/** The paths a browser puts words into a box by, each as the box's events see it. */
export const TYPING_PATHS = ["keys", "insert-text", "paste", "drop", "composition"] as const;
export type TypingPath = (typeof TYPING_PATHS)[number];

/** The box after words were typed along one path: its text and its caret, the selection's end
 *  (after a drop, which leaves the dropped words selected, the end of those words). */
export interface PathTyped {
  readonly path: TypingPath;
  readonly text: string;
  readonly caret: number;
}

/** One word shape put in along every path. */
export interface TypedWords {
  readonly words: string;
  readonly paths: readonly PathTyped[];
}

/** The word shapes put in at a typed-stage caret of `text`: every shape where an item's content
 *  opens, on its own marker line, with the marker of its sublist's first item (the outer item of
 *  `- - Bravo`), at the line's start, before that item's words or right before an inner marker
 *  there; also where that inner marker is an empty item's that CommonMark reads as the outer
 *  item's words, the outer item standing in another item; `Zed` alone at every other caret.
 *  These places come from GFM's tree of `text` alone, never from the checkout's typing rule, so a
 *  rule that stops rewriting words there still meets every shape. */
export function shapesAt(text: string, caret: number, parse: (text: string) => MdNode): readonly string[] {
  const start = text.lastIndexOf("\n", caret - 1) + 1;
  const end = text.indexOf("\n", caret);
  const lineEnd = end === -1 ? text.length : end;
  const items: { readonly node: MdNode; readonly depth: number }[] = [];
  const visit = (node: MdNode, depth: number) => {
    const next = depth + Number(node.type === "listItem");
    const at = node.position?.start.offset ?? -1;
    if (node.type === "listItem" && at >= start && at <= lineEnd) items.push({ depth: next, node });
    for (const child of node.children ?? []) visit(child, next);
  };
  visit(parse(text), 0);
  const contentOf = (node: MdNode) => node.children?.[0]?.position?.start.offset ?? -1;
  const first = items[0] === undefined ? -1 : contentOf(items[0].node);
  if (first === -1 || first > lineEnd) return ["Zed"];
  const place = Math.max(caret, first);
  for (const { node, depth } of items) {
    if (contentOf(node) !== place) continue;
    const block = node.children?.[0];
    if (block?.type === "list") return WORD_SHAPES;
    if (depth > 1 && block?.type === "paragraph" && /^(?:[-+*]|\d{1,9}[.)])[ \t]+$/.test(text.slice(place, lineEnd))) return WORD_SHAPES;
  }
  return ["Zed"];
}

/** Whether `typed` holds each of `shapes` once, each along each path once (`TYPING_PATHS`), and
 *  nothing else, as each side of a typed case must. */
export function holdsShapesAndPaths(
  typed: readonly { readonly words: string; readonly paths: readonly { readonly path: string }[] }[],
  shapes: readonly string[]
): boolean {
  return (
    typed.length === shapes.length &&
    shapes.every((words) => {
      const found = typed.filter((each) => each.words === words);
      return (
        found.length === 1 &&
        found[0].paths.length === TYPING_PATHS.length &&
        TYPING_PATHS.every((path) => found[0].paths.filter((each) => each.path === path).length === 1)
      );
    })
  );
}

/** Whether the key of an Enter case or a caret Tab or Shift+Tab case is typed after: it changed
 *  both the textarea's text (`text` before the key, `after` after it) and the editor's document
 *  (`before` and `doc`, the indices run.ts's document store gives the documents right before and
 *  right after the key, one index for equal documents). Typing after a key that changed nothing in
 *  one box or the other is outside R7 (spec v49): the words stand at the person's own caret, as if
 *  no key had been pressed. Such a case is compared right after the key only, where its no-op key
 *  is still compared. A key a box did not take changes nothing there, but for Enter the helper
 *  leaves to the browser, whose newline changes the text. */
export function typedStage(
  text: string,
  after: string,
  editor: { readonly before: number; readonly doc: number }
): boolean {
  return after !== text && editor.doc !== editor.before;
}

/** Which of the checkout's listeners the box runs: `listenListTyping` where the checkout exports
 *  it; else `textareaListInput` as the `beforeinput` listener alone, as hosts installed it before;
 *  else none, the browser's plain typing. */
export type TypingListener = "listenListTyping" | "textareaListInput" | "none";

/** The textarea helper's exports this module calls, where the checkout has them. */
export interface TypingHelper {
  listenListTyping?(field: HTMLTextAreaElement): () => void;
  textareaListInput?(event: InputEvent, field: HTMLTextAreaElement): boolean;
  /** The host's newline key: its list edit for an Enter keydown, and whether it took the key. */
  textareaListNewline?(event: KeyboardEvent, field: HTMLTextAreaElement, newlineKey: "Enter" | "Shift+Enter"): boolean;
  /** The newline key's edit, for a checkout with no `textareaListNewline`. */
  listNewlineEdit?(text: string, caret: number): { start: number; end: number; text: string; caret: number } | undefined;
}

export interface Typing {
  readonly listener: TypingListener;
  /** `text` with `words` typed at `caret` along each path (`TYPING_PATHS`), each from `text` and
   *  `caret` afresh. */
  type(text: string, caret: number, words: string): readonly PathTyped[];
  close(): Promise<void>;
}

// happy-dom, as far as this module drives it.
interface DomEvent {
  data?: string | null;
}
interface DomTextArea {
  value: string;
  readonly selectionStart: number;
  readonly selectionEnd: number;
  setSelectionRange(start: number, end: number): void;
  dispatchEvent(event: unknown): boolean;
}
interface DomDocument {
  readonly body: { appendChild(node: unknown): void };
  createElement(name: "textarea"): DomTextArea;
}
interface DomWindow {
  readonly document: DomDocument;
  readonly InputEvent: new (type: string, init: Record<string, unknown>) => DomEvent;
  readonly UIEvent: new (type: string, init: Record<string, unknown>) => DomEvent;
  readonly KeyboardEvent: new (type: string, init: Record<string, unknown>) => unknown;
  readonly DataTransfer: new () => { setData(format: string, data: string): void; getData(format: string): string };
  readonly happyDOM: { close(): Promise<void> };
}

/** A box in a happy-dom window, with the checkout's listener (`TypingListener`). happy-dom lacks
 *  three things a browser has, each put in by the smallest stand-in:
 *  - `document.execCommand`: the browser's insertText (no `beforeinput`, as Chromium and the Input
 *    Events tests have it, the text in the selection's place, the caret after it, then one
 *    non-cancelable `input`) and delete (the selection
 *    gone). Not the checkout's `standInExecCommand`, whose `setRangeText(…, "end")` happy-dom
 *    answers with the caret at the end of the whole text;
 *  - `CompositionEvent`, which happy-dom's window names as a plain `Event`: a `UIEvent` that
 *    carries the committed `data`;
 *  - an `InputEvent` whose `data` is null, as a browser's paste and drop are, which happy-dom's
 *    constructor reads as "": the event's own `data` set back to null.
 *  The browser's own typing, where no listener cancels an input, is the text in the selection's
 *  place and the caret after it, set directly: happy-dom's `setRangeText(…, "end")` puts the caret
 *  at the end of the whole text. A drop is Chrome's: its cancelable `beforeinput`, then, unless a
 *  listener cancels it, the words dropped at the caret and left selected, then its `input`. */
export async function openTyping(happyDomPath: string, helper: TypingHelper): Promise<Typing> {
  const { Window } = (await import(happyDomPath)) as { Window: new () => DomWindow };
  const window = new Window();
  const { document } = window;
  const field = document.createElement("textarea");
  document.body.appendChild(field);
  class CompositionEvent extends window.UIEvent {
    constructor(type: string, init: Record<string, unknown> & { readonly data?: string }) {
      super(type, init);
      this.data = init.data ?? "";
    }
  }
  const place = (words: string) => {
    const { value, selectionStart, selectionEnd } = field;
    field.value = value.slice(0, selectionStart) + words + value.slice(selectionEnd);
    field.setSelectionRange(selectionStart + words.length, selectionStart + words.length);
  };
  const inputEvent = (type: string, init: { inputType: string; data: string | null; cancelable: boolean; isComposing?: boolean; dataTransfer?: unknown }) => {
    const event = new window.InputEvent(type, { bubbles: true, ...init, data: init.data ?? "" });
    if (init.data === null) event.data = null;
    return event;
  };
  /** One input, as a browser fires it: `beforeinput`, and unless a listener cancels it the
   *  browser's own typing of `words` and `input`. */
  const input = (inputType: string, data: string | null, words: string, dataTransfer?: unknown) => {
    const before = inputEvent("beforeinput", { cancelable: true, data, dataTransfer, inputType });
    if (!field.dispatchEvent(before)) return;
    place(words);
    field.dispatchEvent(inputEvent("input", { cancelable: false, data, dataTransfer, inputType }));
  };
  Object.defineProperty(document, "execCommand", {
    configurable: true,
    value: (command: string, _showUi?: boolean, value?: string) => {
      if (command === "insertText") {
        const words = value ?? "";
        place(words);
        field.dispatchEvent(inputEvent("input", { cancelable: false, data: words, inputType: "insertText" }));
        return true;
      }
      if (command === "delete") {
        place("");
        return true;
      }
      return false;
    },
  });
  const listener: TypingListener =
    typeof helper.listenListTyping === "function"
      ? "listenListTyping"
      : typeof helper.textareaListInput === "function"
        ? "textareaListInput"
        : "none";
  // happy-dom's textarea is the DOM's HTMLTextAreaElement, the type the checkout's listeners take.
  const box = field as unknown as HTMLTextAreaElement;
  const install = (): (() => void) => {
    if (listener === "listenListTyping") return helper.listenListTyping?.(box) ?? (() => {});
    if (listener === "textareaListInput") {
      const onInput = (event: Event) => helper.textareaListInput?.(event as InputEvent, box);
      box.addEventListener("beforeinput", onInput);
      return () => box.removeEventListener("beforeinput", onInput);
    }
    return () => {};
  };
  const transfer = (words: string) => {
    const data = new window.DataTransfer();
    data.setData("text/plain", words);
    return data;
  };
  /** The box's newline key, Enter, as a person presses it to make a line break: an Enter keydown
   *  to the checkout's `textareaListNewline` with the box's newline key, as the host gives it (its
   *  list edit is one native insertText, whose own input the listener leaves alone); in a checkout
   *  without it, `listNewlineEdit` applied as the Enter stage applies it. Where neither takes the
   *  key, the browser's own line break follows: an `insertLineBreak` input. */
  const newline = () => {
    if (helper.textareaListNewline !== undefined) {
      const press = new window.KeyboardEvent("keydown", { bubbles: true, cancelable: true, key: "Enter" });
      if (helper.textareaListNewline(press as KeyboardEvent, box, "Enter")) return;
    } else {
      const { value, selectionStart, selectionEnd } = field;
      const edit = selectionStart === selectionEnd ? helper.listNewlineEdit?.(value, selectionStart) : undefined;
      if (edit !== undefined) {
        field.value = value.slice(0, edit.start) + edit.text + value.slice(edit.end);
        field.setSelectionRange(edit.caret, edit.caret);
        return;
      }
    }
    input("insertLineBreak", null, "\n");
  };
  const paths: Record<TypingPath, (words: string) => void> = {
    // Each key at the caret the one before left: a character its own insertText, a line break the
    // box's newline key.
    keys: (words) => {
      for (const key of words) {
        if (key === "\n") newline();
        else input("insertText", key, key);
      }
    },
    "insert-text": (words) => input("insertText", words, words),
    paste: (words) => input("insertFromPaste", null, words, transfer(words)),
    // The drop point is the caret: the selection collapsed there. As Chrome drops, the dropped
    // words stay selected when the `input` comes.
    drop: (words) => {
      const at = field.selectionStart;
      field.setSelectionRange(at, at);
      const dataTransfer = transfer(words);
      const init = { data: null, dataTransfer, inputType: "insertFromDrop" };
      if (!field.dispatchEvent(inputEvent("beforeinput", { ...init, cancelable: true }))) return;
      place(words);
      field.setSelectionRange(at, at + words.length);
      field.dispatchEvent(inputEvent("input", { ...init, cancelable: false }));
    },
    // The input method's composition: its start at the caret; the browser's updates, an input of
    // the composition (not cancelable) and the composed words at the caret with the caret after
    // them; then its end with the committed words.
    composition: (words) => {
      field.dispatchEvent(new CompositionEvent("compositionstart", { bubbles: true, data: "" }));
      const update = { cancelable: false, data: words, inputType: "insertCompositionText", isComposing: true };
      field.dispatchEvent(inputEvent("beforeinput", update));
      place(words);
      field.dispatchEvent(inputEvent("input", update));
      field.dispatchEvent(new CompositionEvent("compositionend", { bubbles: true, data: words }));
    },
  };
  // The checkout's listener may read the window's globals, as a page's code does.
  const globals = ["document", "window", "InputEvent", "CompositionEvent", "DataTransfer"] as const;
  const withGlobals = <T>(run: () => T): T => {
    const previous = globals.map((key) => [key, Object.getOwnPropertyDescriptor(globalThis, key)] as const);
    Object.assign(globalThis, {
      CompositionEvent,
      DataTransfer: window.DataTransfer,
      document,
      InputEvent: window.InputEvent,
      window,
    });
    try {
      return run();
    } finally {
      for (const [key, descriptor] of previous) {
        if (descriptor === undefined) Reflect.deleteProperty(globalThis, key);
        else Object.defineProperty(globalThis, key, descriptor);
      }
    }
  };
  return {
    close: () => window.happyDOM.close(),
    listener,
    type: (text, caret, words) =>
      withGlobals(() =>
        TYPING_PATHS.map((path) => {
          field.value = text;
          field.setSelectionRange(caret, caret);
          const uninstall = install();
          try {
            paths[path](words);
          } finally {
            uninstall();
          }
          return { caret: field.selectionEnd, path, text: field.value };
        })
      ),
  };
}
