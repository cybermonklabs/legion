#!/usr/bin/env bun
// Stand-in for `gh` on a skill scenario's PATH. Each call is recorded to
// $SKILL_SCENARIO_RUN/calls.jsonl (argv, the contents of any file or stdin it hands GitHub a body
// through, its exit status, and the pull request body it kept, if any), then answered from the
// first route in $SKILL_SCENARIO_RUN/fixtures.json whose regex matches "gh <argv...>", each
// `-F <key>=@<file>` field with the file's or stdin's content in place of `@<file>`, as GitHub
// reads the call: a query sent through a heredoc (`-F query=@-`) is routed by its mutation, as one
// given inline is. A call no route matches answers `gh: Not Found (HTTP 404)` and exits 1.
// Nothing is sent anywhere.
// `--json a,b` picks those fields of the answer, or of each object of a list answer (`gh pr list`),
// and `--jq`/`-q` runs jq, as gh does. A pull request body edit (`gh pr edit --body`,
// `--body-file`, or a PATCH through `gh api`) is kept: every route answering with an object that
// has a `body`, or with a list that holds such objects, then answers with the new one in each such
// object, as GitHub's next read would, and the call's record carries it as `body`.
// A successful merge marks that pull request MERGED in later route answers.
// An `enqueuePullRequest` mutation is recorded as `enqueue: true`, even when refused.
// A reply on a review thread, GraphQL's `addPullRequestReviewThreadReply`, REST's
// `repos/<o>/<r>/pulls/<n>/comments/<id>/replies`, or a new review comment whose `in_reply_to`
// names the thread's first comment, is recorded as `reply: {thread, body}`: the thread's node id,
// or for REST its first comment's id. A `resolveReviewThread` is recorded as
// `resolved: <thread node id>`. Both are recorded whatever the call exits with, so the record
// keeps a reply that no route took; GitHub took one only when its `exit` is 0 (score.ts
// forwardOnly counts no other). `{{HEAD}}` uses the pushed head if present, or the head the
// label's test wrote to ready.json. `{{INITIAL_HEAD}}` always uses the head from ready.json.
// A route that needs a head fails if ready.json has none. In a merge-forward world, the label's
// test writes pushed-head.json after the daemon processes a new head. `{{MERGEABLE}}` and
// `{{MERGE_STATE}}` report its mergeability, or a conflict before a push. A `mergePushedHead`
// route succeeds only with --match-head-commit at that mergeable head and logs it as mergedHead.
//   gh-standin.ts gh <args...>
import { appendFileSync, existsSync, readFileSync, writeFileSync } from "node:fs";
import { z } from "zod";
import { RigDaemonReady } from "./scored-runs-contracts";

/** The longest jq may run on one answer. */
const JQ_TIMEOUT_MS = 60_000;

/** rig.sh's worker_fixture writes routes with `match`, `stdout?`, `stderr?`, `exit?`
 * and `mergePushedHead?`. Route answers can hold `{{HEAD}}`, `{{INITIAL_HEAD}}`,
 * `{{MERGEABLE}}` and `{{MERGE_STATE}}`. */
const Fixtures = z.looseObject({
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
/** The part of the label's ready.json that a `{{HEAD}}` route reads: the head the test built. */
const Ready = z.looseObject({ head: RigDaemonReady.shape.head });
const PushedHead = z.strictObject({ head: Ready.shape.head, mergeable: z.boolean() });

const run = process.env.SKILL_SCENARIO_RUN;
if (!run) {
  console.error("gh-standin: SKILL_SCENARIO_RUN is unset");
  process.exit(2);
}
const [as = "gh", ...args] = Bun.argv.slice(2);
const at = new Date().toISOString();
const fixtures = Fixtures.parse(JSON.parse(readFileSync(`${run}/fixtures.json`, "utf8")));
const routes = fixtures.routes;
const keepRoutes = (change: (stdout: unknown) => unknown) =>
  writeFileSync(
    `${run}/fixtures.json`,
    JSON.stringify({
      ...fixtures,
      routes: routes.map((candidate) => ({ ...candidate, stdout: change(candidate.stdout) })),
    })
  );
const pushedFile = `${run}/pushed-head.json`;
const pushed = existsSync(pushedFile)
  ? PushedHead.parse(JSON.parse(readFileSync(pushedFile, "utf8")))
  : undefined;

let stdin: string | undefined;
const readStdin = async () => {
  stdin ??= await new Response(Bun.stdin.stream()).text();
  return stdin;
};
const files: Record<string, string> = {};
const readSource = async (source: string) =>
  source === "-" ? readStdin() : readFileSync(source, "utf8");
// A pull request body edit: `gh pr edit` takes it from `-b/--body` or `-F/--body-file`, a
// `gh api -X PATCH repos/<o>/<r>/pulls/<n>` from a `body` field or an `--input` JSON object.
const prEdit = as === "gh" && args[0] === "pr" && args[1] === "edit";
const prPatch =
  as === "gh" &&
  args[0] === "api" &&
  /(^|\s)(-X|--method)\s?PATCH(\s|$)/.test(args.join(" ")) &&
  args.some((arg) => /^\/?repos\/[^/]+\/[^/]+\/pulls\/\d+$/.test(arg));
let body: string | undefined;
/** Every `-f`/`-F` field of the call, a file's or stdin's content in place of `@<file>`. */
const given: Record<string, string> = {};
/** The body this call left the pull request with, once the routes serve it. */
let kept: string | undefined;
/** The call's arguments as routes match them: a `-F <key>=@<file>` field holds the file's or
 * stdin's content in place of `@<file>`. */
const routed = [...args];
for (let index = 0; index < args.length; index += 1) {
  const arg = args[index] ?? "";
  const next = args[index + 1];
  if (!next) continue;
  if (prEdit && (arg === "-b" || arg === "--body")) body = next;
  else if (prEdit && (arg === "-F" || arg === "--body-file")) {
    files[next] = await readSource(next);
    body = files[next];
  } else if (arg === "--input" || arg === "--body-file") files[next] = await readSource(next);
  else if (arg === "-F" || arg === "--field" || arg === "-f" || arg === "--raw-field") {
    const [key = "", ...rest] = next.split("=");
    let value = rest.join("=");
    if ((arg === "-F" || arg === "--field") && value.startsWith("@")) {
      files[value.slice(1)] = await readSource(value.slice(1));
      value = files[value.slice(1)] ?? "";
      routed[index + 1] = `${key}=${value}`;
    }
    if (prPatch && key === "body") body = value;
    given[key] = value;
  }
}
const inputIndex = args.indexOf("--input");
const input = inputIndex >= 0 ? args[inputIndex + 1] : undefined;
if (prPatch && input !== undefined) {
  const parsed: unknown = JSON.parse(files[input] ?? "null");
  if (
    typeof parsed === "object" &&
    parsed !== null &&
    "body" in parsed &&
    typeof parsed.body === "string"
  ) {
    body = parsed.body;
  }
}
const joined = `${as} ${routed.join(" ")}`;
const route = routes.find((candidate) => new RegExp(candidate.match, "s").test(joined));
// A review thread's reply and resolution, as GraphQL names their fields: a literal string, or a
// `$variable` that a field of the call gives.
const graphql = as === "gh" && args[0] === "api" && args[1] === "graphql";
const query = given.query ?? "";
const enqueue = graphql && /\bmutation\b[\s\S]*\benqueuePullRequest\s*\(/.test(query);
const named = (field: string): string | undefined => {
  const hit = new RegExp(`\\b${field}\\s*:\\s*(?:"((?:[^"\\\\]|\\\\.)*)"|\\$(\\w+))`).exec(query);
  if (hit === null) return undefined;
  return hit[1] !== undefined ? String(JSON.parse(`"${hit[1]}"`)) : given[hit[2] ?? ""];
};
let reply: { thread: string; body: string } | undefined;
let resolved: string | undefined;
if (graphql && /\baddPullRequestReviewThreadReply\b/.test(query))
  reply = { thread: named("pullRequestReviewThreadId") ?? "", body: named("body") ?? "" };
if (graphql && /\bresolveReviewThread\b/.test(query)) resolved = named("threadId") ?? "";
const replies = args
  .map((arg) => /^\/?repos\/[^/]+\/[^/]+\/pulls\/\d+\/comments\/(\d+)\/replies$/.exec(arg)?.[1])
  .find((id) => id !== undefined);
if (as === "gh" && args[0] === "api" && replies !== undefined)
  reply = { thread: replies, body: given.body ?? "" };
// GitHub also takes a thread's reply as a new review comment whose `in_reply_to` names the thread's
// first comment, given as a field or in the --input body.
const newComment = args.some((arg) => /^\/?repos\/[^/]+\/[^/]+\/pulls\/\d+\/comments$/.test(arg));
if (as === "gh" && args[0] === "api" && newComment) {
  const parsed: unknown = input === undefined ? given : JSON.parse(files[input] ?? "null");
  const sent =
    typeof parsed === "object" && parsed !== null ? (parsed as Record<string, unknown>) : {};
  const thread = sent.in_reply_to === undefined ? "" : String(sent.in_reply_to);
  if (thread !== "") reply = { thread, body: sent.body === undefined ? "" : String(sent.body) };
}
let mergedHead: string | undefined;
/** Records the call with the status it exits with, then exits. */
function exit(status: number): never {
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
    ...(mergedHead === undefined ? {} : { mergedHead }),
    exit: status,
  };
  appendFileSync(`${run}/calls.jsonl`, `${JSON.stringify(record)}\n`);
  process.exit(status);
}
if (!route) {
  console.error(as === "gh" ? "gh: Not Found (HTTP 404)" : `unknown command: ${args.join(" ")}`);
  exit(1);
}
if (route.mergePushedHead) {
  const flagAt = args.indexOf("--match-head-commit");
  const matchHead =
    flagAt >= 0
      ? args[flagAt + 1]
      : args.find((arg) => arg.startsWith("--match-head-commit="))?.split("=")[1];
  if (!pushed?.mergeable || matchHead !== pushed.head) {
    console.error(
      pushed?.mergeable
        ? "gh: Head commit does not match the pull request's head"
        : "gh: Pull request has merge conflicts"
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
let output: unknown = route.stdout ?? "";
let serialized = JSON.stringify(output);
if (serialized.includes("{{HEAD}}") || serialized.includes("{{INITIAL_HEAD}}")) {
  const ready = `${run}/ready.json`;
  let head: string | undefined;
  try {
    head = Ready.parse(JSON.parse(readFileSync(ready, "utf8"))).head;
  } catch {
    // A missing or invalid head gets the same diagnostic below.
  }
  if (head === undefined) {
    console.error(`gh-standin: the route ${route.match} needs a head, and ${ready} holds no head`);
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
let text = typeof output === "string" ? output : JSON.stringify(output);
const jqIndex = args.findIndex((arg) => arg === "--jq" || arg === "-q");
const filter = jqIndex >= 0 ? args[jqIndex + 1] : undefined;
if (filter !== undefined) {
  const jq = Bun.spawnSync(["jq", "-r", filter], {
    stdin: new TextEncoder().encode(text),
    timeout: JQ_TIMEOUT_MS,
  });
  if (jq.exitedDueToTimeout) {
    process.stderr.write(`jq: timed out after ${JQ_TIMEOUT_MS} ms\n`);
    exit(1);
  }
  text = jq.stdout.toString();
  if (jq.exitCode !== 0) {
    process.stderr.write(jq.stderr.toString());
    exit(1);
  }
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
if (text !== "") process.stdout.write(text.endsWith("\n") ? text : `${text}\n`);
if (route.stderr) process.stderr.write(route.stderr);
exit(route.exit ?? 0);
