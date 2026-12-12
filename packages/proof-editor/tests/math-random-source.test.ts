import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { createHeadlessProof, type HeadlessProofEditor } from "../src/lib-headless";
import { canonicalInlineSource, inlineFormulaMarkdown } from "../src/math";
import { mathBlockSchema } from "./block-schema-fixture";
import { withDomWindow } from "./dom-window";
import { drawingException, drawn } from "./math-canonical-drawing";

// pmdoc's mathSourceCharArguments: after `\char` and its backtick, the token KaTeX's `\char` takes
// whole as its character, another `\char`, a control word, `\verb` or a space.
const charArguments = [
  "\\char`\\char`",
  "\\char`\\alpha",
  "\\char`\\text",
  "\\char`\\verb",
  "\\char` ",
];

// pmdoc's mathSourceCharPrefixes, which go right before a verb.
const charPrefixes = ["\\char`", "\\char`\\char`", "\\char`\\alpha", "\\char`\\text", "\\char` "];

// pmdoc's mathTextContexts, in its order: each construct a writer's pass after the canonical form
// reads beside a formula, as it is spelled before the formula and after it on the formula's line.
// `lines` marks one over two lines, which a table cell's line cannot hold. The first autolink's
// address holds a percent escape. The next four autolinks hold the addresses of pmdoc's
// TestRenderAutolinkBackslash: a backslash at the end, one before a letter, two before a letter and
// one before ASCII punctuation. CommonMark reads no escape inside an autolink, so each backslash is
// part of its address.
const textContexts: { before: string; after: string; lines: boolean }[] = [
  { before: "", after: "", lines: false },
  { before: "[l](u\\})", after: "[l](u\\})", lines: false },
  { before: "[l](u\\{)", after: "[l](u\\{)", lines: false },
  { before: "[l](u&#125;)", after: "[l](u&#125;)", lines: false },
  { before: '[l](<u\\}> "t\\}")', after: '[l](<u\\}> "t\\}")', lines: false },
  { before: "![a\\}](u\\})", after: "![a\\}](u\\})", lines: false },
  { before: '![&#125;](<u\\{> "t&#125;")', after: '![&#125;](<u\\{> "t&#125;")', lines: false },
  { before: "<https://u/a%7D>", after: "<https://u/a%7D>", lines: false },
  { before: "<https://x.y/a\\>", after: "<https://x.y/a\\>", lines: false },
  { before: "<https://x.y/a\\b>", after: "<https://x.y/a\\b>", lines: false },
  { before: "<https://x.y/a\\\\b>", after: "<https://x.y/a\\\\b>", lines: false },
  { before: "<https://x.y/a\\*b>", after: "<https://x.y/a\\*b>", lines: false },
  { before: "*e*", after: "*e*", lines: false },
  { before: "**s**", after: "**s**", lines: false },
  { before: "_e_", after: "_e_", lines: false },
  { before: "`}`", after: "`}`", lines: false },
  { before: "`\\}`", after: "`\\}`", lines: false },
  { before: "`{`", after: "`{`", lines: false },
  { before: "a\\\n}", after: "\\\n}b", lines: true },
  { before: "a  \n}", after: "  \n}b", lines: true },
  { before: "a\n`}`", after: "\n`}`", lines: true },
  { before: "`\n}\n`", after: "`\n}\n`", lines: true },
  { before: "&#49;", after: "&#49;", lines: false },
  { before: "$x$", after: "$y$", lines: false },
];

// The contexts a table cell's line can hold, pmdoc's mathCellTextContexts.
const cellTextContexts = textContexts.filter((context) => !context.lines);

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

  // pmdoc's mathSourceRandom.char: a `\char` argument, then a dollar or a brace.
  char(): string {
    return this.pick(charArguments) + this.pick(["$", "{", "}"]);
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
          const kind = this.n(8);
          if (kind < 2) source += this.verb(false);
          else if (kind === 2) source += this.char();
          else source += this.pick(tokens);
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
        if (this.n(3) === 0) source += this.pick(charPrefixes);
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

  // pmdoc's mathSourceRandom.text: canonical between dollars, its pipes escaped in a table cell,
  // beside a drawn context before it and one after it, each with or without a space between, on a
  // line with or without words around it, in a paragraph or in a one-column table's one cell.
  text(canonical: string, cell: boolean): string {
    const contexts = cell ? cellTextContexts : textContexts;
    const before = contexts[this.n(contexts.length)].before;
    const beforeGap = this.pick(["", " "]);
    const after = contexts[this.n(contexts.length)].after;
    const afterGap = this.pick(["", " "]);
    const words = this.n(2) === 0;
    const spelled = cell ? canonical.replaceAll("|", "\\|") : canonical;
    const formula = canonical === "" ? "" : `$${spelled}$`;
    const gapBefore = before === "" ? "" : beforeGap;
    const gapAfter = after === "" ? "" : afterGap;
    const bare = `${before}${gapBefore}${formula}${gapAfter}${after}`;
    const line = words ? `Before ${bare} after.` : bare;
    return cell ? `| h |\n| --- |\n| ${line} |\n` : `${line}\n`;
  }
}

interface SourceRow {
  source: string;
  cell: boolean;
  canonical?: string;
  // The whole text around the canonical form, the inline formulas Go's reader gives from it, and
  // Go's writing of the tree it reads, "" where it gives none.
  text?: string;
  text_formulas?: string[];
  text_written?: string;
}

/** Whether a Go row holds the whole text's keys, which a Go run older than them does not write. */
function hasTextKeys(row: SourceRow): boolean {
  return (
    typeof row.text === "string" &&
    Array.isArray(row.text_formulas) &&
    typeof row.text_written === "string"
  );
}

/** `value`, a document's JSON, without the block ids that each read mints anew. */
function withoutIds(value: unknown): unknown {
  if (Array.isArray(value)) return value.map(withoutIds);
  if (value === null || typeof value !== "object") return value;
  const out: Record<string, unknown> = {};
  for (const [key, inner] of Object.entries(value)) {
    if (key !== "blockId") out[key] = withoutIds(inner);
  }
  return out;
}

/** Each inline formula of `doc` in document order, and whether it stands in a table cell. */
function inlineFormulas(doc: ProseMirrorNode): { source: string; cell: boolean }[] {
  const formulas: { source: string; cell: boolean }[] = [];
  const walk = (node: ProseMirrorNode, inCell: boolean): void => {
    if (node.type.name === "math_inline") {
      formulas.push({ source: node.textContent, cell: inCell });
      return;
    }
    const here = inCell || node.type.name === "table_cell" || node.type.name === "table_header";
    node.forEach((child) => {
      walk(child, here);
    });
  };
  walk(doc, false);
  return formulas;
}

/** The formula sources the creating engine reads from `markdown`, or null where it refuses it. */
function formulasRead(engine: HeadlessProofEditor, markdown: string): string[] | null {
  try {
    return inlineFormulas(engine.parseMarkdown(markdown)).map(({ source }) => source);
  } catch {
    return null;
  }
}

/** What the creating engine reads and writes of a whole text; each failure is "" where it holds. */
interface TextReading {
  formulas: string[];
  refused: boolean;
  written: string;
  identity: string;
  readBack: string;
  secondWrite: string;
}

/**
 * pmdoc's readMathText in the creating engine. Each formula it reads from `text` must be its own
 * canonical form, in a table cell where it stands in one. Where it reads a formula, it writes the
 * tree; the written text must read back as the same formulas, in order, and the same tree, and a
 * second write of that reading must equal the first.
 */
function readText(engine: HeadlessProofEditor, text: string): TextReading {
  const reading: TextReading = {
    formulas: [],
    refused: false,
    written: "",
    identity: "",
    readBack: "",
    secondWrite: "",
  };
  let doc: ProseMirrorNode;
  try {
    doc = engine.parseMarkdown(text);
  } catch {
    reading.refused = true;
    return reading;
  }
  for (const { source, cell } of inlineFormulas(doc)) {
    reading.formulas.push(source);
    const canonical = canonicalInlineSource(source, cell);
    if (canonical !== source && reading.identity === "") {
      const formula = `${JSON.stringify(source)} (cell=${cell})`;
      reading.identity = `the canonical form of ${formula} is ${JSON.stringify(canonical)}`;
    }
  }
  if (reading.formulas.length === 0) return reading;
  try {
    reading.written = engine.serializeMarkdown(doc);
  } catch (error) {
    reading.readBack = `the writer refuses the tree read: ${String(error)}`;
    return reading;
  }
  const quoted = JSON.stringify(reading.written);
  let back: ProseMirrorNode;
  try {
    back = engine.parseMarkdown(reading.written);
  } catch (error) {
    reading.readBack = `the engine refuses the written text ${quoted}: ${String(error)}`;
    return reading;
  }
  const read = JSON.stringify(inlineFormulas(back).map(({ source }) => source));
  const formulas = JSON.stringify(reading.formulas);
  const tree = JSON.stringify(withoutIds(doc.toJSON()));
  const backTree = JSON.stringify(withoutIds(back.toJSON()));
  if (read !== formulas) {
    reading.readBack = `the written text ${quoted} reads the formulas ${read}, not ${formulas}`;
  } else if (backTree !== tree) {
    reading.readBack = `the written text ${quoted} reads as ${backTree}, not ${tree}`;
  }
  try {
    const again = engine.serializeMarkdown(back);
    if (again !== reading.written) {
      reading.secondWrite = `the second write of ${quoted} gives ${JSON.stringify(again)}`;
    }
  } catch (error) {
    reading.secondWrite = `the writer refuses the written text's tree: ${String(error)}`;
  }
  return reading;
}

// The environment enlarges the bounded CI run. MATH_SOURCE_IN is the Go test's JSONL output;
// each row must match the browser's generated input as well as its canonical bytes, and its whole
// text's formulas as Go's reader gives them. Each whole text puts the canonical form beside drawn
// inline constructs (textContexts): every formula the engine reads from it is its own canonical
// form, and the engine's writing reads back as the same formulas and tree and writes as itself
// again. A text from which the engine reads no formula is rejected and counted by reason.
test("seeded sources keep their canonical form and KaTeX drawing, and read back alone and in whole texts", async () => {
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
  const stale = rows?.findIndex((row) => !hasTextKeys(row)) ?? -1;
  if (stale >= 0) {
    throw new Error(
      `MATH_SOURCE_IN row ${stale} has no text, text_formulas or text_written: an older Go run wrote it; rerun this build's Go test to write the rows again`
    );
  }
  const random = new MathSourceRandom(seed);
  const engine = await createHeadlessProof({
    blockSchema: mathBlockSchema,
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
    texts: 0,
    textFormulas: 0,
    identityFailures: 0,
    writtenReadBackFailures: 0,
    secondWriteFailures: 0,
    readerDifferences: 0,
    // The texts from which the engine reads no formula: it refuses the text, the canonical form is
    // empty, or it reads no formula though the canonical form is not empty.
    rejectedRefused: 0,
    rejectedEmpty: 0,
    rejectedUnread: 0,
  };
  const failures: string[] = [];
  const fail = (kind: string, row: SourceRow, detail: string) => {
    failures.push(`${kind}: ${JSON.stringify(row)} ${detail}`);
  };
  // The second formula opens at the first's closing dollar, alone and between words: the engine
  // reads both and writes them back with nothing between them, as the text was.
  for (const text of ["$x$$y$\n", "a $x$$y$ b\n"]) {
    expect([text, readText(engine, text)]).toEqual([
      text,
      {
        formulas: ["x", "y"],
        refused: false,
        written: text,
        identity: "",
        readBack: "",
        secondWrite: "",
      },
    ]);
  }
  const start = performance.now();
  await withDomWindow((window) => {
    const target = window.document.createElement("span") as unknown as HTMLElement;
    for (let index = 0; index < count; index++) {
      const source = random.source(index);
      const cell = random.n(2) === 0;
      const row: SourceRow = rows?.[index] ?? { source, cell };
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
      const text = random.text(canonical, cell);
      if (rows && row.canonical === canonical && row.text !== text) {
        counts.generatorDifferences++;
        fail("generator", row, `browser text ${JSON.stringify(text)}`);
      }
      const shared = row.text ?? text;
      const reading = readText(engine, shared);
      const where = `index ${index} text ${JSON.stringify(shared)}:`;
      counts.texts++;
      counts.textFormulas += reading.formulas.length;
      if (reading.refused) {
        counts.rejectedRefused++;
      } else if (reading.formulas.length === 0) {
        if ((row.canonical ?? canonical) === "") counts.rejectedEmpty++;
        else counts.rejectedUnread++;
      }
      if (reading.identity !== "") {
        counts.identityFailures++;
        fail("identity", row, `${where} ${reading.identity}`);
      }
      if (reading.readBack !== "") {
        counts.writtenReadBackFailures++;
        fail("written read-back", row, `${where} ${reading.readBack}`);
      }
      if (reading.secondWrite !== "") {
        counts.secondWriteFailures++;
        fail("second write", row, `${where} ${reading.secondWrite}`);
      }
      // Go's reader gives the same formulas from the text, and the engine reads those formulas
      // from Go's writing of it.
      if (rows) {
        const goSources = row.text_formulas ?? [];
        const goFormulas = JSON.stringify(goSources);
        const read = JSON.stringify(reading.formulas);
        if (read !== goFormulas) {
          counts.readerDifferences++;
          fail("Go/browser formulas", row, `${where} the engine reads ${read}`);
        }
        if (goSources.length > 0) {
          const fromGo = JSON.stringify(formulasRead(engine, row.text_written ?? ""));
          if (fromGo !== goFormulas) {
            counts.readerDifferences++;
            fail("Go's written text", row, `${where} the engine reads Go's writing as ${fromGo}`);
          }
        }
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
  expect(counts.textFormulas).toBeGreaterThan(0);
  expect(
    counts.generatorDifferences +
      counts.engineDifferences +
      counts.fixedPointFailures +
      counts.readBackFailures +
      counts.katexDifferences +
      counts.identityFailures +
      counts.writtenReadBackFailures +
      counts.secondWriteFailures +
      counts.readerDifferences
  ).toBe(0);
});
