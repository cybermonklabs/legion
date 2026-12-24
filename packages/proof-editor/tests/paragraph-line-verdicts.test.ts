import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { createHeadlessProof, type HeadlessProofEditor } from "../src/lib-headless.js";
import { serverBlockSchema } from "./block-schema-fixture";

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

function refusal(engine: HeadlessProofEditor, markdown: string): string | undefined {
  try {
    engine.parseMarkdown(markdown);
  } catch (error) {
    return error instanceof Error ? error.message : String(error);
  }
  return undefined;
}

function refusedLine(engine: HeadlessProofEditor, markdown: string): number {
  let line = 0;
  let end = 0;
  while (end < markdown.length) {
    line++;
    const next = markdown.indexOf("\n", end);
    end = next === -1 ? markdown.length : next + 1;
    if (end === markdown.length || refusal(engine, markdown.slice(0, end)) !== undefined) break;
  }
  return line;
}

function verdict(line: number | null): string {
  return line === null ? "taken" : `refused at line ${line}`;
}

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
