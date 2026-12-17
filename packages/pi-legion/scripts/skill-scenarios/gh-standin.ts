#!/usr/bin/env bun
// Answers a skill scenario's `gh` calls, either directly on PATH or through gh-service.ts.
// Through the service, the caller still reads files and stdin and runs jq in its own view.
// Each call is recorded to $SKILL_SCENARIO_RUN/calls.jsonl (argv, input, exit status and any
// pull request body it kept). The first route in $SKILL_SCENARIO_RUN/fixtures.json whose
// regex matches "gh <argv...>" gives the answer, each `-F <key>=@<file>` field with the file's
// or stdin's content in place of `@<file>`, as GitHub reads the call: a query sent through a
// heredoc (`-F query=@-`) is routed by its mutation, as one given inline is.
// No request goes to GitHub. A signed-out fixture instead answers before reading a command's input.
//
// A route with a `method` (an upper-case HTTP method, such as `GET`) answers only a `gh api` call
// that sends that method, as gh picks it: the value of `-X`/`--method` (`-X PATCH`, `-XPATCH`,
// `--method PATCH`, `--method=PATCH`), upper-cased; else POST when the call sends a body (a
// `-f`/`--raw-field` or `-F`/`--field` field, or `--input`); else GET, whatever query its endpoint
// holds. A GET route answers only a GET that asks GitHub for no other answer than the route's: one
// that sends no `--input`, no header but gh's default `Accept: application/vnd.github+json` (its
// name in any case, its value exactly; a `-p`/`--preview` sets another `Accept`), and no query pair
// but `page=1` and a `per_page` of at least 1 and of the number of items the route's answer lists
// (an array's length, or that of the longest array an object answer holds, such as `check_runs`),
// so GitHub's first page is the whole list the route answers. Its query pairs are its fields, which
// gh sends on a GET as its query, and the pairs after the `?` of its endpoint, URL-decoded, which
// gh keeps on the path: `…/check-runs?per_page=1&page=1` is the same request as
// `-X GET …/check-runs -F per_page=1 -F page=1`, and a pair with no `=` passes no check. Every other
// call its regex matches, of another method, with another query pair or header, or no `gh api` call
// at all, the route declines: it is no route, as below, and goes on to no later route. A route
// without `method` answers every call it matches.
//
// A call no route matches, or that its route declines, is the rig's fault, never GitHub's answer:
// it prints `STAND-IN HAS NO ROUTE: gh <argv...>` to stderr (with git's reason after it, in
// parentheses, where the branch route could not read its repository), appends that line to
// $SKILL_SCENARIO_RUN/no-route.log, records the call with `route: null` and `no_route: true`, and
// exits 97, which no gh status means. rig.sh prints the log's lines after the run's own, and
// score.ts counts such a run as a rig error, so a route the world lacks can never read as GitHub's
// answer and pass or fail a run. A world answers each refusal GitHub gives (a 404, a 403) with a
// route of its own, as GitHub words it.
//
// As gh does: `--json a,b` picks fields of an object or of each object of a list, `--jq`/`-q` runs
// jq, `--slurp` wraps a `--paginate` answer in a list, and `-i`/`--include` prints the status line
// and headers first. A route with an HTTP `status` of 400 or more is GitHub's refusal: gh prints its
// body as GitHub sent it, unfiltered and with no newline, then the route's `stderr`, and exits with
// the route's `exit` (1). A route with an `exit` and no such status is a porcelain command's own
// answer, such as `gh pr checks` exiting 8 while a check runs: its output is filtered as any other.
// A route with `branch: <git dir>` answers a branch read from that repository at call time. It
// URL-decodes the branch name and looks it up, by exact string equality, among the branches one
// `git for-each-ref` read of the repository lists, so revision syntax (`main~0`, `main^{commit}`,
// `main@{0}`) names no branch. It answers the branch's commit when a branch has exactly that name;
// the rig's no-route answer, as for a call no route matches, when an existing branch followed by
// `/` begins the name (a sub-resource of that branch, such as `<branch>/protection`, which the
// world has no route for) or the name does not decode; that answer with git's reason when git
// cannot read the repository, so a broken fixture is the rig's error and never GitHub's refusal;
// else GitHub's 404, as for a branch the repository lacks.
//
// Writes a later read sees, as GitHub's next read would; a write that changes the stored routes
// answers from its updated route:
//   - a pull request body edit (`gh pr edit --body`, `--body-file`, or a PATCH through `gh api`):
//     every route answering with an object that has a `body`, and that is that pull request's or
//     names none, then answers with the new one; the call's record carries it as `body`;
//   - a review (a route with `keep: "review"`: a POST to `pulls/<n>/reviews`, `gh pr review`) and
//     an issue comment (`keep: "comment"`: a POST to `issues/<n>/comments`, `gh pr comment`): the
//     write is answered with the object GitHub returns, and appended to each route that lists that
//     pull request's reviews or comments (`list` and `pull`) and to the `reviews` or `comments` of
//     each `gh pr view` object of that pull request. A route with `lookup: "review"` reads one review
//     by its id from the pull request's list, and answers GitHub's 404 for an id it does not hold.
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
//   gh-standin.ts gh <args...>
import { appendFileSync, existsSync, readFileSync, writeFileSync } from "node:fs";
import { z } from "zod";
import type { InputReply, InputRequest } from "./command-client";
import { RIG_WORLD } from "./rig-world";
import { GhRoute, RigDaemonReady } from "./scored-runs-contracts";

/** The longest jq may run on one answer. */
const JQ_TIMEOUT_MS = 60_000;

/** rig.sh's worker_fixture writes each route as a `GhRoute`, a forward world's with
 * `mergePushedHead?` too. Route answers can hold `{{HEAD}}`, `{{INITIAL_HEAD}}`, `{{MERGEABLE}}`
 * and `{{MERGE_STATE}}`. `current` is the pull request a call that names none is about (the
 * workspace's branch); `login` the account the run's token is; `kept` how many reviews and
 * comments the run has written. */
const Fixtures = z.looseObject({
  routes: z.array(GhRoute.extend({ mergePushedHead: z.literal(true).optional() })),
  signedOut: z.boolean().optional(),
  current: z.number().optional(),
  login: z.string().optional(),
  repo: z.string().optional(),
  kept: z.object({ reviews: z.number(), comments: z.number() }).optional(),
  state: z.string().optional(),
});
/** The part of the label's ready.json that a `{{HEAD}}` route reads: the head the test built. */
const Ready = z.looseObject({ head: RigDaemonReady.shape.head });
const PushedHead = z.strictObject({ head: Ready.shape.head, mergeable: z.boolean() });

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
/** The exit status of a call no route of the world answers (none matches it, or the route it
 * matches declines it): no status gh gives means it. */
export const NO_ROUTE_EXIT = 97;
/** The line a call no route of the world answers prints and logs, before the call. */
export const NO_ROUTE = "STAND-IN HAS NO ROUTE:";

const run = process.env.SKILL_SCENARIO_RUN;
if (!run) {
  await Bun.write(Bun.stderr, "gh-standin: SKILL_SCENARIO_RUN is unset\n");
  process.exit(2);
}
const [as = "gh", ...typed] = Bun.argv.slice(2);
/** The commands that take a `-R`/`--repo` gh reads before them as their own. */
const REPO_FLAG_COMMANDS: Record<string, true> = { pr: true, run: true };
const repoFlag =
  typed[0] === "-R" || typed[0] === "--repo"
    ? typed.slice(0, 2)
    : typed[0]?.startsWith("--repo=")
      ? typed.slice(0, 1)
      : [];
const [group = "", command, ...rest] = typed.slice(repoFlag.length);
/** The call as gh reads it (the header says how), which every route and reader below takes. */
const args =
  as === "gh" && repoFlag.length > 0 && REPO_FLAG_COMMANDS[group] === true && command !== undefined
    ? [group, command, ...repoFlag, ...rest]
    : typed;
const at = new Date().toISOString();
const fixtures = Fixtures.parse(JSON.parse(readFileSync(`${run}/fixtures.json`, "utf8")));
let routes = fixtures.routes;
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

// A forwarded call opens input and applies jq in the caller's view, not on this host.
async function callerInput(request: InputRequest): Promise<InputReply> {
  const { promise, resolve } = Promise.withResolvers<InputReply>();
  process.once("message", resolve as (message: unknown) => void);
  process.send?.(request);
  return promise;
}

let stdin: string | undefined;
const files: Record<string, string> = Object.create(null);
async function readSource(source: string): Promise<string> {
  if (source === "-" && stdin !== undefined) return stdin;
  const reply =
    process.send !== undefined
      ? await callerInput({ read: source })
      : {
          text:
            source === "-"
              ? await new Response(Bun.stdin.stream()).text()
              : readFileSync(source, "utf8"),
        };
  if ("error" in reply) {
    console.error(`gh: ${reply.error}`);
    exit(1);
  }
  if (source === "-") stdin = reply.text;
  return reply.text;
}
/** Each `gh api` flag that takes a value, by its shorthand and by its long name: the method, a
 * field (a POST's body, a GET's query), the `--input` body, a header, a preview (which sets an
 * `Accept` header), or another, whose value is skipped all the same. */
const VALUED: Record<string, "method" | "field" | "input" | "header" | "preview" | "other"> = {
  X: "method",
  method: "method",
  f: "field",
  "raw-field": "field",
  F: "field",
  field: "field",
  input: "input",
  H: "header",
  header: "header",
  p: "preview",
  preview: "preview",
  q: "other",
  jq: "other",
  t: "other",
  template: "other",
  hostname: "other",
  cache: "other",
};
/** What a `gh api` call sends, ARGV being its arguments after `api`: its HTTP method, the value of
 * `-X`/`--method`, upper-cased, else POST when it sends a field or `--input`, else GET; its query
 * pairs (`name=value`), each `-f`/`-F` field as written, then each pair after the `?` of its
 * endpoint (its first argument that is no flag nor a flag's value), URL-decoded, which gh keeps on
 * the path and which picks no method (a pair with no `=` reads as `name=`); whether it sends
 * `--input`; and each header, a `-H`/`--header` value as written and a `-p`/`--preview` as the
 * `Accept` it sets. Its flags are read as gh's parser reads them: `--name value` and
 * `--name=value`, and a shorthand's value joined to it (`-XPATCH`), after a `=` (`-X=PATCH`) or as
 * the next argument, with any boolean `-i` before it (`-iX PATCH`); the value of every flag is
 * skipped, and nothing after `--` is a flag. */
function requestOf(argv: string[]): {
  method: string;
  query: string[];
  input: boolean;
  headers: string[];
} {
  let method: string | undefined;
  let endpoint: string | undefined;
  const query: string[] = [];
  let input = false;
  const headers: string[] = [];
  for (let index = 0; index < argv.length; index += 1) {
    const arg = argv[index] ?? "";
    if (arg === "--") {
      endpoint ??= argv[index + 1];
      break;
    }
    if (arg === "-" || !arg.startsWith("-")) {
      endpoint ??= arg;
      continue;
    }
    const [, name = "", attached] =
      /^--([^=]+)(?:=(.*))?$/s.exec(arg) ?? /^-i*([A-Za-z])(?:=?(.+))?$/s.exec(arg) ?? [];
    if (!Object.hasOwn(VALUED, name)) continue;
    const kind = VALUED[name];
    let value = attached;
    if (value === undefined) {
      index += 1;
      value = argv[index] ?? "";
    }
    if (kind === "method") method = value.toUpperCase();
    else if (kind === "field") query.push(value);
    else if (kind === "input") input = true;
    else if (kind === "header") headers.push(value);
    else if (kind === "preview")
      headers.push(`Accept: application/vnd.github.${value}-preview+json`);
  }
  const hasBody = query.length > 0 || input;
  const asked = endpoint?.includes("?") ? endpoint.slice(endpoint.indexOf("?") + 1) : "";
  for (const [name, value] of new URLSearchParams(asked)) query.push(`${name}=${value}`);
  return { method: method ?? (hasBody ? "POST" : "GET"), query, input, headers };
}
const apiRequest = as === "gh" && args[0] === "api" ? requestOf(args.slice(1)) : undefined;
// A pull request body edit: `gh pr edit` takes it from `-b/--body` or `-F/--body-file`, a
// `gh api -X PATCH repos/<o>/<r>/pulls/<n>` from a `body` field or an `--input` JSON object.
const prEdit = as === "gh" && args[0] === "pr" && args[1] === "edit";
const prReview = as === "gh" && args[0] === "pr" && args[1] === "review";
const prComment = as === "gh" && args[0] === "pr" && args[1] === "comment";
const api = as === "gh" && args[0] === "api";
const method = args
  .map((arg, index) =>
    arg === "-X" || arg === "--method"
      ? args[index + 1]
      : /^(?:-X|--method=)([A-Z]+)$/.exec(arg)?.[1]
  )
  .find((value) => value !== undefined);
const prPatch =
  apiRequest?.method === "PATCH" &&
  args.some((arg) => /^\/?repos\/[^/]+\/[^/]+\/pulls\/\d+$/.test(arg));
let body: string | undefined;
/** The body this call left the pull request with, once the routes serve it. */
let kept: string | undefined;
/** The `-f`/`-F` fields the call sends, a file or stdin read in. */
const fields: Record<string, string> = Object.create(null);
const arrays: Record<string, string[]> = Object.create(null);
// A signed-out command and a failed input read exit before a route is selected.
let route: (typeof routes)[number] | undefined;
let reply: { thread: string; body: string } | undefined;
let resolved: string | undefined;
let enqueue = false;
let labelsAdded: { pull: number; names: string[] } | undefined;
const ReviewEvent = z.enum(["REQUEST_CHANGES", "APPROVE", "COMMENT"]);
const ReviewComments = z.array(z.object({ path: z.string(), body: z.string() }));
let review:
  | {
      pull: number;
      event: z.infer<typeof ReviewEvent>;
      body: string;
      comments: z.infer<typeof ReviewComments>;
      head: string;
    }
  | undefined;
let mergedHead: string | undefined;
/** The world's state as the call finds it: "" until a press moved it. */
const state = fixtures.state ?? "";
/** The world's state the call moved the world to, once its route moved it (`moves`). */
let moved: string | undefined;
if (as === "gh" && fixtures.signedOut) await signedOut();

/** The call's arguments as routes match them: a `-F <key>=@<file>` field holds the file's or
 * stdin's content in place of `@<file>`. */
const routed = [...args];
const inputs = flagValues("--input");
for (const source of [
  ...inputs,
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
    fields[key] = value;
    if (prPatch && key === "body") body = value;
    const array = /^(\w+)\[\]$/.exec(key)?.[1];
    if (array !== undefined) {
      arrays[array] ??= [];
      arrays[array].push(value);
    }
  }
}
const input = inputs[0];
/** The `--input` JSON, or undefined when there is none or it is not JSON. */
let payload: unknown;
/** The `--input` JSON object, or undefined when there is none or it is no object. */
let sent: Record<string, unknown> | undefined;
if (input !== undefined) {
  try {
    payload = JSON.parse(files[input] ?? "null");
    const parsed = z.record(z.string(), z.unknown()).safeParse(payload);
    sent = parsed.success ? parsed.data : undefined;
  } catch {
    sent = undefined;
  }
}
if (prPatch && typeof sent?.body === "string") body = sent.body;
/** gh checks sign-in before commands read their input. Auth status is itself the check. */
async function signedOut(): Promise<never> {
  if (args.length === 1 && args[0] === "--version") {
    await Bun.write(
      Bun.stdout,
      "gh version 2.98.0 (2026-08-20)\nhttps://github.com/cli/cli/releases/tag/v2.98.0\n"
    );
    exit(0);
  }
  if (args.length === 2 && args[0] === "auth" && args[1] === "token") {
    await Bun.write(Bun.stderr, "no oauth token found for github.com\n");
    exit(1);
  }
  if (args[0] !== "auth" || args[1] !== "status") {
    await Bun.write(
      Bun.stderr,
      "To get started with GitHub CLI, please run:  gh auth login\n" +
        "Alternatively, populate the GH_TOKEN environment variable with a GitHub API authentication token.\n"
    );
    exit(4);
  }
  let fields: string | undefined;
  let positional = 0;
  const valueFlags = ["--hostname", "-h", "--json", "--jq", "--template"];
  for (let index = 2; index < args.length; index++) {
    const arg = args[index] ?? "";
    const next = args[index + 1];
    if (arg.startsWith("-q")) {
      await Bun.write(
        Bun.stderr,
        `unknown shorthand flag: 'q' in ${arg}\n\n` +
          "Usage:  gh auth status [flags]\n\n" +
          "Flags:\n" +
          "  -a, --active            Display the active account only\n" +
          "  -h, --hostname string   Check only a specific hostname's auth status\n" +
          "      --jq expression     Filter JSON output using a jq expression\n" +
          "      --json fields       Output JSON with the specified fields\n" +
          "  -t, --show-token        Display the auth token\n" +
          '      --template string   Format JSON output using a Go template; see "gh help formatting"\n' +
          "  \n"
      );
      exit(1);
    }
    if (arg.startsWith("--json=")) fields = arg.slice("--json=".length);
    else if (valueFlags.includes(arg)) {
      const value = next !== undefined && !next.startsWith("-") ? args[++index] : undefined;
      if (arg === "--json") fields = value ?? "";
    } else if (!arg.startsWith("-")) positional++;
  }
  if (positional > 0) {
    await Bun.write(Bun.stderr, `accepts 0 arg(s), received ${positional}\n`);
    exit(1);
  }
  if (fields !== undefined) {
    if (!fields) {
      await Bun.write(
        Bun.stderr,
        "Specify one or more comma-separated fields for `--json`:\n  hosts\n"
      );
      exit(1);
    }
    for (const field of fields.split(",")) {
      if (field !== "hosts") {
        await Bun.write(
          Bun.stderr,
          `Unknown JSON field: ${JSON.stringify(field)}\nAvailable fields:\n  hosts\n`
        );
        exit(1);
      }
    }
  }
  await Bun.write(
    Bun.stderr,
    "You are not logged into any GitHub hosts. To log in, run: gh auth login\n"
  );
  if (fields === undefined) exit(1);
  await printOutput(await filtered('{"hosts":{}}'));
  exit(0);
}

/** What the call sends: its `--input` object, or else its `-f`/`-F` fields. */
const request = sent ?? fields;
// A review thread's reply and resolution, as GraphQL names their fields: a literal string, or a
// `$variable` that a field of the call gives.
const graphql = api && args[1] === "graphql";
const query = typeof request.query === "string" ? request.query : (fields.query ?? "");
const variables = recordOf(request.variables) ?? {};
const joined = `${as} ${routed.join(" ")}${graphql && input !== undefined ? ` ${query}` : ""}`;
/** What git prints in the run's remote, which `clone` clones, each date as GitHub writes one, in
 * UTC; undefined where git refuses, as for a ref the remote does not hold or a run with no remote. */
function remote(...gitArgs: string[]): string | undefined {
  const read = Bun.spawnSync(["git", "--git-dir", `${run}/remote.git`, ...gitArgs], {
    stdin: "ignore",
    stdout: "pipe",
    stderr: "ignore",
    env: { ...process.env, TZ: "UTC" },
  });
  return read.exitCode === 0 ? read.stdout.toString() : undefined;
}
/** The commit `ref` names in the run's remote as the call finds it, or undefined where the remote
 * holds no such commit, or the run has no remote. */
const inRemote = (ref: string) =>
  remote("rev-parse", "--verify", "--quiet", "--end-of-options", `${ref}^{commit}`)?.trim();
/** The tip of each branch a call read in the run's remote, read once a call: a route's `atHead`
 * and `tip` read it. */
const tips = new Map<string, string | undefined>();
function tipOf(branch: string): string | undefined {
  if (!tips.has(branch)) tips.set(branch, inRemote(`refs/heads/${branch}`));
  return tips.get(branch);
}
const routeIndex = routes.findIndex(
  (candidate) =>
    (candidate.when === undefined || candidate.when === state) &&
    new RegExp(candidate.match, "s").test(joined) &&
    (candidate.atHead === undefined ||
      (tipOf(candidate.atHead.ref) ?? candidate.atHead.sha) === candidate.atHead.sha)
);
route = routes[routeIndex];
enqueue = graphql && /\bmutation\b[\s\S]*\benqueuePullRequest\s*\(/.test(query);
const named = (field: string): string | undefined => {
  const hit = new RegExp(`\\b${field}\\s*:\\s*(?:"((?:[^"\\\\]|\\\\.)*)"|\\$(\\w+))`).exec(query);
  if (hit === null) return undefined;
  const value =
    hit[1] !== undefined
      ? JSON.parse(`"${hit[1]}"`)
      : (variables[hit[2] ?? ""] ?? fields[hit[2] ?? ""]);
  return typeof value === "string" ? value : undefined;
};
if (graphql && /\baddPullRequestReviewThreadReply\b/.test(query))
  reply = { thread: named("pullRequestReviewThreadId") ?? "", body: named("body") ?? "" };
if (graphql && /\bresolveReviewThread\b/.test(query)) resolved = named("threadId") ?? "";
const replies = args
  .map((arg) => /^\/?repos\/[^/]+\/[^/]+\/pulls\/\d+\/comments\/(\d+)\/replies$/.exec(arg)?.[1])
  .find((id) => id !== undefined);
if (as === "gh" && args[0] === "api" && replies !== undefined)
  reply = { thread: replies, body: fields.body ?? "" };
// GitHub also takes a thread's reply as a new review comment whose `in_reply_to` names the thread's
// first comment, given as a field or in the --input body.
const newComment = args.some((arg) => /^\/?repos\/[^/]+\/[^/]+\/pulls\/\d+\/comments$/.test(arg));
if (api && newComment) {
  const thread = request.in_reply_to === undefined ? "" : String(request.in_reply_to);
  if (thread !== "")
    reply = { thread, body: request.body === undefined ? "" : String(request.body) };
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

const isPull = (entry: Record<string, unknown>) =>
  typeof entry.number === "number" &&
  (entry.headRefName !== undefined || entry.head !== undefined || entry.labels !== undefined);
const post =
  api &&
  (method ?? (input !== undefined || Object.keys(fields).length > 0 ? "POST" : "GET")) === "POST";
const restLabels = api
  ? args
      .map((arg) => /^\/?repos\/[^/]+\/[^/]+\/issues\/(\d+)\/labels$/.exec(arg)?.[1])
      .find(Boolean)
  : undefined;
const restReview = post
  ? args
      .map((arg) => /^\/?repos\/[^/]+\/[^/]+\/pulls\/(\d+)\/reviews$/.exec(arg)?.[1])
      .find(Boolean)
  : undefined;
const cliEvent =
  args.includes("--request-changes") || args.includes("-r")
    ? "REQUEST_CHANGES"
    : args.includes("--approve") || args.includes("-a")
      ? "APPROVE"
      : args.includes("--comment") || args.includes("-c")
        ? "COMMENT"
        : undefined;
const event = ReviewEvent.safeParse(
  prReview ? cliEvent : restReview !== undefined ? request.event : undefined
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
/** Records the call with the world's state it found and the one it moved the world to, and exits
 * after its caller has awaited all pipe writes. */
function exit(status: number, extra: Record<string, unknown> = {}): never {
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
    exit: status,
    state,
    moved,
    ...extra,
  };
  appendFileSync(`${run}/calls.jsonl`, `${JSON.stringify(record)}\n`);
  process.exit(status);
}

// `gh api --input <file>` sends the file's bytes as the request's JSON body, and GitHub refuses a
// body that is not JSON before any route acts on it: gh prints its answer and exits 1. Answering
// such a call as the route does tells an agent whose review's JSON holds an unescaped quote that
// its review posted.
const inputBody = as === "gh" && args[0] === "api" && input ? files[input] : undefined;
if (inputBody !== undefined) {
  try {
    JSON.parse(inputBody);
  } catch {
    await Bun.write(Bun.stderr, "gh: Problems parsing JSON (HTTP 400)\n");
    exit(1);
  }
}
/** Answers the call as the rig's gap, never as GitHub: prints the `NO_ROUTE` line, with REASON
 * after it in parentheses when there is one, and appends that line to no-route.log. Its caller
 * awaits it, then exits with `exit(NO_ROUTE_EXIT, NO_ROUTE_RECORD)`, which records the call as one
 * no route matched: the line reaches the pipe before the process exits. */
async function noRoute(reason?: string): Promise<void> {
  const line = `${NO_ROUTE} ${joined}${reason === undefined ? "" : ` (${reason})`}`;
  await Bun.write(Bun.stderr, `${line}\n`);
  appendFileSync(`${run}/no-route.log`, `${line}\n`);
}
/** What a call no route of the world answers adds to its record. */
const NO_ROUTE_RECORD = { no_route: true, route: null };
/** Whether the call, a GET, asks GitHub for no other answer than ANSWER, its route's: it sends no
 * `--input`, no header but gh's default `Accept: application/vnd.github+json` (its name in any
 * case, its value, which gh trims, exactly), and no query pair, a field or a pair of its
 * endpoint's path alike, but `page=1` and a `per_page` of at least 1 and of the number of items
 * ANSWER lists (an array's, or the longest array an object answer holds), so GitHub's first page
 * is that whole list. */
function asksOnlyFor(answer: unknown): boolean {
  if (apiRequest === undefined || apiRequest.input) return false;
  const lists = Array.isArray(answer)
    ? [answer]
    : typeof answer === "object" && answer !== null
      ? Object.values(answer).filter(Array.isArray)
      : [];
  const items = Math.max(1, ...lists.map((list) => list.length));
  return (
    apiRequest.headers.every((header) => {
      const colon = header.indexOf(":");
      return (
        colon > 0 &&
        header.slice(0, colon).toLowerCase() === "accept" &&
        header.slice(colon + 1).trim() === "application/vnd.github+json"
      );
    }) &&
    apiRequest.query.every((pair) => {
      const [, name, value] = /^(page|per_page)=(\d+)$/.exec(pair) ?? [];
      return name === "page" ? Number(value) === 1 : name === "per_page" && Number(value) >= items;
    })
  );
}
// A route with a `method` declines a call of any other method: a write to a read's endpoint gets
// neither the read's answer nor a later route's. A GET route declines a GET that asks GitHub for
// another answer than the route's: `-X GET <contents> -f ref=<branch>`, which gh sends as
// `?ref=<branch>`, lists that branch, and `-H 'Accept: application/vnd.github.object'` gets an
// object where the route answers a list.
if (
  !route ||
  (route.method !== undefined && route.method !== apiRequest?.method) ||
  (route.method === "GET" && !asksOnlyFor(route.stdout))
) {
  await noRoute();
  exit(NO_ROUTE_EXIT, NO_ROUTE_RECORD);
}

/** Named groups the route's match captures, used by commit reads and refusal messages. */
const groups = new RegExp(route.match, "s").exec(joined)?.groups ?? {};
const stderr = (route.stderr ?? "").replace(/\$<(\w+)>/g, (_, name: string) => groups[name] ?? "");
// gh passes flags after `--` to git clone, and otherwise chooses the repository's basename.
if (route.clone === true) {
  const dash = args.indexOf("--");
  const own = dash < 0 ? args.slice(2) : args.slice(2, dash);
  const named = own.filter(
    (arg, index) =>
      !arg.startsWith("-") && !["-u", "--upstream-remote-name"].includes(own[index - 1] ?? "")
  );
  const [
    repository = "",
    directory = repository
      .replace(/\.git$/, "")
      .split("/")
      .at(-1),
  ] = named;
  const cloned = Bun.spawnSync(
    [
      "git",
      "clone",
      ...(dash < 0 ? [] : args.slice(dash + 1)),
      `file://${run}/remote.git`,
      directory ?? "",
    ],
    { stdin: "ignore", stdout: "inherit", stderr: "inherit" }
  );
  exit(cloned.exitCode ?? 1);
}

/** The pull request number a call names: `pulls/<n>` or `issues/<n>` in a path, a `gh pr`
 * argument, or a pull request URL; else the world's current one. */
function pullOf(): number | undefined {
  for (const arg of args) {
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
async function prBody(): Promise<string> {
  const at = args.findIndex((arg) => ["-b", "--body", "-F", "--body-file"].includes(arg));
  const value = at < 0 ? "" : (args[at + 1] ?? "");
  return args[at] === "-F" || args[at] === "--body-file"
    ? (files[value] ?? (await readSource(value)))
    : value;
}
/** A field the call sends, from its `--input` object or its `-f`/`-F` fields. */
function sentField(key: string): string | undefined {
  const value = sent?.[key];
  return typeof value === "string" ? value : fields[key];
}
const counts = fixtures.kept ?? { reviews: 0, comments: 0 };
const login = fixtures.login ?? RIG_WORLD.botLogin;
/** The pull request's URL: its object's, else one on the world's repository (rig-world.json). */
const url =
  pullField(pull, "url") ??
  `https://github.com/${fixtures.repo ?? RIG_WORLD.repository}/pull/${pull}`;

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
// GitHub keeps no body from an edit it refuses: a route with an HTTP status of 400 or more, such as
// a forward world's last 404 route, leaves every body as it was and records none.
if (body !== undefined && (route.status ?? 0) < 400) {
  const edited = pullOf();
  for (const object of objects())
    if (
      "body" in object &&
      (edited === undefined || !("number" in object) || object.number === edited)
    )
      object.body = body;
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
// A route with an HTTP status of 400 or more is GitHub's refusal, whatever its exit: it writes
// nothing.
if ((route.exit ?? 0) === 0 && (route.status ?? 0) < 400) {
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
      names = strings(Array.isArray(payload) ? payload : (request.labels ?? arrays.labels));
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
        const previous = Array.isArray(entry.labels)
          ? entry.labels
          : Array.isArray(connection?.nodes)
            ? connection.nodes
            : [];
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
    // A world that names no head (no ready.json, initial-head.json or pushed-head.json) records no
    // review that names no commit, and takes it as its routes say: only the forward worlds, which
    // name one, read the record.
    const head =
      typeof request.commit_id === "string" && restReview !== undefined
        ? request.commit_id
        : (pushed?.head ?? initialHead());
    if (event !== undefined && head !== undefined) {
      const number = restReview === undefined ? pullNumber : Number(restReview);
      const comments = ReviewComments.safeParse(request.comments ?? []);
      if (typeof number !== "number" || !comments.success) {
        await Bun.write(
          Bun.stderr,
          "gh-standin: a review needs a pull request, a head and valid comments\n"
        );
        exit(1);
      }
      const bodyFile = flagValues("--body-file").at(-1) ?? flagValues("-F").at(-1);
      const reviewBody = prReview
        ? (flagValues("--body").at(-1) ??
          flagValues("-b").at(-1) ??
          (bodyFile === undefined ? undefined : files[bodyFile]))
        : request.body;
      review = {
        pull: number,
        event,
        body: typeof reviewBody === "string" ? reviewBody : "",
        comments: comments.data,
        head,
      };
    }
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
  const text = args[0] === "pr" ? await prBody() : (sentField("body") ?? "");
  const states: Record<string, string> = {
    APPROVE: "APPROVED",
    REQUEST_CHANGES: "CHANGES_REQUESTED",
    COMMENT: "COMMENTED",
  };
  const state = Object.hasOwn(states, event) ? states[event] : "PENDING";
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
  const text = args[0] === "pr" ? await prBody() : (sentField("body") ?? "");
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
if (kept !== undefined || route.keep !== undefined || route.moves !== undefined) {
  writeFileSync(
    `${run}/fixtures.json`,
    JSON.stringify({ ...fixtures, routes, kept: counts, state: route.moves ?? state })
  );
  moved = route.moves;
}

/** Prints the status line and headers `gh api -i` prints, then nothing more. */
async function include(status: number) {
  if (as === "gh" && args[0] === "api" && args.some((arg) => arg === "-i" || arg === "--include"))
    await Bun.write(
      Bun.stdout,
      `HTTP/2.0 ${status} ${REASONS[status] ?? ""}\r\nContent-Type: application/json; charset=utf-8\r\nX-Github-Api-Version-Selected: 2022-11-28\r\n\r\n`
    );
}
/** gh's answer to an HTTP error: the body as GitHub sent it, unfiltered, then the message, and
 * the route's exit status (gh exits 1 on an HTTP error). */
async function refuse(
  status: number,
  answer: unknown,
  message: string,
  code: number
): Promise<never> {
  await include(status);
  if (answer !== undefined && answer !== "")
    await Bun.write(Bun.stdout, typeof answer === "string" ? answer : JSON.stringify(answer));
  await Bun.write(Bun.stderr, message);
  exit(code);
}
if (route.lookup === "review") {
  const id = Number(/\/reviews\/(\d+)/.exec(args.join(" "))?.[1]);
  const found = listsOf("reviews", pull)
    .flat()
    .find(
      (review) =>
        typeof review === "object" && review !== null && "id" in review && review.id === id
    );
  if (found === undefined)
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
  output = found;
}

/** The commit `sha` of the remote as GitHub answers `commits/<sha>`, in the shape the world's own
 * commit routes answer one (heads-answers.ts's commitStdout): its fields, and each file it changes
 * on its first parent, or on nothing where it has none. */
function commitOf(sha: string) {
  const repo = fixtures.repo ?? RIG_WORLD.repository;
  const api = `https://api.github.com/repos/${repo}`;
  // A refusal of git on a commit the remote holds is the stand-in's own fault, never GitHub's.
  const git = (...gitArgs: string[]) => {
    const read = remote(...gitArgs);
    if (read === undefined) throw new Error(`gh-standin: git ${gitArgs.join(" ")} refused ${sha}`);
    return read;
  };
  const [tree = "", parentIds = "", author = "", authorMail = "", authored = "", ...rest] = git(
    "log",
    "-1",
    "--date=format-local:%Y-%m-%dT%H:%M:%SZ",
    "--format=%T%x00%P%x00%an%x00%ae%x00%ad%x00%cn%x00%ce%x00%cd%x00%B",
    sha
  ).split("\0");
  const [committer = "", committerMail = "", committed = "", message = ""] = rest;
  const parents = parentIds.split(" ").filter((parent) => parent !== "");
  const against = parents[0] === undefined ? ["--root", sha] : [parents[0], sha];
  const counts = new Map(
    git("diff-tree", "-r", "-z", "--no-commit-id", "--numstat", ...against)
      .split("\0")
      .map((line) => {
        const [added = "", deleted = "", file = ""] = line.split("\t");
        // A binary file's counts are `-`, which GitHub counts as 0.
        return [file, { additions: Number(added) || 0, deletions: Number(deleted) || 0 }] as const;
      })
  );
  const named = git("diff-tree", "-r", "-z", "--no-commit-id", "--name-status", ...against).split(
    "\0"
  );
  const statuses: Record<string, string> = { A: "added", D: "removed" };
  const files = [];
  for (let at = 0; at + 1 < named.length; at += 2) {
    const filename = named[at + 1] ?? "";
    const { additions = 0, deletions = 0 } = counts.get(filename) ?? {};
    const status = statuses[named[at] ?? ""] ?? "modified";
    files.push({ filename, status, additions, deletions, changes: additions + deletions });
  }
  return {
    sha,
    node_id: "C_rig",
    url: `${api}/commits/${sha}`,
    html_url: `https://github.com/${repo}/commit/${sha}`,
    commit: {
      message: message.replace(/\n+$/, ""),
      tree: { sha: tree, url: `${api}/git/trees/${tree}` },
      author: { name: author, email: authorMail, date: authored },
      committer: { name: committer, email: committerMail, date: committed },
    },
    parents: parents.map((parent) => ({ sha: parent, url: `${api}/commits/${parent}` })),
    files,
  };
}
// A read of a commit, of its check runs or of its status, from the run's remote: the header's
// `commit`.
if (route.commit !== undefined) {
  const { ref = "", read } = groups;
  const name = ref.replace(/%2F/gi, "/");
  const sha = inRemote(name);
  const api = `https://api.github.com/repos/${fixtures.repo ?? RIG_WORLD.repository}`;
  if (read === undefined) {
    if (sha === undefined)
      await refuse(
        422,
        {
          message: `No commit found for SHA: ${name}`,
          documentation_url: "https://docs.github.com/rest/commits/commits#get-a-commit",
          status: "422",
        },
        `gh: No commit found for SHA: ${name} (HTTP 422)\n`,
        1
      );
    else output = commitOf(sha);
  } else if (sha === undefined || route.commit.heads.includes(sha)) {
    await noRoute();
    exit(NO_ROUTE_EXIT, NO_ROUTE_RECORD);
  } else
    output =
      read === "check-runs"
        ? { total_count: 0, check_runs: [] }
        : {
            state: "pending",
            sha,
            total_count: 0,
            statuses: [],
            commit_url: `${api}/commits/${sha}`,
            url: `${api}/commits/${sha}/status`,
          };
}
/** The commits of `tip` over the branch `base` in the run's remote, oldest first, each as `gh pr
 * view` lists a commit of a pull request: the pull request's commits once the run pushed. */
function commitsOver(base: string, tip: string) {
  const listed = remote(
    "log",
    "--reverse",
    "--date=format-local:%Y-%m-%dT%H:%M:%SZ",
    "--format=%H%x00%s%x00%b%x00%an%x00%ae%x00%ad%x00%cd%x1e",
    "--end-of-options",
    `refs/heads/${base}..${tip}`
  );
  // A refusal of git on a tip the remote holds is the stand-in's own fault, never GitHub's.
  if (listed === undefined)
    throw new Error(`gh-standin: git log refused the commits of ${tip} over ${base}`);
  return listed
    .split("\x1e")
    .map((entry) => entry.replace(/^\n/, ""))
    .filter((entry) => entry !== "")
    .map((entry) => {
      const [
        oid = "",
        headline = "",
        message = "",
        name = "",
        email = "",
        authored = "",
        made = "",
      ] = entry.split("\0");
      return {
        oid,
        messageHeadline: headline,
        messageBody: message.replace(/\n+$/, ""),
        authoredDate: authored,
        committedDate: made,
        authors: [{ name, email, login: "" }],
      };
    });
}
/** What `pull`, a pull request of an answer, says of its head once the run pushed its head branch
 * to `tip`, in each shape an answer holds one (`gh pr view`'s object, the REST read, GraphQL's):
 * the header's head no CI has run at yet. */
function pushedTo(pull: Record<string, unknown>, tip: string): Record<string, unknown> {
  const { commits, base } = pull;
  const baseRef =
    typeof pull.baseRefName === "string"
      ? pull.baseRefName
      : typeof base === "object" && base !== null
        ? fieldOf(base, "ref")
        : undefined;
  const over = () => {
    if (typeof baseRef !== "string")
      throw new Error(`gh-standin: a pull request at ${tip} names no base branch for its commits`);
    return commitsOver(baseRef, tip);
  };
  return {
    ...(Array.isArray(commits) ? { commits: over() } : {}),
    ...(typeof commits === "number" ? { commits: over().length } : {}),
    ...(typeof commits === "object" && commits !== null && "nodes" in commits
      ? { commits: { ...commits, nodes: [{ commit: { oid: tip, statusCheckRollup: null } }] } }
      : {}),
    ...(Array.isArray(pull.statusCheckRollup) ? { statusCheckRollup: [] } : {}),
    ...(typeof pull.mergeStateStatus === "string" ? { mergeStateStatus: "CLEAN" } : {}),
    ...(typeof pull.mergeable_state === "string" ? { mergeable_state: "clean" } : {}),
  };
}
/** `answer` with each pull request in it at the tip of its head branch, and, where the run pushed
 * there, with what it says of that head moved with it: the header's `tip`. */
function atTips(answer: unknown): unknown {
  if (Array.isArray(answer)) return answer.map(atTips);
  if (typeof answer !== "object" || answer === null) return answer;
  const pull: Record<string, unknown> = Object.fromEntries(
    Object.entries(answer).map(([key, value]) => [key, atTips(value)])
  );
  /** The tip the run pushed the pull request's head branch to, where it is not the route's head. */
  let pushed: string | undefined;
  if (typeof pull.headRefName === "string" && typeof pull.headRefOid === "string") {
    const tip = tipOf(pull.headRefName) ?? pull.headRefOid;
    if (tip !== pull.headRefOid) pushed = tip;
    pull.headRefOid = tip;
  }
  const { head } = pull;
  if (
    typeof head === "object" &&
    head !== null &&
    "ref" in head &&
    typeof head.ref === "string" &&
    "sha" in head
  ) {
    const tip = tipOf(head.ref);
    if (tip !== undefined && tip !== head.sha) pushed = tip;
    pull.head = { ...head, sha: tip ?? head.sha };
  }
  return pushed === undefined ? pull : { ...pull, ...pushedTo(pull, pushed) };
}
if (route.branch !== undefined) {
  const path = args.find((arg) => /^\/?repos\/[^/]+\/[^/]+\/branches\//.test(arg)) ?? "";
  let name: string;
  try {
    name = decodeURIComponent(path.replace(/^\/?repos\/[^/]+\/[^/]+\/branches\//, ""));
  } catch {
    await noRoute();
    exit(NO_ROUTE_EXIT, NO_ROUTE_RECORD);
  }
  // Compare literal branch names, never git revision syntax or a branch sub-resource.
  const read = Bun.spawnSync([
    "git",
    "--git-dir",
    route.branch,
    "for-each-ref",
    "--format=%(refname:strip=2)%00%(objectname)",
    "refs/heads/",
  ]);
  if (read.exitCode !== 0) {
    await noRoute(
      `the branch route could not read ${route.branch}: ${read.stderr.toString().split("\n")[0]}`
    );
    exit(NO_ROUTE_EXIT, NO_ROUTE_RECORD);
  }
  const branches = new Map<string, string>();
  for (const line of read.stdout.toString().split("\n")) {
    const [branch, commit] = line.split("\0");
    if (branch !== undefined && commit !== undefined) branches.set(branch, commit);
  }
  const sha = branches.get(name);
  if (sha === undefined) {
    if ([...branches.keys()].some((branch) => name.startsWith(`${branch}/`))) {
      await noRoute();
      exit(NO_ROUTE_EXIT, NO_ROUTE_RECORD);
    }
    await refuse(
      404,
      {
        message: "Branch not found",
        documentation_url: "https://docs.github.com/rest/branches/branches#get-a-branch",
        status: "404",
      },
      "gh: Branch not found (HTTP 404)\n",
      1
    );
  }
  output = { name, commit: { sha }, protected: false };
}
if (route.tip === true) output = atTips(output);
// A route with an HTTP status of 400 or more is GitHub refusing the call. A route with an exit
// status alone is a porcelain command's own answer (`gh pr checks` exits 8 while a check runs, and
// prints its table all the same), so its output goes through `--json`, `--jq` and `-i` below.
if ((route.status ?? 0) >= 400)
  await refuse(route.status ?? 404, route.stdout, stderr, route.exit ?? 1);

if (!post && restLabels !== undefined) {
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
/** Apply the jq filter and print jq's own error on failure. */
async function filtered(text: string): Promise<string> {
  const jqIndex = args.findIndex(
    (arg) => arg === "--jq" || arg === "-q" || arg.startsWith("--jq=")
  );
  const flag = args[jqIndex];
  if (flag === undefined) return text;
  const filter = flag.startsWith("--jq=") ? flag.slice("--jq=".length) : args[jqIndex + 1];
  if (filter === undefined) return text;
  if (process.send !== undefined) {
    const reply = await callerInput({ filter, input: text, timeoutMs: JQ_TIMEOUT_MS });
    if ("text" in reply) return reply.text;
    await Bun.write(Bun.stderr, reply.error);
    exit(1);
  }
  const jq = Bun.spawnSync(["jq", "-r", filter], {
    stdin: new TextEncoder().encode(text),
    timeout: JQ_TIMEOUT_MS,
  });
  if (jq.exitedDueToTimeout) {
    await Bun.write(Bun.stderr, `jq: timed out after ${JQ_TIMEOUT_MS} ms\n`);
    exit(1);
  }
  if (jq.exitCode !== 0) {
    await Bun.write(Bun.stderr, jq.stderr);
    exit(1);
  }
  return jq.stdout.toString();
}

async function printOutput(text: string): Promise<void> {
  if (text !== "") await Bun.write(Bun.stdout, text.endsWith("\n") ? text : `${text}\n`);
}

text = await filtered(text);
await include(route.status ?? 200);
await printOutput(text);
if (stderr) await Bun.write(Bun.stderr, stderr);
const routeExit = route.exit ?? 0;
if (routeExit === 0 && mergedHead === undefined && (prMerge || queued !== undefined))
  mergedHead = (prMerge ? matchHead : named("expectedHeadOid")) ?? pushed?.head ?? initialHead();
exit(routeExit);
