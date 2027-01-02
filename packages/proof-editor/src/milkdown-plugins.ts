import { schemaCtx } from "@milkdown/core";
import type { Ctx, MilkdownPlugin } from "@milkdown/ctx";
import { Plugin, PluginKey } from "@milkdown/kit/prose/state";
import type { RemarkPluginRaw } from "@milkdown/kit/transformer";
import { $markSchema, $nodeSchema, $prose, $remark } from "@milkdown/kit/utils";
import {
  headingSchema,
  imageAttr,
  imageSchema,
  linkAttr,
  linkSchema,
  paragraphSchema,
} from "@milkdown/preset-commonmark";
import { extendListItemSchemaForTask, tableSchema } from "@milkdown/preset-gfm";
import type { Schema } from "@milkdown/prose/model";
import { type BlockSchema, type HostBlockRenderer, typedBlockSpecs } from "./block-schema";
import { breaksAtTheEndLeftOut } from "./breaks-at-the-end";
import { coveredCellsWritten } from "./covered-cells";
import { dispatchHref, dispatchHrefAttribute } from "./dispatch-links";
import { dispatchAskSpec } from "./dispatch-marks";
import { withBlockIdSpec } from "./editor/schema/block-ids";
import { codeBlockSpecExt } from "./editor/schema/code-block-ext";
import { frontmatterSpec } from "./editor/schema/frontmatter";
import {
  linkedImageLinkSpec,
  linkedImageNodeSpec,
  type NativeLinkPath,
  sameAddress,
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

export const coveredCellsWrittenSchema = tableSchema.extendSchema(
  (previous) => (ctx) => coveredCellsWritten(withBlockIdSpec(previous(ctx)))
);

export const breaksAtTheEndLeftOutSchemas: MilkdownPlugin[] = [
  paragraphSchema.extendSchema(
    (previous) => (ctx) => breaksAtTheEndLeftOut(withBlockIdSpec(previous(ctx)))
  ),
  headingSchema.extendSchema(
    (previous) => (ctx) => breaksAtTheEndLeftOut(withBlockIdSpec(previous(ctx)))
  ),
].flat();

export function linkedImageSchemas(nativePath?: NativeLinkPath): MilkdownPlugin[] {
  const link = nativePath === undefined ? linkSchema : nativeDispatchLinkSchema(nativePath);
  return [
    link.extendSchema((previous) => (ctx) => linkedImageLinkSpec(previous(ctx))),
    imageSchema.extendSchema(
      (previous) => (ctx) => linkedImageNodeSpec(previous(ctx), ctx.get(imageAttr.key), nativePath)
    ),
  ].flat();
}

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

function nativeDispatchLinkSchema(resolve: NativeLinkPath) {
  return linkSchema.extendSchema((previous) => (ctx) => {
    const base = previous(ctx);
    const draw = base.toDOM;
    if (draw === undefined) return base;
    return {
      ...base,
      parseDOM: [
        {
          tag: "a[data-dispatch-href][href]",
          getAttrs(dom) {
            if (!(dom instanceof HTMLElement)) return false;
            const written = dom.dataset.dispatchHref;
            const path = written ? resolve(written) : undefined;
            if (path === undefined || !sameAddress(path, dom.getAttribute("href") ?? "")) {
              return false;
            }
            return { href: written, title: dom.getAttribute("title") };
          },
        },
        ...(base.parseDOM ?? []),
      ],
      toDOM(mark, inline) {
        const output = draw(mark, inline);
        const written: string = dispatchHref(mark.attrs.href) ?? mark.attrs.href;
        const path = resolve(written);
        if (path === undefined || !Array.isArray(output)) return output;
        const attrs: unknown = output[1];
        if (typeof attrs !== "object" || attrs === null) return output;
        return ["a", { ...attrs, href: path, "data-dispatch-href": written }];
      },
    };
  });
}

export function configureDispatchLinks(
  ctx: Ctx,
  webLinkReference: ((href: string) => string | undefined) | undefined
): void {
  ctx.set(linkAttr.key, (mark) => {
    const href: unknown = mark.attrs.href;
    const attributes = dispatchHrefAttribute(href);
    const reference =
      typeof href === "string" && /^https?:\/\//iu.test(href)
        ? webLinkReference?.(href)
        : undefined;
    return reference === undefined
      ? attributes
      : { ...attributes, "data-dispatch-authored-link": "", "data-dispatch-ref": reference };
  });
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
