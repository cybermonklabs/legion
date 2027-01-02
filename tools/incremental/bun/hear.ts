// Hears where code takes a piece of the program's own text: a function as text, or a stack, which says on which line each function stands.
// What it gets then depends on every byte of the project's modules, comments and functions that never ran among them.
import { COLLECTIONS, MARKS_GLOBAL, PLACES_GLOBAL, type Places } from "./told";

// As Bun prints them: a statement at the start of a body, or `(mark, expression)` as the body of an arrow function.
const ONE = `${MARKS_GLOBAL}\\[\\d+\\]\\[\\d+\\] ?= ?1`;
const ALONE = new RegExp(`\\{\\s*${ONE};\\s*\\}`, "g");
const FIRST = new RegExp(`\\s*${ONE};`, "g");
const BEFORE = new RegExp(`\\(${ONE}, ?`);
const ASKED = new RegExp(`${PLACES_GLOBAL}\\(`);
/** What can hold a bracket that closes nothing, and the brackets and commas. Bun prints a division with a space behind it. */
const TOKEN =
  /"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|`(?:\\.|[^`\\])*`|\/(?![ =])(?:\\.|\[(?:\\.|[^\]\\])*\]|[^/\\\n])+\/|[()[\]{},]/g;

/** What stands in front of the bracket that closes more than `text` opens, the text behind it, and what of the first is in no bracket. */
function upToTheEnd(text: string): [inner: string, rest: string, outer: string] {
  let open = 0;
  let outer = "";
  let last = 0;
  for (const { 0: token, index } of text.matchAll(TOKEN)) {
    if (open === 0) outer += text.slice(last, index);
    last = index + token.length;
    if (/^[([{]$/.test(token)) open++;
    else if (/^[)\]}]$/.test(token) && --open < 0)
      return [text.slice(0, index), text.slice(last), outer];
    if (open === 0 && token === ",") outer += token;
  }
  return [text, "", outer];
}

/** Bun puts brackets round a sequence as the body of an arrow function, and round an object at its start, which would be a block. */
function bodyOf(inner: string, outer: string): string {
  if (outer.includes(",")) return `(${inner})`;
  if (!inner.startsWith("{")) return inner;
  const object = `{${upToTheEnd(inner.slice(1))[0]}}`;
  return `(${object})${inner.slice(object.length)}`;
}

/** The text of a function as it is without marks. */
function withoutMarks(marked: string): string {
  let text = marked.replace(ALONE, "{}").replace(FIRST, "");
  for (
    let found = ASKED.exec(text) ?? BEFORE.exec(text);
    found;
    found = ASKED.exec(text) ?? BEFORE.exec(text)
  ) {
    const [inner, rest, outer] = upToTheEnd(text.slice(found.index + found[0].length));
    // Before `.stack`, what has an operator outside of its own brackets needs brackets.
    const plain = found[0].startsWith(PLACES_GLOBAL)
      ? outer.replace(/^new /, "").includes(" ")
        ? `(${inner})`
        : inner
      : bodyOf(inner, outer);
    text = text.slice(0, found.index) + plain + rest;
  }
  return text;
}

// The first preload loads this file before any code of the project runs.
const given = COLLECTIONS.map((name) => globalThis[name]);
/** Whether the collections are the engine's own still, as the analysis takes them to be. */
export const isAsGiven = (): boolean =>
  COLLECTIONS.every((name, i) => globalThis[name] === given[i]);

/** What says how a stack is written, before any code of the project runs. */
const writeStack: unknown = Reflect.get(Error, "prepareStackTrace");
/** The files that stand in the text of a stack; `all` where a line of it has another form than Bun gives it. */
function onStack(stack: string): Places {
  const found: string[] = [];
  for (const [, frame = ""] of stack.matchAll(/^ +at (.*)$/gm)) {
    const path = /^(?:async )?(?:.*? \()?(?:file:\/\/)?(\/.*?)(?::\d+)*\)?$/.exec(frame)?.[1];
    if (path) found.push(path);
    else if (frame.includes("/")) return "all";
  }
  return Reflect.get(Error, "prepareStackTrace") === writeStack ? found : "all";
}

/** Calls `heard` each time with the files whose text it is. Code gets the text of a function without the marks in it. */
export function hearTexts(heard: (places: Places) => void): void {
  Object.defineProperty(globalThis, PLACES_GLOBAL, {
    configurable: true,
    value: (of: unknown) => {
      if (typeof of === "object" && of !== null && "stack" in of && typeof of.stack === "string")
        heard(onStack(of.stack));
      return of;
    },
  });
  const own = Function.prototype.toString;
  // A method, as the engine's own one: it has no `prototype` and cannot be called with `new`.
  const { toString } = {
    toString(this: unknown): string {
      const text: string = Reflect.apply(own, this, []);
      if (![MARKS_GLOBAL, PLACES_GLOBAL].some((name) => text.includes(name))) return text;
      heard("all");
      return withoutMarks(text);
    },
  };
  Object.defineProperty(Function.prototype, "toString", {
    value: toString,
    writable: true,
    configurable: true,
  });
}
