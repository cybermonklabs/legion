import type { MilkdownPlugin } from "@milkdown/kit/ctx";
import { linkSchema } from "@milkdown/preset-commonmark";
import { pastedLinkTarget } from "./dispatch-links";

export const dispatchLinkSchema = linkSchema.extendSchema((schema) => (ctx) => ({
  ...schema(ctx),
  parseDOM: [
    {
      tag: "a[href]",
      getAttrs: (dom: HTMLElement) => ({
        href: pastedLinkTarget(dom),
        title: dom.getAttribute("title"),
      }),
    },
  ],
}));

export function withDispatchLinkSchema(
  plugins: readonly MilkdownPlugin[],
  links = dispatchLinkSchema
): MilkdownPlugin[] {
  const preset: readonly MilkdownPlugin[] = linkSchema;
  return plugins.map((plugin) => {
    const at = preset.indexOf(plugin);
    return at === -1 ? plugin : links[at];
  });
}
