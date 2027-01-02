import type { TextPiece, TextRefusal, WideRow } from "@legion/contracts/dispatch-editor-text";
import { stringArrayProblem } from "./go-errors.js";
import type { Cause } from "./messages.js";
import type { Run } from "./run.js";
import { inGoQuotes, outsideSchema, typedBlockOf } from "./shape.js";

type Sent = Pick<TextPiece, "markdown" | "place" | "footnotes">;

const WEIGHTS =
  "a block weighs 3 elements, the empty block an empty container is read as holding 3, a table cell 4, a hard line break 3, an image 3, a piece of inline HTML 2, an autolink 2, a footnote reference 2, an escape 1, and each piece of inline syntax, mark and line of text 1";

const TYPED_ATTRIBUTE = /^(typed block "([^"]*)" attribute "([^"]*)"):? (.*)$/s;

const DELIMITER_CELL = /^[ \t\n\r]*:?-{3,}:?[ \t\n\r]*$/;

const CELLS = /(?:[^\\|]|\\.|\\$)*(?:\||$)/gs;

const SEPARATES = /^(?:[^\\|]|\\.)*\|/s;

function tooLarge(sentence: string): Cause {
  const wraps = "document too large to store";
  return { wraps, message: `${wraps}: ${sentence}` };
}

function rowCells(line: string): readonly string[] {
  const row = line.replace(/^[ \t\r\n]+|[ \t\r\n]+$/g, "").replace(/^\|/, "");
  const cells = row.match(CELLS)?.filter((cell) => cell !== "") ?? [];
  return cells.map((cell) => cell.replace(/\|$/, ""));
}

export function isBodyRow(line: string): boolean {
  return SEPARATES.test(line) && !rowCells(line).every((cell) => DELIMITER_CELL.test(cell));
}

function wideRow({ cells, width, opening }: WideRow): string {
  return `a table row holding ${cells} cells where its table has ${width}, written "${opening}": a cell ends at every | not written \\|, in code and links too, and at a | after an even run of backslashes (\\\\|), and goldmark drops the cells past the table's width, which the browser editor's parser keeps; write a | inside a cell as \\|, or give the header and delimiter rows as many cells as the row`;
}

const FIRST_LINES = 1024;

const LINE_OF_A_PARAGRAPH =
  /^line ([0-9]+): (?:("(?:[^"\\]|\\.)*") continues a paragraph, (.*); (.*)|a typed block opens (inside .*)|(.*))$/s;

function inGoWords(reason: string): string {
  const written = LINE_OF_A_PARAGRAPH.exec(reason);
  if (written === null) return reason;
  const [, line, opening, because, instead, inside, unnumbered] = written;
  if (opening !== undefined) {
    return `line ${line}, ${opening}, continues a paragraph, ${because}, and inline text holds no block; ${instead}`;
  }
  return inside === undefined ? unnumbered : `line ${line} opens a typed block ${inside}`;
}

export function schemaRefusal(reason: string): Cause {
  return outsideSchema(inGoQuotes(inGoWords(reason)));
}

function typedProblem(run: Run, { reason, typed }: TextRefusal): string {
  const written = TYPED_ATTRIBUTE.exec(reason);
  if (written === null || typed === undefined) return outsideSchema(inGoQuotes(reason)).message;
  const [, named, type, attribute, problem] = written;
  const kind = typedBlockOf(run.schema.nodes[type])?.attributes[attribute]?.kind;
  const say = (sentence: string) => outsideSchema(`${named}: ${sentence}`).message;
  if (kind === "minutes") return say(`attribute "${attribute}" ${problem}`);
  if (kind === "string[]") {
    const fault = stringArrayProblem(typed.attributes[attribute]);
    return say(fault === undefined ? "must not contain an empty string" : `${problem}: ${fault}`);
  }
  const sentence = inGoQuotes(problem);
  if (kind !== "block[]") return say(sentence);
  return `line ${typed.line}: ${say(`block pointer refused: ${sentence}`)}`;
}

function lineOfTheElement(run: Run, { markdown, place }: Sent, most: number): number {
  const lines = markdown.split("\n");
  const weightTo = (line: number) =>
    run.text.countsOf(lines.slice(0, line).join("\n"), place).elements;
  let low = { line: 0, weight: 0 };
  let high = { line: lines.length, weight: Number.POSITIVE_INFINITY };
  let guess = FIRST_LINES;
  for (let probe = 1; high.line - low.line > 1; probe++) {
    const line = Math.min(Math.max(guess, low.line + 1), high.line - 1);
    const weight = weightTo(line);
    if (weight > most) high = { line, weight };
    else low = { line, weight };
    const aLine = Number.isFinite(high.weight)
      ? (high.weight - low.weight) / (high.line - low.line)
      : low.weight / low.line;
    guess =
      probe % 4 === 0
        ? (low.line + high.line) >> 1
        : low.line + Math.ceil((most - low.weight) / (aLine || 1));
  }
  return high.line;
}

export function tooManyElements(run: Run, piece: Sent): Cause {
  const { elements } = run.request.limits;
  const line = lineOfTheElement(run, piece, elements - run.spent.elements);
  return tooLarge(
    `this write's markdown makes more than ${elements} elements, passing that at line ${line}; ${WEIGHTS}. Shorten the change, or split the document; an upload of data rather than prose can go up as a file of another content type`
  );
}

interface Padding {
  readonly written: number;
  readonly implied: number;
}

function paddingOf(run: Run, piece: Sent): readonly Padding[] {
  const [{ source }] = run.text.readPieces([{ ...piece, source: "stored" }]);
  const bytes = new TextEncoder().encode(piece.markdown);
  const decoder = new TextDecoder();
  return source.flatMap(({ type, from, to }) => {
    if (type !== "table") return [];
    const lines = decoder.decode(bytes.subarray(from, to)).split("\n");
    const rows = lines.map((line) => rowCells(line.replace(/^[ \t>]+/, "")).length);
    const [width] = rows.splice(0, 2);
    const written = rows.reduce((cells, own) => cells + Math.min(own, width), width);
    return [{ written, implied: (rows.length + 1) * width }];
  });
}

export function paddingRefusal(
  most: number,
  spent: { cells: number; tables: number },
  { written, implied }: Padding
): Cause | undefined {
  spent.tables++;
  spent.cells += implied - written;
  if (spent.cells <= most) return undefined;
  return outsideSchema(
    `table padding: table ${spent.tables} writes ${written} cells, which padding its rows to the table's width would make ${implied}, adding ${implied - written}; tables in this write would add ${spent.cells} cells (limit ${most})`
  );
}

export function tooMuchPadding(run: Run, piece: Sent): Cause {
  const spent = { ...run.spent };
  for (const padding of paddingOf(run, piece)) {
    const refusal = paddingRefusal(run.request.limits.cells, spent, padding);
    if (refusal !== undefined) return refusal;
  }
  throw new Error("the reader refuses the padding of tables that the count allows");
}

export function readerRefusal(run: Run, piece: Sent, refused: TextRefusal): Cause {
  switch (refused.kind) {
    case "elements":
      return refused.reason.startsWith("spelling")
        ? tooLarge(refused.reason)
        : tooManyElements(run, piece);
    case "cells":
      return tooMuchPadding(run, piece);
    case "row":
      return outsideSchema(wideRow(refused.row as WideRow));
    case "typed":
      return { wraps: "outside Proof schema", message: typedProblem(run, refused) };
    default:
      return schemaRefusal(refused.reason);
  }
}
