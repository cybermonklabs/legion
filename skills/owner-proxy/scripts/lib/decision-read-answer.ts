import { askIdFromPath, issueAskFromPath, matchingAsk } from "./dispatch-ask.ts";
import { asObject, field, isStrings, stringField } from "./json.ts";
import { UnreadableJudgeFact } from "./judge-read-failures.ts";
import { timestampMicros } from "./timestamp.ts";

export const identityPath = "/api/v2/me";
const origin = "http://localhost";
const issueKey = /^[A-Z][A-Z\d]*-\d+$/;
const projectKey = /^[A-Z][A-Z\d]*$/;
const uuid = /^[a-f\d]{8}(?:-[a-f\d]{4}){3}-[a-f\d]{12}$/;
const scopeKeys = ["ask", "issue", "artifact"] as const;

export function issueAskList(url: URL): string | undefined {
  if (url.pathname !== "/api/v2/asks") return issueAskFromPath(url.pathname);
  const issues = url.searchParams.getAll("issue");
  return issues.length === 1 && issueKey.test(issues[0]) ? issues[0] : undefined;
}

export function ownerAnswerHistory(url: URL): boolean {
  return url.pathname === "/api/v2/answers" && !scopeKeys.some((key) => url.searchParams.has(key));
}

function validScope(query: URLSearchParams, key: string, pattern: RegExp): boolean {
  const values = query.getAll(key);
  return values.length === 1 && pattern.test(values[0]);
}

function validVersion(version: string): boolean {
  return /^[1-9]\d*$/.test(version) && Number(version) <= 2_147_483_647;
}

function allowedDecisionRead(url: URL): boolean {
  const { pathname, searchParams: query } = url;
  if (askIdFromPath(pathname) || issueAskList(url)) return true;
  const [, , , resource, id, subresource, version, extra] = pathname.split("/");
  if (subresource !== undefined) {
    return (
      resource === "artifacts" &&
      uuid.test(id) &&
      subresource === "versions" &&
      version !== undefined &&
      validVersion(version) &&
      extra === undefined &&
      !query.has("version") &&
      !query.has("download")
    );
  }
  if (id !== undefined) {
    if (resource === "issues") return issueKey.test(id);
    if (resource === "comments") return uuid.test(id);
    return (
      resource === "artifacts" &&
      uuid.test(id) &&
      (!query.has("version") ||
        (query.getAll("version").length === 1 && validVersion(query.get("version") ?? "")))
    );
  }
  switch (resource) {
    case "me":
      return query.size === 0;
    case "issues":
    case "search":
      return true;
    case "comments":
      return (
        (validScope(query, "issue", issueKey) && !query.has("artifact")) ||
        (validScope(query, "artifact", uuid) && !query.has("issue"))
      );
    case "artifacts":
      return (
        ((validScope(query, "issue", issueKey) && !query.has("project")) ||
          (validScope(query, "project", projectKey) && validScope(query, "issue", /^none$/))) &&
        (!query.has("slug") || validScope(query, "slug", /^[a-zA-Z\d._-]+$/))
      );
    case "answers": {
      const scopes = scopeKeys.filter((key) => query.has(key));
      return (
        !query.has("person") &&
        !query.has("until") &&
        !query.has("offset") &&
        (scopes.length === 0 ||
          (scopes.length === 1 &&
            validScope(query, scopes[0], scopes[0] === "issue" ? issueKey : uuid)))
      );
    }
    default:
      return false;
  }
}

export function decisionReadPath(path: string, cut: string): string {
  const url = new URL(path, origin);
  url.searchParams.delete("as_of");
  if (
    !path.startsWith("/api/v2/") ||
    url.origin !== origin ||
    url.hash ||
    url.pathname !== path.split("?", 1)[0] ||
    !allowedDecisionRead(url)
  ) {
    throw new Error(
      "Use a Dispatch issue, ask, artifact, comment, search or decision history read"
    );
  }
  if (url.pathname !== identityPath) url.searchParams.set("as_of", cut);
  return `${url.pathname}${url.search}`;
}

export function decisionReadHistoryKey(path: string): string {
  const url = new URL(path, origin);
  url.searchParams.delete("as_of");
  return `${url.pathname}${url.search}`;
}

function matchingNext(url: URL, next: string): boolean {
  if (!next.startsWith(`${url.pathname}?`)) return false;
  const continuation = new URL(next, origin);
  const token = continuation.searchParams.get("page_token");
  const expectedCut = url.searchParams.get("as_of");
  const at = continuation.searchParams.get("as_of");
  if (
    continuation.hash ||
    continuation.searchParams.getAll("page_token").length !== 1 ||
    !token ||
    token === url.searchParams.get("page_token") ||
    continuation.searchParams.getAll("as_of").length > 1 ||
    (expectedCut !== null && (at === null || timestampMicros(at) !== timestampMicros(expectedCut)))
  )
    return false;
  const filters = (source: URL) => {
    const query = new URLSearchParams(source.searchParams);
    query.delete("page_token");
    query.delete("as_of");
    query.sort();
    return query.toString();
  };
  return filters(url) === filters(continuation);
}

function validComment(value: unknown, issue?: string, artifact?: string): boolean {
  const row = asObject(value);
  if (!row || !uuid.test(stringField(row, "id")) || typeof row.body !== "string") return false;
  if (row.ask_id !== null && !uuid.test(stringField(row, "ask_id"))) return false;
  if (row.reply_to !== null && !uuid.test(stringField(row, "reply_to"))) return false;
  if (
    issue &&
    row.issue_key !== issue &&
    !(row.issue_key === null && uuid.test(stringField(row, "artifact_id")))
  )
    return false;
  if (artifact && row.artifact_id !== artifact) return false;
  if (row.replies === undefined) return true;
  return (
    Array.isArray(row.replies) && row.replies.every((reply) => validComment(reply, issue, artifact))
  );
}

function validArtifact(value: unknown): boolean {
  const project = stringField(value, "project");
  const issue = field(value, "issue_key");
  return (
    uuid.test(stringField(value, "id")) &&
    projectKey.test(project) &&
    Boolean(
      stringField(value, "slug") && stringField(value, "name").trim() && stringField(value, "kind")
    ) &&
    (issue === null ||
      (typeof issue === "string" && issueKey.test(issue) && issue.startsWith(`${project}-`)))
  );
}

function validAnswer(value: unknown, query: URLSearchParams, cut: string): boolean {
  const row = asObject(value);
  const actor = asObject(row?.actor);
  const when = timestampMicros(stringField(row, "created_at"));
  const at = timestampMicros(cut);
  if (
    !row ||
    !stringField(row, "id").trim() ||
    !["answer", "decline", "review"].includes(stringField(row, "type")) ||
    !stringField(row, "outcome").trim() ||
    !actor ||
    !stringField(actor, "kind") ||
    !stringField(actor, "id") ||
    typeof row.by_person !== "boolean" ||
    when === undefined ||
    at === undefined ||
    when > at ||
    !(row.selected === null || isStrings(row.selected)) ||
    !(row.text === null || typeof row.text === "string") ||
    (row.ask_id !== null && !uuid.test(stringField(row, "ask_id"))) ||
    (query.has("ask") && row.ask_id !== query.get("ask")) ||
    !Array.isArray(row.artifacts)
  )
    return false;
  const artifacts = row.artifacts;
  return (
    !query.has("artifact") || artifacts.some((item) => field(item, "id") === query.get("artifact"))
  );
}

export function decisionReadAnswer(path: string, value: unknown): unknown {
  const url = new URL(path, origin);
  const { pathname, searchParams: query } = url;
  const requestedAsk = askIdFromPath(pathname);
  if (requestedAsk) return matchingAsk(value, requestedAsk, path);
  const [, , , resource, id, subresource, number] = pathname.split("/");
  const wrong = (fact: string): never => {
    throw new UnreadableJudgeFact(`Dispatch returned no matching ${fact} at ${path}`);
  };
  const rows = () => {
    const page = asObject(value);
    if (
      !page ||
      !Array.isArray(page.items) ||
      typeof page.total !== "number" ||
      !Number.isSafeInteger(page.total) ||
      page.total < page.items.length ||
      (page.next !== null &&
        (typeof page.next !== "string" || !page.items.length || !matchingNext(url, page.next)))
    )
      return wrong("page");
    return page.items;
  };

  if (pathname === identityPath) {
    const kind = field(value, "kind");
    const person = field(value, "person");
    if (
      (kind !== "user" && kind !== "agent") ||
      (!(typeof person === "string" && person.trim()) && !(kind === "agent" && person === null))
    )
      wrong("caller identity");
  } else if (resource === "search") {
    const kinds = query.getAll("kind").flatMap((kind) => kind.split(","));
    const project = query.get("project");
    if (
      rows().some((row) => {
        const kind = stringField(row, "kind");
        const owner = field(row, "owner");
        const hitProject =
          field(owner, "kind") === "issue"
            ? stringField(owner, "key").split("-", 1)[0]
            : field(owner, "project");
        return (
          !stringField(row, "id").trim() ||
          !["issue", "document", "comment", "ask", "message"].includes(kind) ||
          (kinds.length > 0 && !kinds.includes(kind)) ||
          (project !== null && hitProject !== project)
        );
      })
    )
      wrong("search hit");
  } else if (resource === "answers") {
    if (rows().some((row) => !validAnswer(row, query, query.get("as_of") ?? ""))) wrong("answer");
  } else if (resource === "comments") {
    if (id) {
      if (
        !validComment(value) ||
        field(value, "id") !== id ||
        !Array.isArray(field(value, "replies"))
      )
        wrong("comment");
    } else {
      const issue = query.get("issue") ?? undefined;
      const artifact = query.get("artifact") ?? undefined;
      if (rows().some((row) => !validComment(row, issue, artifact))) wrong("comment");
    }
  } else if (resource === "issues") {
    if (id) {
      if (field(value, "key") !== id || !stringField(value, "title").trim()) wrong("issue");
    } else if (
      rows().some(
        (row) => !issueKey.test(stringField(row, "key")) || !stringField(row, "title").trim()
      )
    ) {
      wrong("issue");
    }
  } else if (resource === "artifacts") {
    if (subresource === "versions") {
      if (field(value, "number") !== Number(number) || typeof field(value, "markdown") !== "string")
        wrong("document version");
    } else if (id) {
      if (field(value, "id") !== id || !validArtifact(value)) wrong("artifact");
      const version = query.get("version");
      if (version !== null && field(field(value, "selected_version"), "number") !== Number(version))
        wrong("document version");
      if (
        hasArtifactText(query) &&
        field(value, "kind") === "doc" &&
        typeof field(value, "markdown") !== "string"
      )
        wrong("document text");
    } else {
      const issue = query.get("issue");
      const project = query.get("project");
      const slug = query.get("slug");
      if (
        rows().some(
          (row) =>
            !validArtifact(row) ||
            field(row, "issue_key") !== (issue === "none" ? null : issue) ||
            (project !== null && field(row, "project") !== project) ||
            (slug !== null && field(row, "slug") !== slug)
        )
      )
        wrong("scoped artifact");
    }
  }
  return value;
}

export function hasArtifactText(query: URLSearchParams): boolean {
  return query.getAll("include").some((value) => value.split(",").includes("text"));
}

export function requiredDecisionRead(path: string, required: ReadonlySet<string>): boolean {
  const url = new URL(path, origin);
  const { pathname, searchParams: query } = url;
  if (pathname === identityPath || ownerAnswerHistory(url)) return true;
  const [, , , resource, id] = pathname.split("/");
  const scoped = resource === "comments" || resource === "artifacts";
  const issue = issueAskList(url) ?? (scoped ? query.get("issue") : null);
  const artifact = scoped ? query.get("artifact") : null;
  return (
    required.has(pathname) ||
    Boolean(id && required.has(`/api/v2/${resource}/${id}`)) ||
    Boolean(issue && required.has(`/api/v2/issues/${issue}`)) ||
    Boolean(artifact && required.has(`/api/v2/artifacts/${artifact}`))
  );
}
