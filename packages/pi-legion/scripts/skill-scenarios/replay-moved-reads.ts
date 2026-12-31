import { goPathSegments } from "./go-request-path";
import { isJson, type Json } from "./replay-values";

export interface MovedRead {
  readonly route: string;
  answer(status: number, body: unknown): { readonly status: number; readonly body: unknown };
}

const DOCUMENT_TEXTS: Readonly<Record<string, string>> = {
  blocks: "/blocks",
  text: "/text",
  "text,blocks": "/text?blocks=true",
};

const LISTED_UNDER_DOCUMENT: ReadonlySet<string> = new Set(["asks", "comments"]);

export function keptRoute(route: string): string {
  return movedDocumentRead(route)?.route ?? route;
}

export function movedDocumentRead(route: string): MovedRead | undefined {
  const { pathname, search, searchParams } = new URL(route, "http://localhost");
  const [api, v2, kind, id, sub, name, ...rest] = goPathSegments(pathname) ?? [];
  if (api !== "api" || v2 !== "v2" || id === undefined || rest.length > 0) return undefined;
  const [, , , , owner, , part] = pathname.split("/");
  if (kind === "artifacts") {
    const document = `/api/v1/artifacts/${owner}`;
    if (sub === undefined) return documentRead(document, id, searchParams);
    if (name !== undefined) {
      return sub === "versions"
        ? moved(
            `${document}/versions/${part}${search.replace(/(?<=[?&])include=blocks(?=&|$)/, "blocks=true")}`,
            (body) => body
          )
        : undefined;
    }
    if (sub === "versions") {
      return moved(document, (body) => {
        const versions = isJson(body) && Array.isArray(body.versions) ? body.versions : [];
        return pageOf(
          searchParams.get("sort") === "-number" ? versions.toReversed() : versions,
          searchParams
        );
      });
    }
    if (LISTED_UNDER_DOCUMENT.has(sub)) {
      return moved(`${document}/${sub}`, (body) => pageOf(rowsOf(body), searchParams));
    }
    if (sub === "events") {
      return moved(`${document}/${sub}${search}`, (body) =>
        Array.isArray(body)
          ? {
              items: body,
              limit: Number(searchParams.get("limit") ?? 200),
              offset: 0,
              total: body.length,
            }
          : body
      );
    }
    return sub === "spec-form"
      ? moved(`${document}/${sub}${search}`, (body) => body)
      : undefined;
  }
  const lists = kind === "issues" || kind === "projects" || kind === "agents";
  if (!lists || sub !== "artifacts" || name !== undefined) return undefined;
  return documentList(`/api/v1/${kind}/${owner}/artifacts`, searchParams);
}

function documentRead(document: string, id: string, query: URLSearchParams): MovedRead | undefined {
  const include = query.get("include");
  if (query.size > (include === null ? 0 : 1)) return undefined;
  if (include === null) return moved(document, rowOf);
  const text = DOCUMENT_TEXTS[include];
  if (text === undefined) return undefined;
  return moved(`${document}${text}`, (body) =>
    include === "blocks" ? { id, blocks: body } : body
  );
}

function documentList(list: string, query: URLSearchParams): MovedRead {
  const slug = query.get("slug");
  if (slug !== null) {
    const blocks = query.get("include") === "blocks";
    const row = moved(`${list}/${encodeURIComponent(slug)}${blocks ? "/blocks" : ""}`, (body) =>
      pageOf([blocks ? { slug, blocks: body } : rowOf(body)], query)
    );
    return {
      route: row.route,
      answer: (status, body) =>
        status === 404 ? { status: 200, body: pageOf([], query) } : row.answer(status, body),
    };
  }
  const asked = new URLSearchParams({
    ...(query.get("issue") === "none" ? { unlinked: "true" } : {}),
    ...(query.get("include_deleted") === "true" ? { include_deleted: "true" } : {}),
  });
  const reference = query.get("reference");
  return moved(`${list}${asked.size === 0 ? "" : `?${asked}`}`, (body) =>
    pageOf(
      rowsOf(body).filter(
        (row) =>
          reference === null ||
          (isJson(row) && [row.id, row.slug, row.name].some((named) => named === reference))
      ),
      query
    )
  );
}

function moved(route: string, answer: (body: unknown) => unknown): MovedRead {
  return {
    route,
    answer: (status, body) => ({
      status,
      body: status >= 200 && status < 300 ? answer(body) : body,
    }),
  };
}

function rowsOf(body: unknown): readonly unknown[] {
  return Array.isArray(body) ? body.map(rowOf) : [];
}

function rowOf(artifact: unknown): unknown {
  if (!isJson(artifact) || !Array.isArray(artifact.versions)) return artifact;
  const { versions, ...row } = artifact;
  const newest = versions.filter(isJson).at(-1);
  return {
    ...row,
    latest_version: newest?.number ?? null,
    latest_version_at: newest?.created_at ?? null,
    latest_version_size: newest?.size ?? null,
    version_count: versions.length,
  };
}

function pageOf(rows: readonly unknown[], query: URLSearchParams): Json {
  const limit = Number(query.get("limit") ?? 50);
  const offset = Number(query.get("offset") ?? 0);
  return { items: rows.slice(offset, offset + limit), limit, offset, total: rows.length };
}
