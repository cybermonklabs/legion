const DISPATCH_HREF = /^\s*dispatch:\/\//i;

export function dispatchHrefAttribute(href: unknown): Record<string, string> {
  if (typeof href !== "string" || !DISPATCH_HREF.test(href)) return {};
  return { "data-dispatch-href": href.trim() };
}

export function pastedLinkTarget(dom: HTMLElement): string | null {
  for (const name of ["data-dispatch-href", "data-dispatch-ref"]) {
    const target = dom.getAttribute(name);
    if (target !== null && DISPATCH_HREF.test(target)) return target.trim();
  }
  return dom.getAttribute("href");
}
