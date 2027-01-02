import { type DOMOutputSpec, type Mark, Schema } from "@milkdown/prose/model";
import type { MarkSchema, NodeSchema } from "@milkdown/transformer";
import { relaxAskContentCheck } from "./ask-content";
import { type BlockSchema, type HostBlockRenderer, typedBlockSpecs } from "./block-schema";
import { coveredCellsWritten } from "./covered-cells";
import { dispatchAskSpec } from "./dispatch-marks";
import { BLOCK_ID_NODES, withBlockIdSpec } from "./editor/schema/block-ids";
import { codeBlockSpecExt } from "./editor/schema/code-block-ext";
import { frontmatterSpec } from "./editor/schema/frontmatter";
import {
  commonmarkMarks,
  commonmarkNodes,
  gfmMarks,
  gfmNodes,
  type NamedMarkSchema,
  type NamedNodeSchema,
  taskListItemSpec,
} from "./editor/schema/headless-schemas";
import { linkedImageLinkSpec, linkedImageNodeSpec } from "./editor/schema/linked-image";
import { proofMarkSpecs } from "./editor/schema/proof-marks";
import { sublistOnMarkerLine } from "./empty-list-paragraph";

export const DISPLAY_HIGHLIGHT_MARK = "searchHighlight";

export interface DisplaySchemaOptions {
  blockSchema?: BlockSchema;
  renderBlock?: HostBlockRenderer;
  searchHighlightToDOM?: (mark: Mark, inline: boolean) => DOMOutputSpec;
}

export type MarkdownParsedSpec = {
  readonly parseMarkdown?: { readonly runner: (...args: never[]) => void };
};

export interface ProofSchemaOptions extends DisplaySchemaOptions {
  wrapSpec?: <Spec extends MarkdownParsedSpec>(spec: Spec) => Spec;
  placedBlocksAtTop?: boolean;
}

function upsert<Spec>(list: [string, Spec][], [name, spec]: readonly [string, Spec]): void {
  const at = list.findIndex(([known]) => known === name);
  if (at === -1) list.push([name, spec]);
  else list[at] = [name, spec];
}

function specNamed<Spec>(list: readonly (readonly [string, Spec])[], name: string): Spec {
  const entry = list.find(([known]) => known === name);
  if (entry === undefined) throw new Error(`no preset copy is named ${name}`);
  return entry[1];
}

function proofNodes(options: ProofSchemaOptions): [string, NodeSchema][] {
  const nodes: [string, NodeSchema][] = [];
  const named: NamedNodeSchema[] = [
    ...commonmarkNodes,
    ["image", linkedImageNodeSpec(specNamed(commonmarkNodes, "image"))],
    ...gfmNodes,
    ["frontmatter", frontmatterSpec],
    ["code_block", codeBlockSpecExt],
    ...(options.blockSchema ? typedBlockSpecs(options.blockSchema, options.renderBlock) : []),
  ];
  for (const entry of named) upsert(nodes, entry);
  for (const name of BLOCK_ID_NODES) {
    const entry = nodes.find(([known]) => known === name);
    if (entry !== undefined) upsert(nodes, [name, withBlockIdSpec(entry[1])]);
  }
  upsert(nodes, ["list_item", sublistOnMarkerLine(taskListItemSpec)]);
  upsert(nodes, ["table", coveredCellsWritten(specNamed(nodes, "table"))]);
  if (options.placedBlocksAtTop) {
    const placed = (options.blockSchema?.types ?? []).filter(
      ({ parents = [] }) => parents.length > 0
    );
    const content = `(${["block", ...placed.map(({ name }) => name)].join(" | ")})+`;
    upsert(nodes, ["doc", { ...specNamed(nodes, "doc"), content }]);
  }
  return nodes;
}

function proofMarks(): [string, MarkSchema][] {
  const marks: [string, MarkSchema][] = [];
  const named: NamedMarkSchema[] = [
    ...commonmarkMarks.filter(([name]) => name === "link"),
    ...commonmarkMarks,
    ["link", linkedImageLinkSpec(specNamed(commonmarkMarks, "link"))],
    ...gfmMarks,
    ...proofMarkSpecs,
    ["dispatchAsk", dispatchAskSpec],
  ];
  for (const entry of named) upsert(marks, entry);
  return marks;
}

export function createProofSchema(options: ProofSchemaOptions = {}): Schema {
  const wrap = options.wrapSpec;
  const nodes = Object.fromEntries(
    proofNodes(options).map(([name, spec]) => [name, wrap ? wrap(spec) : spec])
  );
  const marks: Record<string, unknown> = Object.fromEntries(
    proofMarks().map(([name, spec]) => [name, wrap ? wrap(spec) : spec])
  );
  if (options.searchHighlightToDOM !== undefined) {
    marks[DISPLAY_HIGHLIGHT_MARK] = { toDOM: options.searchHighlightToDOM };
  }
  const schema = new Schema({ nodes: nodes as never, marks: marks as never });
  relaxAskContentCheck(schema);
  return schema;
}

export async function createDisplaySchema(options: DisplaySchemaOptions = {}): Promise<Schema> {
  return createProofSchema(options);
}
