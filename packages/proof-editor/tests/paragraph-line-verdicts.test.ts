import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { createHeadlessProof, type HeadlessProofEditor } from "../src/lib-headless.js";
import { serverBlockSchema } from "./block-schema-fixture";

/**
 * pmdoc's testdata/paragraph-line-verdicts.json, which Go's reader is held to as well
 * (TestParagraphLineVerdictsAreGos and TestParagraphLineNamesAreGos in
 * packages/envoy/internal/dispatch/pmdoc/paragraph_line_verdicts_test.go). It holds two measures
 * of Go's reader: the table, rows, holds the verdict measured on each row's markdown, and the list,
 * namedLines, holds the line a refusal names. The rows put a directive-like line on a paragraph's
 * later line inside a quote, a list item in a quote, nested quotes, a task item in a quote and a
 * task item in a list in a quote, the checkbox on its own line and on the text's line, less than
 * four columns past the containers' prefixes and four or more: a text directive (`:0{x}`), a leaf
 * directive (`::x`), a typed opening (`:::requirement{#r}`), `:x` with no brace, `:::` alone and
 * plain text, with a few more shapes beside them (a lazy line, a tab, a no-break space, an escaped
 * colon, an ordered item, a footnote, a typed block, `:::` then spaces or a tab).
 *
 * A reader's verdict on a row is taken (null) when it reads the whole markdown, else the line it
 * refuses: the smallest k for which it refuses the markdown's first k lines, the text up to and
 * including the k-th line feed. Go's refusal names no line for most directive refusals, so both
 * languages measure the verdict this way rather than read it from the message.
 *
 * The strict reader names a line in its refusal of a directive-like line, a message that starts
 * `line <n>:` (`rejectUnsupportedDirectiveSyntax` in ../src/block-schema.ts), and namedLines holds
 * the n it must name. Go's test measures that line with Go's reader alone: the smallest k for which
 * Go still refuses the markdown with a backslash before the first colon of each line after line k.
 * The two measures differ where a line is refused only once another line follows it, as `:::` then
 * spaces or a tab four columns past a paragraph's prefixes is: the table's verdict is the line that
 * follows, and the named line is the `:::` line.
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
