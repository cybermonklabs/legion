const DISPATCH_HREF = /^\s*dispatch:\/\//i;

export function dispatchHref(href: unknown): string | undefined {
  return typeof href === "string" && DISPATCH_HREF.test(href) ? href.trim() : undefined;
}

export function dispatchHrefAttribute(href: unknown): Record<string, string> {
  const reference = dispatchHref(href);
  return reference === undefined ? {} : { "data-dispatch-href": reference };
}
