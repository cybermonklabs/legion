import { expect, test } from "bun:test";
import { edgesOf } from "./architecture-notes.ts";

const note = "---\ntitle: Alpha\ndepends_on: {beta: build, gamma: runtime}\n---\n\nAlpha's body.\n";
const mark = "\uFEFF";

test("a note that starts with one byte order mark writes the edges it writes without the mark", () => {
  const want: [string, string][] = [
    ["beta", "build"],
    ["gamma", "runtime"],
  ];
  expect([...edgesOf("alpha.md", note)]).toEqual(want);
  expect([...edgesOf("alpha.md", mark + note)]).toEqual(want);
  expect([...edgesOf("alpha.md", mark + note.replaceAll("\n", "\r\n"))]).toEqual(want);
  expect([...edgesOf("alpha.md", mark + note.slice(0, note.indexOf("\n\nAlpha")))]).toEqual(want);
});

test("an immediately closed front-matter block has no edges, with or without one byte order mark", () => {
  for (const text of [
    "---\n---\n",
    `${mark}---\n---\n`,
    `${mark}---\r\n---\r\n`,
    `${mark}---\n---`,
    `${mark}---\n---\nnot: [valid YAML\n---\n`,
  ]) {
    expect([...edgesOf("empty.md", text)]).toEqual([]);
  }
});

test("a front-matter block with no closing line opens no front matter", () => {
  expect(() => edgesOf("open.md", `${mark}---\ndepends_on: {beta: build}\n`)).toThrow(
    "open.md opens with no front matter"
  );
});

test("malformed YAML and a non-fence closing line are refused", () => {
  expect(() => edgesOf("bad.md", "---\ndepends_on: [\n---\n")).toThrow();
  expect(() => edgesOf("bad.md", "---\ndepends_on: {}\n---oops\n")).toThrow();
});

test("the line behind two byte order marks opens no front matter, as notes.Parse reads it", () => {
  expect(() => edgesOf("alpha.md", mark + mark + note)).toThrow(
    "alpha.md opens with no front matter"
  );
});
