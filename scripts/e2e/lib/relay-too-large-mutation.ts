import { MANIFEST } from "./relay-too-large-files";
import {
  type FixtureManifest,
  judgeFixtures,
  readFixtureManifest,
} from "./relay-too-large-fixtures";
import { asObject, at, endedLines, type Path, reasonOf } from "./relay-too-large-formats";

// A mutation of the committed fixtures: the changes a copy of them is made with, and whether the
// fixture check fails that copy with the mutation's own diagnostic. The mutations themselves are
// relay-too-large-mutations.ts's.

/** A copy of the fixtures with one fault, which the check must fail with a diagnostic that holds
 *  EXPECT: fixed words, or words made from the manifest.json of the fixtures the copy was made of
 *  (mutationExpect). */
export interface Mutation {
  name: string;
  expect: string | ((manifest: FixtureManifest) => string);
  apply: (files: Map<string, string>) => void;
}

/** What the check's diagnostic of MUTATION's copy of FILES must hold. */
export function mutationExpect(files: ReadonlyMap<string, string>, mutation: Mutation): string {
  return typeof mutation.expect === "string" ? mutation.expect : mutation.expect(manifestOf(files));
}

export type Change = (text: string) => string;

export function fixtureText(files: ReadonlyMap<string, string>, name: string): string {
  const text = files.get(name);
  if (text === undefined) throw new Error(`the fixtures hold no ${name}`);
  return text;
}

/** CHANGE made to the fixture NAME of FILES, which it must change. */
export function rewrite(files: Map<string, string>, name: string, change: Change): void {
  const before = fixtureText(files, name);
  const after = change(before);
  if (after === before) throw new Error(`the change left ${name} as it was`);
  files.set(name, after);
}

/** The mutation NAME, which makes CHANGE to the fixture FILE and must fail with EXPECT. */
export function edit(
  name: string,
  expect: Mutation["expect"],
  file: string,
  change: Change
): Mutation {
  return { name, expect, apply: (copy) => rewrite(copy, file, change) };
}

/** TO in place of the first FROM, which the text must hold. */
export function swap(from: string, to: string): Change {
  return (text) => {
    if (!text.includes(from)) throw new Error(`no '${from}' to change`);
    return text.replace(from, () => to);
  };
}

/** TO in place of every FROM, which the text must hold. */
export function swapAll(from: string, to: string): Change {
  return (text) => {
    if (!text.includes(from)) throw new Error(`no '${from}' to change`);
    return text.split(from).join(to);
  };
}

/** A change of the text's newline-ended lines. */
export function relines(change: (lines: string[]) => string[]): Change {
  return (text) => `${change(endedLines(text)).join("\n")}\n`;
}

export function drop(line: number): Change {
  return relines((lines) => lines.filter((_, index) => index !== line - 1));
}

export function twice(line: number): Change {
  return relines((lines) => [...lines.slice(0, line), lines[line - 1], ...lines.slice(line)]);
}

export function exchange(a: number, b: number): Change {
  return relines((lines) => {
    const out = [...lines];
    [out[a - 1], out[b - 1]] = [lines[b - 1], lines[a - 1]];
    return out;
  });
}

/** A change of a JSON file: the value at PATH, which must be there, made CHANGE of it; a change to
 *  undefined deletes it. */
export function setJson(path: Path, change: (old: unknown) => unknown): Change {
  return (text) => {
    const root: unknown = JSON.parse(text);
    const parent = asObject(at(root, path.slice(0, -1)));
    const key = path[path.length - 1];
    if (parent === null || typeof key !== "string" || !(key in parent)) {
      throw new Error(`no ${path.join(".")} to change`);
    }
    const value = change(parent[key]);
    if (value === undefined) {
      Reflect.deleteProperty(parent, key);
    } else {
      parent[key] = value;
    }
    return `${JSON.stringify(root, null, 2)}\n`;
  };
}

export function manifestOf(files: ReadonlyMap<string, string>): FixtureManifest {
  return readFixtureManifest(JSON.parse(fixtureText(files, MANIFEST)));
}

/** ID with its last character changed. */
export function other(id: string): string {
  return `${id.slice(0, -1)}${id.endsWith("0") ? "1" : "0"}`;
}

export const plusOne = (old: unknown) => Number(old) + 1;
export const gone = () => undefined;

export interface MutationOutcome {
  caught: boolean;
  diagnostic: string;
}

/** Whether the check fails MUTATION's copy of FILES with its diagnostic, and that diagnostic or
 *  why not. */
export function mutationOutcome(
  files: ReadonlyMap<string, string>,
  mutation: Mutation
): MutationOutcome {
  const copy = new Map(files);
  const name = `mutation "${mutation.name}"`;
  const expect = mutationExpect(files, mutation);
  try {
    mutation.apply(copy);
  } catch (error) {
    return { caught: false, diagnostic: `${name} could not be made: ${reasonOf(error)}` };
  }
  const found = judgeFixtures(copy).failures;
  const match = found.find((failure) => failure.includes(expect));
  if (match !== undefined) return { caught: true, diagnostic: match };
  if (found.length === 0) return { caught: false, diagnostic: `${name} passed the check` };
  return {
    caught: false,
    diagnostic: `${name} failed without "${expect}": ${found.join("; ")}`,
  };
}
