import { beforeAll, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { type DocumentJSON, documentFromJSON } from "../src/document-json";
import { BLOCK_ID_ATTR, createHeadlessProof, type HeadlessProofEditor } from "../src/lib-headless";
import { withMarksEditor } from "./marks-editor";

export function withoutBlockIds(node: DocumentJSON): DocumentJSON {
  const attrs = { ...node.attrs };
  delete attrs[BLOCK_ID_ATTR];
  return { ...node, attrs, content: node.content?.map(withoutBlockIds) };
}

export function withParagraph(
  node: DocumentJSON,
  map: (content: readonly DocumentJSON[]) => DocumentJSON[]
): DocumentJSON {
  if (node.type === "paragraph") return { ...node, content: map(node.content ?? []) };
  const [first, ...rest] = node.content ?? [];
  if (first === undefined) throw new Error(`the ${node.type} holds no paragraph`);
  return { ...node, content: [withParagraph(first, map), ...rest] };
}

type GridNodes = readonly DocumentJSON[];

type Grid = {
  readonly containers: readonly { readonly name: string; readonly tree: DocumentJSON }[];
  readonly html: DocumentJSON;
  readonly endings: readonly {
    readonly name: string;
    readonly after: GridNodes;
    readonly read?: GridNodes;
    readonly editorRead?: GridNodes;
  }[];
  readonly values: readonly {
    readonly html: string;
    readonly ending?: number;
    readonly markdown: readonly string[];
    readonly editor?: readonly string[];
    readonly engineHTML?: GridHTML;
    readonly editorEngineHTML?: GridHTML;
    readonly asHeld?: true | readonly boolean[];
    readonly fixedPoint?: true;
  }[];
};

type GridHTML = string | readonly string[];

type GridRow = {
  readonly name: string;
  readonly bulleted: boolean;
  readonly tree: DocumentJSON;
  readonly markdown: string;
  readonly read: DocumentJSON;
  readonly editor: string;
  readonly editorRead: DocumentJSON;
  readonly fixedPoint: boolean;
  readonly asHeld: boolean;
};

const {
  containers: gridContainers,
  html: gridHtml,
  endings: gridEndings,
  values: gridValues,
}: Grid = JSON.parse(
  readFileSync(
    new URL(
      "../../envoy/internal/dispatch/pmdoc/testdata/hard-break-before-html-grid.json",
      import.meta.url
    ),
    "utf8"
  )
);
function rowsForValue(value: Grid["values"][number]): GridRow[] {
  const ending = gridEndings[value.ending ?? 0];
  if (ending === undefined) throw new Error(`the grid holds no ending ${value.ending}`);
  const html = { ...gridHtml, attrs: { ...gridHtml.attrs, value: value.html } };
  const withValue = (nodes: GridNodes, reading = html): GridNodes =>
    nodes.map((node) => (node.type === "html" ? reading : node));
  const after = withValue(ending.after);
  return gridContainers.map((container, index) => {
    const markdown = value.markdown[index] ?? "";
    const engine =
      (typeof value.engineHTML === "string" ? value.engineHTML : value.engineHTML?.[index]) ??
      value.html;
    const editorEngine =
      (typeof value.editorEngineHTML === "string"
        ? value.editorEngineHTML
        : value.editorEngineHTML?.[index]) ?? engine;
    const engineHtml = { ...html, attrs: { ...html.attrs, value: engine } };
    const editorEngineHtml = { ...html, attrs: { ...html.attrs, value: editorEngine } };
    const read = withValue(ending.read ?? ending.after, engineHtml);
    const editorRead = withValue(
      ending.editorRead ?? ending.read ?? ending.after,
      editorEngineHtml
    );
    const held =
      typeof value.asHeld === "object" ? value.asHeld[index] === true : value.asHeld === true;
    return {
      name: `${JSON.stringify(value.html)} ${ending.name === "" ? "" : `${ending.name} `}${container.name}`,
      bulleted: container.name === "in a bullet list item",
      tree: withParagraph(container.tree, (content) => [...content, html, ...after]),
      markdown,
      read: withParagraph(container.tree, (content) => [...content, engineHtml, ...read]),
      editor: value.editor?.[index] ?? markdown,
      editorRead: withParagraph(container.tree, (content) => [
        ...content,
        editorEngineHtml,
        ...editorRead,
      ]),
      fixedPoint: value.fixedPoint === true && !held,
      asHeld: held,
    };
  });
}

const gridLength = gridValues.length * gridContainers.length;

function gridRows(from: number, to: number): GridRow[] {
  const width = gridContainers.length;
  const firstValue = Math.floor(from / width);
  const lastValue = Math.ceil(to / width);
  const offset = from % width;
  return gridValues
    .slice(firstValue, lastValue)
    .flatMap(rowsForValue)
    .slice(offset, offset + to - from);
}

const GRID_CHUNK = 500;

export function registerHardBreakGridTests(
  shard: "first" | 0 | 1 | 2,
  firstPart: 0 | 1 | 2 = 0
): void {
  let engine: HeadlessProofEditor;
  beforeAll(async () => {
    engine = await createHeadlessProof();
  });

  const split = Math.floor(gridLength / (2 * GRID_CHUNK)) * GRID_CHUNK;
  const firstChunks = split / GRID_CHUNK;
  const firstBoundary = (part: number) =>
    Math.floor((firstChunks * part) / 3) * GRID_CHUNK;
  const tailChunks = Math.ceil((gridLength - split) / GRID_CHUNK);
  const tailBoundary = (part: number) =>
    Math.min(gridLength, split + Math.floor((tailChunks * part) / 3) * GRID_CHUNK);
  if (shard === "first" && firstPart === 0) {
    test("holds every row Go's test writes", () => {
      expect(gridLength).toBeGreaterThanOrEqual(11000);
    });
  }

  const from = shard === "first" ? firstBoundary(firstPart) : tailBoundary(shard);
  const to = shard === "first" ? firstBoundary(firstPart + 1) : tailBoundary(shard + 1);
  const rows = gridRows(from, to);
  for (let start = from; start < to; start += GRID_CHUNK) {
    const offset = start - from;
    const chunk = rows.slice(offset, offset + GRID_CHUNK);
    test(`both writers write rows ${start + 1} to ${start + chunk.length} as Go's test says, and the engine reads that back`, async () => {
      const mismatches: string[] = [];
      await withMarksEditor(
        "",
        ({ handle: live }) => {
          for (const row of chunk) {
            const written = row.bulleted ? `*${row.editor.slice(1)}` : row.editor;
            const tree = documentFromJSON(engine.schema, row.tree);
            live.setDocumentJSON(row.tree);
            for (const [writer, markdown] of [
              ["the headless engine", engine.serializeMarkdown(tree)],
              ["the live editor", live.getMarkdown()],
            ] as const) {
              if (markdown !== written) {
                mismatches.push(
                  `${row.name}: ${writer} writes ${JSON.stringify(markdown)}, want ${JSON.stringify(written)}`
                );
              }
              if (row.fixedPoint) {
                const reread = engine.parseMarkdown(markdown);
                let again: string;
                if (writer === "the headless engine") {
                  again = engine.serializeMarkdown(reread);
                } else {
                  live.setDocumentJSON(reread.toJSON() as DocumentJSON);
                  again = live.getMarkdown();
                  live.setDocumentJSON(row.tree);
                }
                if (again !== markdown) {
                  mismatches.push(
                    `${row.name}: ${writer}'s second output is ${JSON.stringify(again)}, first ${JSON.stringify(markdown)}`
                  );
                }
              }
            }
            const readings: (readonly [markdown: string, want: DocumentJSON])[] = [];
            if (!row.asHeld) readings.push([row.markdown, row.read]);
            if (!row.asHeld && row.editor !== row.markdown)
              readings.push([written, row.editorRead]);
            for (const [markdown, want] of readings) {
              const read = withoutBlockIds(engine.parseMarkdown(markdown).toJSON() as DocumentJSON);
              const wanted = documentFromJSON(engine.schema, want).toJSON() as DocumentJSON;
              if (!Bun.deepEquals(read, withoutBlockIds(wanted))) {
                mismatches.push(
                  `${row.name}: the engine reads ${JSON.stringify(markdown)} as ${JSON.stringify(read)}`
                );
              }
            }
          }
        },
        { proofMarks: false }
      );
      expect(mismatches).toEqual([]);
    });
  }
}
