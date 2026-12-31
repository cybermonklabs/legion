import { readFileSync } from "node:fs";
import { STATUS_CODES } from "node:http";
import { pathSegments, routes } from "./dispatch-routes";
import { parsedJson } from "./json-text";
import { goQuote, isJson, type Json } from "./replay-values";

export interface ApiAnswer {
  readonly status: number;
  readonly contentType: string;
  readonly body: string | Uint8Array;
}

interface Schema {
  readonly $ref?: string;
  readonly properties?: Readonly<Record<string, Schema>>;
  readonly items?: Schema;
}

interface Operation {
  readonly parameters?: readonly {
    readonly in: string;
    readonly name: string;
    readonly schema: { readonly default?: number; readonly maximum?: number };
  }[];
  readonly responses: Readonly<
    Record<string, { readonly content?: Readonly<Record<string, { readonly schema?: Schema }>> }>
  >;
}

interface OpenApi {
  readonly paths: Readonly<Record<string, Readonly<Record<string, Operation>>>>;
  readonly components: { readonly schemas: Readonly<Record<string, Schema>> };
}

export interface DeclaredRoute {
  readonly query: readonly string[];
  readonly limit: { readonly default?: number; readonly maximum?: number } | undefined;
  readonly members: readonly string[] | undefined;
  readonly itemMembers: readonly string[] | undefined;
}

interface FoundRoute {
  readonly route: readonly [string, string, DeclaredRoute];
  readonly params: Readonly<Partial<Record<string, string>>>;
}

type RouteMatch = (method: string, segments: readonly string[]) => FoundRoute | undefined;

const DOCUMENTS = { v1: "dispatch-openapi.json", v2: "dispatch-openapi-v2.json" } as const;
type Version = keyof typeof DOCUMENTS;

const declared: Partial<Record<Version, RouteMatch>> = {};

function declaredRoutes(version: Version): RouteMatch {
  const document = new URL(`../../../contracts/schemas/${DOCUMENTS[version]}`, import.meta.url);
  const { paths, components }: OpenApi = JSON.parse(readFileSync(document, "utf8"));
  const membersOf = (schema: Schema | undefined): readonly string[] | undefined =>
    schema?.$ref === undefined
      ? schema?.properties && Object.keys(schema.properties)
      : membersOf(components.schemas[schema.$ref.replace("#/components/schemas/", "")]);
  const rowOf = (schema: Schema | undefined): Schema | undefined =>
    schema?.$ref === undefined
      ? schema?.properties?.items?.items
      : rowOf(components.schemas[schema.$ref.replace("#/components/schemas/", "")]);
  const inventory = Object.entries(paths).flatMap(([path, operations]) =>
    Object.entries(operations).map(([method, { parameters = [], responses }]) => {
      const query = parameters.filter((parameter) => parameter.in === "query");
      const answer = responses["200"]?.content?.["application/json"]?.schema;
      const route: DeclaredRoute = {
        query: query.map(({ name }) => name).sort(),
        limit: query.find(({ name }) => name === "limit")?.schema,
        members: membersOf(answer),
        itemMembers: membersOf(rowOf(answer)),
      };
      return [method.toUpperCase(), path, route] as const;
    })
  );
  return routes(inventory.sort(([, a], [, b]) => a.split("{").length - b.split("{").length));
}

export function declaredAt(method: string, pathname: string): FoundRoute | undefined {
  const version = isV2(pathname) ? "v2" : "v1";
  declared[version] ??= declaredRoutes(version);
  return declared[version](method, pathSegments(pathname));
}

export function isV2(path: string): boolean {
  return /^\/api\/v2(?:[/?]|$)/.test(path);
}

export function problem(status: number, body: Json): ApiAnswer {
  return {
    status,
    contentType: "application/problem+json",
    body: JSON.stringify({
      type: `https://cybermonklabs.github.io/legion/dispatch/reference/problems/#${String(body.code).toLowerCase()}`,
      title: STATUS_CODES[status] ?? "",
      status,
      detail: body.error,
      ...body,
    }),
  };
}

export function undeclaredRequest(method: string, url: URL): ApiAnswer | undefined {
  const route = declaredAt(method, url.pathname)?.route[2];
  if (route === undefined)
    return problem(404, {
      code: "NO_ROUTE",
      error: `no route for ${method} ${url.pathname}`,
      hint: "GET /api/v2 lists every route",
    });
  const key = [...url.searchParams.keys()].find((name) => !route.query.includes(name));
  if (key === undefined) return undefined;
  return problem(400, {
    code: "QUERY_KEY_UNKNOWN",
    error: `this route does not declare the query key ${goQuote(key)}; it declares ${route.query.join(", ")}`,
    key,
    declared: route.query,
  });
}

const MISSING: Readonly<Partial<Record<string, string>>> = {
  artifacts: "ARTIFACT_NOT_FOUND",
  asks: "ASK_NOT_FOUND",
  comments: "COMMENT_NOT_FOUND",
  handoffs: "HANDOFF_NOT_FOUND",
  issues: "ISSUE_NOT_FOUND",
  messages: "MESSAGE_NOT_FOUND",
  projects: "PROJECT_NOT_FOUND",
};

export function refusalAtV2(pathname: string, answer: ApiAnswer): ApiAnswer {
  const body = parsedAnswer(answer);
  if (!isJson(body)) return answer;
  const missing = MISSING[pathname.split("/")[3] ?? ""];
  return problem(answer.status, {
    ...body,
    ...(body.code === "NOT_FOUND" && missing !== undefined ? { code: missing } : {}),
    ...(typeof body.error === "string"
      ? { error: body.error.replaceAll("/api/v1/", "/api/v2/") }
      : {}),
  });
}

export async function refusedAtV2(pathname: string, response: Response): Promise<Response> {
  const { status, contentType, body } = refusalAtV2(pathname, {
    status: response.status,
    contentType: response.headers.get("content-type") ?? "",
    body: await response.text(),
  });
  const headers = new Headers(response.headers);
  headers.set("content-type", contentType);
  return new Response(body, { status, headers });
}

export function parsedAnswer({ body }: Pick<ApiAnswer, "body">): unknown {
  return parsedJson(typeof body === "string" ? body : Buffer.from(body).toString("utf8"));
}

export function rows(value: unknown): Json[] {
  return Array.isArray(value) ? value.filter(isJson) : [];
}

export function without(value: Json, members: readonly string[]): Json {
  return Object.fromEntries(Object.entries(value).filter(([member]) => !members.includes(member)));
}

export function picked(value: Json, members: readonly string[]): Json {
  return Object.fromEntries(
    members.flatMap((member) => (member in value ? [[member, value[member]]] : []))
  );
}

export function artifactV2(artifact: Json, content: Json = {}): Json {
  const versions = rows(artifact.versions);
  const latest = versions.reduce<Json | undefined>(
    (newest, version) => (Number(newest?.number ?? 0) > Number(version.number) ? newest : version),
    undefined
  );
  return {
    ...without(artifact, ["versions"]),
    latest_version: latest?.number ?? null,
    latest_version_at: latest?.created_at ?? null,
    latest_version_size: latest?.size ?? null,
    version_count: latest?.number ?? 0,
    unsettled: null,
    ...content,
  };
}

export function askV2(ask: Json, issue: Json | undefined, document?: Json): Json {
  const ofIssue = typeof ask.issue_key === "string";
  return {
    ...ask,
    opened_event_id: ask.opened_event_id ?? 0,
    ref: ask.ref ?? (ofIssue ? `dispatch://${ask.issue_key}/ask/${ask.id}` : ""),
    issue: ofIssue
      ? { key: ask.issue_key, ...picked(issue ?? {}, ["title", "status", "assignee"]) }
      : null,
    document: document === undefined ? null : picked(document, ["name", "project", "slug"]),
    priority: issue?.resolved_priority ?? null,
    last_reply: ask.last_reply ?? null,
  };
}
