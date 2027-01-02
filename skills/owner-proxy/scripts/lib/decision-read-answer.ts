import { askIdFromPath, issueAskFromPath, matchingAsk } from "./dispatch-ask.ts";
import { field, stringField } from "./json.ts";
import { UnreadableJudgeFact } from "./judge-read-failures.ts";

const identityPath = "/api/v1/whoami";
const issueKey = /^[A-Z][A-Z\d]*-\d+$/;
const itemId = /^[a-f\d-]{36}$/;
const askId = /^[a-f\d]{8}(?:-[a-f\d]{4}){3}-[a-f\d]{12}$/;
const resource =
  /^\/(?:me\/(?:answers|reviews)|search(?:\/results)?|issues(?:\/[A-Z][A-Z\d]*-\d+(?:\/(?:comments|artifacts(?:\/[a-zA-Z\d._-]+)?))?)?|comments\/[a-f\d-]{36}|artifacts\/[a-f\d-]{36}(?:\/comments|\/versions\/\d+)?)$/;

export function issueAskList(url: URL): string | undefined {
  if (url.pathname !== "/api/v2/asks") return issueAskFromPath(url.pathname);
  const issues = url.searchParams.getAll("issue");
  return issues.length === 1 && issueKey.test(issues[0]) ? issues[0] : undefined;
}

export function decisionReadPath(path: string, cut: string): string {
  const url = new URL(path, "http://localhost");
  const requestedAsk = askIdFromPath(path.split(/[?#]/, 1)[0] ?? "");
  if (
    !path.startsWith("/api/") ||
    url.origin !== "http://localhost" ||
    (!requestedAsk &&
      !issueAskList(url) &&
      !(url.pathname.startsWith("/api/v1/") && resource.test(url.pathname.slice("/api/v1".length))))
  )
    throw new Error(
      "Use a Dispatch issue, ask, artifact, comment, search or decision history read"
    );
  url.searchParams.delete("as_of");
  const history = url.pathname.startsWith("/api/v1/me/");
  url.searchParams.set(history ? "until" : "as_of", cut);
  return `${url.pathname}${url.search}`;
}

export function decisionReadHistoryKey(path: string): string {
  const url = new URL(path, "http://localhost");
  url.searchParams.delete("as_of");
  if (url.pathname.startsWith("/api/v1/me/")) url.searchParams.delete("until");
  return `${url.pathname}${url.search}`;
}

export function decisionReadAnswer(path: string, value: unknown): unknown {
  const url = new URL(path, "http://localhost");
  const { pathname, searchParams } = url;
  const requestedAsk = askIdFromPath(pathname);
  if (requestedAsk) return matchingAsk(value, requestedAsk, path);
  const [, , , resource, id, subresource, numberOrSlug] = pathname.split("/");
  const wrong = (fact: string): never => {
    throw new UnreadableJudgeFact(`Dispatch returned no matching ${fact} at ${path}`);
  };
  const list = (key?: string) => {
    const rows = key ? field(value, key) : value;
    if (!Array.isArray(rows)) wrong("list");
    return rows as unknown[];
  };
  const checkArtifact = (answer: unknown) => {
    if (!itemId.test(stringField(answer, "id"))) wrong("artifact");
  };

  if (pathname === identityPath) {
    const kind = field(value, "kind");
    const user = kind === "user" && stringField(value, "login").trim();
    const owner = field(value, "owner");
    if (!user && !(kind === "agent" && (owner === null || stringField(value, "owner").trim())))
      wrong("caller identity");
  } else if (resource === "search") {
    list("results");
  } else if (resource === "me") {
    list("rows");
  } else if (resource === "asks" && id) {
    wrong("ask");
  } else if (resource === "comments" && id) {
    const comment = field(value, "comment");
    const ask = field(comment, "ask_id");
    if (
      field(comment, "id") !== id ||
      (ask !== null && (typeof ask !== "string" || !askId.test(ask)))
    ) {
      wrong("comment");
    }
  } else if (resource === "issues") {
    if (!id) {
      list(searchParams.has("limit") || searchParams.has("offset") ? "issues" : undefined);
    } else if (!subresource) {
      if (field(value, "key") !== id || !stringField(value, "title").trim()) wrong("issue");
    } else if (subresource === "artifacts" && numberOrSlug) {
      checkArtifact(value);
      if (
        field(value, "issue_key") !== id ||
        (field(value, "slug") !== numberOrSlug && field(value, "name") !== numberOrSlug)
      )
        wrong("issue artifact");
    } else {
      const threaded = subresource === "comments" && searchParams.get("order") === "activity";
      const rows = list(threaded ? "threads" : undefined);
      if (subresource === "artifacts") {
        for (const row of rows) {
          checkArtifact(row);
          if (field(row, "issue_key") !== id) wrong("issue artifact");
        }
      }
    }
  } else if (resource === "artifacts") {
    if (!subresource) {
      if (field(value, "id") !== id) wrong("artifact");
    } else if (subresource === "comments") {
      list();
    } else if (subresource === "versions") {
      if (
        field(value, "number") !== Number(numberOrSlug) ||
        typeof field(value, "markdown") !== "string"
      )
        wrong("document version");
    }
  }
  return value;
}

export function requiredDecisionRead(path: string, required: ReadonlySet<string>): boolean {
  const url = new URL(path, "http://localhost");
  const { pathname } = url;
  if (pathname === identityPath || pathname.startsWith("/api/v1/me/")) return true;
  if (askIdFromPath(pathname)) return required.has(pathname);
  const askIssue = issueAskList(url);
  if (askIssue) return required.has(`/api/v1/issues/${askIssue}`);
  if (!pathname.startsWith("/api/v1/")) return false;
  const [, , , resource, id] = pathname.split("/");
  return Boolean(
    id &&
      ((resource === "issues" && issueKey.test(id)) ||
        ((resource === "artifacts" || resource === "comments") && itemId.test(id))) &&
      required.has(`/api/v1/${resource}/${id}`)
  );
}
