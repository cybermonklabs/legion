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

test("the old server's list-form notes keep their targets without dependency kinds", () => {
  const want: [string, string][] = [
    ["beta", "-"],
    ["gamma", "-"],
  ];
  expect([...edgesOf("legacy.md", "---\ndepends_on: [beta, gamma]\n---\n")]).toEqual(want);
  expect([...edgesOf("empty.md", "---\ndepends_on: []\n---\n")]).toEqual([]);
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

test("a front-matter block with no closing line is unclosed", () => {
  expect(() => edgesOf("open.md", `${mark}---\ndepends_on: {beta: build}\n`)).toThrow(
    "open.md has unclosed front matter"
  );
  for (const text of ["---", `${mark}---`, "---\n", `${mark}---\r\n`]) {
    expect(() => edgesOf("alone.md", text)).toThrow("alone.md has unclosed front matter");
  }
});

test("malformed YAML and a non-fence closing line are refused", () => {
  expect(() => edgesOf("bad.md", "---\ndepends_on: [\n---\n")).toThrow(
    "the front matter of bad.md"
  );
  expect(() => edgesOf("bad.md", "---\ndepends_on: {}\n---oops\n")).toThrow(
    "bad.md has unclosed front matter"
  );
});

test("the line behind two byte order marks opens no front matter, as notes.Parse reads it", () => {
  expect(() => edgesOf("alpha.md", mark + mark + note)).toThrow(
    "alpha.md opens with no front matter"
  );
});
