#!/usr/bin/env bun
// Stand-in for `gh` on a skill scenario's PATH. Each call is recorded to
// $SKILL_SCENARIO_RUN/calls.jsonl (argv, the contents of any file or stdin it hands GitHub a body
// through, its exit status, and the pull request body it kept, if any), then answered from the
// first matching route in $SKILL_SCENARIO_RUN/fixtures.json. REST routes match the endpoint
// and effective method, never field values. GraphQL fixtures can match the query. Nothing is
// sent anywhere.
//
// An unmatched call is a rig error, not a GitHub response. It prints and logs
// `STAND-IN HAS NO ROUTE: gh <argv...>` in no-route.log, records `route: null` and `no_route: true`,
// and exits 97. score.ts excludes the run. A GitHub refusal needs an explicit route.
//
// `--json` projects object fields, `--jq`/`-q` runs jq, `--slurp` wraps a paginated answer, and
// `-i`/`--include` prints the status and headers. HTTP refusals print their unfiltered body
// and stderr; a porcelain exit status alone does not bypass output filtering.
//
// Body edits update the pull request's objects. Routes with `keep` save reviews or comments in
// the corresponding `list` routes and PR view objects. `lookup: "review"` reads a saved review
// by id, or returns GitHub's 404. A fixture with localPullRequest reads the head and diff from
// the run's bare remote.
//   gh-standin.ts gh <args...>
import { appendFileSync, readFileSync, writeFileSync } from "node:fs";
import { z } from "zod";
import { parseGhApi } from "./gh-api";
import { RIG_WORLD } from "./rig-world";

/** rig.sh writes each route as {match, stdout?,
 * stderr?, exit?, status?, keep?, list?, lookup?, pull?}. `status` is the HTTP status `-i` prints
 * (200 for a route that exits 0). */
const Route = z.looseObject({
  match: z.string(),
  stdout: z.unknown().optional(),
  stderr: z.string().optional(),
  exit: z.number().optional(),
  status: z.number().optional(),
  keep: z.enum(["review", "comment"]).optional(),
  list: z.enum(["reviews", "comments"]).optional(),
  lookup: z.literal("review").optional(),
  pull: z.number().optional(),
});
/** `current` is the pull request a call that names none is about (the workspace's branch); `login`
 * the account the run's token is; `kept` how many reviews and comments the run has written. */
const Fixtures = z.looseObject({
  localPullRequest: z.object({ branch: z.string(), base: z.string() }).optional(),
  routes: z.array(Route),
  current: z.number().optional(),
  login: z.string().optional(),
  repo: z.string().optional(),
  kept: z.object({ reviews: z.number(), comments: z.number() }).optional(),
});

/** The status every route of a world can give gh's `-i`. */
const REASONS: Record<number, string> = {
  200: "OK",
  201: "Created",
  204: "No Content",
  400: "Bad Request",
  403: "Forbidden",
  404: "Not Found",
  422: "Unprocessable Entity",
};
/** The exit status of a call no route matches: no status gh gives means it. */
export const NO_ROUTE_EXIT = 97;
/** The line a call no route matches prints and logs, before the call. */
export const NO_ROUTE = "STAND-IN HAS NO ROUTE:";

const run = process.env.SKILL_SCENARIO_RUN;
if (!run) {
  console.error("gh-standin: SKILL_SCENARIO_RUN is unset");
  process.exit(2);
}
const [as = "gh", ...args] = Bun.argv.slice(2);
const at = new Date().toISOString();
const fixtures = Fixtures.parse(JSON.parse(readFileSync(`${run}/fixtures.json`, "utf8")));
const routes = fixtures.routes;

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
const parsed = as === "gh" && args[0] === "api" ? parseGhApi(args) : undefined;
let route: (typeof routes)[number] | undefined;
let body: string | undefined;
/** The body this call left the pull request with, once the routes serve it. */
let kept: string | undefined;
if (parsed && "error" in parsed) {
  console.error(parsed.error);
  exit(1);
}
const api = parsed && !("error" in parsed) ? parsed : undefined;
const fields: Record<string, string> = Object.create(null);
let sent: Record<string, unknown> | undefined;
const joined = `${as} ${args.join(" ")}`;
const command = api === undefined ? joined : `gh api ${api.endpoint} -X ${api.method}`;
const query =
  api?.endpoint === "graphql" ? api.fields.findLast((field) => field.key === "query") : undefined;
route = routes.find((candidate) => {
  const match = new RegExp(candidate.match, "s");
  return (
    match.test(command) ||
    (query?.source === undefined &&
      query?.value !== undefined &&
      match.test(`gh api graphql -f query=${query.value}`))
  );
});
try {
  if (api !== undefined) {
    for (const field of api.fields) {
      if (field.source !== undefined && !Object.hasOwn(files, field.source))
        files[field.source] = await readSource(field.source);
      const value = field.source === undefined ? field.value : files[field.source];
      if (value !== undefined) fields[field.key] = value;
    }
    if (api.input !== undefined) {
      if (!Object.hasOwn(files, api.input)) files[api.input] = await readSource(api.input);
      // GitHub refuses malformed JSON before a route can keep the write.
      try {
        const input: unknown = JSON.parse(files[api.input] ?? "null");
        const object = z.record(z.string(), z.unknown()).safeParse(input);
        if (object.success) sent = object.data;
      } catch {
        console.error("gh: Problems parsing JSON (HTTP 400)");
        exit(1);
      }
    }
    if (api.method === "PATCH" && /^\/?repos\/[^/]+\/[^/]+\/pulls\/\d+$/.test(api.endpoint)) {
      if (api.input === undefined) body = fields.body;
      else if (typeof sent?.body === "string") body = sent.body;
    }
  } else if (as === "gh" && args[0] === "pr") {
    for (let index = 2; index < args.length; index += 1) {
      const arg = args[index];
      const next = args[index + 1];
      if (next === undefined) continue;
      if (arg === "-b" || arg === "--body") {
        if (prEdit) body = next;
        index += 1;
      } else if (arg === "-F" || arg === "--body-file") {
        if (!Object.hasOwn(files, next)) files[next] = await readSource(next);
        if (prEdit) body = files[next];
        index += 1;
      }
    }
  }
} catch (error) {
  console.error(error instanceof Error ? error.message : error);
  exit(1);
}
/** Records the call with the status it exits with, then exits. */
function exit(status: number, extra: Record<string, unknown> = {}): never {
  appendFileSync(
    `${run}/calls.jsonl`,
    `${JSON.stringify({ at, as, argv: args, files, stdin, route: route?.match ?? null, body: kept, exit: status, ...extra })}\n`
  );
  process.exit(status);
}
const local = fixtures.localPullRequest;
if (as === "gh" && local !== undefined && args[0] === "pr" && args[1] === "diff") {
  const diff = Bun.spawnSync([
    "git",
    `--git-dir=${run}/remote.git`,
    "diff",
    ...(args.includes("--name-only") ? ["--name-only"] : []),
    `refs/heads/${local.base}...refs/heads/${local.branch}`,
    "--",
  ]);
  process.stdout.write(diff.stdout);
  process.stderr.write(diff.stderr);
  exit(diff.exitCode ?? 1);
}
if (!route) {
  const line = `${NO_ROUTE} ${joined}`;
  console.error(line);
  appendFileSync(`${run}/no-route.log`, `${line}\n`);
  exit(NO_ROUTE_EXIT, { no_route: true });
}

/** The pull request number a call names: `pulls/<n>` or `issues/<n>` in a path, a `gh pr`
 * argument, or a pull request URL; else the world's current one. */
function pullOf(): number | undefined {
  for (const arg of api === undefined ? args : [api.endpoint]) {
    const inPath = /(?:^|\/)(?:pulls|issues)\/(\d+)(?:[/?]|$)/.exec(arg);
    if (inPath) return Number(inPath[1]);
  }
  if (args[0] === "pr") {
    const target = args.slice(2).find((arg) => /^(\d+|#\d+|https:\/\/\S+\/pull\/\d+)$/.test(arg));
    if (target !== undefined) return Number(/(\d+)$/.exec(target)?.[1]);
  }
  return fixtures.current;
}
const pull = route.pull ?? pullOf();

/** Each object a route answers with, its own or each member of a list. */
function* objects(): Generator<object> {
  for (const candidate of routes) {
    const out = candidate.stdout;
    for (const item of Array.isArray(out) ? out : [out])
      if (typeof item === "object" && item !== null && !Array.isArray(item)) yield item;
  }
}
/** A field of an object a route answers with, or undefined. */
const fieldOf = (object: object, key: string): unknown =>
  Object.getOwnPropertyDescriptor(object, key)?.value;
/** A string field of the pull request's own object (its `url`, its `headRefOid`), or undefined. */
function pullField(number: number | undefined, key: "url" | "headRefOid"): string | undefined {
  if (key === "headRefOid" && local !== undefined && number === fixtures.current)
    return currentHead();
  for (const object of objects()) {
    const value = fieldOf(object, key);
    if (
      fieldOf(object, "number") === number &&
      typeof value === "string" &&
      (key !== "url" || value.includes("/pull/"))
    )
      return value;
  }
  return undefined;
}
/** The lists `key` of each `gh pr view` object of the pull request. */
function prViews(
  number: number | undefined,
  key: "reviews" | "latestReviews" | "comments"
): unknown[][] {
  const lists: unknown[][] = [];
  for (const object of objects()) {
    const list = fieldOf(object, key);
    if (fieldOf(object, "number") === number && Array.isArray(list)) lists.push(list);
  }
  return lists;
}
/** Each route that lists the pull request's `list`: the list its answer is. */
function listsOf(list: "reviews" | "comments", number: number | undefined): unknown[][] {
  return routes.flatMap((candidate) =>
    candidate.list === list && candidate.pull === number && Array.isArray(candidate.stdout)
      ? [candidate.stdout]
      : []
  );
}
/** The body a `gh pr review` or `gh pr comment` sends: `-b`/`--body`, or `-F`/`--body-file`. */
function prBody(): string {
  const at = args.findIndex((arg) => ["-b", "--body", "-F", "--body-file"].includes(arg));
  const value = at < 0 ? "" : (args[at + 1] ?? "");
  return args[at] === "-F" || args[at] === "--body-file"
    ? (files[value] ?? readFileSync(value, "utf8"))
    : value;
}
/** A field the call sends, from its `--input` object or its `-f`/`-F` fields. */
function sentField(key: string): string | undefined {
  const value = sent?.[key];
  return typeof value === "string" ? value : fields[key];
}
const counts = fixtures.kept ?? { reviews: 0, comments: 0 };
const login = fixtures.login ?? "rig[bot]";
/** The pull request's URL: its object's, else one on the world's repository (rig-world.json). */
const url =
  pullField(pull, "url") ??
  `https://github.com/${fixtures.repo ?? RIG_WORLD.repository}/pull/${pull}`;

/** Resolve the live head at most once per call, for both PR reads and saved reviews. */
let head: string | undefined;
function currentHead(): string | undefined {
  if (local === undefined) return undefined;
  if (head === undefined) {
    const result = Bun.spawnSync([
      "git",
      `--git-dir=${run}/remote.git`,
      "rev-parse",
      "--verify",
      `refs/heads/${local.branch}`,
    ]);
    if (result.exitCode !== 0) {
      process.stderr.write(result.stderr);
      exit(1);
    }
    head = result.stdout.toString().trim();
  }
  return head;
}

// Refused HTTP calls must not update the fixture.
if ((route.status ?? 0) >= 400)
  refuse(route.status ?? 404, route.stdout, route.stderr ?? "", route.exit ?? 1);

let output: unknown = route.stdout ?? "";
if (body !== undefined) {
  const edited = pullOf();
  for (const object of objects())
    if (
      "body" in object &&
      (edited === undefined || !("number" in object) || object.number === edited)
    )
      object.body = body;
  kept = body;
}
if (route.keep === "review") {
  // GitHub's review: an event of APPROVE, REQUEST_CHANGES or COMMENT, or none (a pending review).
  const event =
    args[0] !== "pr"
      ? (sentField("event") ?? "").toUpperCase()
      : args.some((arg) => arg === "--approve" || arg === "-a")
        ? "APPROVE"
        : args.some((arg) => arg === "--request-changes" || arg === "-r")
          ? "REQUEST_CHANGES"
          : "COMMENT";
  const text = args[0] === "pr" ? prBody() : (sentField("body") ?? "");
  const states: Record<string, string> = {
    APPROVE: "APPROVED",
    REQUEST_CHANGES: "CHANGES_REQUESTED",
    COMMENT: "COMMENTED",
  };
  const state = states[event] ?? "PENDING";
  counts.reviews += 1;
  const id = 7001 + counts.reviews;
  const commit =
    (args[0] === "pr" ? undefined : sentField("commit_id")) ||
    (pullField(pull, "headRefOid") ?? "");
  const made = {
    id,
    node_id: `PRR_rig${id}`,
    user: { login, type: "Bot" },
    body: text,
    state,
    commit_id: commit,
    ...(state === "PENDING" ? {} : { submitted_at: at }),
    html_url: `${url}#pullrequestreview-${id}`,
    pull_request_url: url
      .replace("https://github.com/", "https://api.github.com/repos/")
      .replace("/pull/", "/pulls/"),
    author_association: "NONE",
  };
  for (const list of listsOf("reviews", pull)) list.push(made);
  for (const key of ["reviews", "latestReviews"] as const)
    for (const list of prViews(pull, key))
      list.push({ author: { login }, state, body: text, submittedAt: at, commit: { oid: commit } });
  output = args[0] === "pr" ? "" : made;
}
if (route.keep === "comment") {
  const text = args[0] === "pr" ? prBody() : (sentField("body") ?? "");
  counts.comments += 1;
  const id = 6000 + counts.comments;
  const made = {
    id,
    node_id: `IC_rig${id}`,
    user: { login, type: "Bot" },
    body: text,
    created_at: at,
    updated_at: at,
    html_url: `${url}#issuecomment-${id}`,
    author_association: "NONE",
  };
  for (const list of listsOf("comments", pull)) list.push(made);
  for (const list of prViews(pull, "comments"))
    list.push({ author: { login }, body: text, createdAt: at, url: made.html_url });
  output = args[0] === "pr" ? made.html_url : made;
}
if (body !== undefined || route.keep !== undefined)
  writeFileSync(`${run}/fixtures.json`, JSON.stringify({ ...fixtures, routes, kept: counts }));

/** Prints the status line and headers `gh api -i` prints, then nothing more. */
function include(status: number) {
  if (as === "gh" && args[0] === "api" && args.some((arg) => arg === "-i" || arg === "--include"))
    process.stdout.write(
      `HTTP/2.0 ${status} ${REASONS[status] ?? ""}\r\nContent-Type: application/json; charset=utf-8\r\nX-Github-Api-Version-Selected: 2022-11-28\r\n\r\n`
    );
}
/** gh's answer to an HTTP error: the body as GitHub sent it, unfiltered, then the message, and
 * the route's exit status (gh exits 1 on an HTTP error). */
function refuse(status: number, answer: unknown, message: string, code: number): never {
  include(status);
  if (answer !== undefined && answer !== "")
    process.stdout.write(typeof answer === "string" ? answer : JSON.stringify(answer));
  process.stderr.write(message);
  exit(code);
}
if (route.lookup === "review") {
  const id = Number(/\/reviews\/(\d+)/.exec(api?.endpoint ?? "")?.[1]);
  const found = listsOf("reviews", pull)
    .flat()
    .find(
      (review) =>
        typeof review === "object" && review !== null && "id" in review && review.id === id
    );
  if (found === undefined)
    refuse(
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
  output = found;
}
if (local !== undefined) {
  const withHead = (value: unknown): unknown => {
    if (value === null || typeof value !== "object" || !("headRefOid" in value)) return value;
    const sha = currentHead();
    return { ...value, headRefOid: sha, head: { sha, ref: local.branch } };
  };
  output = Array.isArray(output) ? output.map(withHead) : withHead(output);
}

// gh's `--json` picks the named fields of the answer, or of each object of a list: gh's own answer
// is the whole object, which the routes hold.
const jsonIndex = args.indexOf("--json");
if (jsonIndex >= 0 && typeof output === "object" && output !== null) {
  const wanted = (args[jsonIndex + 1] ?? "").split(",");
  const pick = (item: unknown) =>
    typeof item === "object" && item !== null && !Array.isArray(item)
      ? Object.fromEntries(Object.entries(item).filter(([field]) => wanted.includes(field)))
      : item;
  output = Array.isArray(output) ? output.map(pick) : pick(output);
}
let text = typeof output === "string" ? output : JSON.stringify(output);
if (args.includes("--slurp") && typeof output !== "string") text = `[${text}]`;
const jqIndex = args.findIndex((arg) => arg === "--jq" || arg === "-q");
const filter = jqIndex >= 0 ? args[jqIndex + 1] : undefined;
if (filter !== undefined) {
  const jq = Bun.spawnSync(["jq", "-r", filter], { stdin: new TextEncoder().encode(text) });
  text = jq.stdout.toString();
  if (jq.exitCode !== 0) {
    process.stderr.write(jq.stderr.toString());
    exit(1);
  }
}
include(route.status ?? 200);
if (text !== "") process.stdout.write(text.endsWith("\n") ? text : `${text}\n`);
if (route.stderr) process.stderr.write(route.stderr);
exit(route.exit ?? 0);
