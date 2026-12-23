import type { Ctx } from "@milkdown/kit/ctx";
import { linkAttr } from "@milkdown/preset-commonmark";

const DISPATCH_HREF = /^\s*dispatch:\/\//i;

export function dispatchHrefAttribute(href: unknown): Record<string, string> {
  if (typeof href !== "string" || !DISPATCH_HREF.test(href)) return {};
  return { "data-dispatch-href": href.trim() };
}

export function configureDispatchLinks(ctx: Ctx): void {
  ctx.set(linkAttr.key, (mark) => dispatchHrefAttribute(mark.attrs.href));
}
