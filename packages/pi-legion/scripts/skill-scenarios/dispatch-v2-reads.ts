import { pathSegments } from "./dispatch-routes";
import {
  type ApiAnswer,
  artifactV2,
  askV2,
  type DeclaredRoute,
  declaredAt,
  isV2,
  parsedAnswer,
  picked,
  problem,
  refusalAtV2,
  rows,
  undeclaredRequest,
  without,
} from "./dispatch-v2";
import { parseInstant } from "./production-dispatch";
import { isJson, type Json, text } from "./replay-values";

export interface V1Reads {
  readonly read: (route: string) => ApiAnswer | undefined;
  readonly known: (route: string) => ApiAnswer | undefined;
  readonly artifact: (id: string) => Json | undefined;
  readonly routes: readonly string[];
}

export interface Move {
  readonly v1?: string;
  readonly under?: string;
  readonly query?: Readonly<Record<string, string>>;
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
  "/me/answers": { under: "rows", query: PERSON_HISTORY },
  "/me/reviews": { under: "rows", query: PERSON_HISTORY },
  "/me/signins": { v1: "/signins", under: "signins" },
  "/me/threads": { v1: "/me/replies", under: "rows" },
  "/messages/{id}/corrections": { v1: "/messages/{id}/history", under: "entries" },
  "/priorities": { under: "priorities" },
  "/priorities/{id}/acts": { v1: "/priorities/{id}/history" },
  "/projects/{key}/plans": { under: "issues", query: { from: "since", to: "until" } },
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
  "/asks",
  "/dashboard-builds",
  "/issues/{key}/collaborators",
  "/issues/{key}/references",
  "/issues/{key}/steps",
  "/me/inbox",
  "/me/marks",
  "/me/marks/{kind}/{id}",
  "/nodes",
  "/projects/{key}/near-copy-checks",
]);

export const THREAD_MEMBERS = [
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
export const ISSUE_INCLUDES = [
  "blocker_evidence",
  "blocks",
  "children",
  "comment_count",
  "design_gates",
  "open_asks",
  "plan_needs",
  "progress",
  "referenced_by_count",
];
export const REACH_MEMBERS = [
  "holder_state",
  "last_seen",
  "route_holder",
  "route_status",
  "route_status_reason",
  "takeable_at",
];
export const TEXT_MEMBERS = ["asks", "markdown", "markdown_tree", "token", "unsettled", "version"];
const PAGE_MEMBERS = ["items", "total", "limit", "offset"];
const V1_PAGE: Readonly<Partial<Record<string, number>>> = { events: 200, log: 1000 };
const THREAD_PAGE = 20;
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

export function included(query: URLSearchParams): ReadonlySet<string> {
  return new Set(query.getAll("include").flatMap((names) => names.split(",")));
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
  readonly limit: number;
  readonly offset: number;

  constructor(
    readonly url: URL,
    readonly params: Readonly<Partial<Record<string, string>>>,
    readonly declared: DeclaredRoute,
    readonly v1: V1Reads
  ) {
    const asked = url.searchParams;
    this.include = included(asked);
    this.query = new URLSearchParams(asked);
    for (const name of ["include", "limit", "offset"]) this.query.delete(name);
    const bounds = this.include.has("thread")
      ? { default: THREAD_PAGE, maximum: THREAD_PAGE }
      : declared.limit;
    const most = bounds?.maximum ?? Number.MAX_SAFE_INTEGER;
    this.limit = asked.has("limit")
      ? wholeNumber(asked.getAll("limit"), 1, most)
      : (bounds?.default ?? most);
    this.offset = asked.has("offset")
      ? wholeNumber(asked.getAll("offset"), 0, Number.MAX_SAFE_INTEGER)
      : 0;
    if (Number.isNaN(this.limit))
      throw new Ended(
        problem(400, {
          code: "INVALID_LIMIT",
          error: `limit must be one integer from 1 to ${most}`,
        })
      );
    if (Number.isNaN(this.offset))
      throw new Ended(
        problem(400, {
          code: "INVALID_OFFSET",
          error: "offset must be one integer of 0 or more",
        })
      );
  }

  at(template: string, query?: URLSearchParams): string {
    return v1At(template, this.params, query);
  }

  answer(route: string): unknown {
    const answer = this.v1.read(route);
    if (answer === undefined) return undefined;
    if (answer.status >= 300) throw new Ended(refusalAtV2(this.url.pathname, answer));
    return parsedAnswer(answer);
  }

  object(route: string): Json {
    const body = this.answer(route);
    if (!isJson(body)) throw new Ended(undefined);
    return body;
  }

  issue(key: unknown): Json | undefined {
    if (typeof key !== "string") return undefined;
    const answer = this.v1.known(v1At("/issues/{key}", { key }));
    const body = answer?.status === 200 ? parsedAnswer(answer) : undefined;
    return isJson(body) ? body : undefined;
  }

  page(listed: readonly unknown[], extra: Json = {}, total: unknown = listed.length): Json {
    const { itemMembers } = this.declared;
    const items = listed
      .slice(this.offset, this.offset + this.limit)
      .map((row) => (itemMembers === undefined || !isJson(row) ? row : picked(row, itemMembers)));
    return { ...extra, items, total, limit: this.limit, offset: this.offset };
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
      const listed = Array.isArray(body) ? body : isJson(body) ? (body[under] ?? []) : undefined;
      if (!Array.isArray(listed)) continue;
      const given = new URL(route, "http://localhost").searchParams;
      const from = Number(given.get("offset") ?? 0);
      const end = from + listed.length;
      const most = Number(
        given.get("limit") ?? V1_PAGE[template.split("/").at(-1) ?? ""] ?? Infinity
      );
      const counted = isJson(body) && typeof body.total === "number" ? body.total : undefined;
      const total = counted ?? (listed.length < most ? end : undefined);
      const asAsked = from === this.offset && Number(given.get("limit")) === this.limit;
      if (from > this.offset || (this.offset + this.limit > end && total !== end && !asAsked))
        continue;
      return {
        listed: [...Array.from({ length: from }), ...listed],
        extra: isJson(body) ? without(body, [under, ...PAGE_MEMBERS]) : {},
        total: total ?? end,
      };
    }
    throw new Ended(undefined);
  }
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

function contentOf(read: Read, bases: readonly string[], kind: unknown): Json {
  const texts = read.include.has("text");
  const blocked = read.include.has("blocks");
  if ((!texts && !blocked) || (kind !== undefined && kind !== "doc")) return {};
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
  const { version, ...held } = picked(
    isJson(live) ? live : {},
    texts ? TEXT_MEMBERS : ["unsettled"]
  );
  return {
    ...held,
    ...(typeof version === "number" ? { version } : {}),
    ...(blocked ? { blocks } : {}),
  };
}

function artifactRow(read: Read, artifact: Json, named: readonly string[] = []): Json {
  const bases = [...new Set([...named, ...documentBases(String(artifact.id), artifact)])];
  return artifactV2(artifact, contentOf(read, bases, artifact.kind));
}

function artifactRead(read: Read): Json {
  const id = read.params.id ?? "";
  const own = read.answer(read.at("/artifacts/{id}"));
  const artifact = own ?? (read.include.size === 0 ? undefined : read.v1.artifact(id));
  if (isJson(artifact)) return artifactRow(read, artifact);
  if (read.include.size === 0) throw new Ended(undefined);
  return { id, ...contentOf(read, documentBases(id, undefined), undefined) };
}

function artifactList(read: Read, template: string): Json {
  const query = new URLSearchParams(read.query);
  const slug = query.get("slug");
  const unlinked = query.get("issue") === "none";
  query.delete("slug");
  if (unlinked) {
    query.delete("issue");
    if (slug === null) query.set("unlinked", "true");
  }
  if (slug !== null && query.size === 0 && (unlinked || !template.startsWith("/projects/"))) {
    const named = `${read.at(template)}/${encodeURIComponent(slug)}`;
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
    {},
    slug === null ? total : kept.length
  );
}

function versionRead(read: Read): never {
  const query = new URLSearchParams(read.query);
  if (read.include.has("blocks")) query.set("blocks", "true");
  const id = read.params.id ?? "";
  for (const base of documentBases(id, read.v1.artifact(id))) {
    const number = encodeURIComponent(read.params.number ?? "");
    const answer = read.v1.read(`${base}/versions/${number}${query.size === 0 ? "" : `?${query}`}`);
    if (answer !== undefined)
      throw new Ended(answer.status < 300 ? answer : refusalAtV2(read.url.pathname, answer));
  }
  throw new Ended(undefined);
}

function versionList(read: Read): Json {
  const artifact = read.object(read.at("/artifacts/{id}"));
  const versions = rows(artifact.versions).sort((a, b) => Number(a.number) - Number(b.number));
  if (Number(artifact.version_count ?? versions.length) > versions.length)
    throw new Ended(undefined);
  return read.page(read.query.get("sort") === "-number" ? versions.reverse() : versions);
}

function issueMembers(query: URLSearchParams): string[] {
  return [...included(query), ...(query.get("exclude") === "artifacts" ? [] : ["artifacts"])];
}

export function leftOutAtV2(routes: readonly string[], key: string, issue: Json): string[] {
  const reads = routes
    .map((route) => new URL(route, "http://localhost"))
    .filter(({ pathname }) => pathname === `/api/v2/issues/${encodeURIComponent(key)}`);
  const held = reads.flatMap(({ searchParams }) => issueMembers(searchParams));
  return [...ISSUE_INCLUDES, "artifacts", "legion", "reach"].filter(
    (member) =>
      reads.length > 0 &&
      !held.includes(member) &&
      !((member === "reach" ? "route_holder" : member) in issue)
  );
}

function issueRead(read: Read): Json {
  const { include } = read;
  const issue = read.object(read.at("/issues/{key}"));
  const legion = include.has("legion") ? read.answer(read.at("/issues/{key}/legion")) : undefined;
  const asked = issueMembers(read.url.searchParams);
  if (
    leftOutAtV2(read.v1.routes, read.params.key ?? "", issue).some(
      (member) => asked.includes(member) && (member !== "legion" || legion === undefined)
    )
  )
    throw new Ended(undefined);
  const listed = ["artifacts", "blocks", "children", "design_gates", "open_asks"];
  const members = (read.declared.members ?? []).filter(
    (member) =>
      !listed.includes(member) &&
      (member !== "plan_needed_by" || include.has("blocks")) &&
      (!ISSUE_INCLUDES.includes(member) || (include.has(member) && issue[member] !== null))
  );
  return {
    ...picked(issue, members),
    ...(read.query.get("exclude") === "artifacts" || issue.artifacts === undefined
      ? {}
      : { artifacts: rows(issue.artifacts).map((artifact) => artifactV2(artifact)) }),
    ...(include.has("blocks") ? { blocks: issue.blocks ?? [] } : {}),
    ...(include.has("children") && "children" in issue ? { children: issue.children ?? [] } : {}),
    ...(include.has("design_gates") && "design_gates" in issue
      ? { design_gates: issue.design_gates ?? [] }
      : {}),
    ...(include.has("open_asks") && "open_asks" in issue
      ? {
          open_asks: rows(issue.open_asks).map((ask) =>
            askV2({ issue_key: issue.key, ...ask }, issue)
          ),
        }
      : {}),
    ...(include.has("reach") ? { reach: picked(issue, REACH_MEMBERS) } : {}),
    ...(legion === undefined ? {} : { legion }),
  };
}

function askRow(read: Read, ask: Json): Json {
  const document =
    typeof ask.issue_key !== "string" && typeof ask.artifact_id === "string"
      ? read.v1.artifact(ask.artifact_id)
      : undefined;
  return askV2(ask, read.issue(ask.issue_key), document);
}

function askRead(read: Read): Json {
  const { ask, ...thread } = read.object(read.at("/asks/{id}"));
  if (!isJson(ask)) throw new Ended(undefined);
  const last = rows(thread.replies).at(-1);
  const lastReply = last === undefined ? null : picked(last, ["author", "created_at"]);
  return {
    ...without(askRow(read, { last_reply: lastReply, ...ask }), ["write_recipients"]),
    ...(read.include.has("thread") ? { thread: picked(thread, THREAD_MEMBERS) } : {}),
  };
}

function askList(read: Read, template: string): Json {
  const query = new URLSearchParams(read.query);
  if (read.include.has("thread")) query.set("thread", "1");
  const { listed, total } = read.list(template, query);
  return read.page(
    listed.map((ask) => (isJson(ask) ? askRow(read, ask) : ask)),
    {},
    total
  );
}

function openAsks(read: Read): Json {
  const query = renamed(read.query, { from: "since" });
  if ((query.get("state") ?? "open") !== "open") throw new Ended(undefined);
  query.delete("state");
  const { listed, extra } = read.list("/asks/open", query, "asks");
  return read.page(
    rows(listed).map((listedAsk) => {
      const { ask } = read.object(v1At("/asks/{id}", { id: String(listedAsk.id) }));
      return askRow(read, isJson(ask) ? { ...ask, ...listedAsk } : listedAsk);
    }),
    picked(extra, ["as_of", "count", "waiting_on_agent", "waiting_on_human"])
  );
}

function sessionAnswers(read: Read): Json {
  const query = renamed(read.query, { from: "since" });
  const answer = read.object(read.at("/agents/{session_id}/answers", query));
  return read.page(
    rows(answer.items),
    { session_id: answer.session_id, from: answer.since, to: null },
    answer.total
  );
}

function threadV2(item: unknown, member: "comment" | "message"): Json {
  const post = isJson(item) ? item[member] : undefined;
  if (!isJson(item) || !isJson(post)) throw new Ended(undefined);
  return { ...without(post, ["write_recipients"]), replies: item.replies ?? [] };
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
  return {
    ...threadV2(item, member),
    ...(read.include.has("blocks") ? { blocks: read.object(`${own}/blocks`) } : {}),
  };
}

function handoffList(read: Read): Json {
  const phase = read.query.get("phase");
  const sort = read.query.get("sort") ?? "-created_at";
  const body = read.include.has("body");
  const listed = read.answer(read.at("/issues/{key}/handoffs"));
  if (!Array.isArray(listed)) {
    if (phase === null || sort !== "-version" || read.limit !== 1 || read.offset !== 0)
      throw new Ended(undefined);
    const latest = read.object(
      v1At("/issues/{key}/handoffs/{phase}/latest", { ...read.params, phase })
    );
    return read.page([body ? latest : without(latest, ["body"])], {}, latest.version);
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
  return {
    ...page,
    items: rows(page.items).map((handoff) => ({
      ...handoff,
      ...picked(read.object(v1At("/handoffs/{id}", { id: String(handoff.id) })), [
        "body",
        "field_trees",
      ]),
    })),
  };
}

function eventList(read: Read, template: string): Json {
  const after = read.query.get("after");
  const before = read.query.get("before");
  const ids = read.query.getAll("ids").flatMap((each) => each.split(","));
  const newestFirst =
    (read.query.get("sort") ?? (after === null && before !== null ? "-seq" : "seq")) === "-seq";
  const whole =
    read.v1.known(read.at(template)) === undefined ? [] : read.answer(read.at(template));
  if (!Array.isArray(whole) || whole.length === 0 || whole.length >= Number(V1_PAGE.events)) {
    const query = new URLSearchParams(read.query);
    query.delete("sort");
    if (newestFirst !== (before !== null)) throw new Ended(undefined);
    const { listed, total } = read.list(template, query);
    return read.page(listed, {}, total);
  }
  const kept = rows(whole)
    .filter(
      ({ id, seq }) =>
        (after === null || Number(seq) > Number(after)) &&
        (before === null || Number(seq) < Number(before)) &&
        (ids.length === 0 || ids.includes(String(id)))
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
    admin: false,
  };
}

function issueList(read: Read): Json {
  const reference = read.query.get("ref");
  if (reference === null) {
    const page = movedRead(read, "/issues");
    return {
      ...page,
      items: rows(page.items).map((issue) => ({ last_event_id: null, ...issue })),
    };
  }
  const answer = read.v1.read(v1At("/issues/resolve", {}, new URLSearchParams({ ref: reference })));
  if (answer?.status === 404) return read.page([]);
  const found = answer === undefined ? undefined : parsedAnswer(answer);
  const issue = isJson(found) ? read.issue(found.key) : undefined;
  if (issue === undefined || read.query.size > 1) throw new Ended(undefined);
  return read.page([{ last_event_id: null, ...issue }]);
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
    {},
    total
  );
}

function artifactReferences(read: Read): Json {
  const references = read.object(read.at("/artifacts/{id}/references"));
  return read.page(
    read.query.get("direction") === "out"
      ? rows(references.outgoing).map((row) => ({
          ...row,
          ...(isJson(row.artifact) ? { artifact: artifactV2(row.artifact) } : {}),
        }))
      : rows(references.referenced_by)
  );
}

function threads(read: Read, template: string): Json {
  const { listed, total } = read.list(template, read.query);
  return read.page(
    listed.map((item) =>
      item === undefined
        ? item
        : { ...threadV2(item, "message"), unread: isJson(item) && item.unread === true }
    ),
    {},
    total
  );
}

function decisionList(read: Read, template: string): Json {
  const { open_questions: questions, ...page } = movedRead(read, template);
  return read.include.has("open_questions")
    ? { ...page, open_questions: rows(questions).map((ask) => askRow(read, ask)) }
    : page;
}

function searchResults(read: Read, template: string): Json {
  const page = movedRead(read, template);
  const { project, updated_since: from, ...filters } = isJson(page.filters) ? page.filters : {};
  return {
    ...page,
    filters: {
      ...filters,
      project: typeof project === "string" ? [project] : null,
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

function relatedCheckStats(read: Read, template: string): Json {
  const stats = movedRead(read, template);
  return { ...stats, project: typeof stats.project === "string" ? [stats.project] : null };
}

function movedRead(read: Read, template: string): Json {
  const { v1 = template, under, query }: Move = MOVED_READS[template] ?? {};
  const asked = renamed(read.query, query);
  if (read.declared.limit === undefined) {
    const body = read.object(read.at(v1, asked));
    return read.declared.members === undefined ? body : picked(body, read.declared.members);
  }
  const { listed, extra, total } = read.list(v1, asked, under);
  return read.page(listed, picked(extra, read.declared.members ?? []), total);
}

const CONVERTED: Readonly<Partial<Record<string, (read: Read, template: string) => Json>>> = {
  "/agents/{session_id}/answers": sessionAnswers,
  "/agents/{session_id}/artifacts": artifactList,
  "/agents/{session_id}/messages": threads,
  "/artifacts/{id}": artifactRead,
  "/artifacts/{id}/asks": askList,
  "/artifacts/{id}/events": eventList,
  "/artifacts/{id}/references": artifactReferences,
  "/artifacts/{id}/versions": versionList,
  "/artifacts/{id}/versions/{number}": versionRead,
  "/asks": openAsks,
  "/asks/{id}": askRead,
  "/comments/{id}": (read) => postRead(read, "comment"),
  "/issues": issueList,
  "/issues/{key}": issueRead,
  "/issues/{key}/artifacts": artifactList,
  "/issues/{key}/asks": askList,
  "/issues/{key}/decisions": decisionList,
  "/issues/{key}/events": eventList,
  "/issues/{key}/handoffs": handoffList,
  "/issues/{key}/messages": threads,
  "/me": me,
  "/me/answers": personHistory,
  "/me/reviews": personHistory,
  "/messages/{id}": (read) => postRead(read, "message"),
  "/projects": projectList,
  "/projects/{key}/artifacts": artifactList,
  "/related-check-stats": relatedCheckStats,
  "/search-results": searchResults,
};

export function v2Read(url: URL, v1: V1Reads): ApiAnswer | undefined {
  const undeclared = undeclaredRequest("GET", url);
  if (undeclared !== undefined) return undeclared;
  const found = declaredAt("GET", url.pathname);
  if (found === undefined) return undefined;
  const template = found.route[1].slice("/api/v2".length);
  const convert = CONVERTED[template] ?? (NO_V1_FORM.has(template) ? undefined : movedRead);
  if (convert === undefined) return undefined;
  try {
    const body = convert(new Read(url, found.params, found.route[2], v1), template);
    return { status: 200, contentType: "application/json", body: JSON.stringify(body) };
  } catch (error) {
    if (error instanceof Ended) return error.answer;
    throw error;
  }
}
