import { DISPATCH_AS_OF_NOT_SERVED } from "@legion/contracts/dispatch-api-limits";
import { everyRow } from "@legion/contracts/whole-list";
import { z } from "zod";
import { goPathSegments } from "./go-request-path";
import { parsedJson } from "./json-text";
import type { CapturedRead } from "./owner-cases-contracts";
import { cliRoute, DispatchRefusal } from "./planning-capture";
import { documentAt } from "./production-dispatch";
import type { Json } from "./replay-values";

export type UncapturedRead = { path: string; code: string };

export type CaptureRead = (route: string) => Promise<CapturedRead | UncapturedRead>;

class Unread extends Error {
  constructor(readonly read: CapturedRead | UncapturedRead) {
    super(`Dispatch GET ${read.path} gave no answer`);
  }
}

const OWNERS: ReadonlySet<string> = new Set(["agents", "issues", "projects"]);
const ALSO_DOCUMENTS: ReadonlySet<string> = new Set([
  "block-links",
  "definitions",
  "lenses",
  "words",
]);

const EVENT_SORTS: Readonly<Partial<Record<string, string>>> = { asc: "seq", desc: "-seq" };

const DOCUMENT_PARTS: ReadonlySet<string> = new Set([
  "asks",
  "blocks",
  "comments",
  "events",
  "text",
  "versions",
]);

const Page = z.looseObject({
  items: z.array(z.looseObject({})).nullable(),
  total: z.number().int(),
});
const Blocks = z.looseObject({ blocks: z.array(z.unknown()) });

export function capturingDocuments(send: CaptureRead): CaptureRead {
  const sent = new Map<string, CapturedRead | UncapturedRead>();

  async function read(route: string): Promise<CapturedRead> {
    const answer = sent.get(route) ?? (await send(route));
    sent.set(route, answer);
    if ("code" in answer || answer.status !== 200) throw new Unread(answer);
    return answer;
  }

  async function body<T>(route: string, schema: z.ZodType<T>, what: string): Promise<T> {
    const answer = await read(route);
    const parsed = schema.safeParse("body" in answer ? parsedJson(answer.body) : undefined);
    if (!parsed.success) throw new DispatchRefusal(`Dispatch GET ${route} answered no ${what}`);
    return parsed.data;
  }

  function rows(
    list: readonly string[],
    key: "id" | "number",
    query: Readonly<Record<string, string>> = {}
  ): Promise<Json[]> {
    return everyRow(
      (page) => body(cliRoute(list, { ...query, ...page }), Page, "page"),
      (row) => String(row[key]),
      `Dispatch GET ${cliRoute(list, query)} answered another list on each reading`
    );
  }

  async function withVersions(row: Json): Promise<Json> {
    if (row.deleted_at != null) return row;
    const versions = ["api", "v2", "artifacts", String(row.id), "versions"];
    return { ...row, versions: await rows(versions, "number") };
  }

  async function document(
    id: string,
    [part, name, ...rest]: readonly string[],
    query: Readonly<Record<string, string>>
  ): Promise<CapturedRead | { readonly value: unknown } | undefined> {
    const at = ["api", "v2", "artifacts", id];
    const { blocks, ...asked } = query;
    if (rest.length > 0) return undefined;
    if (part === "versions" && name !== undefined) {
      return read(
        cliRoute([...at, part, name], {
          ...asked,
          ...(blocks === "true" ? { include: "blocks" } : {}),
        })
      );
    }
    if (name !== undefined) return undefined;
    if (part === undefined)
      return { value: await withVersions(await body(cliRoute(at), z.looseObject({}), "document")) };
    if (part === "text")
      return read(cliRoute(at, { include: blocks === "true" ? "text,blocks" : "text" }));
    if (part === "blocks")
      return { value: (await body(cliRoute(at, { include: part }), Blocks, "blocks")).blocks };
    if (part === "comments" || part === "asks")
      return { value: await rows([...at, part], "id", query) };
    if (part === "events") {
      const { order, ...window } = query;
      const sort = order === undefined ? {} : { sort: EVENT_SORTS[order] ?? order };
      const page = await body(cliRoute([...at, part], { ...window, ...sort }), Page, "page");
      return { value: page.items ?? [] };
    }
    return undefined;
  }

  async function owned(
    kind: string,
    owner: string,
    [slug, ...part]: readonly string[],
    { unlinked, versions: _versions, ...query }: Readonly<Record<string, string>>
  ): Promise<CapturedRead | { readonly value: unknown } | undefined> {
    const list = ["api", "v2", kind, owner, "artifacts"];
    if (slug === undefined) {
      const listed = await rows(list, "id", {
        ...(unlinked === "true" ? { issue: "none" } : {}),
        ...query,
      });
      const value: Json[] = [];
      for (const row of listed) value.push(await withVersions(row));
      return { value };
    }
    if (part[0] !== undefined && !DOCUMENT_PARTS.has(part[0])) return undefined;
    const named = await rows(list, "id", {
      ...(kind === "projects" ? { issue: "none" } : {}),
      ...(kind === "agents" ? {} : { include_deleted: "true" }),
      slug,
    });
    const row = documentAt(named, slug);
    if (row !== undefined) return document(String(row.id), part, query);
    const path = cliRoute([...list, slug]);
    if (named.length > 0) throw new Unread({ path, code: "ARTIFACT_REFERENCE_AMBIGUOUS" });
    throw new Unread({
      path,
      status: 404,
      contentType: "application/json",
      body: JSON.stringify({ code: "ARTIFACT_NOT_FOUND", error: "artifact not found" }),
    });
  }

  return async (route) => {
    const { pathname, searchParams } = new URL(route, "http://localhost");
    const [api, version, kind = "", id = "", ...part] = goPathSegments(pathname) ?? [];
    if (api !== "api" || version !== "v1") return send(route);
    const query = Object.fromEntries(searchParams);
    const listed = OWNERS.has(kind) && part[0] === "artifacts";
    const other = ALSO_DOCUMENTS.has(kind) || (kind === "me" && id === "definitions");
    if (kind !== "artifacts" && !listed && !other) return send(route);
    try {
      const kept = other
        ? undefined
        : listed
          ? await owned(kind, id, part.slice(1), query)
          : await document(id, part, query);
      if (kept === undefined) return { path: route, code: DISPATCH_AS_OF_NOT_SERVED };
      if (!("value" in kept)) return { ...kept, path: route };
      return {
        path: route,
        status: 200,
        contentType: "application/json",
        body: JSON.stringify(kept.value),
      };
    } catch (error) {
      if (!(error instanceof Unread)) throw error;
      return { ...error.read, path: route };
    }
  };
}
