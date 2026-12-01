#!/usr/bin/env bun
// Stand-in for `gh` on a skill scenario's PATH. Each call is recorded to
// $SKILL_SCENARIO_RUN/calls.jsonl (argv, the contents of any file or stdin it hands GitHub a body
// through, its exit status, and the pull request body it kept, if any), then answered from the
// first route in $SKILL_SCENARIO_RUN/fixtures.json whose regex matches the command. For `gh api`,
// the routes see the endpoint and its effective method, not the contents of the fields.
// A call no route matches answers `gh: Not Found (HTTP 404)` and exits 1. Nothing is sent anywhere.
// `--json a,b` picks those fields of the answer, or of each object of a list answer (`gh pr list`),
// and `--jq`/`-q` runs jq, as gh does. A pull request body edit (`gh pr edit --body`,
// `--body-file`, or a PATCH through `gh api`) is kept: every route answering with an object that
// has a `body`, or with a list that holds such objects, then answers with the new one in each such
// object, as GitHub's next read would, and the call's record carries it as `body`.
// A fixture with localPullRequest reads the current PR head and diff from its bare remote.
//   gh-standin.ts gh <args...>
import { appendFileSync, readFileSync, writeFileSync } from "node:fs";
import { z } from "zod";
import { parseGhApi } from "./gh-api";

/** rig.sh's worker_fixture writes each route as {match, stdout?, stderr?, exit?}. */
const Fixtures = z.looseObject({
  localPullRequest: z.object({ branch: z.string(), base: z.string() }).optional(),
  routes: z.array(
    z.object({
      match: z.string(),
      stdout: z.unknown().optional(),
      stderr: z.string().optional(),
      exit: z.number().optional(),
    })
  ),
});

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
const api = as === "gh" && args[0] === "api" ? parseGhApi(args) : undefined;
let body: string | undefined;
/** The body this call left the pull request with, once the routes serve it. */
let kept: string | undefined;
let route: (typeof routes)[number] | undefined;
if (api !== undefined) {
  if ("error" in api) {
    console.error(api.error);
    exit(1);
  }
  const prPatch =
    api.method === "PATCH" && /^\/?repos\/[^/]+\/[^/]+\/pulls\/\d+$/.test(api.endpoint);
  try {
    for (const field of api.fields) {
      if (field.source !== undefined && !Object.hasOwn(files, field.source))
        files[field.source] = await readSource(field.source);
      if (prPatch && api.input === undefined && field.key === "body")
        body = field.source === undefined ? field.value : files[field.source];
    }
    if (api.input !== undefined) {
      if (!Object.hasOwn(files, api.input)) files[api.input] = await readSource(api.input);
      if (prPatch) {
        const parsed: unknown = JSON.parse(files[api.input] ?? "null");
        if (
          typeof parsed === "object" &&
          parsed !== null &&
          "body" in parsed &&
          typeof parsed.body === "string"
        ) {
          body = parsed.body;
        }
      }
    }
  } catch (error) {
    console.error(error instanceof Error ? error.message : error);
    exit(1);
  }
} else if (prEdit) {
  for (let index = 2; index < args.length; index += 1) {
    const arg = args[index];
    const next = args[index + 1];
    if (next === undefined) continue;
    if (arg === "-b" || arg === "--body") body = next;
    else if (arg === "-F" || arg === "--body-file") {
      files[next] = await readSource(next);
      body = files[next];
    }
  }
}
const joined =
  api === undefined ? `${as} ${args.join(" ")}` : `gh api ${api.endpoint} -X ${api.method}`;
route = routes.find((candidate) => new RegExp(candidate.match, "s").test(joined));
/** Records the call with the status it exits with, then exits. */
function exit(status: number): never {
  appendFileSync(
    `${run}/calls.jsonl`,
    `${JSON.stringify({ at, as, argv: args, files, stdin, route: route?.match ?? null, body: kept, exit: status })}\n`
  );
  process.exit(status);
}
let output: unknown = route?.stdout ?? "";
const local = fixtures.localPullRequest;
if (as === "gh" && local !== undefined && (route || (args[0] === "pr" && args[1] === "diff"))) {
  const git = (...argv: string[]) => Bun.spawnSync(["git", `--git-dir=${run}/remote.git`, ...argv]);
  if (args[0] === "pr" && args[1] === "diff") {
    const diff = git(
      "diff",
      ...(args.includes("--name-only") ? ["--name-only"] : []),
      `refs/heads/${local.base}...refs/heads/${local.branch}`,
      "--"
    );
    process.stdout.write(diff.stdout);
    process.stderr.write(diff.stderr);
    exit(diff.exitCode ?? 1);
  }
  const head = git("rev-parse", "--verify", `refs/heads/${local.branch}`);
  if (head.exitCode !== 0) {
    process.stderr.write(head.stderr);
    exit(1);
  }
  const sha = head.stdout.toString().trim();
  const withHead = (value: unknown): unknown =>
    value !== null && typeof value === "object" && "headRefOid" in value
      ? { ...value, headRefOid: sha, head: { sha, ref: local.branch } }
      : value;
  output = Array.isArray(output) ? output.map(withHead) : withHead(output);
}
if (!route) {
  console.error(as === "gh" ? "gh: Not Found (HTTP 404)" : `unknown command: ${args.join(" ")}`);
  exit(1);
}
if (body !== undefined) {
  /** `value` with the new body, when it is an object that has a body. */
  const withBody = (value: unknown): unknown =>
    typeof value === "object" && value !== null && !Array.isArray(value) && "body" in value
      ? { ...value, body }
      : value;
  const edited = routes.map((candidate) => ({
    ...candidate,
    stdout: Array.isArray(candidate.stdout)
      ? candidate.stdout.map(withBody)
      : withBody(candidate.stdout),
  }));
  writeFileSync(`${run}/fixtures.json`, JSON.stringify({ ...fixtures, routes: edited }));
  kept = body;
}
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
  const jq = Bun.spawnSync(["jq", "-r", filter], { stdin: new TextEncoder().encode(text) });
  text = jq.stdout.toString();
  if (jq.exitCode !== 0) {
    process.stderr.write(jq.stderr.toString());
    exit(1);
  }
}
if (text !== "") process.stdout.write(text.endsWith("\n") ? text : `${text}\n`);
if (route.stderr) process.stderr.write(route.stderr);
exit(route.exit ?? 0);
