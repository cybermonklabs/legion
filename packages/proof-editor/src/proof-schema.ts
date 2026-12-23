import { editorViewCtx, marksCtx, nodesCtx, remarkStringifyOptionsCtx } from "@milkdown/core";
import { Clock, Container, Ctx } from "@milkdown/ctx";
import { schema as commonmarkSchema, linkSchema } from "@milkdown/preset-commonmark";
import { schema as gfmSchema } from "@milkdown/preset-gfm";
import {
  type DOMOutputSpec,
  type Mark,
  type Node as ProseMirrorNode,
  Schema,
} from "@milkdown/prose/model";
import { codeBlockExtPlugins } from "proof-sdk-upstream/src/editor/schema/code-block-ext";
import { frontmatterSchema } from "proof-sdk-upstream/src/editor/schema/frontmatter";
import { proofMarkPlugins } from "proof-sdk-upstream/src/editor/schema/proof-marks";
import type { Options as RemarkStringifyOptions } from "remark-stringify";
import { type BlockSchema, blockSchemaPlugins, type HostBlockRenderer } from "./block-schema";
import { relaxContentChecks } from "./content-shapes";
import { configureDispatchLinks } from "./dispatch-links";
import { dispatchMarkPlugins } from "./dispatch-marks";
import { blockIdSchemas } from "./editor/schema/block-ids";
import { sublistOnMarkerLineSchema } from "./empty-list-paragraph";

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
  viewDoc?: () => ProseMirrorNode | null;
}

export async function createProofSchema(options: ProofSchemaOptions = {}): Promise<Schema> {
  const ctx = new Ctx(new Container(), new Clock());

  ctx.inject(nodesCtx, []);
  ctx.inject(marksCtx, []);
  ctx.inject(remarkStringifyOptionsCtx, { handlers: {}, encode: [] } as RemarkStringifyOptions);

  const viewDoc = options.viewDoc ?? (() => null);
  ctx.inject(editorViewCtx, {
    state: {
      get doc() {
        return viewDoc();
      },
    },
  } as never);

  const plugins = [
    ...linkSchema,
    ...commonmarkSchema,
    ...gfmSchema,
    ...frontmatterSchema,
    ...codeBlockExtPlugins,
    ...(options.blockSchema ? blockSchemaPlugins(options.blockSchema, options.renderBlock) : []),
    ...blockIdSchemas,
    ...sublistOnMarkerLineSchema,
    ...proofMarkPlugins,
    ...dispatchMarkPlugins,
  ].flat();

  for (const plugin of new Set(plugins)) {
    const runner = plugin(ctx);
    if (typeof runner === "function") {
      await runner();
    }
  }

  configureDispatchLinks(ctx);
  const wrap = options.wrapSpec;
  const nodes = Object.fromEntries(
    (ctx.get(nodesCtx) as [string, MarkdownParsedSpec][]).map(([name, spec]) => [
      name,
      wrap ? wrap(spec) : spec,
    ])
  );
  const marks: Record<string, unknown> = Object.fromEntries(
    (ctx.get(marksCtx) as [string, MarkdownParsedSpec][]).map(([name, spec]) => [
      name,
      wrap ? wrap(spec) : spec,
    ])
  );
  if (options.searchHighlightToDOM !== undefined) {
    marks[DISPLAY_HIGHLIGHT_MARK] = { toDOM: options.searchHighlightToDOM };
  }
  const schema = new Schema({ nodes: nodes as never, marks: marks as never });
  relaxContentChecks(schema, options.blockSchema);
  return schema;
}

export async function createDisplaySchema(options: DisplaySchemaOptions = {}): Promise<Schema> {
  return createProofSchema(options);
}
