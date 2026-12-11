import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { createHeadlessProof } from "../src/lib-headless";
import { canonicalInlineSource, inlineFormulaMarkdown } from "../src/math";
import { serverBlockSchema } from "./block-schema-fixture";
import { withDomWindow } from "./dom-window";
import { drawingException, drawn } from "./math-canonical-drawing";

// xorshift32 and every source choice match pmdoc's mathSourceRandom.
class MathSourceRandom {
  constructor(private state: number) {}

  n(limit: number): number {
    let x = this.state;
    x ^= x << 13;
    x ^= x >>> 17;
    x ^= x << 5;
    this.state = x >>> 0;
    return this.state % limit;
  }

  pick(parts: string[]): string {
    return parts[this.n(parts.length)];
  }

  verb(pastGroup: boolean): string {
    const delimiter = this.pick([
      "\\",
      "$",
      " ",
      "\t",
      "\n",
      "\r",
      "\u2028",
      "|",
      "!",
      "+",
      "/",
      ":",
      ";",
      "=",
      "%",
      "{",
      "}",
      "¡",
      "V",
    ]);
    const star = this.n(2) === 0 || delimiter === "V";
    const prefix = star ? "\\verb*" : "\\verb";
    let body = pastGroup && delimiter !== "}" ? "}" : "";
    const parts = ["a", "$", "\\", "|", "!", "+", "/", ":", ";", "=", "%", "{", "}", "\\|", "b"];
    const steps = 1 + this.n(6);
    for (let step = 0; step < steps; step++) {
      const part = this.pick(parts);
      if (!part.includes(delimiter)) body += part;
    }
    const closing = this.n(5) === 0 ? "" : delimiter;
    return prefix + delimiter + body + closing;
  }

  piece(depth: number): string {
    switch (this.n(8)) {
      case 0:
        if (depth < 2) return `\\text{${this.piece(depth + 1)}${this.piece(depth + 1)}}`;
        break;
      case 1:
        if (depth < 2) return `{${this.piece(depth + 1)}}`;
        break;
      case 2:
        return this.verb(false);
      case 3:
        return "%c\nb";
      case 4:
        return this.pick(["\n", "\r", "\r\n"]);
      case 5:
        return "\\text{$x$}";
    }
    return this.pick(["a", "b", " ", "$x$", "\\$", "|", "\\alpha", "\\LaTeX"]);
  }

  source(index: number): string {
    let source = "";
    switch (index % 6) {
      case 0: {
        const tokens = [
          "\\text{",
          "{",
          "}",
          "$",
          "\\$",
          "\\",
          "\\\\",
          "%c\nb",
          "\r",
          "\n",
          "|",
          "a",
          " ",
          "\\alpha",
          "\\LaTeX",
        ];
        const steps = 2 + this.n(10);
        for (let step = 0; step < steps; step++) {
          source += this.n(4) === 0 ? this.verb(false) : this.pick(tokens);
        }
        break;
      }
      case 1: {
        const steps = 1 + this.n(4);
        for (let step = 0; step < steps; step++) source += this.piece(0);
        break;
      }
      case 2:
        source += "\\text{";
        source += this.pick(["", "a", "$x$", "\\text{b}", " "]);
        source += this.verb(true);
        source += this.pick(["", "}", "b}", "$y$}", "}$z$"]);
        break;
      case 3: {
        const steps = 2 + this.n(3);
        for (let step = 0; step < steps; step++) {
          if (step > 0) source += this.pick(["\n", "\r\n", "\r", "\u2028", "\n  "]);
          source += this.pick([
            "\\verb|x",
            "\\verb!a",
            "\\verb",
            "\\verb*",
            "a",
            "|",
            "!",
            "$",
            " ",
          ]);
          source += this.verb(false);
        }
        break;
      }
      case 4: {
        source += this.pick(["$x$", "\\text{$x$}", "{x}", "a", "", "%c\nb"]);
        const group = this.n(2) === 0;
        if (group) source += "\\text{";
        source += this.verb(false);
        source += this.pick(["$y$", "\\$", "|", "%c\nb", "\r", "\n", "{}"]);
        if (group && this.n(2) === 0) source += "}";
        break;
      }
      case 5: {
        // Match the Go generator's fallback-heavy open/closed/open line.
        source += `\\verb${this.pick(["¥", "£", "#", " "])}`;
        const delimiter = this.pick(["$", "\u2028", "\r", "\n"]);
        const content = this.pick(["|!+/:;=", "!+/:;=|", "=;:/+!|"]);
        source += `\\verb${delimiter}${content}${delimiter}`;
        source += `\\verb${this.pick([" ", "#", "¤"])}${content}`;
        break;
      }
    }
    return source;
  }
}

interface SourceRow {
  source: string;
  cell: boolean;
  canonical?: string;
}

// The environment enlarges the bounded CI run. MATH_SOURCE_IN is the Go test's JSONL output;
// each row must match the browser's generated input as well as its canonical bytes.
test("seeded sources keep their canonical form, read back and keep their KaTeX drawing", async () => {
  const count = Number(process.env.MATH_SOURCE_COUNT ?? 1024);
  const seed = Number(process.env.MATH_SOURCE_SEED ?? 276855);
  expect(Number.isSafeInteger(count) && count > 0).toBe(true);
  expect(Number.isInteger(seed) && seed > 0 && seed <= 0xffffffff).toBe(true);
  const input = process.env.MATH_SOURCE_IN;
  const rows: SourceRow[] | undefined = input
    ? readFileSync(input, "utf8")
        .trimEnd()
        .split("\n")
        .map((line) => JSON.parse(line) as SourceRow)
    : undefined;
  if (rows) expect(rows.length).toBe(count);
  const random = new MathSourceRandom(seed);
  const engine = await createHeadlessProof({
    blockSchema: { ...serverBlockSchema, version: serverBlockSchema.version + 1 },
  });
  const counts = {
    sources: 0,
    generatorDifferences: 0,
    engineDifferences: 0,
    fixedPointFailures: 0,
    readBackFailures: 0,
    katexDifferences: 0,
    drawn: 0,
    sourceErrors: 0,
    verbDollars: 0,
    splits: 0,
    commentSpaces: 0,
    commentControlWords: 0,
    controlSpaceLines: 0,
    // The drawings that two exceptions or more explain together.
    combined: 0,
  };
  const failures: string[] = [];
  const fail = (kind: string, row: SourceRow, detail: string) => {
    failures.push(`${kind}: ${JSON.stringify(row)} ${detail}`);
  };
  const start = performance.now();
  await withDomWindow((window) => {
    const target = window.document.createElement("span") as unknown as HTMLElement;
    for (let index = 0; index < count; index++) {
      const source = random.source(index);
      const cell = random.n(2) === 0;
      const row = rows?.[index] ?? { source, cell };
      counts.sources++;
      if (row.source !== source || row.cell !== cell) {
        counts.generatorDifferences++;
        fail("generator", row, `browser input ${JSON.stringify({ source, cell })}`);
      }
      const canonical = canonicalInlineSource(row.source, row.cell);
      if (row.canonical !== undefined && canonical !== row.canonical) {
        counts.engineDifferences++;
        fail("Go/browser bytes", row, `browser ${JSON.stringify(canonical)}`);
      }
      const again = canonicalInlineSource(canonical, row.cell);
      if (again !== canonical) {
        counts.fixedPointFailures++;
        fail("fixed point", row, `${JSON.stringify(canonical)} -> ${JSON.stringify(again)}`);
      }
      // An empty canonical form is no formula, which the writer leaves out: its line holds the
      // words around it alone.
      const empty = row.cell ? "| h |\n| --- |\n| Before after. |\n" : "Before after.\n";
      const markdown = canonical === "" ? empty : inlineFormulaMarkdown(canonical, row.cell);
      const sources: string[] = [];
      try {
        engine.parseMarkdown(markdown).descendants((node) => {
          if (node.type.name === "math_inline") {
            sources.push(node.textContent);
            return false;
          }
          return true;
        });
        if (
          canonical === "" ? sources.length !== 0 : sources.length !== 1 || sources[0] !== canonical
        ) {
          counts.readBackFailures++;
          fail(
            "read-back",
            row,
            `canonical ${JSON.stringify(canonical)} read ${JSON.stringify(sources)}`
          );
        }
      } catch (error) {
        counts.readBackFailures++;
        fail("read-back", row, String(error));
      }
      const before = drawn(target, row.source);
      if (before === null) {
        counts.sourceErrors++;
        continue;
      }
      counts.drawn++;
      const after = drawn(target, canonical);
      if (after === before) continue;
      const exceptions = drawingException(
        row.source,
        canonical,
        { cell: row.cell },
        before,
        after,
        (source) => drawn(target, source)
      );
      if (exceptions === null) {
        counts.katexDifferences++;
        fail(
          "KaTeX",
          row,
          `canonical ${JSON.stringify(canonical)}${after === null ? " is an error" : " draws otherwise"}`
        );
        continue;
      }
      for (const exception of exceptions) counts[exception]++;
      if (exceptions.length > 1) counts.combined++;
    }
  });
  console.info(
    `Math source run seed=${seed} ${JSON.stringify(counts)} elapsed_ms=${(performance.now() - start).toFixed(1)}`
  );
  expect(failures).toEqual([]);
  expect(counts.drawn).toBeGreaterThan(0);
  expect(
    counts.generatorDifferences +
      counts.engineDifferences +
      counts.fixedPointFailures +
      counts.readBackFailures +
      counts.katexDifferences
  ).toBe(0);
});
