import { HANDOFF_PHASE_PATTERN, HANDOFF_PHASE_RULE_WORDS } from "@legion/contracts/dispatch-tools";
import { pathSegments } from "./dispatch-routes";
import {
  type ApiAnswer,
  artifactV2,
  askV2,
  type DeclaredRoute,
  declaredAt,
  ignoredKeys,
  isV2,
  parsedAnswer,
  picked,
  problem,
  queryValues,
  refusalAtV2,
  rows,
  STAND_INS,
  undeclaredRequest,
  wholeInteger,
  without,
} from "./dispatch-v2";
import { parseInstant } from "./production-dispatch";
import { goQuote, isJson, type Json, text } from "./replay-values";

export interface V1Reads {
  readonly read: (route: string) => ApiAnswer | undefined;
  readonly known: (route: string) => ApiAnswer | undefined;
  readonly artifact: (id: string) => Json | undefined;
  readonly opened: (ask: unknown) => boolean;
  readonly routes: readonly string[];
}

export interface Move {
  readonly v1?: string;
  readonly under?: string;
  readonly query?: Readonly<Record<string, string>>;
  readonly row?: (row: Json) => Json;
}

const PERSON_HISTORY = { from: "since", to: "until", token_name: "through_token" };
const THROUGH_TOKEN: Readonly<Partial<Record<string, string>>> = { true: "yes", false: "no" };

export const MOVED_READS: Readonly<Partial<Record<string, Move>>> = {
  "/block-links": { under: "links" },
  "/block-schema": { v1: "/schema/blocks" },
  "/ci-reconcile-passes": { v1: "/ci-reconcile/passes" },
  "/comments/{id}/corrections": { v1: "/comments/{id}/history", under: "entries" },
  "/credential-grants": { under: "grants" },
  "/credential-requests": { under: "pending" },
  "/deploys": { under: "deploys" },
  "/events": { v1: "/events/log" },
  "/going-actions": { v1: "/going/catalogue", under: "actions" },
  "/issues": {
    under: "issues",
    query: {
      updated_from: "updated_since",
      closed_from: "closed_since",
      closed_to: "closed_before",
      sort: "order",
    },
  },
  "/issues/{key}/checks": { v1: "/issues/{key}/results", under: "checks" },
  "/issues/{key}/decisions": { under: "decisions" },
  "/issues/{key}/role-holder-set": { v1: "/issues/{key}/role-holders" },
  "/issues/{key}/step-tasks": { v1: "/issues/{key}/steps", under: "tasks" },
  "/known-sessions": { v1: "/agents/known", under: "sessions" },
  "/limit-set": { v1: "/limits" },
  "/machine-logins": { under: "credentials" },
  "/me/answers": { under: "rows", query: PERSON_HISTORY, row: answerOrReply },
  "/me/reviews": { under: "rows", query: PERSON_HISTORY },
  "/me/signins": { v1: "/signins", under: "signins" },
  "/me/threads": { v1: "/me/replies", under: "rows", row: noLabelsOfNoIssue },
  "/messages/{id}/corrections": { v1: "/messages/{id}/history", under: "entries" },
  "/priorities": { under: "priorities" },
  "/priorities/{id}/acts": { v1: "/priorities/{id}/history" },
  "/reference-targets": { under: "targets" },
  "/references": { under: "edges" },
  "/related-check-stats": { v1: "/related-checks" },
  "/repositories/{owner}/{repo}/app-installation": {
    v1: "/github/app-installation/{owner}/{repo}",
  },
  "/search-coverage": { v1: "/search/coverage" },
  "/search-results": {
    v1: "/search/results",
    under: "results",
    query: { from: "updated_since" },
  },
  "/settings/credential-broker": { v1: "/credentials/capabilities" },
  "/settings/text-model": { v1: "/going/capability" },
  "/users": { under: "users" },
};

export const NO_V1_FORM: ReadonlySet<string> = new Set([
  "/dashboard-builds",
  "/issues/{key}/collaborators",
  "/issues/{key}/references",
  "/issues/{key}/steps",
  "/me/inbox",
  "/me/marks",
  "/me/marks/{kind}/{id}",
  "/nodes",
  "/projects/{key}/near-copy-checks",
  "/projects/{key}/plans",
]);

const THREAD_MEMBERS = [
  "answers",
  "claimant",
  "edits",
  "followers",
  "replies",
  "route",
  "route_holder",
  "route_status",
  "route_status_reason",
];
const REACH_MEMBERS = [
  "holder_state",
  "last_seen",
  "route_holder",
  "route_status",
  "route_status_reason",
  "takeable_at",
];
const TEXT_MEMBERS = [
  "asks",
  "delete_count",
  "markdown",
  "markdown_tree",
  "token",
  "unsettled",
  "version",
];
const PAGE_MEMBERS = ["items", "total", "limit", "offset", "next"];
const REFUSED_FOR_THE_DATA: Readonly<Partial<Record<number, "each" | readonly string[]>>> = {
  400: ["ARTIFACT_AGENT_OWNED", "ARTIFACT_LINKED", "INVALID_ISSUE_REF", "NOT_DOCUMENT"],
  403: "each",
  404: "each",
  409: "each",
  410: ["ARTIFACT_DELETED"],
  422: "each",
};
const V1_PAGE: Readonly<Partial<Record<string, number>>> = {
  "/agents/{session_id}/artifacts": 100,
  "/artifacts/{id}/events": 200,
  "/broadcasts": 50,
  "/comments/{id}/history": 200,
  "/events/log": 1000,
  "/issues/{key}/events": 200,
  "/messages/{id}/history": 200,
};
const RENDERING_INCLUDES = ["text", "blocks", "body", "steps", "thread"];
const RENDERED_PAGE = 20;
const INCLUDED_AT: Readonly<Partial<Record<string, readonly string[]>>> = {
  fault_issues: ["priority_work_parked.issues", "work_under_no_priority.issues"],
  task_identities: ["blocks"],
  text: ["markdown"],
};
const LOSSLESS_V1_FORMS: ReadonlySet<string> = new Set([
  "referenced_by_count=none",
  "versions=latest",
  "view=full",
]);

class Ended extends Error {
  constructor(readonly answer: ApiAnswer | undefined) {
    super("the read has its answer");
  }
}

function refused(code: string, error: string): Ended {
  return new Ended(problem(400, { code, error }));
}

export function renamed(
  query: URLSearchParams,
  names: Readonly<Record<string, string>> = {}
): URLSearchParams {
  return new URLSearchParams(
    [...query].map(([name, value]): [string, string] => [
      names[name] ?? name,
      name === "through_token" ? (THROUGH_TOKEN[value] ?? value) : value,
    ])
  );
}

export function included(url: URL, { query }: DeclaredRoute): ReadonlySet<string> {
  return new Set(queryValues(url, "include", query.get("include")));
}

export function includedAt(include: string): readonly (readonly string[])[] {
  return (INCLUDED_AT[include] ?? [include]).map((path) => path.split("."));
}

export function v1At(
  template: string,
  params: Readonly<Partial<Record<string, string>>>,
  query?: URLSearchParams
): string {
  const path = template.replace(/\{([^}]+)\}/g, (_, name) =>
    encodeURIComponent(params[name] ?? "")
  );
  return `/api/v1${path}${query === undefined || query.size === 0 ? "" : `?${query}`}`;
}

export function canonicalRoute(route: string): string {
  const { pathname, searchParams } = new URL(route, "http://localhost");
  const members = [...searchParams].map((entry) => entry.join("="));
  return JSON.stringify([
    pathSegments(pathname),
    ...members.filter((member) => isV2(pathname) || !LOSSLESS_V1_FORMS.has(member)).sort(),
  ]);
}

function wholeNumber(given: readonly string[], least: number, most: number): number {
  const [raw = ""] = given;
  const value = /^\+?\d+$/.test(raw) ? Number(raw) : Number.NaN;
  return given.length === 1 && value >= least && value <= most ? value : Number.NaN;
}

class Read {
  readonly query: URLSearchParams;
  readonly include: ReadonlySet<string>;
  readonly parts: ReadonlySet<string>;
  readonly limit: number;
  readonly offset: number;

  constructor(
    readonly url: URL,
    readonly params: Readonly<Partial<Record<string, string>>>,
    readonly declared: DeclaredRoute,
    readonly v1: V1Reads
  ) {
    const asked = url.searchParams;
    this.include = included(url, declared);
    const exclude = declared.query.get("exclude");
    const excluded = queryValues(url, "exclude", exclude);
    this.parts = new Set([
      ...this.include,
      ...(exclude?.schema.items?.enum ?? []).filter((part) => !excluded.includes(part)),
    ]);
    this.query = new URLSearchParams(asked);
    for (const name of ["include", "limit", "offset"]) this.query.delete(name);
    const bounds = declared.query.get("limit")?.schema;
    const rendering = RENDERING_INCLUDES.filter((name) => bounds && this.include.has(name));
    const least = bounds?.minimum ?? 1;
    const most = bounds?.maximum ?? Number.MAX_SAFE_INTEGER;
    const page = rendering.length === 0 ? most : RENDERED_PAGE;
    this.limit = asked.has("limit")
      ? wholeNumber(asked.getAll("limit"), least, most)
      : Math.min(bounds?.default ?? most, page);
    this.offset = asked.has("offset")
      ? wholeNumber(asked.getAll("offset"), 0, Number.MAX_SAFE_INTEGER)
      : 0;
    if (Number.isNaN(this.limit))
      throw refused("INVALID_LIMIT", `limit must be one integer from ${least} to ${most}`);
    if (this.limit > page)
      throw refused(
        "INVALID_LIMIT",
        `limit must be one integer from 1 to ${page} with ${rendering.map((name) => `include=${name}`).join(" and ")}, which render${rendering.length === 1 ? "s" : ""} each listed row`
      );
    if (Number.isNaN(this.offset))
      throw refused("INVALID_OFFSET", "offset must be one integer of 0 or more");
  }

  at(template: string, query?: URLSearchParams): string {
    return v1At(template, this.params, query);
  }

  answer(route: string): unknown {
    const answer = ignoredKeys(route).length > 0 ? undefined : this.v1.read(route);
    if (answer === undefined) return undefined;
    if (answer.status >= 300) throw new Ended(dataRefusal(this.url, answer));
    return parsedAnswer(answer);
  }

  object(route: string): Json {
    const body = this.answer(route);
    if (!isJson(body)) throw new Ended(undefined);
    return body;
  }

  held(route: string): Json | undefined {
    const answer = this.v1.known(route);
    const body = answer?.status === 200 ? parsedAnswer(answer) : undefined;
    return isJson(body) ? body : undefined;
  }

  issue(key: unknown): Json | undefined {
    return typeof key === "string" ? this.held(v1At("/issues/{key}", { key })) : undefined;
  }

  page(listed: readonly unknown[], members: Json = {}): Json {
    const { limit, offset } = this;
    const { itemMembers, members: declared } = this.declared;
    const items = listed
      .slice(offset, offset + limit)
      .map((row) => (itemMembers === undefined || !isJson(row) ? row : picked(row, itemMembers)));
    const page: Json = { total: listed.length, ...members, items, limit, offset };
    const ends = typeof page.total === "number" && offset + items.length >= page.total;
    return ends && declared?.includes("next") === true ? { ...page, next: null } : page;
  }

  list(template: string, query: URLSearchParams, under = "items") {
    const whole = this.at(template, query);
    const asked = canonicalRoute(whole);
    const windows = this.v1.routes.filter((route) => {
      const { pathname, searchParams } = new URL(route, "http://localhost");
      searchParams.delete("limit");
      searchParams.delete("offset");
      return canonicalRoute(`${pathname}?${searchParams}`) === asked;
    });
    for (const route of new Set([whole, ...windows])) {
      const body = this.answer(route);
      const held = isJson(body) ? body[under] : body;
      const listed = held === null ? [] : held;
      if (!Array.isArray(listed)) continue;
      const given = new URL(route, "http://localhost").searchParams;
      const from = Number(given.get("offset") ?? 0);
      const end = from + listed.length;
      const most = Number(given.get("limit") ?? V1_PAGE[template] ?? Infinity);
      const counted = isJson(body) && typeof body.total === "number" ? body.total : undefined;
      const total = counted ?? (listed.length < most ? end : undefined);
      if (from > this.offset || (this.offset + this.limit > end && end < (total ?? Infinity)))
        continue;
      return {
        listed: [...Array.from({ length: from }), ...listed],
        extra: isJson(body) ? without(body, [under, ...PAGE_MEMBERS]) : {},
        total,
      };
    }
    throw new Ended(undefined);
  }
}

function dataRefusal(url: URL, answer: ApiAnswer): ApiAnswer | undefined {
  const refusal = refusalAtV2(url.pathname, answer);
  const codes = REFUSED_FOR_THE_DATA[refusal.status];
  const body = parsedAnswer(refusal);
  const code = isJson(body) ? body.code : undefined;
  return codes === "each" || codes?.some((known) => known === code) ? refusal : undefined;
}

function documentBases(id: string, artifact: Json | undefined): string[] {
  const own = v1At("/artifacts/{id}", { id });
  const slug = text(artifact?.slug);
  if (artifact === undefined || slug === undefined) return [own];
  for (const [member, template] of [
    ["issue_key", "/issues/{owner}/artifacts/{slug}"],
    ["session_id", "/agents/{owner}/artifacts/{slug}"],
    ["project", "/projects/{owner}/artifacts/{slug}"],
  ] as const) {
    const owner = artifact[member];
    if (typeof owner === "string") return [own, v1At(template, { owner, slug })];
  }
  return [own];
}

function textless({ kind, deleted_at: deleted }: Json): boolean {
  return (typeof kind === "string" && kind !== "doc") || typeof deleted === "string";
}

function contentOf(read: Read, bases: readonly string[], artifact: Json): Json {
  const texts = read.include.has("text");
  const blocked = read.include.has("blocks");
  if ((!texts && !blocked) || textless(artifact)) return {};
  const first = (...suffixes: string[]) => {
    for (const suffix of suffixes) {
      for (const base of bases) {
        const body = read.answer(`${base}${suffix}`);
        if (body !== undefined) return body;
      }
    }
    return undefined;
  };
  const live = blocked
    ? first("/text?blocks=true", ...(texts ? ["/text"] : []))
    : first("/text", "/text?blocks=true");
  const blocks = blocked ? ((isJson(live) ? live.blocks : undefined) ?? first("/blocks")) : [];
  if ((texts && !isJson(live)) || !Array.isArray(blocks)) throw new Ended(undefined);
  const { version, ...held } = texts && isJson(live) ? picked(live, TEXT_MEMBERS) : {};
  return {
    ...held,
    ...(typeof version === "number" ? { version } : {}),
    ...(blocked ? { blocks } : {}),
  };
}

function artifactRow(read: Read, artifact: Json, named: readonly string[] = []): Json {
  const bases = [...new Set([...named, ...documentBases(String(artifact.id), artifact)])];
  return artifactV2(artifact, contentOf(read, bases, artifact));
}

function artifactRead(read: Read): Json {
  const id = read.params.id ?? "";
  const own = read.answer(read.at("/artifacts/{id}"));
  const artifact = own ?? (read.include.size === 0 ? undefined : read.v1.artifact(id));
  if (!isJson(artifact)) throw new Ended(undefined);
  const number = read.query.get("version");
  return number === null ? artifactRow(read, artifact) : artifactAtVersion(read, artifact, number);
}

function artifactAtVersion(read: Read, artifact: Json, number: string): Json {
  if (textless(artifact)) {
    const versions = wholeVersions(artifact);
    const selected = versions?.find((version) => String(version.number) === number);
    if (selected === undefined)
      throw new Ended(versions === undefined ? undefined : versionMissing(number));
    return artifactV2(artifact, { selected_version: selected });
  }
  const { markdown, blocks, ...selected } = versionAt(read, number);
  return artifactV2(artifact, {
    version: selected.number,
    unsettled: false,
    selected_version: selected,
    ...(read.include.has("text") ? { markdown } : {}),
    ...(read.include.has("blocks") ? { blocks } : {}),
  });
}

export function documentsAtV1(template: string, asked: URLSearchParams) {
  const query = new URLSearchParams(asked);
  const slug = query.get("slug");
  const unlinked = query.get("issue") === "none";
  query.delete("slug");
  if (unlinked) query.delete("issue");
  const named =
    slug !== null &&
    [...query.keys()].every((key) => key === "include_deleted") &&
    (unlinked || !template.startsWith("/projects/"));
  if (unlinked) query.set("unlinked", "true");
  return { slug, query, suffix: named ? `/${encodeURIComponent(slug)}` : undefined };
}

function artifactList(read: Read, template: string): Json {
  const { slug, query, suffix } = documentsAtV1(template, read.query);
  if (suffix !== undefined) {
    const named = `${read.at(template)}${suffix}`;
    const answer = read.v1.read(named);
    if (answer?.status === 404) return read.page([]);
    const artifact = answer?.status === 200 ? parsedAnswer(answer) : undefined;
    if (isJson(artifact)) return read.page([artifactRow(read, artifact, [named])]);
  }
  const { listed, total } = read.list(template, query);
  const kept = rows(listed).filter(
    (artifact) => slug === null || artifact.slug === slug || artifact.name === slug
  );
  return read.page(
    kept.map((artifact) => artifactRow(read, artifact)),
    { total: slug === null || total === undefined ? total : kept.length }
  );
}

const OWNER_LISTS = [
  ["project", "/projects/{key}/artifacts", "key"],
  ["issue", "/issues/{key}/artifacts", "key"],
  ["agent", "/agents/{session_id}/artifacts", "session_id"],
] as const;

export function listOfOwner(asked: URLSearchParams) {
  for (const [owner, template, param] of OWNER_LISTS) {
    const id = asked.get(owner);
    if (id === null) continue;
    const query = new URLSearchParams(asked);
    query.delete(owner);
    return { template, params: { [param]: id }, query };
  }
  return undefined;
}

function artifactListOfOwner(read: Read): Json {
  const owned = listOfOwner(read.url.searchParams);
  if (owned === undefined || read.query.has("page_token")) throw new Ended(undefined);
  const { template, params, query } = owned;
  const url = new URL(v1At(template, params, query).replace("/api/v1/", "/api/v2/"), read.url);
  const issue = template.startsWith("/issues/")
    ? read.v1.known(v1At("/issues/{key}", params))
    : undefined;
  if (issue?.status === 404) throw new Ended(dataRefusal(url, issue));
  const page = artifactList(new Read(url, params, read.declared, read.v1), template);
  return picked(page, read.declared.members ?? []);
}

function versionMissing(number: string): ApiAnswer {
  return problem(404, {
    code: "VERSION_NOT_FOUND",
    error: `the document has no version ${number}`,
  });
}

function versionAt(read: Read, number: string): Json {
  const query = new URLSearchParams(read.query);
  query.delete("version");
  if (read.include.has("blocks")) query.set("blocks", "true");
  const { id = "" } = read.params;
  const artifact = read.v1.artifact(id);
  const missing = versionMissing(number);
  for (const base of documentBases(id, artifact)) {
    const named = `${base}/versions/${encodeURIComponent(number)}`;
    const answer = read.v1.read(`${named}${query.size === 0 ? "" : `?${query}`}`);
    if (answer === undefined) continue;
    if (answer.status === 404 || answer.status === 400)
      throw new Ended(artifact === undefined ? undefined : missing);
    if (answer.status >= 300) throw new Ended(dataRefusal(read.url, answer));
    const body = parsedAnswer(answer);
    if (isJson(body) && (artifact?.kind ?? "doc") === "doc") return body;
    throw new Ended(artifact?.kind === "doc" ? undefined : answer);
  }
  const listed = wholeVersions(artifact);
  const lacking = listed?.every((version) => String(version.number) !== number) === true;
  throw new Ended(lacking ? missing : undefined);
}

function wholeVersions(artifact: Json | undefined): Json[] | undefined {
  if (!Array.isArray(artifact?.versions)) return undefined;
  const versions = rows(artifact.versions);
  return Number(artifact.version_count ?? versions.length) > versions.length ? undefined : versions;
}

function versionList(read: Read): Json {
  const artifact =
    read.answer(read.at("/artifacts/{id}")) ?? read.v1.artifact(read.params.id ?? "");
  const versions = wholeVersions(isJson(artifact) ? artifact : undefined)?.sort(
    (a, b) => Number(a.number) - Number(b.number)
  );
  if (versions === undefined) throw new Ended(undefined);
  return read.page(read.query.get("sort") === "-number" ? versions.reverse() : versions);
}

function eligibility(read: Read, { blocked_by: blockers }: Json): Json {
  const unmet = (Array.isArray(blockers) ? blockers : []).filter((key) => {
    const blocker = read.issue(key);
    if (blocker === undefined) throw new Ended(undefined);
    return blocker.status !== "done";
  });
  return { eligible: unmet.length === 0, unmet_blockers: unmet.sort() };
}

function issueRead(read: Read): Json {
  const { parts, declared } = read;
  const { artifacts, open_asks: asks, ...issue } = read.object(read.at("/issues/{key}"));
  const optional = ["include", "exclude"].flatMap(
    (name) => declared.query.get(name)?.schema.items?.enum ?? []
  );
  const members = (declared.members ?? []).filter(
    (member) =>
      (!optional.includes(member) || parts.has(member)) &&
      (member !== "plan_needed_by" || parts.has("blocks"))
  );
  return picked(
    {
      comment_count: 0,
      conversation_nodes: STAND_INS.conversationNodesOfIssue,
      ...issue,
      ...eligibility(read, issue),
      artifacts:
        artifacts === undefined ? undefined : rows(artifacts).map((each) => artifactV2(each)),
      open_asks: Array.isArray(asks)
        ? rows(asks).map((ask) => askRow(read, { issue_key: issue.key, ...ask }))
        : undefined,
      reach: picked(issue, REACH_MEMBERS),
    },
    members
  );
}

function lastReply(read: Read, ask: Json): unknown {
  if (ask.last_reply !== undefined) return ask.last_reply;
  const replies = read.held(v1At("/asks/{id}", { id: String(ask.id) }))?.replies;
  if (!Array.isArray(replies)) return undefined;
  const [last] = rows(replies).slice(-1);
  return last === undefined ? null : picked(last, ["author", "created_at"]);
}

function commentV2(comment: Json): Json {
  return { direct_session_id: null, broadcast_id: null, ...comment };
}

function repliesV2(thread: Json): Json {
  return Array.isArray(thread.replies)
    ? { ...thread, replies: rows(thread.replies).map(commentV2) }
    : thread;
}

function commentList(read: Read, template: string): Json {
  const page = movedRead(read, template);
  return { ...page, items: rows(page.items).map(commentV2) };
}

function askRow(read: Read, ask: Json): Json {
  const document =
    typeof ask.issue_key !== "string" && typeof ask.artifact_id === "string"
      ? read.held(v1At("/artifacts/{id}", { id: ask.artifact_id }))
      : undefined;
  const opened = read.v1.opened(ask.id) ? STAND_INS.openedEventIdOfRunAsk : undefined;
  return {
    ...askV2(ask, read.issue(ask.issue_key), document),
    opened_event_id: ask.opened_event_id ?? opened,
    last_reply: lastReply(read, ask),
    ...(isJson(ask.thread) ? { thread: repliesV2(ask.thread) } : {}),
  };
}

function askRead(read: Read): Json {
  const { ask, ...thread } = read.object(read.at("/asks/{id}"));
  if (!isJson(ask)) throw new Ended(undefined);
  return {
    ...without(askRow(read, ask), ["write_recipients"]),
    ...(read.include.has("thread") ? { thread: repliesV2(picked(thread, THREAD_MEMBERS)) } : {}),
  };
}

export function asksQueryAtV1(
  template: string,
  asked: URLSearchParams,
  include: ReadonlySet<string>
): URLSearchParams {
  const query = new URLSearchParams(asked);
  if (include.has("thread") && template === "/issues/{key}/asks") query.set("thread", "1");
  if (query.get("state") === "resolved") query.delete("state");
  return query;
}

function askList(read: Read, template: string): Json {
  const { listed, total } = read.list(template, asksQueryAtV1(template, read.query, read.include));
  const converted = (asks: readonly unknown[]) =>
    asks.map((ask) => (isJson(ask) ? askRow(read, ask) : ask));
  if (read.query.get("state") !== "resolved") return read.page(converted(listed), { total });
  const whole = rows(listed);
  if (whole.length !== total) throw new Ended(undefined);
  return read.page(converted(whole.filter((ask) => ask.state === "resolved")));
}

function openAsks(read: Read): Json {
  const query = new URLSearchParams(read.query);
  if ((query.get("state") ?? "open") !== "open") throw new Ended(undefined);
  query.delete("state");
  const { listed, extra, total } = read.list("/asks/open", query, "asks");
  return read.page(
    rows(listed).map((listedAsk) => {
      const { ask } = read.object(v1At("/asks/{id}", { id: String(listedAsk.id) }));
      if (!isJson(ask)) throw new Ended(undefined);
      return askRow(read, { ...ask, last_reply: listedAsk.last_reply });
    }),
    { ...picked(extra, ["as_of", "count", "waiting_on_agent", "waiting_on_human"]), total }
  );
}

function sessionAnswers(read: Read, template: string): Json {
  const { listed, extra, total } = read.list(template, renamed(read.query, { from: "since" }));
  return read.page(listed, { session_id: extra.session_id, from: extra.since, to: null, total });
}

function threadV2(item: unknown, member: "comment" | "message"): Json {
  const post = isJson(item) ? item[member] : undefined;
  if (!isJson(item) || !isJson(post)) throw new Ended(undefined);
  const thread = { ...without(post, ["write_recipients"]), replies: item.replies };
  return member === "comment" ? commentV2(repliesV2(thread)) : thread;
}

function postRead(read: Read, member: "comment" | "message"): Json {
  const own = read.at(`/${member}s/{id}`);
  const ofIssue = read.v1.routes.find(
    (route) =>
      route.startsWith("/api/v1/issues/") &&
      route.split("/").length === 7 &&
      route.endsWith(own.slice("/api/v1".length))
  );
  const item = read.answer(own) ?? (ofIssue === undefined ? undefined : read.answer(ofIssue));
  const post = threadV2(item, member);
  const decided = isJson(post.suggestion) && typeof post.suggestion.accepted === "boolean";
  if (decided && post.deleted_at === null) throw new Ended(undefined);
  return {
    ...post,
    ...(read.include.has("blocks") ? { blocks: read.object(`${own}/blocks`) } : {}),
  };
}

export function latestHandoffAtV1(
  params: Readonly<Partial<Record<string, string>>>,
  asked: URLSearchParams
): string | undefined {
  const phase = asked.get("phase") || undefined;
  const newest =
    asked.get("sort") === "-version" &&
    wholeInteger(asked.get("limit") ?? "") === 1 &&
    wholeInteger(asked.get("offset") ?? "0") === 0;
  return phase !== undefined && newest
    ? v1At("/issues/{key}/handoffs/{phase}/latest", { ...params, phase })
    : undefined;
}

function handoffList(read: Read): Json {
  const listed = read.answer(read.at("/issues/{key}/handoffs"));
  const phase = read.query.get("phase") || null;
  if (phase !== null && !HANDOFF_PHASE_PATTERN.test(phase))
    throw refused(
      "HANDOFF_INPUT",
      `${JSON.stringify(phase)} is not a handoff phase: ${HANDOFF_PHASE_RULE_WORDS}`
    );
  const sort = read.query.get("sort") ?? "-created_at";
  const body = read.include.has("body");
  const latestRoute = latestHandoffAtV1(read.params, read.url.searchParams);
  if (listed !== null && !Array.isArray(listed)) {
    if (latestRoute === undefined) throw new Ended(undefined);
    if (noHandoff(read.v1.known(latestRoute))) return read.page([]);
    const latest = read.object(latestRoute);
    return read.page([body ? latest : without(latest, ["body"])], { total: latest.version });
  }
  const oldestFirst = rows(listed)
    .filter((handoff) => phase === null || handoff.phase === phase)
    .reverse()
    .sort((a, b) =>
      sort.endsWith("version")
        ? Number(a.version) - Number(b.version)
        : Date.parse(String(a.created_at)) - Date.parse(String(b.created_at))
    );
  const page = read.page(sort.startsWith("-") ? oldestFirst.reverse() : oldestFirst);
  if (!body) return page;
  const latest = latestRoute === undefined ? undefined : read.held(latestRoute);
  return {
    ...page,
    items: rows(page.items).map((handoff) => {
      const whole =
        latest !== undefined && latest.id === handoff.id
          ? latest
          : read.object(v1At("/handoffs/{id}", { id: String(handoff.id) }));
      return { ...handoff, ...picked(whole, ["body", "field_trees"]) };
    }),
  };
}

function noHandoff(answer: ApiAnswer | undefined): boolean {
  const body = answer?.status === 404 ? parsedAnswer(answer) : undefined;
  return isJson(body) && body.code === "HANDOFF_NOT_FOUND";
}

const WHOLE_LOG_KEYS = ["after", "before", "ids", "session", "sort"];
const LARGEST_SEQ = 2 ** 31 - 1;

function position(read: Read, name: "after" | "before"): number | undefined {
  const given = read.query.get(name);
  if (given === null) return undefined;
  const value = wholeInteger(given);
  if (value >= 0 && value <= LARGEST_SEQ) return value;
  const range = value > LARGEST_SEQ ? `from 0 to ${LARGEST_SEQ}` : "of 0 or more";
  const shown = value > LARGEST_SEQ ? value : goQuote(given);
  throw refused(
    "POSITION_INVALID",
    `${name} reads this log's seq, an integer ${range}; ${shown} is none`
  );
}

function eventList(read: Read, template: string): Json {
  const after = position(read, "after");
  const before = position(read, "before");
  const ids = queryValues(read.url, "ids", read.declared.query.get("ids")).map(Number);
  const order = after === undefined && before !== undefined ? "-seq" : "seq";
  const newestFirst = (read.query.get("sort") ?? order) === "-seq";
  const windowed = [...read.query.keys()].every((key) => WHOLE_LOG_KEYS.includes(key));
  const whole = windowed ? read.answer(read.at(template)) : undefined;
  if (!Array.isArray(whole) || whole.length >= Number(V1_PAGE[template])) {
    const query = new URLSearchParams(read.query);
    query.delete("sort");
    if (newestFirst !== (before !== undefined)) throw new Ended(undefined);
    const { listed, total } = read.list(template, query);
    return read.page(listed, { total });
  }
  const last = Math.max(0, ...rows(whole).map(({ seq }) => Number(seq)));
  if (after !== undefined && after > last)
    throw refused(
      "POSITION_INVALID",
      `after is ${after}, above this log's last seq, ${last}: no seq above it has been written`
    );
  const kept = rows(whole)
    .filter(
      ({ id, seq }) =>
        Number(seq) > (after ?? -1) &&
        Number(seq) < (before ?? Infinity) &&
        (ids.length === 0 || ids.includes(Number(id)))
    )
    .sort((a, b) => Number(a.seq) - Number(b.seq));
  return read.page(newestFirst ? kept.reverse() : kept);
}

function me(read: Read): Json {
  const who = read.object("/api/v1/whoami");
  const nullable = ["session", "service", "project", "project_scope", "cut", "member_kind"];
  return {
    kind: who.kind,
    person: who.login ?? who.owner ?? null,
    ...Object.fromEntries(nullable.map((member) => [member, who[member] ?? null])),
    scopes: who.scopes,
    sign_in_required: who.sign_in_required ?? false,
    admin: STAND_INS.adminOfRun,
  };
}

const FILE_LIMITS = {
  file_bytes: STAND_INS.fileBytes,
  file_too_large: STAND_INS.fileTooLarge,
};

function limitSet(read: Read, template: string): Json {
  return { ...movedRead(read, template), ...FILE_LIMITS };
}

function schemaRead(read: Read): Json {
  const blocks = read.object("/api/v1/schema/blocks");
  const limits = read.held("/api/v1/limits") ?? STAND_INS.limits;
  const body = {
    ...without(blocks, ["store_types"]),
    lens_kinds: rows(blocks.lens_kinds),
    limits: { ...limits, ...FILE_LIMITS },
  };
  return read.declared.whole(body) ? body : { ...body, lens_kinds: [] };
}

function issueRow(read: Read, issue: Json): Json {
  return {
    last_event_id: STAND_INS.lastEventIdOfIssueRow,
    ...issue,
    ...eligibility(read, issue),
  };
}

function issueList(read: Read): Json {
  const reference = read.query.get("ref");
  if (reference === null) {
    const page = movedRead(read, "/issues");
    return { ...page, items: rows(page.items).map((issue) => issueRow(read, issue)) };
  }
  const answer = read.v1.read(v1At("/issues/resolve", {}, new URLSearchParams({ ref: reference })));
  if (answer?.status === 404) return read.page([]);
  if (answer !== undefined && answer.status >= 300) throw new Ended(dataRefusal(read.url, answer));
  const found = answer === undefined ? undefined : parsedAnswer(answer);
  const issue = isJson(found) ? read.issue(found.key) : undefined;
  if (issue === undefined || read.query.size > 1) throw new Ended(undefined);
  const asks = Array.isArray(issue.open_asks) ? issue.open_asks.length : undefined;
  return read.page([{ ...issueRow(read, issue), open_asks: asks }]);
}

function projectList(read: Read): Json {
  const { listed, total } = read.list("/projects", read.query);
  const assignees = read.include.has("default_assignee")
    ? rows(read.answer("/api/v1/settings/project-default-assignees"))
    : [];
  return read.page(
    rows(listed).map(({ default_repo: repository, ...project }) => {
      const assigned = assignees.find((each) => each.project === project.key);
      return {
        ...project,
        ...(repository === undefined ? {} : { default_repository: repository }),
        ...(assigned === undefined ? {} : { default_assignee: assigned.assignee }),
      };
    }),
    { total }
  );
}

function artifactReferences(read: Read): Json {
  const references = read.object(read.at("/artifacts/{id}/references"));
  const { outgoing, referenced_by: incoming } = references;
  const out = read.query.get("direction") === "out";
  const listed = out ? outgoing : incoming;
  if (listed === undefined) throw new Ended(undefined);
  return read.page(
    rows(listed).map((row) => ({
      ...without(row, row.issue_key === null ? ["issue_key"] : []),
      ...(out && isJson(row.artifact) ? { artifact: artifactV2(row.artifact) } : {}),
    }))
  );
}

function eventLog(read: Read, template: string): Json {
  return { ...movedRead(read, template), total: null };
}

function threads(read: Read, template: string): Json {
  const { listed, total } = read.list(template, read.query);
  return read.page(
    listed.map((item) =>
      item === undefined
        ? item
        : { ...threadV2(item, "message"), unread: isJson(item) && item.unread === true }
    ),
    { total }
  );
}

function decisionList(read: Read, template: string): Json {
  const { open_questions: questions, entries, ...page } = movedRead(read, template);
  return {
    ...page,
    ...(read.include.has("entries") ? { entries } : {}),
    ...(read.include.has("open_questions")
      ? {
          open_questions: Array.isArray(questions)
            ? rows(questions).map((ask) => askRow(read, ask))
            : undefined,
        }
      : {}),
  };
}

function searchResults(read: Read, template: string): Json {
  const page = movedRead(read, template);
  const { project, updated_since: from, ...filters } = isJson(page.filters) ? page.filters : {};
  return {
    ...page,
    filters: {
      ...filters,
      project: typeof project === "string" ? [project] : [],
      ...(from === undefined ? {} : { from }),
    },
  };
}

function personHistory(read: Read, template: string): Json {
  const page = movedRead(read, template);
  const to = parseInstant(read.query.get("to") ?? "");
  const late = (row: Json) => {
    const at = parseInstant(String(row.at ?? row.created_at));
    return to !== undefined && at !== undefined && at >= to;
  };
  if (rows(page.items).some(late)) throw new Ended(undefined);
  return page;
}

function noLabelsOfNoIssue(row: Json): Json {
  const ofOwner = isJson(row.owner) ? row.owner.issue : undefined;
  const ofNoIssue = [row.issue, ofOwner, row.root].every((held) => held === undefined);
  return ofNoIssue ? { labels: [], ...row } : row;
}

function answerOrReply(row: Json): Json {
  const ofAnswer = { agreement: STAND_INS.agreementOfAnswer, through_token: null };
  return {
    waiting_on_person: null,
    ...(row.kind === "answer" ? ofAnswer : {}),
    ...noLabelsOfNoIssue(row),
  };
}

function checkList(read: Read, template: string): Json {
  const page = movedRead(read, template);
  const comparedNothing = ({ issue_key: key, compared_nothing: reason }: Json) => {
    if (reason !== "no_pull_request_or_branch") return reason;
    const repository = read.issue(key)?.resolved_repo;
    if (repository === undefined) throw new Ended(undefined);
    return repository === null ? "no_repository" : "no_pull_request";
  };
  return {
    ...page,
    items: rows(page.items).map((check) => ({
      ...check,
      compared_nothing: comparedNothing(check),
      results: Array.isArray(check.results)
        ? rows(check.results).map((result) => without(result, ["currency"]))
        : check.results,
    })),
  };
}

function priorityList(read: Read, template: string): Json {
  const page = movedRead(read, template);
  if (read.include.has("fault_issues")) return page;
  const members = ["priority_work_parked", "work_under_no_priority"];
  return {
    ...page,
    ...Object.fromEntries(
      members.map((member) => {
        const work = page[member];
        return [member, isJson(work) ? without(work, ["issues"]) : work];
      })
    ),
  };
}

function relatedCheckStats(read: Read, template: string): Json {
  const stats = movedRead(read, template);
  return { ...stats, project: typeof stats.project === "string" ? [stats.project] : null };
}

function movedRead(read: Read, template: string): Json {
  const { v1 = template, under, query, row = (held) => held }: Move = MOVED_READS[template] ?? {};
  const asked = renamed(read.query, query);
  if (!read.declared.query.has("limit")) {
    const body = read.object(read.at(v1, asked));
    return read.declared.members === undefined ? body : picked(body, read.declared.members);
  }
  const { listed, extra, total } = read.list(v1, asked, under);
  const shown = listed.map((held) => (isJson(held) ? row(held) : held));
  return read.page(shown, { ...picked(extra, read.declared.members ?? []), total });
}

const CONVERTED: Readonly<Partial<Record<string, (read: Read, template: string) => Json>>> = {
  "/agents/{session_id}/answers": sessionAnswers,
  "/agents/{session_id}/artifacts": artifactList,
  "/agents/{session_id}/messages": threads,
  "/artifacts": artifactListOfOwner,
  "/artifacts/{id}": artifactRead,
  "/artifacts/{id}/asks": askList,
  "/artifacts/{id}/comments": commentList,
  "/artifacts/{id}/events": eventList,
  "/artifacts/{id}/references": artifactReferences,
  "/artifacts/{id}/versions": versionList,
  "/artifacts/{id}/versions/{number}": (read) => versionAt(read, read.params.number ?? ""),
  "/asks": openAsks,
  "/asks/{id}": askRead,
  "/block-schema": (read, template) =>
    without(movedRead(read, template), ["lens_kinds", "store_types"]),
  "/comments/{id}": (read) => postRead(read, "comment"),
  "/events": eventLog,
  "/issues": issueList,
  "/issues/{key}": issueRead,
  "/issues/{key}/artifacts": artifactList,
  "/issues/{key}/asks": askList,
  "/issues/{key}/checks": checkList,
  "/issues/{key}/comments": commentList,
  "/issues/{key}/decisions": decisionList,
  "/issues/{key}/events": eventList,
  "/issues/{key}/handoffs": handoffList,
  "/issues/{key}/messages": threads,
  "/limit-set": limitSet,
  "/me": me,
  "/me/answers": personHistory,
  "/me/reviews": personHistory,
  "/messages/{id}": (read) => postRead(read, "message"),
  "/priorities": priorityList,
  "/projects": projectList,
  "/projects/{key}/artifacts": artifactList,
  "/related-check-stats": relatedCheckStats,
  "/schema": schemaRead,
  "/search-results": searchResults,
};

function holdsParts({ parts, declared }: Read, body: Json): boolean {
  return [...parts].every((part) =>
    includedAt(part).every(([first = "", ...rest]) => {
      const holders = declared.members?.includes(first) === true ? [body] : rows(body.items);
      return holders.every((holder) => {
        const held = rest.reduce((at, name) => (isJson(at) ? at[name] : undefined), holder[first]);
        return held !== undefined || (["text", "blocks"].includes(part) && textless(holder));
      });
    })
  );
}

export function v2Read(url: URL, v1: V1Reads): ApiAnswer | undefined {
  const undeclared = undeclaredRequest("GET", url);
  if (undeclared !== undefined) return undeclared;
  const found = declaredAt("GET", url.pathname);
  if (found === undefined) return undefined;
  const template = found.route[1].slice("/api/v2".length);
  const convert = CONVERTED[template] ?? (NO_V1_FORM.has(template) ? undefined : movedRead);
  const identities = included(url, found.route[2]).has("task_identities");
  if (convert === undefined || identities || url.searchParams.has("as_of")) return undefined;
  const issue = template.startsWith("/issues/{key}/")
    ? v1.known(v1At("/issues/{key}", found.params))
    : undefined;
  if (issue?.status === 404) return dataRefusal(url, issue);
  try {
    const read = new Read(url, found.params, found.route[2], v1);
    const body = convert(read, template);
    if (!read.declared.whole(body) || !holdsParts(read, body)) return undefined;
    return { status: 200, contentType: "application/json", body: JSON.stringify(body) };
  } catch (error) {
    if (error instanceof Ended) return error.answer;
    throw error;
  }
}
