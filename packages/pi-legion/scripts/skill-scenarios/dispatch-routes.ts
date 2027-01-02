type Scope = "issue" | "document" | "text" | "none";
type Route = readonly [method: string, path: string, ...unknown[]];
type TextRoute = readonly [method: string, path: string, scope: Scope, fields: readonly string[]];

const PRIORITY_WRITE_ROUTES = [
  ["POST", "/api/v1/issues"],
  ["PATCH", "/api/v1/issues/{key}"],
  ["POST", "/api/v2/issues"],
  ["PATCH", "/api/v2/issues/{key}"],
] as const;

export const CREDENTIAL_ROUTES = [
  ["POST", "/api/v1/credential-grants/{id}/revoke"],
  ["POST", "/api/v1/credential-requests/machine-lookup"],
  ["POST", "/api/v1/credential-requests/{id}/approve"],
  ["POST", "/api/v1/credential-requests/{id}/deny"],
  ["POST", "/api/v1/credential-requests/{id}/dismiss"],
  ["POST", "/api/v1/me/agent-tokens"],
  ["DELETE", "/api/v1/me/agent-tokens/{id}"],
  ["PATCH", "/api/v1/me/agent-tokens/{id}"],
  ["DELETE", "/api/v2/credential-grants/{id}"],
  ["PUT", "/api/v2/credential-requests/{id}/state"],
  ["POST", "/api/v2/machine-login-lookups"],
  ["DELETE", "/api/v2/machine-logins/{id}"],
  ["POST", "/api/v2/me/agent-tokens"],
  ["DELETE", "/api/v2/me/agent-tokens/{id}"],
  ["PATCH", "/api/v2/me/agent-tokens/{id}"],
  ["DELETE", "/api/v2/me/signins/{id}"],
  ["DELETE", "/api/v2/tokens/{id}"],
  ["PUT", "/api/v1/projects/{key}/controller"],
  ["PUT", "/api/v2/projects/{key}/controller"],
] as const;

const BODY = ["body"];
const ASK = ["question", "options"];
const COMMENT = ["body", "suggestion.replace_with"];
const REPLY = ["body", "error"];
const CHECK_IN_REPORT = [
  "fields.overall",
  "fields.finished.[]",
  "fields.doing.[]",
  "fields.blocked.[].what",
  "fields.blocked.[].cause",
  "fields.from_you.[]",
  "fields.tasks.[].line",
];

export const TEXT_ROUTES = [
  ["POST", "/api/v1/agents/{session_id}/messages", "none", BODY],
  ["POST", "/api/v1/artifacts/{id}/asks", "document", ASK],
  ["POST", "/api/v1/artifacts/{id}/comments", "document", COMMENT],
  ["PATCH", "/api/v1/asks/{id}", "text", ASK],
  ["PATCH", "/api/v1/comments/{id}", "text", BODY],
  ["POST", "/api/v1/comments/{id}/direct-replies", "text", REPLY],
  ["POST", "/api/v1/comments/{id}/reply", "text", REPLY],
  ["POST", "/api/v1/issues/{key}/asks", "issue", ASK],
  ["POST", "/api/v1/issues/{key}/comments", "issue", COMMENT],
  ["POST", "/api/v1/issues/{key}/handoffs/{phase}", "none", BODY],
  ["POST", "/api/v1/issues/{key}/messages", "issue", BODY],
  ["PATCH", "/api/v1/messages/{id}", "text", BODY],
  ["POST", "/api/v1/messages/{id}/reply", "text", REPLY],
  ["POST", "/api/v2/agents/{session_id}/comments", "none", BODY],
  ["POST", "/api/v2/agents/{session_id}/messages", "none", BODY],
  ["POST", "/api/v2/artifacts/{id}/asks", "document", ASK],
  ["POST", "/api/v2/artifacts/{id}/comments", "document", COMMENT],
  ["PATCH", "/api/v2/asks/{id}", "text", ASK],
  ["POST", "/api/v2/broadcasts", "none", BODY],
  ["PATCH", "/api/v2/comments/{id}", "text", BODY],
  ["PUT", "/api/v2/comments/{id}/body", "text", BODY],
  ["POST", "/api/v2/comments/{id}/direct-replies", "text", REPLY],
  ["POST", "/api/v2/comments/{id}/replies", "text", REPLY],
  ["POST", "/api/v2/issues/{key}/asks", "issue", ASK],
  ["POST", "/api/v2/issues/{key}/check-in/reports", "issue", CHECK_IN_REPORT],
  ["POST", "/api/v2/issues/{key}/comments", "issue", COMMENT],
  ["POST", "/api/v2/issues/{key}/handoffs", "none", BODY],
  ["POST", "/api/v2/issues/{key}/messages", "issue", BODY],
  ["PATCH", "/api/v2/messages/{id}", "text", BODY],
  ["POST", "/api/v2/messages/{id}/replies", "text", REPLY],
] as const satisfies readonly TextRoute[];

const ISSUE_PATCH_TEXT = ["title", "components.reason", "labels", "labels_add", "fold_reason"];

const BOTH_API_TEXT_FIELDS = [
  ["PATCH", "/artifacts/{id}", ["name"]],
  ["POST", "/artifacts/{id}/approval-requests", ["summary"]],
  ["POST", "/artifacts/{id}/reviews", ["reason"]],
  ["POST", "/artifacts/{id}/versions", ["summary"]],
  ["POST", "/issues", ["spec", "title", "components.reason", "labels"]],
  [
    "PUT",
    "/issues/{key}/attestations/{generation}/{task}/{attester}/{place}",
    ["attester_block_id", "task_block_id"],
  ],
  [
    "POST",
    "/issues/{key}/constraints",
    ["measurement", "reference", "standard", "taken_where", "value"],
  ],
  ["POST", "/issues/{key}/nodes/{id}/findings", ["text"]],
  ["PUT", "/issues/{key}/plans/{id}", ["tasks.[].block_id", "cancellations.[].reason"]],
  ["POST", "/issues/{key}/result-carries", ["reason"]],
  ["POST", "/issues/{key}/results", ["negative_control", "observed", "run", "surface"]],
  ["POST", "/issues/{key}/risks", ["early_warning", "heading", "prevention"]],
  ["PUT", "/issues/{key}/steps/{id}", ["report"]],
  ["PUT", "/issues/{key}/steps/{id}/experiment", ["report"]],
  ["PUT", "/issues/{key}/steps/{id}/rating", ["rating_reason", "report"]],
  ["POST", "/me/agent-tokens", ["name"]],
  ["POST", "/me/push-subscriptions", ["device_label"]],
  ["PATCH", "/priorities/{id}", ["description", "title"]],
  ["POST", "/projects", ["name"]],
] as const;

const OTHER_TEXT_ROUTES: readonly TextRoute[] = [
  ...BOTH_API_TEXT_FIELDS.flatMap(([method, path, fields]) =>
    ["v1", "v2"].map((version): TextRoute => [method, `/api/${version}${path}`, "none", fields])
  ),
  ["PATCH", "/api/v1/issues/{key}", "none", ISSUE_PATCH_TEXT],
  [
    "PATCH",
    "/api/v2/issues/{key}",
    "none",
    [
      ...ISSUE_PATCH_TEXT,
      "check_in.prompt",
      "milestones.map_key.name",
      "milestones.map_key.status_note",
    ],
  ],
  ["POST", "/api/v1/artifacts/{id}/rebuild", "none", ["markdown"]],
  ["POST", "/api/v1/artifacts/{id}/versions/{number}/reviews", "none", ["reason"]],
  ["POST", "/api/v1/asks/{id}/answer", "none", ["text"]],
  ["POST", "/api/v1/asks/{id}/decline", "none", ["note"]],
  ["POST", "/api/v1/asks/{id}/instructed-rewrites", "none", ["instructions"]],
  ["POST", "/api/v1/asks/{id}/resolve", "none", ["reason"]],
  [
    "POST",
    "/api/v1/issues/{key}/artifacts/{slug}/premortem-convert",
    "none",
    ["prevented_by.[].reason"],
  ],
  ["POST", "/api/v1/issues/{key}/artifacts/{slug}/versions", "none", ["summary"]],
  ["POST", "/api/v1/projects/{key}/artifacts/{slug}/versions", "none", ["summary"]],
  ["POST", "/api/v1/projects/{key}/results", "none", ["observed"]],
  ["POST", "/api/v2/projects/{key}/spec-check-results", "none", ["observed"]],
  ["POST", "/api/v1/results/{id}/retract", "none", ["reason"]],
  ["POST", "/api/v2/artifacts/{id}/rebuilds", "none", ["markdown"]],
  ["POST", "/api/v2/asks/{id}/instructed-rewrites", "none", ["instructions"]],
  ["PUT", "/api/v2/asks/{id}/rewrite", "none", ["instructions"]],
  ["PUT", "/api/v2/asks/{id}/state", "none", ["reason", "text"]],
  ["POST", "/api/v2/issues/{key}/lenses", "none", ["findings.[]", "verdict"]],
  [
    "PUT",
    "/api/v2/issues/{key}/pull-request-attestations/{generation}/{task}/{attester}/{place}/{owner}/{repo}/{number}",
    "none",
    ["attester_block_id", "task_block_id"],
  ],
  ["PUT", "/api/v2/issues/{key}/state", "none", ["reason"]],
  ["POST", "/api/v2/priorities", "none", ["description", "title"]],
  ["POST", "/api/v2/going-requests", "none", ["words"]],
  ["POST", "/api/v2/going-runs", "none", ["words"]],
  ["PUT", "/api/v2/going-runs/{id}/plan-review", "none", []],
  ["PUT", "/api/v2/issues/{key}/claim-plan", "none", []],
  ["PUT", "/api/v2/issues/{key}/claim-steps/{task}/state", "none", []],
  ["POST", "/api/v2/issues/{key}/close", "none", ["comment", "reason"]],
  ["POST", "/api/v2/issues/{key}/notice-comments", "none", BODY],
  [
    "POST",
    "/api/v2/issues/{key}/node-operations",
    "none",
    [
      "ops.[].text",
      "ops.[].fields.base",
      "ops.[].fields.branches",
      "ops.[].fields.ci_check",
      "ops.[].fields.ci_repo",
      "ops.[].fields.job",
      "ops.[].fields.negative_control",
      "ops.[].fields.program",
      "ops.[].fields.run",
      "ops.[].fields.runner",
      "ops.[].fields.selector",
      "ops.[].fields.statement",
      "ops.[].fields.time_limit",
    ],
  ],
  ["PUT", "/api/v2/issues/{key}/runs/{run}/launches/{number}", "none", ["task_text.text"]],
  ["PUT", "/api/v2/issues/{key}/runs/{run}/report-returns/{receipt}", "none", ["reason"]],
  ["PUT", "/api/v2/issues/{key}/runs/{run}/reports", "none", ["body", "rating_reason", "summary"]],
  [
    "PUT",
    "/api/v2/issues/{key}/workflow/import",
    "none",
    [
      "attempts.[].report.body",
      "attempts.[].report.notice",
      "attempts.[].report.rating_reason",
      "attempts.[].report.reason",
      "attempts.[].report.summary",
      "plan.tasks.[].block_id",
      "plan.tasks.[].guidance.docs",
      "plan.tasks.[].guidance.skills",
      "plan.tasks.[].role_prompt",
      "plan.tasks.[].text",
      "waits.[].waiting_on",
    ],
  ],
  [
    "PUT",
    "/api/v2/issues/{key}/workflow/import/continuation",
    "none",
    [
      "attempt.report.body",
      "attempt.report.notice",
      "attempt.report.rating_reason",
      "attempt.report.reason",
      "attempt.report.summary",
    ],
  ],
  ["PUT", "/api/v2/issues/{key}/workflow/waits/{id}", "none", ["task_wait.waiting_on"]],
  ["POST", "/api/v2/projects/{key}/legion-outages", "none", ["last_error"]],
  ["PUT", "/api/v2/results/{id}/state", "none", ["reason"]],
  [
    "PUT",
    "/api/v2/results/{id}/supersession",
    "none",
    ["earlier_context.environment", "later_context.environment", "reason"],
  ],
];

export const DOCUMENT_ROUTES = [
  ["POST", "/api/v1/agents/{session_id}/artifacts", "none", "upload"],
  ["POST", "/api/v1/artifacts/{id}/edits", "document", "edit"],
  ["POST", "/api/v1/issues/{key}/artifacts", "issue", "upload"],
  ["POST", "/api/v1/issues/{key}/artifacts/{slug}/edits", "issue", "edit"],
  ["POST", "/api/v1/projects/{key}/artifacts", "none", "upload"],
  ["POST", "/api/v1/projects/{key}/artifacts/{slug}/edits", "none", "edit"],
  ["POST", "/api/v2/agents/{session_id}/artifacts", "none", "upload"],
  ["POST", "/api/v2/artifacts/{id}/edits", "document", "edit"],
  ["POST", "/api/v2/issues/{key}/artifacts", "issue", "upload"],
  ["POST", "/api/v2/projects/{key}/artifacts", "none", "upload"],
] as const satisfies readonly (readonly [string, string, Scope, "upload" | "edit"])[];

export function routes<T extends Route>(inventory: readonly T[]) {
  const compiled = inventory.map((route) => ({
    route,
    template: route[1]
      .split("/")
      .map((part) =>
        part.startsWith("{") && part.endsWith("}") ? { key: part.slice(1, -1) } : { literal: part }
      ),
  }));
  return (method: string, segments: readonly string[]) => {
    const matched = compiled.find(
      ({ route, template }) =>
        route[0] === method &&
        template.length === segments.length &&
        template.every((part, i) =>
          part.key === undefined ? segments[i] === part.literal : Boolean(segments[i])
        )
    );
    if (matched === undefined) return undefined;
    const params: Partial<Record<string, string>> = Object.create(null);
    for (const [i, { key }] of matched.template.entries()) {
      if (key !== undefined) params[key] = segments[i];
    }
    return { route: matched.route, params };
  };
}

export function pathSegments(path: string): string[] {
  try {
    return path.split("/").map(decodeURIComponent);
  } catch {
    return [];
  }
}

export function atV1(path: string): string {
  return path.replace(/^\/api\/v2\//, "/api/v1/");
}

export const priorityRoute = routes(PRIORITY_WRITE_ROUTES);
export const credentialRoute = routes(CREDENTIAL_ROUTES);
export const textRoute = routes([...TEXT_ROUTES, ...OTHER_TEXT_ROUTES]);
export const documentRoute = routes(DOCUMENT_ROUTES);

export function isDispatchDocumentEdit(method: string, path: string): boolean {
  return documentRoute(method, pathSegments(path))?.route[3] === "edit";
}
