import type { z } from "zod";
import { declaredAt, isV2 } from "./dispatch-v2";
import { included, MOVED_READS, NO_V1_FORM, renamed, v1At } from "./dispatch-v2-reads";

const PAGED_AT_V1: ReadonlySet<string> = new Set(["/issues", "/projects/{key}/plans"]);

export function v1Routes(route: string): string[] {
  const url = new URL(route, "http://localhost");
  const found = declaredAt("GET", url.pathname);
  const template = found?.route[1].slice("/api/v2".length) ?? "";
  if (found === undefined || NO_V1_FORM.has(template)) return [];
  const { params } = found;
  const { v1 = template, query: names } = MOVED_READS[template] ?? {};
  const include = included(url, found.route[2]);
  const query = renamed(url.searchParams, names);
  for (const name of ["include", "limit", "offset"]) query.delete(name);
  const own = v1At(v1, params, query);
  const contents = (base: string) => [
    base,
    ...(include.has("text") ? [`${base}/text`] : []),
    ...(include.has("blocks") ? [`${base}/blocks`] : []),
    ...(include.has("text") && include.has("blocks") ? [`${base}/text?blocks=true`] : []),
  ];
  switch (template) {
    case "/issues/{key}":
      return [
        v1At(template, params),
        ...(include.has("legion") ? [v1At(`${template}/legion`, params)] : []),
      ];
    case "/artifacts/{id}":
      return contents(own);
    case "/artifacts/{id}/versions/{number}":
      return [`${own}${include.has("blocks") ? "?blocks=true" : ""}`];
    case "/me":
      return ["/api/v1/whoami"];
    case "/issues/{key}/artifacts":
    case "/agents/{session_id}/artifacts":
    case "/projects/{key}/artifacts": {
      const slug = query.get("slug");
      return slug === null
        ? [own]
        : contents(`${v1At(template, params)}/${encodeURIComponent(slug)}`);
    }
    case "/artifacts/{id}/versions":
      return [v1At("/artifacts/{id}", params)];
    case "/issues/{key}/handoffs": {
      const phase = query.get("phase");
      const listed = v1At(template, params);
      return phase !== null && query.get("sort") === "-version" && include.has("body")
        ? [`${listed}/${encodeURIComponent(phase)}/latest`]
        : [listed];
    }
    default:
  }
  if (query.has("sort")) {
    query.delete("sort");
    return [v1At(v1, params, query)];
  }
  if (!PAGED_AT_V1.has(template)) return [own];
  if (Number(url.searchParams.get("offset") ?? 0) > 0) return [];
  const limit = found.route[2].query.get("limit")?.schema.default;
  query.set("limit", url.searchParams.get("limit") ?? String(limit));
  return [v1At(v1, params, query)];
}

function readAt(path: string) {
  return declaredAt("GET", new URL(path, "http://localhost").pathname);
}

function capturedAsSent(route: string): boolean {
  return !isV2(route) || readAt(route)?.route[2].query.has("as_of") === true;
}

export function capturedAtV1(route: string, context: z.RefinementCtx): string[] {
  if (capturedAsSent(route)) return [route];
  const routes = v1Routes(route);
  if (routes.length === 0 || routes.some((path) => readAt(path) === undefined))
    context.addIssue({
      code: "custom",
      message: `${route} has no /api/v1 read to capture at the case's time`,
    });
  return routes;
}

export function overridesAtV1(
  overrides: readonly { readonly path: string }[],
  context: z.RefinementCtx
): void {
  for (const { path } of overrides)
    if (!capturedAsSent(path))
      context.addIssue({
        code: "custom",
        message: `the Dispatch override of ${path} must name the /api/v1 read it replaces`,
      });
}

export function withheldPaths(paths: readonly string[]): string[] {
  return [...new Set(paths.flatMap((path) => (isV2(path) ? [path, ...v1Routes(path)] : [path])))];
}
