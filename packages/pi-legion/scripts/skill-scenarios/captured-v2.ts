import type { z } from "zod";
import { declaredAt, isV2, parsedAnswer, picked, rows, without } from "./dispatch-v2";
import {
  included,
  MOVED_READS,
  NO_V1_FORM,
  REACH_MEMBERS,
  renamed,
  TEXT_MEMBERS,
  THREAD_MEMBERS,
  v1At,
} from "./dispatch-v2-reads";
import { isJson, type Json } from "./replay-values";

interface V1Form {
  readonly path: string;
  readonly of?: (answer: Json) => unknown;
  readonly row?: (row: Json) => Json;
  readonly each?: (row: Json) => string;
  readonly under?: string;
}

interface Gathered<T> {
  readonly read: T;
  body: unknown;
  readonly under: string | undefined;
  readonly pages: Map<number, readonly Json[]>;
}

const PAGED_AT_V1: ReadonlySet<string> = new Set(["/issues", "/projects/{key}/plans"]);

const VERSION_FACTS = [
  "latest_version",
  "latest_version_at",
  "latest_version_size",
  "version_count",
];

function artifactV1(artifact: Json): Json {
  const {
    latest_version: number,
    latest_version_at: created,
    latest_version_size: size,
  } = artifact;
  const latest = {
    number,
    created_at: created,
    ...(size === null ? {} : { size }),
    ...picked(artifact, ["token"]),
  };
  return {
    ...without(artifact, [...VERSION_FACTS, ...TEXT_MEMBERS, "blocks"]),
    ...(Number(artifact.version_count) > 1 ? picked(artifact, ["version_count"]) : {}),
    versions: artifact.versions ?? (typeof number === "number" ? [latest] : []),
  };
}

function askV1(ask: Json): Json {
  return without(ask, ["document", "issue", "priority", "thread", "write_recipients"]);
}

function threadV1(member: "comment" | "message", post: Json): Json {
  return {
    [member]: without(post, ["blocks", "replies", "unread"]),
    replies: post.replies ?? [],
    ...picked(post, ["unread"]),
  };
}

function issueV1({ legion: _legion, reach, ...issue }: Json): Json {
  return {
    ...issue,
    ...(isJson(reach) ? picked(reach, REACH_MEMBERS) : {}),
    ...(Array.isArray(issue.artifacts) ? { artifacts: rows(issue.artifacts).map(artifactV1) } : {}),
    ...(Array.isArray(issue.open_asks) ? { open_asks: rows(issue.open_asks).map(askV1) } : {}),
  };
}

function textForms(base: string, include: ReadonlySet<string>, of: (answer: Json) => Json) {
  const text = (answer: Json) => ({ version: null, ...picked(of(answer), TEXT_MEMBERS) });
  const forms: V1Form[] = [];
  if (include.has("text")) forms.push({ path: `${base}/text`, of: text });
  if (include.has("blocks")) {
    forms.push({ path: `${base}/blocks`, of: (answer) => of(answer).blocks });
    if (include.has("text"))
      forms.push({
        path: `${base}/text?blocks=true`,
        of: (answer) => ({ ...text(answer), blocks: of(answer).blocks }),
      });
  }
  return forms;
}

export function v1FormsOf(route: string): readonly V1Form[] {
  const url = new URL(route, "http://localhost");
  const found = declaredAt("GET", url.pathname);
  const template = found?.route[1].slice("/api/v2".length) ?? "";
  if (found === undefined || NO_V1_FORM.has(template)) return [];
  const { params } = found;
  const { limit } = found.route[2];
  const { v1 = template, under, query: names } = MOVED_READS[template] ?? {};
  const include = included(url.searchParams);
  const query = renamed(url.searchParams, names);
  for (const name of ["include", "limit", "offset"]) query.delete(name);
  const own = v1At(v1, params, query);
  switch (template) {
    case "/issues/{key}":
      return [
        { path: v1At(template, params), of: issueV1 },
        ...(include.has("legion")
          ? [{ path: `${v1At(template, params)}/legion`, of: ({ legion }: Json) => legion }]
          : []),
      ];
    case "/artifacts/{id}":
      return [{ path: own, of: artifactV1 }, ...textForms(own, include, (answer) => answer)];
    case "/artifacts/{id}/versions/{number}":
      return [
        {
          path: `${own}${include.has("blocks") ? "?blocks=true" : ""}`,
          of: (answer) => answer,
        },
      ];
    case "/asks/{id}":
      return [
        {
          path: own,
          of: (ask) => ({
            ask: askV1(ask),
            ...picked(isJson(ask.thread) ? ask.thread : {}, THREAD_MEMBERS),
          }),
        },
      ];
    case "/comments/{id}":
      return [{ path: own, of: (post) => threadV1("comment", post) }];
    case "/messages/{id}":
      return [{ path: own, of: (post) => threadV1("message", post) }];
    case "/me":
      return [
        {
          path: "/api/v1/whoami",
          of: ({ person, admin: _admin, ...who }) => ({
            ...who,
            [who.kind === "user" ? "login" : "owner"]: person,
          }),
        },
      ];
    case "/issues/{key}/artifacts":
    case "/agents/{session_id}/artifacts":
    case "/projects/{key}/artifacts": {
      const slug = query.get("slug");
      if (slug === null) return [{ path: own, row: artifactV1 }];
      const named = `${v1At(template, params)}/${encodeURIComponent(slug)}`;
      const one = (answer: Json) => rows(answer.items)[0] ?? {};
      return [
        {
          path: named,
          of: (answer) => (answer.total === 0 ? undefined : artifactV1(one(answer))),
        },
        ...textForms(named, include, one),
      ];
    }
    case "/artifacts/{id}/versions":
      return [{ path: v1At("/artifacts/{id}", params) }];
    case "/issues/{key}/asks":
    case "/artifacts/{id}/asks":
      return [{ path: own, row: askV1 }];
    case "/issues/{key}/messages":
    case "/agents/{session_id}/messages":
      return [{ path: own, row: (post) => threadV1("message", post) }];
    case "/issues/{key}/handoffs": {
      const listed = v1At(template, params);
      const phase = query.get("phase");
      if (phase !== null && query.get("sort") === "-version" && include.has("body"))
        return [
          {
            path: `${listed}/${encodeURIComponent(phase)}/latest`,
            of: ({ items, offset }) => (offset === 0 ? rows(items)[0] : undefined),
          },
        ];
      return [
        query.size > 0
          ? { path: listed }
          : {
              path: listed,
              row: (handoff) => without(handoff, ["body", "field_trees"]),
              ...(include.has("body")
                ? { each: ({ id }: Json) => v1At("/handoffs/{id}", { id: String(id) }) }
                : {}),
            },
      ];
    }
    default:
  }
  if (query.has("sort")) {
    query.delete("sort");
    return [{ path: v1At(v1, params, query) }];
  }
  if (limit === undefined) return [{ path: own, of: (answer) => answer }];
  if (!PAGED_AT_V1.has(template)) return [{ path: own, row: (row) => row, under }];
  if (Number(url.searchParams.get("offset") ?? 0) > 0) return [];
  query.set("limit", url.searchParams.get("limit") ?? String(limit.default));
  return [
    {
      path: v1At(v1, params, query),
      of: ({ items, offset: _offset, limit: _limit, ...page }) => ({
        ...(params.key === undefined ? {} : { project: params.key }),
        ...page,
        [under ?? "items"]: items,
      }),
    },
  ];
}

function whole<T>({ pages, under }: Gathered<T>, total: unknown): unknown {
  const listed: Json[] = [];
  for (let page = pages.get(0); page?.length; page = pages.get(listed.length)) listed.push(...page);
  if (listed.length !== total) return undefined;
  return under === undefined ? listed : { [under]: listed };
}

export function withV1Forms<T extends { readonly path: string }>(reads: readonly T[]): T[] {
  const held = new Set(reads.map((read) => read.path));
  const gathered = new Map<string, Gathered<T>>();
  const gather = (path: string, read: T, under?: string): Gathered<T> => {
    const forms = gathered.get(path) ?? { read, body: undefined, under, pages: new Map() };
    gathered.set(path, forms);
    return forms;
  };
  for (const read of reads) {
    const body = "body" in read && typeof read.body === "string" ? read.body : undefined;
    if (!isV2(read.path) || body === undefined || ("status" in read && read.status !== 200))
      continue;
    const answer = parsedAnswer({ body });
    if (!isJson(answer)) continue;
    for (const { path, of, row, each, under } of v1FormsOf(read.path)) {
      if (of !== undefined) {
        const formed = of(answer);
        const forms = gather(path, read);
        forms.body = isJson(formed) && isJson(forms.body) ? { ...forms.body, ...formed } : formed;
      }
      if (row === undefined) continue;
      const items = rows(answer.items);
      const forms = gather(path, read, under);
      forms.pages.set(Number(answer.offset), items.map(row));
      forms.body = whole(forms, answer.total);
      if (each !== undefined) for (const item of items) gather(each(item), read).body = item;
    }
  }
  return [
    ...reads,
    ...[...gathered].flatMap(([path, { read, body }]) =>
      body === undefined || held.has(path) ? [] : [{ ...read, path, body: JSON.stringify(body) }]
    ),
  ];
}

export function v1Routes(route: string): string[] {
  return isV2(route) ? v1FormsOf(route).map(({ path }) => path) : [route];
}

function readAt(path: string) {
  return declaredAt("GET", new URL(path, "http://localhost").pathname);
}

function capturedAsSent(route: string): boolean {
  return !isV2(route) || readAt(route)?.route[2].query.includes("as_of") === true;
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

export function overridesAtV1<T extends { readonly path: string }>(
  overrides: readonly T[],
  context: z.RefinementCtx
): T[] {
  const formed = withV1Forms(overrides).filter(({ path }) => capturedAsSent(path));
  for (const { path } of overrides) {
    if (capturedAsSent(path)) continue;
    const routes = v1Routes(path);
    if (routes.length === 0 || !routes.every((route) => formed.some((read) => read.path === route)))
      context.addIssue({
        code: "custom",
        message: `the Dispatch override of ${path} gives no whole /api/v1 answer to stage`,
      });
  }
  return formed;
}

export function withheldPaths(paths: readonly string[]): string[] {
  return [...new Set(paths.flatMap((path) => [path, ...v1Routes(path)]))];
}
