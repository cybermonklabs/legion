/**
 * The link mark whose HTML reading takes a Dispatch link's target back: a link pasted as HTML from
 * a page Dispatch drew keeps its `dispatch://` target, which `href` no longer holds there
 * (./dispatch-links.ts draws the target beside the `href` the sanitizer keeps).
 */

import type { MilkdownPlugin } from "@milkdown/kit/ctx";
import { linkSchema } from "@milkdown/preset-commonmark";

const DISPATCH_HREF = /^\s*dispatch:\/\//i;

/** The `dispatch://` target a page Dispatch drew carries beside a link's `href`: the editor draws
 *  it in `data-dispatch-href`, and a comment, a message or an ask body draws a reference's in
 *  `data-dispatch-ref`, beside the dashboard's path in `href`
 *  (packages/dispatch/web/src/features/refs/RefLink.tsx). */
function drawnTarget(dom: HTMLElement): string | null {
  for (const name of ["data-dispatch-href", "data-dispatch-ref"]) {
    const target = dom.getAttribute(name);
    if (target !== null && DISPATCH_HREF.test(target)) return target.trim();
  }
  return null;
}

/** The commonmark preset's link mark, whose HTML reading takes a link's target from
 *  `data-dispatch-href`, then `data-dispatch-ref`, then `href`. */
export const dispatchLinkSchema = linkSchema.extendSchema((schema) => (ctx) => ({
  ...schema(ctx),
  parseDOM: [
    {
      tag: "a[href]",
      getAttrs: (dom: HTMLElement) => ({
        href: drawnTarget(dom) ?? dom.getAttribute("href"),
        title: dom.getAttribute("title"),
      }),
    },
  ],
}));

/** `plugins` with each of the preset's own `linkSchema` plugins replaced, in its place, by
 *  `dispatchLinkSchema`'s. Both register the mark `link`, and Milkdown keeps the spec registered
 *  last under the first one's rank, so the preset's would otherwise stand in for the extension. */
export function withDispatchLinkSchema(plugins: readonly MilkdownPlugin[]): MilkdownPlugin[] {
  const preset: readonly MilkdownPlugin[] = linkSchema;
  return plugins.map((plugin) => {
    const at = preset.indexOf(plugin);
    return at === -1 ? plugin : dispatchLinkSchema[at];
  });
}
