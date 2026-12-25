import { schemaCtx } from "@milkdown/core";
import type { Ctx, MilkdownPlugin } from "@milkdown/ctx";
import { Plugin, PluginKey } from "@milkdown/kit/prose/state";
import type { RemarkPluginRaw } from "@milkdown/kit/transformer";
import { $markSchema, $nodeSchema, $prose, $remark } from "@milkdown/kit/utils";
import { imageAttr, imageSchema, linkAttr, linkSchema } from "@milkdown/preset-commonmark";
import { extendListItemSchemaForTask } from "@milkdown/preset-gfm";
import type { Schema } from "@milkdown/prose/model";
import { type BlockSchema, type HostBlockRenderer, typedBlockSpecs } from "./block-schema";
import { dispatchHrefAttribute } from "./dispatch-links";
import { dispatchAskSpec } from "./dispatch-marks";
import { codeBlockSpecExt } from "./editor/schema/code-block-ext";
import { frontmatterSpec } from "./editor/schema/frontmatter";
import {
  linkedImageLinkSpec,
  linkedImageNodeSpec,
  withoutImageLinkMarks,
} from "./editor/schema/linked-image";
import { proofMarkSpecs } from "./editor/schema/proof-marks";
import { sublistOnMarkerLine } from "./empty-list-paragraph";
import {
  type ParseRemarkOptions,
  parseRemarkSteps,
  type TypedBlocksPolicy,
  type WithoutSchema,
} from "./remark-plugins";

export const frontmatterSchema = $nodeSchema("frontmatter", () => frontmatterSpec);

export const codeBlockSchemaExt = $nodeSchema("code_block", () => codeBlockSpecExt);

export const proofMarkPlugins: MilkdownPlugin[] = proofMarkSpecs.flatMap(([name, spec]) =>
  $markSchema(name, () => spec)
);

export const dispatchMarkPlugins = $markSchema("dispatchAsk", () => dispatchAskSpec);

export const sublistOnMarkerLineSchema = extendListItemSchemaForTask.extendSchema(
  (previous) => (ctx) => sublistOnMarkerLine(previous(ctx))
);

/** The commonmark preset's link and image schemas, each replaced in place, so `link` keeps its
 *  rank: the image gains `link` and `linkTitle` (./editor/schema/linked-image.ts). */
export const linkedImageSchemas = [
  linkSchema.extendSchema((previous) => (ctx) => linkedImageLinkSpec(previous(ctx))),
  imageSchema.extendSchema(
    (previous) => (ctx) => linkedImageNodeSpec(previous(ctx), ctx.get(imageAttr.key))
  ),
].flat();

/** A pasted or dropped picture holds no link mark (./editor/schema/linked-image.ts). */
export const linkedImagePastePlugin = $prose(
  () =>
    new Plugin({
      key: new PluginKey("linked-image-paste"),
      props: { transformPasted: (slice, view) => withoutImageLinkMarks(slice, view.state.schema) },
    })
);

export function blockSchemaPlugins(
  schema: BlockSchema,
  renderBlock?: HostBlockRenderer,
  documentRef?: string
): MilkdownPlugin[] {
  return typedBlockSpecs(schema, renderBlock, documentRef).flatMap(([name, spec]) =>
    $nodeSchema(name, () => spec)
  );
}

export function configureDispatchLinks(ctx: Ctx): void {
  ctx.set(linkAttr.key, (mark) => dispatchHrefAttribute(mark.attrs.href));
}

export function milkdownRemarkPlugins(
  options: Omit<ParseRemarkOptions, "typedBlocks"> & {
    readonly typedBlocks: WithoutSchema<TypedBlocksPolicy>;
  }
): MilkdownPlugin[] {
  let editor: Ctx | undefined;
  const editorSchema = (): Schema => {
    if (editor === undefined) throw new Error("milkdownRemarkPlugins: no editor has loaded them");
    return editor.get(schemaCtx);
  };
  const typedBlocks: TypedBlocksPolicy =
    options.typedBlocks.mode === "none"
      ? options.typedBlocks
      : { ...options.typedBlocks, getSchema: editorSchema };
  return parseRemarkSteps({ ...options, typedBlocks }).flatMap(({ plugin, option }) =>
    $remark(
      plugin.name,
      (ctx) => {
        editor = ctx;
        return plugin as RemarkPluginRaw<unknown>;
      },
      option
    )
  );
}
