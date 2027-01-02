import { readFileSync } from "node:fs";
import { STATUS_CODES } from "node:http";
import { pathSegments, routes } from "./dispatch-routes";
import { parsedJson } from "./json-text";
import { parseInstant } from "./production-dispatch";
import { goQuote, isJson, type Json, text } from "./replay-values";

export interface ApiAnswer {
  readonly status: number;
  readonly contentType: string;
  readonly body: string | Uint8Array;
}

interface Schema {
  readonly $ref?: string;
  readonly type?: string | readonly string[];
  readonly enum?: readonly string[];
  readonly anyOf?: readonly Schema[];
  readonly oneOf?: readonly Schema[];
  readonly allOf?: readonly Schema[];
  readonly properties?: Readonly<Record<string, Schema>>;
  readonly additionalProperties?: boolean | Schema;
  readonly required?: readonly string[];
  readonly items?: Schema;
  readonly format?: string;
  readonly default?: number;
  readonly minimum?: number;
  readonly maximum?: number;
}

type Content = Readonly<Record<string, { readonly schema?: Schema }>>;

interface Parameter {
  readonly in: string;
  readonly name: string;
  readonly schema: Schema;
  readonly "x-comma-list"?: boolean;
}

interface RequestBody {
  readonly required?: boolean;
  readonly content: Content;
}

interface Operation {
  readonly parameters?: readonly Parameter[];
  readonly requestBody?: RequestBody;
  readonly responses: Readonly<Record<string, { readonly content?: Content }>>;
}

interface OpenApi {
  readonly paths: Readonly<Record<string, Readonly<Record<string, Operation>>>>;
  readonly components: { readonly schemas: Readonly<Record<string, Schema>> };
}

export interface DeclaredRoute {
  readonly query: ReadonlyMap<string, Parameter>;
  readonly requestBody: RequestBody | undefined;
  readonly bodyMembers: readonly string[] | undefined;
  readonly members: readonly string[] | undefined;
  readonly itemMembers: readonly string[] | undefined;
  readonly whole: (body: unknown) => boolean;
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
  const resolved = (schema: Schema = {}): Schema =>
    schema.$ref === undefined
      ? schema
      : resolved(components.schemas[schema.$ref.replace("#/components/schemas/", "")]);
  const membersOf = (given: Schema | undefined): string[] | undefined => {
    const schema = resolved(given);
    const parts = [...(schema.anyOf ?? schema.oneOf ?? []), ...(schema.allOf ?? [])];
    const held = [schema.properties && Object.keys(schema.properties), ...parts.map(membersOf)];
    const named = held.filter((members) => members !== undefined);
    return named.length === 0 ? undefined : [...new Set(named.flat())];
  };
  const whole = (given: Schema | undefined, value: unknown): boolean => {
    const schema = resolved(given);
    const branches = schema.anyOf ?? schema.oneOf;
    if (branches?.some((branch) => whole(branch, value)) === false) return false;
    if (schema.allOf?.every((part) => whole(part, value)) === false) return false;
    const kind = value === null ? "null" : Array.isArray(value) ? "array" : typeof value;
    const types = schema.type === undefined ? [kind] : [schema.type].flat();
    if (!types.includes(kind) && !(kind === "number" && types.includes("integer"))) return false;
    if (Array.isArray(value)) return value.every((item) => whole(schema.items, item));
    if (!isJson(value))
      return (
        value !== undefined && (typeof value !== "string" || schema.enum?.includes(value) !== false)
      );
    const { properties = {}, additionalProperties: other, required = [] } = schema;
    return (
      required.every((member) => value[member] !== undefined) &&
      Object.entries(value).every(
        ([member, held]) =>
          held === undefined ||
          whole(properties[member] ?? (typeof other === "object" ? other : undefined), held)
      )
    );
  };
  const inventory = Object.entries(paths).flatMap(([path, operations]) =>
    Object.entries(operations).map(([method, { parameters = [], requestBody, responses }]) => {
      const query = parameters
        .filter((parameter) => parameter.in === "query")
        .map((parameter) => [parameter.name, parameter] as const)
        .sort(([a], [b]) => (a < b ? -1 : 1));
      const answer = responses["200"]?.content?.["application/json"]?.schema;
      const route: DeclaredRoute = {
        query: new Map(query),
        requestBody,
        bodyMembers: membersOf(requestBody?.content["application/json"]?.schema),
        members: membersOf(answer),
        itemMembers: membersOf(resolved(answer).properties?.items?.items),
        whole: (body) => whole(answer, body),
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

export function ignoredKeys(path: string): string[] {
  const { pathname, searchParams } = new URL(path, "http://localhost");
  const query = declaredAt("GET", pathname)?.route[2].query;
  if (query === undefined) return [];
  return [...new Set(searchParams.keys())].filter((key) => {
    const type = query.get(key)?.schema.type;
    return !query.has(key) || (type !== "array" && searchParams.getAll(key).length > 1);
  });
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

export function queryValues(url: URL, name: string, parameter?: Parameter): string[] {
  const given = url.searchParams.getAll(name);
  return parameter?.["x-comma-list"] === true ? given.flatMap((each) => each.split(",")) : given;
}

function integerRange({ minimum, maximum }: Schema): string {
  if (minimum !== undefined && maximum !== undefined)
    return `an integer from ${minimum} to ${maximum}`;
  if (minimum !== undefined) return `an integer of ${minimum} or more`;
  return maximum === undefined ? "an integer" : `an integer of ${maximum} or less`;
}

function malformed(url: URL, name: string, parameter: Parameter): string | undefined {
  const values = queryValues(url, name, parameter);
  const { items } = parameter.schema;
  if (items === undefined && values.length > 1)
    return `${name} is given ${values.length} times; it takes one value`;
  const each = items ?? parameter.schema;
  const { minimum = -Infinity, maximum = Infinity } = each;
  if (
    each.type === "integer" &&
    values.some((value) => {
      const number = wholeInteger(value);
      return !(number >= minimum && number <= maximum);
    })
  )
    return `${name} must be ${integerRange(each)}`;
  if (each.type === "boolean" && values.some((value) => !["true", "false"].includes(value)))
    return `${name} takes true or false`;
  if (each.format === "date-time" && values.some((value) => parseInstant(value) === undefined))
    return `${name} must be an RFC3339 time, such as 2026-11-17T09:00:00Z`;
  return undefined;
}

export function wholeInteger(text: string): number {
  return /^[+-]?\d+$/.test(text) ? Number(text) : Number.NaN;
}

export function undeclaredRequest(method: string, url: URL): ApiAnswer | undefined {
  const route = declaredAt(method, url.pathname)?.route[2];
  if (route === undefined)
    return problem(404, {
      code: "NO_ROUTE",
      error: `no route for ${method} ${url.pathname}`,
      hint: "GET /api/v2 lists every route",
    });
  const declared = [...route.query.keys()];
  const key = [...url.searchParams.keys()].find((name) => !route.query.has(name));
  if (key !== undefined)
    return problem(400, {
      code: "QUERY_KEY_UNKNOWN",
      error: `this route does not declare the query key ${goQuote(key)}; it declares ${declared.join(", ")}`,
      key,
      declared,
    });
  for (const [name, parameter] of route.query) {
    if (name === "limit" || name === "offset") continue;
    const error = malformed(url, name, parameter);
    if (error !== undefined) return problem(400, { code: "INVALID_QUERY", error });
    const values = parameter.schema.enum ?? parameter.schema.items?.enum;
    const stray = queryValues(url, name, parameter).find((value) => !values?.includes(value));
    if (values === undefined || stray === undefined) continue;
    const takes =
      name === "sort"
        ? `one of ${values.filter((value) => !value.startsWith("-")).join(", ")}, each ascending, or descending after a -`
        : `${values.join(", ")}; ${goQuote(stray)} is none of them`;
    return problem(400, { code: "INVALID_QUERY", error: `${name} takes ${takes}` });
  }
  return undefined;
}

export function undeclaredBody(
  method: string,
  url: URL,
  type: string,
  bytes: Uint8Array
): ApiAnswer | undefined {
  const declared = declaredAt(method, url.pathname)?.route[2].requestBody;
  if (declared === undefined || (declared.required !== true && bytes.length === 0))
    return undefined;
  const media = type.split(";")[0]?.trim().toLowerCase() ?? "";
  if (Object.hasOwn(declared.content, media) || media.endsWith("+json")) return undefined;
  return problem(415, {
    code: "JSON_CONTENT_TYPE",
    error: "JSON mutations require Content-Type application/json",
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
  const noId = body.code === "COMMENT_ID_INPUT" || body.code === "MESSAGE_ID_INPUT";
  return problem(noId ? 404 : answer.status, {
    ...body,
    ...((noId || body.code === "NOT_FOUND") && missing !== undefined ? { code: missing } : {}),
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

export function answered({ status, contentType, body }: ApiAnswer): Response {
  return new Response(body, { status, headers: { "content-type": contentType } });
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

export const STAND_INS = {
  adminOfRun: false,
  agreementOfAnswer: null,
  conversationNodesOfIssue: false,
  fileBytes: 25 * 2 ** 20,
  fileTooLarge:
    "artifact blob exceeds 25 MB; split the file into parts of at most 25 MiB, or keep it outside Dispatch and link it from the issue",
  lastEventIdOfIssueRow: null,
  limits: {
    approval_summary_units: 1000,
    ask_options: 8,
    ask_question_units: 1000,
    ask_units: 32_000,
    block_units: 32_000,
    document_bytes: 2 ** 20,
    event_body_units: 32_000,
    handoff_bytes: 2 ** 18,
    item_blocks: 2 ** 15,
    request_bytes: 2 ** 20,
  },
  openedEventIdOfRunAsk: 0,
} as const;

export function artifactV2(artifact: Json, content: Json = {}): Json {
  const versions = Array.isArray(artifact.versions) ? rows(artifact.versions) : undefined;
  const latest = versions?.reduce<Json | undefined>(
    (newest, version) => (Number(newest?.number ?? 0) > Number(version.number) ? newest : version),
    undefined
  );
  return {
    ...without(artifact, ["versions"]),
    ...(versions === undefined
      ? {}
      : {
          latest_version: latest?.number ?? null,
          latest_version_at: latest?.created_at ?? null,
          latest_version_size: latest?.size ?? null,
          version_count: artifact.version_count ?? versions.length,
        }),
    unsettled: null,
    ...content,
  };
}

function scopeDocument(ask: Json, issue: Json | undefined): Json {
  const of = (holder: unknown, member: string) =>
    isJson(holder) ? text(holder[member]) : undefined;
  const id =
    of(ask.block_artifact, "id") ??
    of(ask.anchor, "artifact_id") ??
    of(ask, "artifact_id") ??
    of(issue, "primary_artifact_id");
  return id === undefined || id === "" ? {} : { scope_artifact_id: id };
}

export function askV2(ask: Json, issue: Json | undefined, document?: Json): Json {
  const ofIssue = typeof ask.issue_key === "string";
  const place = ofIssue
    ? ask.issue_key
    : document && `${document.project}/artifact/${document.slug}`;
  return {
    ...ask,
    ref: place === undefined ? undefined : `dispatch://${place}/ask/${ask.id}`,
    issue: ofIssue ? issue && picked(issue, ["key", "title", "status", "assignee"]) : null,
    document: ofIssue ? null : document && picked(document, ["name", "project", "slug"]),
    priority: ofIssue ? issue?.priority : null,
    ...scopeDocument(ask, issue),
  };
}
