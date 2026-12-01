/**
 * Preserves a `dispatch://` link target through Milkdown's href sanitizer.
 *
 * The commonmark preset's link mark renders `href` through `sanitizeLinkHref`, which
 * allows only http/https/mailto/tel/ftp, so a Markdown link to a Dispatch object —
 * `[spec](dispatch://CORE-1/spec)` — reaches the DOM as `<a href="">`. The sanitizer is
 * the right default for a document a stranger can edit, so it stays; the target is
 * carried alongside it as `data-dispatch-href`, and the host rewrites the anchor to its
 * own route from that attribute. Any other scheme is left to the sanitizer alone.
 *
 * The link mark's HTML reading takes the target back (`dispatchLinkSchema`): a link pasted as
 * HTML from a page Dispatch drew keeps its `dispatch://` target, which `href` no longer holds.
 */

import { linkAttr, linkSchema } from '@milkdown/preset-commonmark';
import type { Ctx, MilkdownPlugin } from '@milkdown/kit/ctx';

const DISPATCH_HREF = /^\s*dispatch:\/\//i;

export function dispatchHrefAttribute(href: unknown): Record<string, string> {
  if (typeof href !== 'string' || !DISPATCH_HREF.test(href)) return {};
  return { 'data-dispatch-href': href.trim() };
}

/** Configures the commonmark link mark's extra DOM attributes; call inside `.config()` (browser)
 *  or against the headless ctx before the schema plugins run. */
export function configureDispatchLinks(ctx: Ctx): void {
  ctx.set(linkAttr.key, (mark) => dispatchHrefAttribute(mark.attrs.href));
}

/** The `dispatch://` target a page Dispatch drew carries beside a link's `href`: the editor draws
 *  it in `data-dispatch-href`, and a comment, a message or an ask body draws a reference's in
 *  `data-dispatch-ref`, beside the dashboard's path in `href`
 *  (packages/dispatch/web/src/features/refs/RefLink.tsx). */
function drawnTarget(dom: HTMLElement): string | null {
  for (const name of ['data-dispatch-href', 'data-dispatch-ref']) {
    const target = dom.getAttribute(name);
    if (target !== null && DISPATCH_HREF.test(target)) return target.trim();
  }
  return null;
}

/** The commonmark preset's link mark, whose HTML reading takes a link's target from
 *  `data-dispatch-href`, then `data-dispatch-ref`, then `href`. */
export const dispatchLinkSchema = linkSchema.extendSchema((schema) => (ctx) => ({
  ...schema(ctx),
  parseDOM: [{
    tag: 'a[href]',
    getAttrs: (dom: HTMLElement) => ({
      href: drawnTarget(dom) ?? dom.getAttribute('href'),
      title: dom.getAttribute('title'),
    }),
  }],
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
