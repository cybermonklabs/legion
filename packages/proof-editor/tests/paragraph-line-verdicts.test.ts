import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { createHeadlessProof, type HeadlessProofEditor } from "../src/lib-headless.js";
import { serverBlockSchema } from "./block-schema-fixture";

/**
 * pmdoc's testdata/paragraph-line-verdicts.json, Go's verdict on each row's markdown, which Go's
 * reader is held to as well (TestParagraphLineVerdictsAreGos in
 * packages/envoy/internal/dispatch/pmdoc/paragraph_line_verdicts_test.go). The rows put a
 * directive-like line on a paragraph's later line inside a quote, a list item in a quote, nested
 * quotes, a task item in a quote and a task item in a list in a quote, the checkbox on its own line
 * and on the text's line, less than four columns past the containers' prefixes and four or more: a
 * text directive (`:0{x}`), a leaf directive (`::x`), a typed opening (`:::requirement{#r}`), `:x`
 * with no brace, `:::` alone and plain text, with a few more shapes beside them (a lazy line, a
 * tab, a no-break space, an escaped colon, an ordered item, a footnote, a typed block).
 *
 * A reader's verdict on a row is taken (null) when it reads the whole markdown, else the line it
 * refuses: the smallest k for which it refuses the markdown's first k lines, the text up to and
 * including the k-th line feed. Go's refusal names no line for most directive refusals, so both
 * languages measure the line this way rather than read it from the message. The strict reader
 * names a line in its refusal of a directive-like line (`rejectUnsupportedDirectiveSyntax` in
 * ../src/block-schema.ts), and where its refusal of the whole markdown starts `line <n>:`, n is the
 * measured line too.
 */
interface Fixture {
  readonly rows: readonly {
    readonly case: string;
    readonly markdown: string;
    readonly refusedLine: number | null;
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
    if (refusal(engine, markdown.slice(0, end)) !== undefined) break;
  }
  return line;
}

/** A verdict as a mismatch names it: taken, or the line refused. */
function verdict(line: number | null): string {
  return line === null ? "taken" : `refused at line ${line}`;
}

test("the strict reader gives Go's verdict on each paragraph line", async () => {
  const engine = await createHeadlessProof({ blockSchema: serverBlockSchema });
  expect(fixture.rows.length).toBeGreaterThan(0);
  const wrong = fixture.rows.flatMap((row) => {
    const message = refusal(engine, row.markdown);
    const line = message === undefined ? null : refusedLine(engine, row.markdown);
    const reported = message?.match(/^line (\d+):/)?.[1];
    const gave =
      reported === undefined || Number(reported) === line
        ? verdict(line)
        : `${verdict(line)}, reported as line ${reported}`;
    const want = verdict(row.refusedLine);
    return gave === want
      ? []
      : [`${row.case}, ${JSON.stringify(row.markdown)}: ${gave}, want ${want}`];
  });
  expect(wrong).toEqual([]);
});
