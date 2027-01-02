import { readFileSync } from "node:fs";
import { isDeepStrictEqual } from "node:util";
import type { BlockSchema } from "../src/block-schema.js";
import type { DisplayMode } from "../src/server-display.js";
import type { Outline } from "../src/server-outline.js";
import { createServerText, type ServerText } from "../src/server-text.js";

const DOCTEXT = new URL("../../envoy/internal/dispatch/", import.meta.url);

interface DisplayCase {
  readonly name: string;
  readonly mode: DisplayMode;
  readonly markdown: string;
  readonly repeat?: Readonly<Record<string, readonly [piece: string, times: number]>>;
  readonly why?: string;
}

export interface TreeCase extends DisplayCase {
  readonly tree?: unknown;
  readonly go?: unknown;
}

export interface PlacesCase extends DisplayCase {
  readonly places: Partial<Outline>;
  readonly go?: unknown;
}

const pathOf = (file: string) => new URL(`doctext/testdata/display/${file}.json`, DOCTEXT);

const rowsOf = (file: string) => JSON.parse(readFileSync(pathOf(file), "utf8"));

export const treeCases = (): TreeCase[] => rowsOf("trees");

export const placesCases = (): PlacesCase[] => rowsOf("places");

export function fullText({ repeat = {} }: DisplayCase, text: string): string {
  return Object.entries(repeat).reduce(
    (full, [word, [piece, times]]) => full.replaceAll(word, piece.repeat(times)),
    text
  );
}

function shortText({ repeat = {} }: DisplayCase, text: string): string {
  return Object.entries(repeat).reduce(
    (short, [word, [piece, times]]) => short.replaceAll(piece.repeat(times), word),
    text
  );
}

export function treeOf(text: ServerText, row: TreeCase): unknown {
  const [tree] = text.displayTrees([{ markdown: fullText(row, row.markdown), mode: row.mode }]);
  return tree === "" ? undefined : JSON.parse(shortText(row, tree));
}

export function placesOf(text: ServerText, row: PlacesCase): Partial<Outline> {
  const markdown = fullText(row, row.markdown);
  const [outline] = text.displayOutlines([{ markdown, mode: row.mode }]);
  return Object.fromEntries(Object.entries(outline).filter(([list]) => list in row.places));
}

async function compare<Row extends DisplayCase>(
  file: string,
  field: keyof Row,
  answer: (row: Row) => unknown
): Promise<void> {
  const rows = (rowsOf(file) as Row[]).map((row) => {
    const answered = answer(row);
    if (isDeepStrictEqual(answered, row[field])) return row;
    const both = [row[field], answered].map((value) => `\n  ${JSON.stringify(value)}`).join("");
    console.log(`${row.name}, ${row.mode}${both}`);
    return { ...row, [field]: answered };
  });
  if (!process.argv.includes("--update")) return;
  await Bun.write(pathOf(file), `[\n${rows.map((row) => `${JSON.stringify(row)}\n`).join(",")}]\n`);
}

if (import.meta.main) {
  const schema: BlockSchema = JSON.parse(
    readFileSync(new URL("pmdoc/schema/blocks.json", DOCTEXT), "utf8")
  );
  const text = await createServerText(schema);
  await compare<TreeCase>("trees", "tree", (row) => treeOf(text, row));
  await compare<PlacesCase>("places", "places", (row) => placesOf(text, row));
}
