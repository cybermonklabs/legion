import { expect, test } from "bun:test";
import {
  TextHistory,
  type TextRange,
  type TextSnapshot,
  type UndoAction,
  undoKeyOf,
} from "../src/textarea-history";
import { withDomWindow } from "./dom-window";

// An input's time, in epoch milliseconds. prosemirror-history reads a time of 0 as no input
// before, so the inputs here start later.
const START = 1_000_000;

/** A box holding `text` with `start` to `end` selected, and its history. */
function open(text: string, start: number, end = start): [TextHistory, TextSnapshot] {
  return [new TextHistory(text, { start, end }), { text, start, end }];
}

/** Types `typed` over `box`'s selection at `time`, as one `input` event `history` records, and
 *  answers the box after it. */
function type(history: TextHistory, box: TextSnapshot, typed: string, time: number): TextSnapshot {
  const caret = box.start + typed.length;
  const after = {
    text: box.text.slice(0, box.start) + typed + box.text.slice(box.end),
    start: caret,
    end: caret,
  };
  history.input(box, after, { time });
  return after;
}

/** Types each character of `run` 100 ms after the one before, the first at `time`. */
function typeRun(history: TextHistory, box: TextSnapshot, run: string, time: number): TextSnapshot {
  let at = box;
  for (const [index, char] of [...run].entries()) at = type(history, at, char, time + 100 * index);
  return at;
}

/** Presses Backspace in `box` at `time`: deletes its selection, or the character before its caret. */
function backspace(history: TextHistory, box: TextSnapshot, time: number): TextSnapshot {
  const start = box.start === box.end ? box.start - 1 : box.start;
  const after = { text: box.text.slice(0, start) + box.text.slice(box.end), start, end: start };
  history.input(box, after, { time });
  return after;
}

/** Presses Delete in `box` at `time`: deletes its selection, or the character after its caret. */
function forwardDelete(history: TextHistory, box: TextSnapshot, time: number): TextSnapshot {
  const { start } = box;
  const to = start === box.end ? start + 1 : box.end;
  const after = { text: box.text.slice(0, start) + box.text.slice(to), start, end: start };
  history.input(box, after, { time });
  return after;
}

test("a run typed with no pause over 500 ms is one undo, back to the text and caret before it", () => {
  const [history, box] = open("Hello", 5);
  typeRun(history, box, " world", START);
  expect(history.text).toBe("Hello world");
  expect(history.undo()).toEqual({ text: "Hello", start: 5, end: 5 });
  expect(history.canUndo).toBe(false);
});

test("a pause over 500 ms splits a typed run into two undos", () => {
  const [history, box] = open("", 0);
  const typed = typeRun(history, box, "ab", START);
  typeRun(history, typed, "cd", START + 100 + 501);
  expect(history.text).toBe("abcd");
  expect(history.undo()).toEqual({ text: "ab", start: 2, end: 2 });
  expect(history.undo()).toEqual({ text: "", start: 0, end: 0 });
  expect(history.canUndo).toBe(false);
});

test("close() splits a typed run into two undos", () => {
  const [history, box] = open("", 0);
  const typed = typeRun(history, box, "ab", START);
  history.close();
  typeRun(history, typed, "cd", START + 200);
  expect(history.text).toBe("abcd");
  expect(history.undo()).toEqual({ text: "ab", start: 2, end: 2 });
  expect(history.undo()).toEqual({ text: "", start: 0, end: 0 });
  expect(history.canUndo).toBe(false);
});

test("a mark's restore goes back to the history as it stood, undo and redo steps included, each time", () => {
  const [history, box] = open("", 0);
  const typed = typeRun(history, box, "ab", START);
  history.close();
  typeRun(history, typed, "cd", START + 200);
  expect(history.undo()).toEqual({ text: "ab", start: 2, end: 2 });
  const mark = history.mark();
  expect(mark.text).toBe("ab");
  for (const time of [START + 1000, START + 2000]) {
    type(history, typed, "x", time);
    expect([history.text, history.canRedo]).toEqual(["abx", false]);
    mark.restore();
    expect([history.text, history.canRedo]).toEqual(["ab", true]);
  }
  expect(history.redo()).toEqual({ text: "abcd", start: 4, end: 4 });
  expect(history.undo()).toEqual({ text: "ab", start: 2, end: 2 });
  expect(history.undo()).toEqual({ text: "", start: 0, end: 0 });
  expect(history.canUndo).toBe(false);
});

test("after Select All and typing over, undo gives back the replaced text with all of it selected", () => {
  // Select All moves the selection alone, which fires no input.
  const [history] = open("old words", 9);
  typeRun(history, { text: "old words", start: 0, end: 9 }, "new", START);
  expect(history.text).toBe("new");
  expect(history.undo()).toEqual({ text: "old words", start: 0, end: 9 });
  expect(history.canUndo).toBe(false);
});

test("Backspace run in the middle of the text is one undo, back to the text and caret before it", () => {
  const [history, box] = open("one two three", 7);
  let at = box;
  for (const time of [START, START + 100, START + 200]) at = backspace(history, at, time);
  expect(history.text).toBe("one  three");
  expect(history.undo()).toEqual({ text: "one two three", start: 7, end: 7 });
  expect(history.canUndo).toBe(false);
});

test("deleting a selection in the middle of the text, undo gives it back selected", () => {
  const [history, box] = open("one two three", 4, 7);
  backspace(history, box, START);
  expect(history.text).toBe("one  three");
  expect(history.undo()).toEqual({ text: "one two three", start: 4, end: 7 });
});

test("a backward selection cut comes back backward on undo, and redo leaves the caret the cut left", () => {
  const selected: TextRange = { start: 4, end: 7, direction: "backward" };
  const history = new TextHistory("abc XYZ", selected);
  history.input(selected, { text: "abc ", start: 4, end: 4 }, { time: START });
  expect(history.undo()).toEqual({ text: "abc XYZ", ...selected });
  expect(history.redo()).toEqual({ text: "abc ", start: 4, end: 4 });
  expect(history.undo()).toEqual({ text: "abc XYZ", ...selected });
});

test("a run typed over a forward selection comes back selected forward on undo, though each later key found a caret", () => {
  const selected: TextRange = { start: 4, end: 7, direction: "forward" };
  const history = new TextHistory("abc XYZ", selected);
  const typed = typeRun(history, { text: "abc XYZ", ...selected }, "ok", START);
  expect(history.text).toBe("abc ok");
  expect(history.undo()).toEqual({ text: "abc XYZ", ...selected });
  expect(history.redo()).toEqual(typed);
  expect(history.undo()).toEqual({ text: "abc XYZ", ...selected });
});

test("text typed over a selection whose direction alone changed comes back in that direction", () => {
  // The history stands at the word selected forward; the reader selects it again from its end.
  const history = new TextHistory("one two", { start: 4, end: 7, direction: "forward" });
  const backward: TextRange = { start: 4, end: 7, direction: "backward" };
  history.input(backward, { text: "one 2", start: 5, end: 5 }, { time: START });
  expect(history.undo()).toEqual({ text: "one two", ...backward });
});

test("undo gives back a step's first selection and redo its last, though the selection moved after the step closed", () => {
  const [history, box] = open("Hello", 5);
  typeRun(history, box, "!!", START);
  // Before each key the reader selects "Hello" from its end with a caret key or a pointer press,
  // which closes the step and changes no text.
  const selectHello = () => {
    history.close();
    history.select({ start: 0, end: 5, direction: "backward" });
  };
  selectHello();
  expect(history.undo()).toEqual({ text: "Hello", start: 5, end: 5 });
  selectHello();
  expect(history.redo()).toEqual({ text: "Hello!!", start: 7, end: 7 });
  selectHello();
  expect(history.undo()).toEqual({ text: "Hello", start: 5, end: 5 });
});

test("a selection that moves while its step is open is where the step ends, and redo puts it back", () => {
  // " XY" dropped at the end is selected when the drop's input comes, and the selection settles
  // after it before the step closes.
  const [history, box] = open("abcd", 0);
  history.input(box, { text: "abcd XY", start: 5, end: 7 }, { time: START });
  history.select({ start: 7, end: 7 });
  history.close();
  // A click once the step closed changes no step.
  history.select({ start: 2, end: 2 });
  expect(history.undo()).toEqual({ text: "abcd", start: 0, end: 0 });
  expect(history.redo()).toEqual({ text: "abcd XY", start: 7, end: 7 });
});

test("a forward selection that moves while its step is open is where the step ends, and redo puts it back forward", () => {
  // " XY" dropped at the end is selected when the drop's input comes, with no direction, and the
  // selection settles on it forward before the step closes.
  const [history, box] = open("abcd", 0);
  history.input(box, { text: "abcd XY", start: 5, end: 7 }, { time: START });
  history.select({ start: 5, end: 7, direction: "forward" });
  history.close();
  // A click once the step closed changes no step.
  history.select({ start: 2, end: 2 });
  expect(history.undo()).toEqual({ text: "abcd", start: 0, end: 0 });
  expect(history.redo()).toEqual({ text: "abcd XY", start: 5, end: 7, direction: "forward" });
});

test("each of two steps undone and redone gives back its own selections, wherever the caret stood", () => {
  const [history, box] = open("Hello", 5);
  typeRun(history, box, " world", START);
  // The reader selects "Hello" and types over it.
  typeRun(history, { text: "Hello world", start: 0, end: 5 }, "Hi", START + 2000);
  expect(history.text).toBe("Hi world");
  // Before each key the reader clicks somewhere in the text: the press closes the step, and the
  // click changes no text.
  const keys = [
    [4, () => history.undo(), { text: "Hello world", start: 0, end: 5 }],
    [1, () => history.undo(), { text: "Hello", start: 5, end: 5 }],
    [0, () => history.redo(), { text: "Hello world", start: 11, end: 11 }],
    [3, () => history.redo(), { text: "Hi world", start: 2, end: 2 }],
    [6, () => history.undo(), { text: "Hello world", start: 0, end: 5 }],
    [9, () => history.undo(), { text: "Hello", start: 5, end: 5 }],
  ] as const;
  for (const [caret, key, restored] of keys) {
    history.close();
    history.select({ start: caret, end: caret });
    expect({ caret, restored: key() }).toEqual({ caret, restored });
  }
  expect([history.canUndo, history.canRedo]).toEqual([false, true]);
});

test("a step that leaves its text selected backward is redone with it selected backward", () => {
  // The input writes " three" and selects "three" from its end.
  const [history, box] = open("one two", 7);
  const written: TextSnapshot = { text: "one two three", start: 8, end: 13, direction: "backward" };
  history.input(box, written, { time: START });
  // Before each key the reader clicks in the text, which closes the step and changes no text.
  history.close();
  history.select({ start: 0, end: 0 });
  expect(history.undo()).toEqual({ text: "one two", start: 7, end: 7 });
  history.close();
  history.select({ start: 2, end: 2 });
  expect(history.redo()).toEqual(written);
});

test("a step over a forward selection undoes to it forward and redoes to the forward selection it ended at, each time", () => {
  // The input writes "three" over "two", both selected forward, as a list key carries a
  // selection through its edit.
  const selected: TextRange = { start: 4, end: 7, direction: "forward" };
  const history = new TextHistory("one two", selected);
  const written: TextSnapshot = { text: "one three", start: 4, end: 9, direction: "forward" };
  history.input(selected, written, { time: START });
  // Before each key the reader clicks in the text, which closes the step and changes no text.
  const keys = [
    [0, () => history.undo(), { text: "one two", ...selected }],
    [2, () => history.redo(), written],
    [1, () => history.undo(), { text: "one two", ...selected }],
    [3, () => history.redo(), written],
  ] as const;
  for (const [caret, key, restored] of keys) {
    history.close();
    history.select({ start: caret, end: caret });
    expect({ caret, restored: key() }).toEqual({ caret, restored });
  }
});

test("a step over a selection of no direction undoes and redoes to selections of none, though a forward one stood at each key", () => {
  // The input writes "three" over "two" and selects it, with no direction either time.
  const selected = { start: 4, end: 7 };
  const history = new TextHistory("one two", selected);
  const written = { text: "one three", start: 4, end: 9 };
  history.input(selected, written, { time: START });
  // Before each key the reader selects "one" forward, which closes the step and changes no text.
  const selectOne = () => {
    history.close();
    history.select({ start: 0, end: 3, direction: "forward" });
  };
  selectOne();
  expect(history.undo()).toEqual({ text: "one two", ...selected });
  selectOne();
  expect(history.redo()).toEqual(written);
  selectOne();
  expect(history.undo()).toEqual({ text: "one two", ...selected });
});

test("steps past prosemirror-history's depth are cut, and the steps kept undo and redo in order", () => {
  // prosemirror-history keeps 100 steps, and cuts the oldest once an input makes 121.
  const [history, box] = open("", 0);
  let at = box;
  for (let step = 0; step < 121; step++) {
    history.close();
    at = type(history, at, "x", START + 100 * step);
  }
  const undone: (TextSnapshot | null)[] = [];
  while (history.canUndo) undone.push(history.undo());
  expect(undone).toHaveLength(100);
  expect(undone.at(-1)).toEqual({ text: "x".repeat(21), start: 21, end: 21 });
  expect(history.undo()).toBeNull();
  const redone: (TextSnapshot | null)[] = [];
  while (history.canRedo) redone.push(history.redo());
  expect(redone).toHaveLength(100);
  expect(redone.at(-1)).toEqual(at);
  expect(history.redo()).toBeNull();
});

test("text typed into a run of one character is one undo with the text typed after it", () => {
  const [history, box] = open("    foo", 0);
  typeRun(history, box, " x", START);
  expect(history.text).toBe(" x    foo");
  expect(history.undo()).toEqual({ text: "    foo", start: 0, end: 0 });
  expect(history.canUndo).toBe(false);
});

test("one composition is one undo, though it pauses over 500 ms between its inputs", () => {
  const [history, box] = open("Say ", 4);
  let at = box;
  for (const [index, composing] of ["n", "に", "にh", "にほ", "日本"].entries()) {
    const caret = 4 + composing.length;
    const after = { text: `Say ${composing}`, start: caret, end: caret };
    history.input(at, after, { composition: 1, time: START + 1000 * index });
    at = after;
  }
  expect(history.text).toBe("Say 日本");
  expect(history.undo()).toEqual({ text: "Say ", start: 4, end: 4 });
  expect(history.canUndo).toBe(false);
});

test("reset leaves nothing to undo or redo", () => {
  const [history, box] = open("", 0);
  typeRun(history, typeRun(history, box, "ab", START), "cd", START + 1000);
  history.undo();
  expect([history.canUndo, history.canRedo]).toEqual([true, true]);
  history.reset("Fresh text", { start: 10, end: 10 });
  expect(history.text).toBe("Fresh text");
  expect([history.canUndo, history.canRedo]).toEqual([false, false]);
  expect(history.undo()).toBeNull();
  expect(history.redo()).toBeNull();
  expect(history.text).toBe("Fresh text");
});

test("redo after undo gives back the text and the caret the undo took back", () => {
  const [history, box] = open("Hello", 5);
  typeRun(history, box, "!!", START);
  expect(history.undo()).toEqual({ text: "Hello", start: 5, end: 5 });
  expect(history.redo()).toEqual({ text: "Hello!!", start: 7, end: 7 });
  expect([history.canUndo, history.canRedo]).toEqual([true, false]);
});

test("typing after an undo leaves nothing to redo", () => {
  const [history, box] = open("Hello", 5);
  typeRun(history, box, "!!", START);
  history.undo();
  type(history, box, "?", START + 1000);
  expect(history.text).toBe("Hello?");
  expect(history.canRedo).toBe(false);
  expect(history.redo()).toBeNull();
});

test("undo and redo with nothing to do give null and leave the text", () => {
  const [history] = open("Hello", 5);
  expect(history.undo()).toBeNull();
  expect(history.redo()).toBeNull();
  expect(history.text).toBe("Hello");
});

test("an input that leaves the text as it was records nothing", () => {
  const [history, box] = open("Hello", 5);
  history.input(box, { text: "Hello", start: 2, end: 2 }, { time: START });
  expect(history.canUndo).toBe(false);
  expect(history.undo()).toBeNull();
});

test("newlines in the text keep its offsets", () => {
  const [history, box] = open("first\nsecond", 6);
  const typed = typeRun(history, box, "new\n", START);
  expect(typed).toEqual({ text: "first\nnew\nsecond", start: 10, end: 10 });
  expect(history.text).toBe(typed.text);
  expect(history.undo()).toEqual({ text: "first\nsecond", start: 6, end: 6 });
  expect(history.redo()).toEqual(typed);
  // A selection across a newline, from "st" of the first line to "ne" of the second.
  type(history, { ...typed, start: 3, end: 8 }, "X", START + 2000);
  expect(history.text).toBe("firXw\nsecond");
  expect(history.undo()).toEqual({ text: "first\nnew\nsecond", start: 3, end: 8 });
});

test("Delete and Backspace in a run of one character undo to the text and caret before them, wherever the caret stands", () => {
  const presses = [
    [0, forwardDelete],
    [2, forwardDelete],
    [2, backspace],
    [4, backspace],
  ] as const;
  for (const [caret, press] of presses) {
    const [history, box] = open("aaaa", caret);
    const pressed = press(history, press(history, box, START), START + 100);
    expect(history.text).toBe("aa");
    expect(history.undo()).toEqual({ text: "aaaa", start: caret, end: caret });
    expect(history.canUndo).toBe(false);
    expect(history.redo()).toEqual(pressed);
  }
});

// 😀 and 😁 are two UTF-16 code units each, and their first code unit is the same.
test("emoji typed, deleted and typed over a selection keep their UTF-16 offsets", () => {
  const [history, box] = open("😁", 0);
  const typed = typeRun(history, box, "😀😀", START);
  expect(typed).toEqual({ text: "😀😀😁", start: 4, end: 4 });
  expect(history.undo()).toEqual({ text: "😁", start: 0, end: 0 });
  expect(history.redo()).toEqual(typed);
  history.input(typed, { text: "😀😁", start: 2, end: 2 }, { time: START + 1000 });
  expect(history.text).toBe("😀😁");
  expect(history.undo()).toEqual(typed);

  // A selection that ends in the emoji typed over it.
  const [over, selected] = open("a😀b", 0, 3);
  const typedOver = type(over, selected, "😀", START);
  expect(typedOver).toEqual({ text: "😀b", start: 2, end: 2 });
  expect(over.undo()).toEqual({ text: "a😀b", start: 0, end: 3 });
  expect(over.redo()).toEqual(typedOver);
});

// A script's write in the same input as a key, where no selection of the input reaches it.
test("an input that also changed text outside its selections is one undo of all it changed", () => {
  const inputs: [number, TextSnapshot][] = [
    // "X" typed after "abc", and "def" written as "deg".
    [3, { text: "abcX deg", start: 4, end: 4 }],
    // "X" typed at the end, and "abc" written as "abd".
    [7, { text: "abd defX", start: 8, end: 8 }],
  ];
  for (const [caret, after] of inputs) {
    const [history, box] = open("abc def", caret);
    history.input(box, after, { time: START });
    expect(history.text).toBe(after.text);
    expect(history.undo()).toEqual({ text: "abc def", start: caret, end: caret });
    expect(history.redo()).toEqual(after);
  }
});

/** Each platform's user agent, as `hasMod` reads it, its command key and the other platform's. */
const PLATFORMS = [
  [
    "macOS",
    "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.2 Safari/605.1.15",
    "metaKey",
    "ctrlKey",
  ],
  [
    "Linux",
    "Mozilla/5.0 (X11; Linux x86_64; rv:133.0) Gecko/20100101 Firefox/133.0",
    "ctrlKey",
    "metaKey",
  ],
] as const;

/** Each chord held with the platform's command key, Mod: its key, the rest of its keydown and
 *  what it asks for. */
const CHORDS: [string, string, KeyboardEventInit, UndoAction | null][] = [
  ["Mod-z", "z", { keyCode: 90 }, "undo"],
  ["Mod-Shift-z", "Z", { keyCode: 90, shiftKey: true }, "redo"],
  ["Mod-Shift-z read as z (Caps Lock)", "z", { keyCode: 90, shiftKey: true }, "redo"],
  ["Mod-y", "y", { keyCode: 89 }, "redo"],
  ["Mod-Shift-y", "Y", { keyCode: 89, shiftKey: true }, null],
  ["Mod-z read as я on a Cyrillic layout", "я", { keyCode: 90 }, "undo"],
  ["Mod-Shift-z read as Я on a Cyrillic layout", "Я", { keyCode: 90, shiftKey: true }, "redo"],
  ["Mod-y read as н on a Cyrillic layout", "н", { keyCode: 89 }, "redo"],
  ["Mod-Alt-z", "z", { keyCode: 90, altKey: true }, null],
  ["Mod-z during a composition", "z", { keyCode: 90, isComposing: true }, null],
  ["Mod-Space whose key code reads 90", " ", { keyCode: 90 }, null],
  ["Mod-x", "x", { keyCode: 88 }, null],
];

/** What `undoKeyOf` answers for a keydown of `key` with `init`, on a browser whose user agent is
 *  `userAgent`. */
function keyAction(userAgent: string, key: string, init: KeyboardEventInit) {
  return withDomWindow(() => {
    const own = Object.getOwnPropertyDescriptor(globalThis, "navigator");
    Object.defineProperty(globalThis, "navigator", { configurable: true, value: { userAgent } });
    try {
      return undoKeyOf(new KeyboardEvent("keydown", { key, ...init }));
    } finally {
      if (own === undefined) Reflect.deleteProperty(globalThis, "navigator");
      else Object.defineProperty(globalThis, "navigator", own);
    }
  });
}

for (const [platform, userAgent, mod, other] of PLATFORMS) {
  const modName = mod === "metaKey" ? "Meta" : "Ctrl";
  for (const [chord, key, init, action] of CHORDS) {
    test(`on ${platform}, ${chord.replace("Mod", modName)} asks for ${action ?? "nothing"}`, async () => {
      expect(await keyAction(userAgent, key, { ...init, [mod]: true })).toBe(action);
    });
  }

  test(`on ${platform}, z asks for nothing without ${modName}, with the other platform's key in its place, or with both`, async () => {
    expect(await keyAction(userAgent, "z", { keyCode: 90 })).toBeNull();
    expect(await keyAction(userAgent, "z", { keyCode: 90, [other]: true })).toBeNull();
    expect(await keyAction(userAgent, "z", { keyCode: 90, [mod]: true, [other]: true })).toBeNull();
  });
}
