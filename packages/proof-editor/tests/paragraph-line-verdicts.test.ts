import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import remarkGfm from "remark-gfm";
import remarkParse from "remark-parse";
import { unified } from "unified";
import { createHeadlessProof, type HeadlessProofEditor } from "../src/lib-headless.js";
import { firstRefusedParagraphLine } from "../src/paragraph-lines.js";
import { serverBlockSchema } from "./block-schema-fixture";

/**
 * pmdoc's testdata/paragraph-line-verdicts.json, which Go's reader is held to as well
 * (TestParagraphLineVerdictsAreGos and TestParagraphLineNamesAreGos in
 * packages/envoy/internal/dispatch/pmdoc/paragraph_line_verdicts_test.go). It holds two measures
 * of Go's reader: the table, rows, holds the verdict measured on each row's markdown, and the list,
 * namedLines, holds the line a refusal names. Each row's case names the shape of its markdown.
 *
 * A reader's verdict on a row is taken (null) when it reads the whole markdown, else the line it
 * refuses: the smallest k for which it refuses the markdown's first k lines, the text up to and
 * including the k-th line feed. Go's refusal names no line for most directive refusals, so both
 * languages measure the verdict this way rather than read it from the message.
 *
 * The strict reader names a line in its refusal of a directive-like line, a message that starts
 * `line <n>:` (`rejectUnsupportedDirectiveSyntax` in ../src/block-schema.ts), and namedLines holds
 * the n it must name, which Go's test measures with Go's reader alone (TestParagraphLineNamesAreGos
 * says how). The two measures differ where a line is refused only once another line follows it,
 * as `:::` then spaces or a tab four columns past a paragraph's prefixes is: the table's verdict is
 * the line that follows, and the named line is the `:::` line.
 */
interface Fixture {
  readonly rows: readonly {
    readonly case: string;
    readonly markdown: string;
    readonly refusedLine: number | null;
  }[];
  readonly namedLines: readonly {
    readonly case: string;
    readonly markdown: string;
    readonly line: number;
  }[];
}

const fixture: Fixture = JSON.parse(
  readFileSync(
    new URL(
      "../../envoy/internal/dispatch/pmdoc/testdata/paragraph-line-verdicts.json",
      import.meta.url
    ),
    "utf8"
  )
);

/** The message `engine` refuses `markdown` with, or undefined when it reads the whole of it. */
function refusal(engine: HeadlessProofEditor, markdown: string): string | undefined {
  try {
    engine.parseMarkdown(markdown);
  } catch (error) {
    return error instanceof Error ? error.message : String(error);
  }
  return undefined;
}

/** The smallest k for which `engine` refuses the first k lines of `markdown`, which it refuses. */
function refusedLine(engine: HeadlessProofEditor, markdown: string): number {
  let line = 0;
  let end = 0;
  while (end < markdown.length) {
    line++;
    const next = markdown.indexOf("\n", end);
    end = next === -1 ? markdown.length : next + 1;
    // The whole markdown is known refused, so its parse is not repeated.
    if (end === markdown.length || refusal(engine, markdown.slice(0, end)) !== undefined) break;
  }
  return line;
}

/** A verdict as a mismatch names it: taken, or the line refused. */
function verdict(line: number | null): string {
  return line === null ? "taken" : `refused at line ${line}`;
}

/** A refusal as a mismatch names it: taken, the line its message names, or the message. */
function named(message: string | undefined): string {
  if (message === undefined) return "taken";
  const line = message.match(/^line (\d+):/)?.[1];
  return line === undefined ? `refused naming no line: ${message}` : `refused naming line ${line}`;
}

test("the strict reader gives Go's verdict on each paragraph line", async () => {
  const engine = await createHeadlessProof({ blockSchema: serverBlockSchema });
  expect(fixture.rows.length).toBeGreaterThan(0);
  const wrong = fixture.rows.flatMap((row) => {
    const message = refusal(engine, row.markdown);
    const line = message === undefined ? null : refusedLine(engine, row.markdown);
    const gave = verdict(line);
    const want = verdict(row.refusedLine);
    return gave === want
      ? []
      : [`${row.case}, ${JSON.stringify(row.markdown)}: ${gave}, want ${want}`];
  });
  expect(wrong).toEqual([]);
});

test("the strict reader's refusal names the line Go refuses", async () => {
  const engine = await createHeadlessProof({ blockSchema: serverBlockSchema });
  expect(fixture.namedLines.length).toBeGreaterThan(0);
  const wrong = fixture.namedLines.flatMap((row) => {
    const message = refusal(engine, row.markdown);
    return message?.startsWith(`line ${row.line}:`)
      ? []
      : [
          `${row.case}, ${JSON.stringify(row.markdown)}: ${named(message)}, want refused naming line ${row.line}`,
        ];
  });
  expect(wrong).toEqual([]);
});

type ParagraphTree = Parameters<typeof firstRefusedParagraphLine>[0];

function paragraphTree(markdown: string, depth = 0, start = 0): ParagraphTree {
  let node: ParagraphTree = {
    type: "paragraph",
    position: { start: { offset: start }, end: { offset: markdown.length } },
  };
  for (let level = 0; level < depth; level++) {
    node = { type: "containerDirective", children: [node] };
  }
  return { type: "root", children: [node] };
}

test("paragraph checks retain each line segment and unbound callback order", () => {
  for (const newline of ["\n", "\r\n", "\r"]) {
    for (const row of [
      { lines: [""], expected: ["", ""] },
      { lines: ["alpha", ""], expected: ["alpha", "alpha", "", ""] },
      { lines: ["alpha", "", ""], expected: ["alpha", "alpha", "", "", "", ""] },
      {
        lines: ["alpha \t", " beta  ", "gamma\t"],
        expected: ["alpha \t", "alpha \t", "beta  ", "beta  ", "gamma\t", "gamma"],
      },
      { lines: ["😀alpha", ""], expected: ["😀alpha", "😀alpha", "", ""] },
    ]) {
      const markdown = row.lines.join(newline);
      const calls: [string, number][] = [];
      const result = firstRefusedParagraphLine(
        paragraphTree(markdown, 2),
        markdown,
        function (this: unknown, line, depth) {
          expect(this).toBeUndefined();
          calls.push([line, depth]);
          return undefined;
        }
      );
      expect(result).toBeUndefined();
      expect(calls).toEqual(row.expected.map((line, index) => [line, index % 2 === 0 ? 2 : 0]));
    }
  }
  const markdown = "\ufeffalpha\n";
  const calls: string[] = [];
  expect(
    firstRefusedParagraphLine(paragraphTree(markdown, 0, 1), markdown, (line) => {
      calls.push(line);
      return undefined;
    })
  ).toBeUndefined();
  expect(calls).toEqual(["alpha", "alpha", "", ""]);
});

test("paragraph line filters keep the first reading's refusal and normalization", () => {
  const markdown = "reject\n  accept  ";
  const calls: unknown[] = [];
  const accepted = "r2";
  const result = firstRefusedParagraphLine(
    paragraphTree(markdown, 2),
    markdown,
    (line, depth) => {
      calls.push([line, depth]);
      return line === "reject" ? "r1" : line === "accept" ? accepted : undefined;
    },
    (reason) => {
      calls.push(["counts", reason]);
      return reason === accepted;
    }
  );
  expect(result).toBe(`line 2: ${accepted}`);
  expect(calls).toEqual([
    ["reject", 2],
    ["counts", "r1"],
    ["accept  ", 2],
    ["accept", 0],
    ["counts", accepted],
  ]);

  const opening = ":::unit{#id}";
  const source = `${opening} \t\nbody`;
  const readings: [string, number][] = [];
  expect(
    firstRefusedParagraphLine(paragraphTree(source, 2), source, (line, depth) => {
      readings.push([line, depth]);
      return undefined;
    })
  ).toBeUndefined();
  expect(readings).toEqual([
    [opening, 2],
    [`${opening} \t`, 0],
    ["body", 2],
    ["body", 0],
  ]);
});

test("paragraph line callback errors propagate unchanged", () => {
  const error = new Error("callback");
  let thrown: unknown;
  try {
    firstRefusedParagraphLine(paragraphTree("x"), "x", () => {
      throw error;
    });
  } catch (caught) {
    thrown = caught;
  }
  expect(thrown).toBe(error);
  thrown = undefined;
  try {
    firstRefusedParagraphLine(
      paragraphTree("x"),
      "x",
      () => "r",
      () => {
        throw error;
      }
    );
  } catch (caught) {
    thrown = caught;
  }
  expect(thrown).toBe(error);
});

test("paragraph checks do not split a new array for each ordinary list item", () => {
  const items = 2_048;
  const markdown = "- x\n".repeat(items);
  const tree = unified().use(remarkParse).use(remarkGfm).parse(markdown);
  const split = String.prototype.split;
  let splits = 0;
  let judged = 0;
  let result: string | undefined;
  String.prototype.split = new Proxy(split, {
    apply(target, receiver, args) {
      splits++;
      return Reflect.apply(target, receiver, args);
    },
  });
  try {
    result = firstRefusedParagraphLine(tree, markdown, () => {
      judged++;
      return undefined;
    });
  } finally {
    String.prototype.split = split;
  }
  expect(result).toBeUndefined();
  expect(judged).toBe(2 * items);
  console.log(`PARAGRAPH_SPLITS items=${items} splits=${splits} judged=${judged}`);
  expect(splits).toBeLessThan(items / 4);
});
