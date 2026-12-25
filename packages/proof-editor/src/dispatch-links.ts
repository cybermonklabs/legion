const DISPATCH_HREF = /^\s*dispatch:\/\//i;

export function dispatchHrefAttribute(href: unknown): Record<string, string> {
  if (typeof href !== "string" || !DISPATCH_HREF.test(href)) return {};
  return { "data-dispatch-href": href.trim() };
}
