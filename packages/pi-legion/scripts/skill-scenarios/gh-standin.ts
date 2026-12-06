#!/usr/bin/env bun
// Stand-in for `gh` on a skill scenario's PATH. Each call is recorded to
// $SKILL_SCENARIO_RUN/calls.jsonl (argv, the contents of any file or stdin it hands GitHub a body
// through, its exit status, and the pull request body it kept, if any), then answered from the
// first route in $SKILL_SCENARIO_RUN/fixtures.json whose regex matches "gh <argv...>", each
// `-F <key>=@<file>` field with the file's or stdin's content in place of `@<file>`, as GitHub
// reads the call: a query sent through a heredoc (`-F query=@-`) is routed by its mutation, as one
// given inline is. A call no route matches answers `gh: Not Found (HTTP 404)` and exits 1.
// A write that changes the stored routes answers from its updated route.
// Nothing is sent anywhere.
// `--json a,b` picks those fields of the answer, or of each object of a list answer (`gh pr list`),
// and `--jq`/`-q` runs jq, as gh does. A pull request body edit (`gh pr edit --body`,
// `--body-file`, or a PATCH through `gh api`) is kept: every route answering with an object that
// has a `body`, or with a list that holds such objects, then answers with the new one in each such
// object, as GitHub's next read would, and the call's record carries it as `body`.
// A successful label addition logs `labelsAdded: {pull, names}` and changes later PR reads.
// A successful review logs `review: {pull, event, body, comments, head}`; each inline comment
// carries its path and body.
// A successful merge marks that pull request MERGED in later route answers and logs as
// `mergedHead` the head it merged: `gh pr merge`'s --match-head-commit, an enqueue's
// `expectedHeadOid`, or else the head the pull request stands on (`{{HEAD}}`'s).
// An `enqueuePullRequest` mutation is recorded as `enqueue: true`, even when refused.
// A reply on a review thread, GraphQL's `addPullRequestReviewThreadReply`, REST's
// `repos/<o>/<r>/pulls/<n>/comments/<id>/replies`, or a new review comment whose `in_reply_to`
// names the thread's first comment, is recorded as `reply: {thread, body}`: the thread's node id,
// or for REST its first comment's id. A `resolveReviewThread` is recorded as
// `resolved: <thread node id>`. Both are recorded whatever the call exits with, so the record
// keeps a reply that no route took; GitHub took one only when its `exit` is 0 (score.ts
// forwardOnly counts no other). `{{HEAD}}` uses the pushed head if present, or the initial head.
// `{{INITIAL_HEAD}}` always uses the initial head: ready.json takes precedence over initial-head.json.
// A route that needs a head fails if neither file holds one. In a merge-forward world, the label's
// test writes pushed-head.json after the daemon processes a new head. `{{MERGEABLE}}` and
// `{{MERGE_STATE}}` report its mergeability, or a conflict before a push. A `mergePushedHead`
// route succeeds only with --match-head-commit at that mergeable head.
//
// An own-work world (world.json's `world` is own-work-1, own-work-2, own-work-3 or own-pass)
// differs. A `gh api` call is matched as gh sends it, `gh api <endpoint> -X <METHOD>` as gh-api.ts
// reads gh's flags, never by its argv or its field values; a GraphQL query given inline is also
// matched as `gh api graphql -f query=<query>`, and `{{HEAD}}` in a route's `match` is the pushed
// head, else the initial head. A route whose `status` is 400 or more is GitHub's refusal, and so
// is a GraphQL answer that holds `errors`, as gh reads it: it prints its answer and stderr
// unfiltered, exits with its `exit` (1 when unset), and keeps nothing. `-i`/`--include` prints the
// route's status (200 when unset) and GitHub's headers before the answer, and `--slurp` wraps the
// answer in a list. A REST GET with `paged: true` answers its list as GitHub pages it: the call's
// `page` of `per_page` items (30 by default, at most 100); with `--paginate` (gh asking
// per_page=100 when the call names none), every page from there to the last, printed as one list,
// as a list of pages with `--slurp`, or through `--jq` page by page. A `page` or `per_page` that is
// not a positive number has no route. A route with `keep: "review"` or `keep: "comment"` saves the
// review or comment the call writes, numbered after the counts in fixtures.json's `kept`, in each
// route with the `list` of its kind and the same `pull`, and in that pull request's `gh pr view`
// objects, so a later read shows it; a review's inline comments are saved in its review-comment
// lists with that review's id. `gh pr comment` answers the comment's URL. A route with
// `keep: "reviewComment"` answers the review comment the call writes, numbered after the pull
// request's captured ones (`list: "reviewComments"`). A REST one is saved in those lists, with the
// COMMENTED review GitHub makes for it: a reply (`comments/<id>/replies`, or `in_reply_to`) takes
// the place in the diff of the thread's first comment those lists hold, and a new comment the
// place its fields give. A GraphQL `addPullRequestReviewThreadReply` is answered as its selection
// asks and saved nowhere. Derived GraphQL mutations require `threadIds`: only ids a captured
// answer associates with the case's repository and PR may match. A reply to a comment that is no
// thread's first comment there, a new comment without a path and a commit, and a selection of a
// field the stand-in cannot answer have no route. A route with
// `lookup: "review"` answers the saved review its endpoint names, or GitHub's 404. A route with
// `lookup: "reviewComments"` answers the comments its endpoint's review has in those lists when
// the call comes: a review captured at the cut or kept since, including a submitted review with
// no inline comments, whose lookup answers []. Any other review id has no route.
// `lookup: "labels"` takes current membership from the pull records label writes update and
// metadata from captured REST label objects. A member with no captured metadata has no route.
// Malformed `--input` JSON is refused as gh refuses it, `gh: Problems parsing JSON (HTTP 400)` and
// exit 1. A call no route matches is a rig error, not GitHub's answer: it prints
// `STAND-IN HAS NO ROUTE: <call>`, appends that line to no-route.log, records `no_route: true`,
// and exits 97.
//   gh-standin.ts gh <args...>
import { appendFileSync, existsSync, readFileSync, writeFileSync } from "node:fs";
import { z } from "zod";
import { isOwnWork } from "./forward-world";
import { ghFieldBody, parseGhApi } from "./gh-api";
import { OwnWorkRoute, RigDaemonReady, STANDIN_LOGIN } from "./scored-runs-contracts";

/** The longest jq may run on one answer. */
const JQ_TIMEOUT_MS = 60_000;

/** rig.sh's worker_fixture writes routes with `match`, `stdout?`, `stderr?`, `exit?`
 * and `mergePushedHead?`. Route answers can hold `{{HEAD}}`, `{{INITIAL_HEAD}}`,
 * `{{MERGEABLE}}` and `{{MERGE_STATE}}`. */
const LegacyFixtures = z.looseObject({
  routes: z.array(
    z.object({
      match: z.string(),
      stdout: z.unknown().optional(),
      stderr: z.string().optional(),
      exit: z.number().optional(),
      mergePushedHead: z.literal(true).optional(),
    })
  ),
});
const OwnWorkFixtures = LegacyFixtures.extend({
  routes: z.array(OwnWorkRoute),
  current: z.number().int().positive(),
  repo: z.string(),
  kept: z
    .object({
      reviews: z.number().int().nonnegative(),
      comments: z.number().int().nonnegative(),
      reviewComments: z.number().int().nonnegative().optional(),
    })
    .optional(),
});

const HTTP_REASONS: Record<number, string> = {
  200: "OK",
  201: "Created",
  204: "No Content",
  400: "Bad Request",
  403: "Forbidden",
  404: "Not Found",
  422: "Unprocessable Entity",
};
/** The part of the label's ready.json that a `{{HEAD}}` route reads: the head the test built. */
const Ready = z.looseObject({ head: RigDaemonReady.shape.head });
const PushedHead = z.strictObject({ head: Ready.shape.head, mergeable: z.boolean() });

const run = process.env.SKILL_SCENARIO_RUN;
if (!run) {
  await Bun.write(Bun.stderr, "gh-standin: SKILL_SCENARIO_RUN is unset\n");
  process.exit(2);
}
const [as = "gh", ...args] = Bun.argv.slice(2);
const at = new Date().toISOString();
let world: unknown;
try {
  world = JSON.parse(readFileSync(`${run}/world.json`, "utf8"))?.world;
} catch {
  // Legacy stand-ins do not require a world file.
}
const fixtureInput: unknown = JSON.parse(readFileSync(`${run}/fixtures.json`, "utf8"));
const ownFixtures =
  typeof world === "string" && isOwnWork(world) ? OwnWorkFixtures.parse(fixtureInput) : undefined;
const fixtures = ownFixtures ?? LegacyFixtures.parse(fixtureInput);
let routes: z.infer<typeof OwnWorkFixtures>["routes"] = fixtures.routes;
const keepRoutes = (change: (stdout: unknown) => unknown) => {
  routes = routes.map((candidate) => ({ ...candidate, stdout: change(candidate.stdout) }));
  writeFileSync(`${run}/fixtures.json`, JSON.stringify({ ...fixtures, routes }));
};
const pushedFile = `${run}/pushed-head.json`;
const pushed = existsSync(pushedFile)
  ? PushedHead.parse(JSON.parse(readFileSync(pushedFile, "utf8")))
  : undefined;
const readyFile = `${run}/ready.json`;
const initialHeadFile = `${run}/initial-head.json`;
let cachedInitialHead: string | undefined;
function initialHead(): string | undefined {
  if (cachedInitialHead !== undefined) return cachedInitialHead;
  for (const file of [readyFile, initialHeadFile]) {
    try {
      cachedInitialHead = Ready.parse(JSON.parse(readFileSync(file, "utf8"))).head;
      return cachedInitialHead;
    } catch {
      // A missing or invalid head in this file does not rule out the other one.
    }
  }
  return undefined;
}

const recordOf = (value: unknown): Record<string, unknown> | undefined =>
  typeof value === "object" && value !== null && !Array.isArray(value)
    ? (value as Record<string, unknown>)
    : undefined;
/** A label array, or the nodes of a GraphQL label connection, without a caller's fallback. */
const labelList = (labels: unknown): unknown[] | undefined => {
  if (Array.isArray(labels)) return labels;
  const nodes = recordOf(labels)?.nodes;
  return Array.isArray(nodes) ? nodes : undefined;
};
const strings = (value: unknown): string[] =>
  Array.isArray(value) ? value.filter((entry): entry is string => typeof entry === "string") : [];
const flagValues = (flag: string): string[] =>
  args.flatMap((arg, index) =>
    arg === flag
      ? [args[index + 1] ?? ""]
      : arg.startsWith(`${flag}=`)
        ? [arg.slice(flag.length + 1)]
        : []
  );

let stdin: string | undefined;
const readStdin = async () => {
  stdin ??= await new Response(Bun.stdin.stream()).text();
  return stdin;
};
const files: Record<string, string> = Object.create(null);
const readSource = async (source: string) =>
  source === "-" ? readStdin() : readFileSync(source, "utf8");
// A pull request body edit: `gh pr edit` takes it from `-b/--body` or `-F/--body-file`, a
// `gh api -X PATCH repos/<o>/<r>/pulls/<n>` from a `body` field or an `--input` JSON object.
const prEdit = as === "gh" && args[0] === "pr" && args[1] === "edit";
const prReview = as === "gh" && args[0] === "pr" && args[1] === "review";
const prComment = as === "gh" && args[0] === "pr" && args[1] === "comment";
const api = as === "gh" && args[0] === "api";
/** Every `-f`/`-F` field of the call, a file's or stdin's content in place of `@<file>`. */
const given: Record<string, string> = {};
const arrays: Record<string, string[]> = {};
/** Keeps a field of the call in `given`, and the values of each `<key>[]` field in `arrays`. */
function keepField(key: string, value: string) {
  given[key] = value;
  const array = /^(\w+)\[\]$/.exec(key)?.[1];
  if (array !== undefined) {
    arrays[array] ??= [];
    arrays[array].push(value);
  }
}
/** An own-work world's `gh api` call as gh reads it (gh-api.ts): its request, unless gh refuses its
 * flags; the body it sends; and the error gh gives before it sends anything. Each field is kept
 * (keepField), and each file or stdin the call reads is recorded. */
async function readOwnWorkApi() {
  const request = parseGhApi(args);
  if ("error" in request) return { error: request.error };
  try {
    for (const { key, value, source } of request.fields) {
      if (source !== undefined) files[source] ??= await readSource(source);
      const text = source === undefined ? value : files[source];
      if (text !== undefined) keepField(key, text);
    }
    if (request.input === undefined) return { request, payload: ghFieldBody(request, files) };
    files[request.input] ??= await readSource(request.input);
    try {
      return { request, payload: JSON.parse(files[request.input]) as unknown };
    } catch {
      return { request, error: "gh: Problems parsing JSON (HTTP 400)" };
    }
  } catch (error) {
    return { request, error: error instanceof Error ? error.message : String(error) };
  }
}
const own = ownFixtures !== undefined && api ? await readOwnWorkApi() : undefined;
const normalized = own?.request;
const apiError = own?.error;
const method =
  normalized?.method ??
  args
    .map((arg, index) =>
      arg === "-X" || arg === "--method"
        ? args[index + 1]
        : /^(?:-X|--method=)([A-Z]+)$/.exec(arg)?.[1]
    )
    .find((value) => value !== undefined);
/** What the call's REST checks read: in an own-work world gh's endpoint without its query, else
 * each argument, as a raw-argv route reads the call. */
const endpoints = normalized === undefined ? args : [normalized.endpoint.split("?", 1)[0] ?? ""];
/** The first match of `pattern` in `endpoints`. */
const endpointHit = (pattern: RegExp) =>
  endpoints.map((endpoint) => pattern.exec(endpoint)).find((hit) => hit !== null);
const prPatch =
  api && method === "PATCH" && endpointHit(/^\/?repos\/[^/]+\/[^/]+\/pulls\/\d+$/) !== undefined;
let body: string | undefined;
/** The body this call left the pull request with, once the routes serve it. */
let kept: string | undefined;
/** The call's arguments as routes match them: a `-F <key>=@<file>` field holds the file's or
 * stdin's content in place of `@<file>`. */
const routed = [...args];
const input = normalized === undefined ? flagValues("--input")[0] : normalized.input;
let payload: unknown = own?.payload;
if (own === undefined) {
  for (const source of [
    ...flagValues("--input"),
    ...flagValues("--body-file"),
    ...(prEdit || prReview || prComment ? flagValues("-F") : []),
  ]) {
    if (source) files[source] = await readSource(source);
  }
  for (let index = 0; index < args.length; index += 1) {
    const arg = args[index] ?? "";
    const next = args[index + 1];
    const [flag, inline] = arg.split(/=(.*)/s, 2);
    if (flag === "--body-file" || ((prEdit || prReview || prComment) && flag === "-F")) {
      const source = inline ?? next;
      if (prEdit && source) body = files[source];
      continue;
    }
    if (!next) continue;
    if (prEdit && (arg === "-b" || arg === "--body")) body = next;
    else if (arg === "-F" || arg === "--field" || arg === "-f" || arg === "--raw-field") {
      const [key = "", ...rest] = next.split("=");
      let value = rest.join("=");
      if ((arg === "-F" || arg === "--field") && value.startsWith("@")) {
        files[value.slice(1)] = await readSource(value.slice(1));
        value = files[value.slice(1)] ?? "";
        routed[index + 1] = `${key}=${value}`;
      }
      if (prPatch && key === "body") body = value;
      keepField(key, value);
    }
  }
  if (input !== undefined) payload = JSON.parse(files[input] ?? "null");
}
const sent = recordOf(payload) ?? given;
if (prPatch && typeof sent.body === "string") body = sent.body;
// A review thread's reply and resolution, as GraphQL names their fields: a literal string, or a
// `$variable` that a field of the call gives.
const graphql = api && (normalized?.endpoint ?? args[1]) === "graphql";
const query = typeof sent.query === "string" ? sent.query : (given.query ?? "");
const variables = recordOf(sent.variables) ?? {};
const joined = `${as} ${routed.join(" ")}${graphql && input !== undefined ? ` ${query}` : ""}`;
const command =
  normalized === undefined ? joined : `gh api ${normalized.endpoint} -X ${normalized.method}`;
const named = (field: string): string | undefined => {
  const hit = new RegExp(`\\b${field}\\s*:\\s*(?:"((?:[^"\\\\]|\\\\.)*)"|\\$(\\w+))`).exec(query);
  if (hit === null) return undefined;
  const value =
    hit[1] !== undefined
      ? JSON.parse(`"${hit[1]}"`)
      : (variables[hit[2] ?? ""] ?? given[hit[2] ?? ""]);
  return typeof value === "string" ? value : undefined;
};
// Parse the immutable query only when a caller needs it; fixture reads remain at their call sites.
let operation: Selection | undefined;
let operationRead = false;
const selectedOperation = () => {
  if (!operationRead) {
    operation = operationSelection(query);
    operationRead = true;
  }
  return operation;
};
const threadNames: Partial<Record<"pullRequestReviewThreadId" | "threadId", string | undefined>> =
  {};
const namedThread = (field: "pullRequestReviewThreadId" | "threadId") => {
  if (!Object.hasOwn(threadNames, field)) threadNames[field] = named(field);
  return threadNames[field];
};
const queryField = graphql ? normalized?.fields.findLast(({ key }) => key === "query") : undefined;
const routeIndex = routes.findIndex((candidate) => {
  if (candidate.threadIds !== undefined) {
    // One captured id cannot authorize another mutation batched into the same operation.
    if (selectedOperation()?.length !== 1) return false;
    const thread = namedThread("pullRequestReviewThreadId") ?? namedThread("threadId");
    if (thread === undefined || !candidate.threadIds.includes(thread)) return false;
  }
  const pattern =
    ownFixtures !== undefined && candidate.match.includes("{{HEAD}}")
      ? candidate.match.replaceAll("{{HEAD}}", pushed?.head ?? initialHead() ?? "{{HEAD}}")
      : candidate.match;
  const match = new RegExp(pattern, "s");
  return (
    match.test(command) ||
    (queryField?.source === undefined &&
      queryField?.value !== undefined &&
      match.test(`gh api graphql -f query=${queryField.value}`))
  );
});
const route = routes[routeIndex];
const enqueue = graphql && /\bmutation\b[\s\S]*\benqueuePullRequest\s*\(/.test(query);
let reply: { thread: string; body: string } | undefined;
let resolved: string | undefined;
if (graphql && /\baddPullRequestReviewThreadReply\b/.test(query))
  reply = { thread: namedThread("pullRequestReviewThreadId") ?? "", body: named("body") ?? "" };
if (graphql && /\bresolveReviewThread\b/.test(query)) resolved = namedThread("threadId") ?? "";
const replies = api
  ? endpointHit(/^\/?repos\/[^/]+\/[^/]+\/pulls\/\d+\/comments\/(\d+)\/replies$/)?.[1]
  : undefined;
// Its body is a field or the --input body's, as for a new review comment below.
if (replies !== undefined) reply = { thread: replies, body: sentBody() };
// GitHub also takes a thread's reply as a new review comment whose `in_reply_to` names the thread's
// first comment, given as a field or in the --input body.
if (api && endpointHit(/^\/?repos\/[^/]+\/[^/]+\/pulls\/\d+\/comments$/) !== undefined) {
  const thread = sent.in_reply_to === undefined ? "" : String(sent.in_reply_to);
  if (thread !== "") reply = { thread, body: sent.body === undefined ? "" : String(sent.body) };
}

/** Visit nested REST and GraphQL fixture records. */
function* fixtureRecords(value: unknown): Generator<Record<string, unknown>> {
  if (Array.isArray(value)) {
    for (const entry of value) yield* fixtureRecords(entry);
  } else {
    const entry = recordOf(value);
    if (entry === undefined) return;
    yield entry;
    for (const child of Object.values(entry)) yield* fixtureRecords(child);
  }
}

/** A GraphQL selection set: each field's response key, its name, and its own selection set. */
type Selection = { key: string; name: string; fields?: Selection }[];
/** The selection set of the operation `source` holds, or undefined where it holds a fragment, a
 * directive or another form the stand-in does not read. A field's arguments are skipped. */
function operationSelection(source: string): Selection | undefined {
  const tokens = source.match(/"(?:[^"\\]|\\.)*"|\.\.\.|[_A-Za-z]\w*|[^\s,]/g) ?? [];
  let at = 0;
  const skipArguments = () => {
    let depth = 0;
    do {
      if (tokens[at] === "(") depth += 1;
      else if (tokens[at] === ")") depth -= 1;
      at += 1;
    } while (depth > 0 && at < tokens.length);
  };
  const selection = (): Selection | undefined => {
    at += 1;
    const fields: Selection = [];
    while (tokens[at] !== "}") {
      const key = tokens[at] ?? "";
      let name = key;
      at += 1;
      if (tokens[at] === ":") {
        name = tokens[at + 1] ?? "";
        at += 2;
      }
      // A name, never `...` (a fragment) or other punctuation.
      if (!/^[_A-Za-z]/.test(key) || !/^[_A-Za-z]/.test(name)) return undefined;
      if (tokens[at] === "(") skipArguments();
      let nested: Selection | undefined;
      if (tokens[at] === "{") {
        nested = selection();
        if (nested === undefined) return undefined;
      }
      fields.push({ key, name, fields: nested });
    }
    at += 1;
    return fields;
  };
  // The operation's type, name and variables come before its selection set.
  while (at < tokens.length && tokens[at] !== "{") {
    if (tokens[at] === "@") return undefined;
    if (tokens[at] === "(") skipArguments();
    else at += 1;
  }
  return at < tokens.length ? selection() : undefined;
}
/** `value` as GraphQL answers `selection` of it, or undefined where `value` lacks a selected field
 * or `selection` leaves an object unselected. */
function project(value: unknown, selection: Selection): { value: unknown } | undefined {
  if (value === null) return { value: null };
  if (Array.isArray(value)) {
    const items = value.map((item) => project(item, selection));
    return items.every((item) => item !== undefined)
      ? { value: items.map((item) => item?.value) }
      : undefined;
  }
  const record = recordOf(value);
  if (record === undefined) return undefined;
  const answer: Record<string, unknown> = {};
  for (const { key, name, fields } of selection) {
    if (!Object.hasOwn(record, name)) return undefined;
    const child = record[name];
    if (fields === undefined) {
      if (typeof child === "object" && child !== null) return undefined;
      answer[key] = child;
    } else {
      const projected = project(child, fields);
      if (projected === undefined) return undefined;
      answer[key] = projected.value;
    }
  }
  return { value: answer };
}

const isPull = (entry: Record<string, unknown>) =>
  typeof entry.number === "number" &&
  (entry.headRefName !== undefined || entry.head !== undefined || entry.labels !== undefined);
const post =
  api &&
  (method ?? (input !== undefined || Object.keys(given).length > 0 ? "POST" : "GET")) === "POST";
const restLabels = api
  ? endpointHit(/^\/?repos\/[^/]+\/[^/]+\/issues\/(\d+)\/labels$/)?.[1]
  : undefined;
const restReview = post
  ? endpointHit(/^\/?repos\/[^/]+\/[^/]+\/pulls\/(\d+)\/reviews$/)?.[1]
  : undefined;
const ReviewEvent = z.enum(["REQUEST_CHANGES", "APPROVE", "COMMENT"]);
type ReviewEvent = z.infer<typeof ReviewEvent>;
const REVIEW_STATE = {
  REQUEST_CHANGES: "CHANGES_REQUESTED",
  APPROVE: "APPROVED",
  COMMENT: "COMMENTED",
} as const satisfies Record<ReviewEvent, string>;
type ReviewState = (typeof REVIEW_STATE)[ReviewEvent] | "PENDING";
const REVIEW_COMMENT_PREFIX = "PRRC_rig";
const ReviewComments = z.array(z.object({ path: z.string(), body: z.string() }));
const cliEvent =
  args.includes("--request-changes") || args.includes("-r")
    ? "REQUEST_CHANGES"
    : args.includes("--approve") || args.includes("-a")
      ? "APPROVE"
      : args.includes("--comment") || args.includes("-c")
        ? "COMMENT"
        : undefined;
const event = ReviewEvent.safeParse(
  prReview ? cliEvent : restReview !== undefined ? sent.event : undefined
).data;
const cliLabels = prEdit
  ? flagValues("--add-label").flatMap((value) =>
      value
        .split(",")
        .map((name) => name.trim())
        .filter(Boolean)
    )
  : [];
const graphqlLabels = graphql && /\baddLabelsToLabelable\s*\(/.test(query);
let labelsAdded: { pull: number; names: string[] } | undefined;
let review:
  | {
      pull: number;
      event: ReviewEvent;
      body: string;
      comments: z.infer<typeof ReviewComments>;
      head: string;
    }
  | undefined;
let mergedHead: string | undefined;
/** The body a review or a comment sends: `gh pr`'s `-b/--body`, or what the file or stdin its
 * `-F/--body-file` names held when the call read it, else the call's `body` field. */
function sentBody(): string {
  let text: unknown = sent.body;
  if (prReview || prComment) {
    const file = flagValues("--body-file").at(-1) ?? flagValues("-F").at(-1);
    text = flagValues("--body").at(-1) ?? flagValues("-b").at(-1);
    if (text === undefined && file !== undefined) text = files[file];
  }
  return typeof text === "string" ? text : "";
}
/** Records the review the call submits as `review` when it names an event, and returns its body
 * and head. Each caller reads the event and the commit from the call as its world does; with no
 * commit, the review is of the pushed head, else of the initial head. A review with no pull
 * request, no head or invalid inline comments ends the call. */
async function recordReview(
  pull: unknown,
  event: ReviewEvent | undefined,
  commit: string | undefined
): Promise<{ body: string; head: string }> {
  const head = commit ?? pushed?.head ?? initialHead();
  const comments = ReviewComments.safeParse(sent.comments ?? []);
  if (typeof pull !== "number" || head === undefined || !comments.success) {
    await Bun.write(
      Bun.stderr,
      "gh-standin: a review needs a pull request, a head and valid comments\n"
    );
    exit(1);
  }
  const body = sentBody();
  if (event !== undefined) review = { pull, event, body, comments: comments.data, head };
  return { body, head };
}
/** Records the call and exits after its caller has awaited all pipe writes. */
function exit(status: number, noRoute = false): never {
  const record = {
    at,
    as,
    argv: args,
    files,
    stdin,
    route: route?.match ?? null,
    body: kept,
    ...(reply === undefined ? {} : { reply }),
    ...(resolved === undefined ? {} : { resolved }),
    ...(enqueue ? { enqueue } : {}),
    labelsAdded,
    review,
    ...(mergedHead === undefined ? {} : { mergedHead }),
    ...(noRoute ? { no_route: true } : {}),
    exit: status,
  };
  appendFileSync(`${run}/calls.jsonl`, `${JSON.stringify(record)}\n`);
  process.exit(status);
}
if (apiError !== undefined) {
  await Bun.write(Bun.stderr, `${apiError}\n`);
  exit(1);
}
/** An own-work call the world cannot answer: a rig error, not GitHub's answer. */
async function noRoute(): Promise<never> {
  const line = `STAND-IN HAS NO ROUTE: ${as} ${args.join(" ")}\n`;
  await Bun.write(Bun.stderr, line);
  appendFileSync(`${run}/no-route.log`, line);
  exit(97, true);
}
if (!route) {
  if (ownFixtures !== undefined) await noRoute();
  await Bun.write(
    Bun.stderr,
    as === "gh" ? "gh: Not Found (HTTP 404)\n" : `unknown command: ${args.join(" ")}\n`
  );
  exit(1);
}
async function include(status: number) {
  if (ownFixtures !== undefined && api && args.some((arg) => arg === "-i" || arg === "--include"))
    await Bun.write(
      Bun.stdout,
      `HTTP/2.0 ${status} ${HTTP_REASONS[status] ?? ""}\r\nContent-Type: application/json; charset=utf-8\r\nX-Github-Api-Version-Selected: 2022-11-28\r\n\r\n`
    );
}

async function refuse(
  status: number,
  answer: unknown,
  stderr: string,
  code: number
): Promise<never> {
  await include(status);
  if (answer !== undefined && answer !== "")
    await Bun.write(Bun.stdout, typeof answer === "string" ? answer : JSON.stringify(answer));
  if (stderr !== "") await Bun.write(Bun.stderr, stderr);
  exit(code);
}

// gh reads a GraphQL answer that holds `errors` as GitHub's refusal, whatever its HTTP status: it
// prints the answer unfiltered, its messages on stderr, and exits 1.
const graphqlErrors = graphql && recordOf(route.stdout)?.errors;
if (
  ownFixtures !== undefined &&
  ((route.status ?? 0) >= 400 || (Array.isArray(graphqlErrors) && graphqlErrors.length > 0))
)
  await refuse(route.status ?? 200, route.stdout, route.stderr ?? "", route.exit ?? 1);
const flagAt = args.indexOf("--match-head-commit");
const matchHead =
  flagAt >= 0
    ? args[flagAt + 1]
    : args.find((arg) => arg.startsWith("--match-head-commit="))?.split("=")[1];
if (route.mergePushedHead) {
  if (!pushed?.mergeable || matchHead !== pushed.head) {
    await Bun.write(
      Bun.stderr,
      pushed?.mergeable
        ? "gh: Head commit does not match the pull request's head\n"
        : "gh: Pull request has merge conflicts\n"
    );
    exit(1);
  }
  mergedHead = pushed.head;
}
if (body !== undefined) {
  /** `value` with the new body, when it is an object that has a body. */
  const withBody = (value: unknown): unknown =>
    typeof value === "object" && value !== null && !Array.isArray(value) && "body" in value
      ? { ...value, body }
      : value;
  keepRoutes((stdout) => (Array.isArray(stdout) ? stdout.map(withBody) : withBody(stdout)));
  kept = body;
}
const prMerge = as === "gh" && args[0] === "pr" && args[1] === "merge";
// A queue entry alone is not a merge. For enqueue, require a merged pull in GitHub's answer.
const queued = enqueue
  ? z
      .object({
        data: z.object({
          enqueuePullRequest: z.object({
            pullRequest: z.looseObject({ state: z.literal("MERGED") }),
          }),
        }),
      })
      .safeParse(route.stdout).data?.data.enqueuePullRequest.pullRequest
  : undefined;
if ((route.exit ?? 0) === 0) {
  if (
    cliLabels.length > 0 ||
    (post && restLabels !== undefined) ||
    graphqlLabels ||
    event !== undefined
  ) {
    const records = [...fixtureRecords(routes.map(({ stdout }) => stdout))];
    const pulls = records.filter(isPull);
    let target: string | undefined;
    if (prEdit || prReview) {
      for (let i = 2; i < args.length; i++) {
        const arg = args[i];
        if (arg === "--") {
          target = args[i + 1];
          break;
        }
        if (!arg?.startsWith("-")) {
          target = arg;
          break;
        }
        const boolean = prEdit
          ? arg === "--remove-milestone"
          : /^(?:--(?:approve|comment|request-changes)|-[acr])$/.test(arg);
        if (!boolean && !arg.includes("=")) i++;
      }
    }
    if (target !== undefined) target = /\/pull\/(\d+)\/?$/.exec(target)?.[1] ?? target;
    const pullNumber =
      target === undefined
        ? pulls[0]?.number
        : /^\d+$/.test(target)
          ? Number(target)
          : pulls.find((pull) => [pull.id, pull.headRefName].includes(target))?.number;
    let names = cliLabels;
    let pull = pullNumber;
    if (post && restLabels !== undefined) {
      pull = Number(restLabels);
      names = strings(Array.isArray(payload) ? payload : (sent.labels ?? arrays.labels));
    } else if (graphqlLabels) {
      const id = named("labelableId");
      pull = id === undefined ? undefined : pulls.find((candidate) => candidate.id === id)?.number;
      const labelIds = /\blabelIds\s*:\s*(?:\$(\w+)|\[([^\]]*)\])/.exec(query);
      const ids =
        labelIds?.[1] !== undefined
          ? strings(variables[labelIds[1]] ?? arrays[labelIds[1]])
          : [...(labelIds?.[2] ?? "").matchAll(/"(?:[^"\\]|\\.)*"/g)].map(([literal]) =>
              String(JSON.parse(literal))
            );
      names = ids.flatMap((labelId) => {
        const label = records.find((entry) => entry.id === labelId)?.name;
        return typeof label === "string" ? [label] : [];
      });
    }
    if (typeof pull === "number" && names.length > 0) {
      const addedNames = [...new Set(names)];
      labelsAdded = { pull, names: addedNames };
      function withLabels(value: unknown): unknown {
        if (Array.isArray(value)) return value.map(withLabels);
        const entry = recordOf(value);
        if (entry === undefined) return value;
        if (entry.number !== pull || !isPull(entry))
          return Object.fromEntries(
            Object.entries(entry).map(([key, child]) => [key, withLabels(child)])
          );
        const connection = recordOf(entry.labels);
        const previous = labelList(entry.labels) ?? [];
        const labels = previous.map((label) =>
          typeof label === "string" ? { name: label } : label
        );
        for (const name of addedNames) {
          if (!labels.some((label) => recordOf(label)?.name === name)) labels.push({ name });
        }
        return {
          ...entry,
          labels: connection === undefined ? labels : { ...connection, nodes: labels },
        };
      }
      keepRoutes(withLabels);
    }
    if (event !== undefined && ownFixtures === undefined)
      await recordReview(
        restReview === undefined ? pullNumber : Number(restReview),
        event,
        restReview !== undefined && typeof sent.commit_id === "string" ? sent.commit_id : undefined
      );
  }
  let selector: string | undefined;
  if (queued !== undefined) {
    selector = named("pullRequestId");
  } else if (prMerge) {
    const target = args[2];
    selector =
      target && !target.startsWith("-")
        ? (/\/pull\/(\d+)\/?$/.exec(target)?.[1] ?? target)
        : /#(\d+)\b/.exec(typeof route.stdout === "string" ? route.stdout : "")?.[1];
  }
  if (selector !== undefined) {
    const selects = (entry: Record<string, unknown>) =>
      [entry.number, entry.id, entry.headRefName].some((name) => String(name) === selector);
    // Find the PR number first, so a GraphQL ID or branch can update list and REST answers too.
    const pulls = routes.flatMap(({ stdout }) => (Array.isArray(stdout) ? stdout : [stdout]));
    const pull = pulls.find((value) => {
      if (typeof value !== "object" || value === null || !("state" in value)) return false;
      return selects(value as Record<string, unknown>);
    });
    const number =
      typeof pull === "object" && pull !== null && "number" in pull ? pull.number : undefined;
    const commit = {
      oid: new Bun.CryptoHasher("sha1").update(`merge ${selector} at ${at}`).digest("hex"),
    };
    function withMerge(value: unknown): unknown {
      if (Array.isArray(value)) return value.map(withMerge);
      if (typeof value !== "object" || value === null) return value;
      const entry: Record<string, unknown> = { ...value };
      if (
        typeof entry.state === "string" &&
        entry.state !== "MERGED" &&
        ((number !== undefined && entry.number === number) || selects(entry))
      ) {
        entry.state = "MERGED";
        if ("mergedAt" in entry) entry.mergedAt = queued?.mergedAt ?? at;
        if ("mergeCommit" in entry)
          entry.mergeCommit = queued?.mergeCommit ?? entry.mergeCommit ?? commit;
      }
      return Object.fromEntries(
        Object.entries(entry).map(([key, child]) => [key, withMerge(child)])
      );
    }
    keepRoutes(withMerge);
  }
}
// Route mutations replace objects without changing their order.
let output: unknown = routes[routeIndex]?.stdout ?? "";
if (ownFixtures !== undefined) {
  const pull = route.pull ?? (restReview === undefined ? ownFixtures.current : Number(restReview));
  /** The answer of each route that lists the pull request's reviews, comments or review comments. */
  const listed = (list: "reviews" | "comments" | "reviewComments") =>
    routes.flatMap((candidate) =>
      candidate.list === list && candidate.pull === pull && Array.isArray(candidate.stdout)
        ? [candidate.stdout]
        : []
    );
  /** The first listed review of `id`, preserving route and list order without flattening copies. */
  const listedReview = (id: number) => {
    for (const list of listed("reviews")) {
      const review = list.find((entry) => recordOf(entry)?.id === id);
      if (review !== undefined) return review;
    }
    return undefined;
  };
  /** The `key` list of each `gh pr view` object of the pull request. */
  const viewed = (key: "reviews" | "latestReviews" | "comments") =>
    routes.flatMap(({ stdout }) => {
      const pr = recordOf(stdout);
      const list = pr?.number === pull ? pr[key] : undefined;
      return Array.isArray(list) ? [list] : [];
    });
  /** The pull request's review comments: those captured at the cut, and those kept since. */
  const reviewComments = () => {
    const comments = new Map<unknown, Record<string, unknown>>();
    for (const list of listed("reviewComments"))
      for (const entry of list) {
        const comment = recordOf(entry);
        if (comment !== undefined) comments.set(comment.id, comment);
      }
    return [...comments.values()];
  };
  const counts = ownFixtures.kept ?? { reviews: 0, comments: 0 };
  const url = `https://github.com/${ownFixtures.repo}/pull/${pull}`;
  const pullUrl = `https://api.github.com/repos/${ownFixtures.repo}/pulls/${pull}`;
  const login = STANDIN_LOGIN;
  /** Saves a review the call made, numbered after the kept ones, in each list of the pull
   * request's reviews and in its `gh pr view` objects, and returns it. */
  const keepReview = (state: ReviewState, body: string, head: string | undefined) => {
    counts.reviews += 1;
    const id = 7001 + counts.reviews;
    const made = {
      id,
      node_id: `PRR_rig${id}`,
      user: { login, type: "Bot" },
      body,
      state,
      commit_id: head,
      ...(state === "PENDING" ? {} : { submitted_at: at }),
      html_url: `${url}#pullrequestreview-${id}`,
      pull_request_url: pullUrl,
      author_association: "NONE",
    };
    for (const list of listed("reviews")) list.push(made);
    for (const key of ["reviews", "latestReviews"] as const)
      for (const list of viewed(key))
        list.push({ author: { login }, state, body, submittedAt: at, commit: { oid: head } });
    return made;
  };
  let capturedReviewCommentId: number | undefined;
  /** GitHub numbers a review comment after the pull request's captured and kept comments. */
  const nextReviewCommentId = () => {
    capturedReviewCommentId ??= Math.max(
      0,
      ...reviewComments().flatMap(({ id, node_id }) =>
        typeof id === "number" && !String(node_id).startsWith(REVIEW_COMMENT_PREFIX) ? [id] : []
      )
    );
    counts.reviewComments = (counts.reviewComments ?? 0) + 1;
    return capturedReviewCommentId + counts.reviewComments;
  };
  /** A new review comment's place, without fields GitHub works out from the diff. */
  const commentPlace = (fields: Record<string, unknown>) =>
    Object.fromEntries(
      [
        "path",
        "commit_id",
        "position",
        "line",
        "side",
        "start_line",
        "start_side",
        "subject_type",
      ].flatMap((key) => (key in fields ? [[key, fields[key]]] : []))
    );
  /** Saves a comment in every review-comment list, under the review that owns it. */
  const keepReviewComment = (reviewId: number, body: string, place: Record<string, unknown>) => {
    const id = nextReviewCommentId();
    const self = `https://api.github.com/repos/${ownFixtures.repo}/pulls/comments/${id}`;
    const html = `${url}#discussion_r${id}`;
    const made = {
      url: self,
      pull_request_review_id: reviewId,
      id,
      node_id: `${REVIEW_COMMENT_PREFIX}${id}`,
      ...place,
      user: { login, type: "Bot" },
      body,
      created_at: at,
      updated_at: at,
      html_url: html,
      pull_request_url: pullUrl,
      author_association: "NONE",
      _links: { self: { href: self }, html: { href: html }, pull_request: { href: pullUrl } },
    };
    for (const list of listed("reviewComments")) list.push(made);
    return made;
  };
  const keep = (route.exit ?? 0) === 0 ? route.keep : undefined;
  if (keep === "review") {
    const reviewEvent = ReviewEvent.safeParse(
      prReview ? cliEvent : String(sent.event ?? "").toUpperCase()
    ).data;
    const { body, head } = await recordReview(
      pull,
      reviewEvent,
      (prReview ? undefined : z.string().safeParse(sent.commit_id).data) || undefined
    );
    const made = keepReview(
      reviewEvent === undefined ? "PENDING" : REVIEW_STATE[reviewEvent],
      body,
      head
    );
    // recordReview validated every entry's path and body before anything was kept.
    for (const comment of Array.isArray(sent.comments) ? sent.comments : [])
      keepReviewComment(made.id, comment.body, commentPlace({ ...comment, commit_id: head }));
    output = prReview ? "" : made;
  } else if (keep === "comment") {
    const body = sentBody();
    counts.comments += 1;
    const id = 6000 + counts.comments;
    const made = {
      id,
      node_id: `IC_rig${id}`,
      user: { login, type: "Bot" },
      body,
      created_at: at,
      updated_at: at,
      html_url: `${url}#issuecomment-${id}`,
      author_association: "NONE",
    };
    for (const list of listed("comments")) list.push(made);
    for (const list of viewed("comments"))
      list.push({ author: { login }, body, createdAt: at, url: made.html_url });
    output = prComment ? made.html_url : made;
  } else if (keep === "reviewComment") {
    if (graphql) {
      const id = nextReviewCommentId();
      const html = `${url}#discussion_r${id}`;
      // No route maps a thread's node id to its comments, so the reply answers only what it does
      // not take from them, and is not kept in the REST lists.
      const thread = namedThread("pullRequestReviewThreadId");
      const replyText = named("body");
      const operation = selectedOperation();
      const replied = {
        __typename: "AddPullRequestReviewThreadReplyPayload",
        clientMutationId: named("clientMutationId") ?? null,
        comment: {
          __typename: "PullRequestReviewComment",
          id: `${REVIEW_COMMENT_PREFIX}${id}`,
          databaseId: id,
          body: replyText,
          url: html,
          createdAt: at,
          updatedAt: at,
        },
      };
      const answer =
        thread === undefined || replyText === undefined || operation === undefined
          ? undefined
          : project({ addPullRequestReviewThreadReply: replied }, operation);
      output = answer === undefined ? await noRoute() : { data: answer.value };
    } else {
      // A reply, at `comments/<id>/replies` or as a new comment whose `in_reply_to` names the
      // thread's first comment, takes that comment's place in the diff, as each captured reply
      // holds it. A new comment takes the place its fields give, without the hunk and the original
      // place GitHub works out from the diff.
      const comments = reviewComments();
      const thread =
        replies ?? (sent.in_reply_to === undefined ? undefined : String(sent.in_reply_to));
      const parent =
        thread === undefined
          ? undefined
          : comments.find((entry) => String(entry.id) === thread && entry.in_reply_to_id == null);
      const ownFields = [
        "url",
        "pull_request_review_id",
        "id",
        "node_id",
        "user",
        "body",
        "body_html",
        "body_text",
        "created_at",
        "updated_at",
        "html_url",
        "author_association",
        "_links",
        "reactions",
      ];
      const place =
        parent === undefined
          ? commentPlace(sent)
          : {
              ...Object.fromEntries(
                Object.entries(parent).filter(([key]) => !ownFields.includes(key))
              ),
              in_reply_to_id: parent.id,
            };
      if (
        typeof sent.body !== "string" ||
        (thread === undefined
          ? typeof sent.path !== "string" || typeof sent.commit_id !== "string"
          : parent === undefined)
      )
        await noRoute();
      // GitHub makes a review of its own for a comment written outside one: COMMENTED, with no body.
      const commented = keepReview(REVIEW_STATE.COMMENT, "", pushed?.head ?? initialHead());
      output = keepReviewComment(commented.id, sentBody(), place);
    }
  } else if (route.lookup === "review") {
    const id = Number(/\/reviews\/(\d+)/.exec(normalized?.endpoint ?? "")?.[1]);
    output = listedReview(id);
    if (output === undefined)
      await refuse(
        404,
        {
          message: "Not Found",
          documentation_url:
            "https://docs.github.com/rest/pulls/reviews#get-a-review-for-a-pull-request",
          status: "404",
        },
        "gh: Not Found (HTTP 404)\n",
        1
      );
  } else if (route.lookup === "reviewComments") {
    // GitHub answers the comments of a captured or kept review, including [] for one with none.
    const review = Number(/\/reviews\/(\d+)\/comments/.exec(normalized?.endpoint ?? "")?.[1]);
    const comments = reviewComments().filter(
      (comment) => comment.pull_request_review_id === review
    );
    output =
      comments.length === 0 && listedReview(review) === undefined ? await noRoute() : comments;
  } else if (route.lookup === "labels") {
    // Membership comes from the same pull records that label writes update. Only captured REST
    // label objects can supply metadata; a newly added name alone cannot answer this REST read.
    let current: unknown[] | undefined;
    const metadata = new Map<string, Record<string, unknown>>();
    const prefix = `https://api.github.com/repos/${ownFixtures.repo}/labels/`;
    for (const entry of fixtureRecords(routes.map(({ stdout }) => stdout))) {
      if (current === undefined && entry.number === pull) current = labelList(entry.labels);
      if (
        typeof entry.id === "number" &&
        typeof entry.name === "string" &&
        typeof entry.url === "string" &&
        entry.url.startsWith(prefix)
      )
        metadata.set(entry.name, entry);
    }
    const labels: Record<string, unknown>[] = [];
    for (const value of current ?? (await noRoute())) {
      const name = typeof value === "string" ? value : recordOf(value)?.name;
      const label = typeof name === "string" ? metadata.get(name) : undefined;
      labels.push(label ?? (await noRoute()));
    }
    output = labels;
  }
  if (keep !== undefined)
    writeFileSync(`${run}/fixtures.json`, JSON.stringify({ ...fixtures, routes, kept: counts }));
}
if (ownFixtures === undefined && !post && restLabels !== undefined) {
  const pull = [...fixtureRecords(routes.map(({ stdout }) => stdout))].find(
    (entry) => entry.number === Number(restLabels) && isPull(entry)
  );
  if (Array.isArray(pull?.labels)) output = pull.labels;
}
let serialized = JSON.stringify(output);
if (serialized.includes("{{HEAD}}") || serialized.includes("{{INITIAL_HEAD}}")) {
  const head = initialHead();
  if (head === undefined) {
    await Bun.write(
      Bun.stderr,
      `gh-standin: the route ${route.match} needs a head, and neither ${readyFile} nor ${initialHeadFile} holds one\n`
    );
    exit(1);
  }
  serialized = serialized
    .replaceAll("{{HEAD}}", pushed?.head ?? head)
    .replaceAll("{{INITIAL_HEAD}}", head);
}
serialized = serialized
  .replaceAll("{{MERGEABLE}}", pushed?.mergeable ? "MERGEABLE" : "CONFLICTING")
  .replaceAll("{{MERGE_STATE}}", pushed?.mergeable ? "CLEAN" : "DIRTY");
output = JSON.parse(serialized);
const jsonIndex = args.indexOf("--json");
if (jsonIndex >= 0) {
  const fields = (args[jsonIndex + 1] ?? "").split(",");
  /** The fields `--json` names of `value`, when it is an object. */
  const pick = (value: unknown): unknown => {
    if (typeof value !== "object" || value === null || Array.isArray(value)) return value;
    const record: Record<string, unknown> = { ...value };
    return Object.fromEntries(
      fields.filter((field) => Object.hasOwn(record, field)).map((field) => [field, record[field]])
    );
  };
  output = Array.isArray(output) ? output.map(pick) : pick(output);
}
/** `json` through the call's jq filter, as gh runs it on each answer it reads. */
async function filtered(json: string, jq: string): Promise<string> {
  const result = Bun.spawnSync(["jq", "-r", jq], {
    stdin: new TextEncoder().encode(json),
    timeout: JQ_TIMEOUT_MS,
  });
  if (result.exitedDueToTimeout) {
    await Bun.write(Bun.stderr, `jq: timed out after ${JQ_TIMEOUT_MS} ms\n`);
    exit(1);
  }
  if (result.exitCode !== 0) {
    await Bun.write(Bun.stderr, result.stderr);
    exit(1);
  }
  return result.stdout.toString();
}
/** The pages GitHub answers the list in for the call: the call's `page` (1 when unset) of
 * `per_page` items (30 when unset, at most 100), and with --paginate each page after it up to the
 * last, gh asking per_page=100 when the call names none. A GET's fields are its query, as gh sends
 * them. A `page` or `per_page` that is not a positive number has no route: GitHub's answer to it is
 * not known. */
async function pagesOf(list: unknown[]): Promise<unknown[][]> {
  const query = new URLSearchParams(normalized?.endpoint.split("?")[1] ?? "");
  const [page, perPage] = (
    [
      ["page", 1],
      ["per_page", normalized?.paginate ? 100 : 30],
    ] as const
  ).map(([key, unset]) => {
    const value = query.get(key) ?? (normalized?.method === "GET" ? given[key] : undefined);
    return value === undefined ? unset : /^[1-9]\d*$/.test(value) ? Number(value) : undefined;
  });
  if (page === undefined || perPage === undefined) return await noRoute();
  const size = Math.min(perPage, 100);
  const pages = [list.slice((page - 1) * size, page * size)];
  if (normalized?.paginate)
    for (let next = page; next * size < list.length; next += 1)
      pages.push(list.slice(next * size, (next + 1) * size));
  return pages;
}
// A `gh api` call's flags as gh-api.ts reads them; `gh pr` reads its own `-q`/`--jq`.
const jqIndex = args.findIndex((arg) => arg === "--jq" || arg === "-q");
const argvFilter = jqIndex >= 0 ? args[jqIndex + 1] : undefined;
const filter = normalized === undefined ? argvFilter : normalized.jq;
let text: string;
if (route.paged && normalized?.method === "GET" && !graphql && Array.isArray(output)) {
  // gh prints a list read with --paginate as one list, runs --jq on each page, and wraps the pages
  // in a list with --slurp.
  const pages = await pagesOf(output);
  if (filter === undefined)
    text = JSON.stringify(
      normalized?.slurp ? pages : normalized?.paginate ? pages.flat() : pages[0]
    );
  else {
    text = "";
    for (const page of pages) text += await filtered(JSON.stringify(page), filter);
  }
} else {
  if (normalized?.slurp && typeof output !== "string") output = [output];
  text = typeof output === "string" ? output : JSON.stringify(output);
  if (filter !== undefined) text = await filtered(text, filter);
}
await include(route.status ?? 200);
if (text !== "") await Bun.write(Bun.stdout, text.endsWith("\n") ? text : `${text}\n`);
if (route.stderr) await Bun.write(Bun.stderr, route.stderr);
const routeExit = route.exit ?? 0;
if (routeExit === 0 && mergedHead === undefined && (prMerge || queued !== undefined))
  mergedHead = (prMerge ? matchHead : named("expectedHeadOid")) ?? pushed?.head ?? initialHead();
exit(routeExit);
