// The typing: the word shapes put in after a key, and the textarea's side of each path, words put
// into a real DOM textarea with the checkout's own listener installed, along each path a browser
// puts words into a box. The DOM is happy-dom, the Proof editor harness's own (resolved from
// <root>/packages/proof-editor), with three stand-ins for what it lacks (`openTyping`). The
// editor's side of each path is `Editor.put` (editor.ts). The textarea's key is here too
// (`textareaKey`): the helper's edit, and the same key through the checkout's key handler in that
// box, with what the box's own code did besides its text (`BoxConduct`).
import type { CaseSpec, ItemPlaces, Key, MdNode } from "./cases.ts";
import type { Helper } from "./editor.ts";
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
 *  (after a drop, which leaves the dropped words selected, the end of those words), and what its
 *  own code did besides (`BoxConduct`). */
export interface PathTyped extends BoxConduct {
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

/** A native command the box issued through `document.execCommand`: the selection it replaced, as
 *  that stood at the call, and the words it put there (none for `delete`). */
export interface NativeCommand {
  readonly command: "insertText" | "delete";
  readonly start: number;
  readonly end: number;
  readonly text: string;
}

/** What the box's own code did besides its text during a key or along one path: each error it
 *  raised, thrown out of a key handler or a helper, or caught by the window from a listener, and
 *  each breach of one native edit per change (`nativeEditBreach`). happy-dom reports a listener's
 *  error only as the window's `error` event and goes on, the browser's own input included, so the
 *  text alone can hide it. Each list is absent where empty. */
export interface BoxConduct {
  readonly errors?: readonly string[];
  readonly breaches?: readonly string[];
  readonly commands?: readonly NativeCommand[];
}

/** Why one step of the box's own code, one call into its key handler or one event's listeners,
 *  breaks one native edit per change, or undefined where it keeps it. The box's undo is the
 *  browser's undo of one native command, so a step that changes the text `before` into `after`
 *  issues exactly one (`commands`), whose replaced range and words give `after` from `before`; a
 *  step that changes nothing issues none. */
export function nativeEditBreach(before: string, after: string, commands: readonly NativeCommand[]): string | undefined {
  if (commands.length === 0)
    return after === before ? undefined : `changed the text with no native command: ${JSON.stringify(before)} to ${JSON.stringify(after)}`;
  if (commands.length > 1) return `issued ${commands.length} native commands for one change: ${JSON.stringify(commands)}`;
  const [command] = commands;
  if (after === before) return `issued a native command where the text did not change: ${JSON.stringify(command)}`;
  const made = before.slice(0, command.start) + command.text + before.slice(command.end);
  return made === after
    ? undefined
    : `native ${command.command} over ${command.start}..${command.end} gives ${JSON.stringify(made)}, not the box's ${JSON.stringify(after)}`;
}

/** An error as a record keeps it: its name and message, and the first frame of its stack. */
function errorText(error: unknown): string {
  if (!(error instanceof Error)) return String(error);
  const frame = error.stack?.split("\n").find((line) => line.trimStart().startsWith("at "))?.trim();
  return `${error.name}: ${error.message}${frame === undefined ? "" : ` (${frame})`}`;
}

function conductOf(errors: readonly string[], breaches: readonly string[], commands: readonly NativeCommand[]): BoxConduct {
  return {
    ...(errors.length > 0 ? { errors } : {}),
    ...(breaches.length > 0 ? { breaches } : {}),
    ...(commands.length > 0 ? { commands } : {}),
  };
}

/** The textarea's key without the words typed after it (`textareaKey`). */
export interface KeyPressed extends BoxConduct {
  readonly range: readonly [number, number];
  readonly taken: boolean;
  /** The helper took the key with an edit that changes nothing: for Tab and Shift+Tab an empty
   *  range and replacement, as `textareaListKey` reads one; for the newline key an edit that
   *  leaves the text as it was. */
  readonly noChange: boolean;
  /** The text right after the key. */
  readonly text: string;
  /** For Enter and a caret Tab or Shift+Tab, the caret the key left, where the words are put in. */
  readonly caretAfterKey: number | undefined;
  /** The caret, or the ends of the selection, as the key left them: Enter's edit's caret, or the
   *  one after the browser's newline; where the Tab edit maps them, or where they were where the
   *  helper returns none. */
  readonly selectionAfterKey: readonly [number, number];
}

/** The textarea's key on `text` at `from`, or over `from`..`to` for a selection, applying the
 *  helper's edit as the probes do: Enter's edit, or the browser's own newline where the helper
 *  returns none; Tab's and Shift+Tab's edit, or nothing. For Enter and a caret Tab or Shift+Tab,
 *  the caret the key left, where words typed after it go in: Enter's edit's caret, or the one after
 *  the browser's newline; the Tab edit's mapped caret, as `textareaListKey` puts the caret back, or
 *  the same place where the helper returns nothing. A selection is not typed after, since typing
 *  would replace it. The same key goes through the checkout's key handler in `typing`'s box
 *  (`Typing.press`): what that box's code did besides its text is the key's, and so is a handler
 *  that leaves another text than the edit. An edit that throws leaves the text and the selection
 *  as they were, with its error, so that the case is still compared. */
export function textareaKey(helper: Helper, typing: Typing, text: string, key: Key, from: number, to: number | undefined): KeyPressed {
  const errors: string[] = [];
  let planned: KeyPressed;
  try {
    planned = helperKey(helper, text, key, from, to);
  } catch (error) {
    errors.push(errorText(error));
    const end = to ?? from;
    planned = { caretAfterKey: undefined, noChange: false, range: [from, end], selectionAfterKey: [from, end], taken: false, text };
  }
  const pressed = typing.press(text, from, to ?? from, key);
  if (pressed === undefined) return { ...planned, ...conductOf(errors, [], []) };
  const breaches = [...(pressed.breaches ?? [])];
  if (errors.length === 0 && pressed.errors === undefined && pressed.text !== planned.text)
    breaches.push(`the key handler left ${JSON.stringify(pressed.text)}, not the edit's ${JSON.stringify(planned.text)}`);
  return { ...planned, ...conductOf([...errors, ...(pressed.errors ?? [])], breaches, pressed.commands) };
}

function helperKey(helper: Helper, text: string, key: Key, from: number, to: number | undefined): KeyPressed {
  if (key === "Enter") {
    const edit = helper.listNewlineEdit(text, from);
    const after =
      edit === undefined
        ? `${text.slice(0, from)}\n${text.slice(from)}`
        : text.slice(0, edit.start) + edit.text + text.slice(edit.end);
    const caret = edit === undefined ? from + 1 : edit.caret;
    return {
      caretAfterKey: caret,
      noChange: edit !== undefined && after === text,
      range: [from, from],
      selectionAfterKey: [caret, caret],
      taken: edit !== undefined,
      text: after,
    };
  }
  const end = to ?? from;
  const outdent = key === "Shift-Tab";
  const edit = to === undefined ? helper.listTabEdit(text, from, outdent) : helper.listSelectionTabEdit(text, from, end, outdent);
  const after = edit === undefined ? text : text.slice(0, edit.start) + edit.replacement + text.slice(edit.end);
  const selectionAfterKey = edit === undefined ? ([from, end] as const) : ([edit.map(from), edit.map(end)] as const);
  return {
    caretAfterKey: to === undefined ? selectionAfterKey[0] : undefined,
    noChange: edit !== undefined && edit.start === edit.end && edit.replacement === "",
    range: [from, end],
    selectionAfterKey,
    taken: edit !== undefined,
    text: after,
  };
}

/** Which of the checkout's listeners the box runs: `listenListTyping` where the checkout exports
 *  it; else `textareaListInput` as the `beforeinput` listener alone, as hosts installed it before;
 *  else none, the browser's plain typing. */
export type TypingListener = "listenListTyping" | "textareaListInput" | "none";

/** The textarea helper's exports this module calls, where the checkout has them. */
export interface TypingHelper {
  listenListTyping?(field: HTMLTextAreaElement): () => void;
  textareaListInput?(event: InputEvent, field: HTMLTextAreaElement): boolean;
  /** The host's Tab and Shift+Tab: its list edit for a Tab keydown, and whether it took the key. */
  textareaListKey?(event: KeyboardEvent, field: HTMLTextAreaElement): boolean;
  /** The host's newline key: its list edit for an Enter keydown, and whether it took the key. */
  textareaListNewline?(event: KeyboardEvent, field: HTMLTextAreaElement, newlineKey: "Enter" | "Shift+Enter"): boolean;
  /** The newline key's edit, for a checkout with no `textareaListNewline`. */
  listNewlineEdit?(text: string, caret: number): { start: number; end: number; text: string; caret: number } | undefined;
}

/** The listener the box runs for `helper` (`TypingListener`). */
export function typingListener(helper: TypingHelper): TypingListener {
  return typeof helper.listenListTyping === "function"
    ? "listenListTyping"
    : typeof helper.textareaListInput === "function"
      ? "textareaListInput"
      : "none";
}

/** A key pressed in the box through the checkout's key handler: the text and the selection it
 *  left, whether the handler took the key, the native commands the box issued, and what its code
 *  did besides (`BoxConduct`). */
export interface KeyHandled extends BoxConduct {
  readonly text: string;
  readonly selection: readonly [number, number];
  readonly taken: boolean;
  readonly commands: readonly NativeCommand[];
}

export interface Typing {
  readonly listener: TypingListener;
  /** `text` with `words` typed at `caret` along each path (`TYPING_PATHS`), each from `text` and
   *  `caret` afresh. */
  type(text: string, caret: number, words: string): readonly PathTyped[];
  /** `key` pressed on `text` with `from`..`to` selected, through the checkout's handler for it as
   *  a host calls it on a keydown, with the checkout's listener installed: `textareaListKey` for
   *  Tab and Shift+Tab, `textareaListNewline` for Enter, where a handler that does not take the
   *  key leaves the browser's own line break. Undefined where the checkout has no such handler. */
  press(text: string, from: number, to: number, key: Key): KeyHandled | undefined;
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
  addEventListener(type: "error", listener: (event: { readonly error?: unknown; readonly message?: string }) => void): void;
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
 *  listener cancels it, the words dropped at the caret and left selected, then its `input`.
 *  Each step of the box's own code, one call into a key handler or one event fired at the box, is
 *  checked once it returns against the native commands it issued (`nativeEditBreach`); an event a
 *  step fires inside itself, as a command's own `input`, is that step's. The browser's own typing
 *  is no step. A throw out of the box's code and each window `error` event during a key or a path
 *  are that key's or that path's errors (`BoxConduct`). */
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
  // What the box's code does during the key or the path now running (`watch`).
  let watched: { readonly commands: NativeCommand[]; readonly errors: string[]; readonly breaches: string[] } | undefined;
  let stepping = false;
  const step = <T>(run: () => T): T => {
    const seen = watched;
    if (stepping || seen === undefined) return run();
    const before = field.value;
    const issued = seen.commands.length;
    stepping = true;
    try {
      return run();
    } finally {
      stepping = false;
      const breach = nativeEditBreach(before, field.value, seen.commands.slice(issued));
      if (breach !== undefined) seen.breaches.push(breach);
    }
  };
  const dispatch = (event: unknown) => step(() => field.dispatchEvent(event));
  window.addEventListener("error", (event) => watched?.errors.push(errorText(event.error ?? event.message)));
  const watch = (run: () => void) => {
    const seen = { breaches: [] as string[], commands: [] as NativeCommand[], errors: [] as string[] };
    watched = seen;
    try {
      run();
    } catch (error) {
      seen.errors.push(errorText(error));
    } finally {
      watched = undefined;
    }
    return seen;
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
    if (!dispatch(before)) return;
    place(words);
    dispatch(inputEvent("input", { cancelable: false, data, dataTransfer, inputType }));
  };
  Object.defineProperty(document, "execCommand", {
    configurable: true,
    value: (command: string, _showUi?: boolean, value?: string) => {
      if (command !== "insertText" && command !== "delete") return false;
      const words = command === "insertText" ? (value ?? "") : "";
      watched?.commands.push({ command, end: field.selectionEnd, start: field.selectionStart, text: words });
      place(words);
      if (command === "insertText") field.dispatchEvent(inputEvent("input", { cancelable: false, data: words, inputType: "insertText" }));
      return true;
    },
  });
  const listener = typingListener(helper);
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
      if (step(() => helper.textareaListNewline?.(press as KeyboardEvent, box, "Enter"))) return;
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
      if (!dispatch(inputEvent("beforeinput", { ...init, cancelable: true }))) return;
      place(words);
      field.setSelectionRange(at, at + words.length);
      dispatch(inputEvent("input", { ...init, cancelable: false }));
    },
    // The input method's composition: its start at the caret; the browser's updates, an input of
    // the composition (not cancelable) and the composed words at the caret with the caret after
    // them; then its end with the committed words.
    composition: (words) => {
      dispatch(new CompositionEvent("compositionstart", { bubbles: true, data: "" }));
      const update = { cancelable: false, data: words, inputType: "insertCompositionText", isComposing: true };
      dispatch(inputEvent("beforeinput", update));
      place(words);
      dispatch(inputEvent("input", update));
      dispatch(new CompositionEvent("compositionend", { bubbles: true, data: words }));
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
    press: (text, from, to, key) => {
      if ((key === "Enter" ? helper.textareaListNewline : helper.textareaListKey) === undefined) return undefined;
      return withGlobals(() => {
        field.value = text;
        field.setSelectionRange(from, to);
        let taken = false;
        const seen = watch(() => {
          const uninstall = install();
          try {
            const event = new window.KeyboardEvent("keydown", {
              bubbles: true,
              cancelable: true,
              key: key === "Enter" ? "Enter" : "Tab",
              shiftKey: key === "Shift-Tab",
            }) as KeyboardEvent;
            taken = step(() => (key === "Enter" ? helper.textareaListNewline?.(event, box, "Enter") : helper.textareaListKey?.(event, box))) === true;
            if (!taken && key === "Enter") input("insertLineBreak", null, "\n");
          } finally {
            uninstall();
          }
        });
        return {
          commands: seen.commands,
          selection: [field.selectionStart, field.selectionEnd],
          taken,
          text: field.value,
          ...conductOf(seen.errors, seen.breaches, seen.commands),
        };
      });
    },
    type: (text, caret, words) =>
      withGlobals(() =>
        TYPING_PATHS.map((path) => {
          field.value = text;
          field.setSelectionRange(caret, caret);
          const seen = watch(() => {
            const uninstall = install();
            try {
              paths[path](words);
            } finally {
              uninstall();
            }
          });
          return { caret: field.selectionEnd, path, text: field.value, ...conductOf(seen.errors, seen.breaches, seen.commands) };
        })
      ),
  };
}
