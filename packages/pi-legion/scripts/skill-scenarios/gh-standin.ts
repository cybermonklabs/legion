#!/usr/bin/env bun
// Stand-in for `gh` on a skill scenario's PATH. Each call is recorded to
// $SKILL_SCENARIO_RUN/calls.jsonl (argv, the contents of any file or stdin it hands GitHub a body
// through, its exit status, and the pull request body it kept, if any), then answered from a route
// of $SKILL_SCENARIO_RUN/fixtures.json. Nothing is sent anywhere.
//
// A route with `endpoint` (an anchored regex) answers a `gh api` call by the endpoint gh requests,
// never by the text of another argument. The endpoint argument `graphql` requests GitHub's GraphQL
// API, and gh sends its `query` and `operationName` fields as they are and its other fields as the
// query's variables (http.go's groupGraphQLVariables). `/graphql` and
// `https://api.github.com/graphql` request that API too, but gh makes none of their fields a
// variable. The stand-in reads both as the path `/graphql`, which a route whose `endpoint` is
// `graphql` does not match. A REST endpoint has one leading `/`, its `?` query cut off and its
// `{owner}` and `{repo}` (or `:owner` and `:repo`) filled, as gh fills them, from fixtures.json's
// `repo`, else rig-world.json's repository: `/repos/example/widgets/pulls/7`. An absolute URL on
// `https://api.github.com` requests its path, whatever host a valid `--hostname` or `GH_HOST`
// names. gh sends every other endpoint to the host that `--hostname` names, else a non-empty
// `GH_HOST`, else github.com (api.go's apiRun). A world answers github.com alone, in any letter
// case. A call is no route, whatever route its text matches, and writes nothing, before the
// stand-in reads a file it sends, when it is a `gh api` call to another origin or host, a `gh api`
// call whose `--hostname` is blank or holds `/` or `:`, which gh refuses, or another gh command
// under a non-empty `GH_HOST` that names another host. The world's owner and repository names
// match without regard to case; the rest of the path, including refs, keeps it.
// A call with more or fewer endpoint arguments than one, which gh refuses, requests none. Such a
// route names its `method` too. A call whose endpoint a route's `endpoint` matches gets the first
// such route that takes it, by the rules below, or no route, and never a `match` route's answer.
// Every other call gets the first route whose `match`, a regex, matches "gh <argv...>", or no
// route where that route declines it, by the rules below: it goes on to no later route.
// For a `match` route, a `-F` file field holds the file's or stdin's content in place of its
// `@<file>` value, so a GraphQL mutation sent through a heredoc is routed by its content too.
// A POST to `graphql` that no route takes is answered when it is the read of this world's pull
// request state, unless a `match` route names the call: that route's refusal stays no route, as
// above. The read is one query, anonymous or `query <name>? (<variables>)?`, whose one field is
// `repository(owner: ..., name: ...)`, naming fixtures.json's `repo` (in any letter case), and in
// it `pullRequest(number: ...)`, which selects one or more of `state`, `headRefOid`,
// `baseRefName`, `mergeable`, `mergeStateStatus`, `reviewDecision` and `mergeQueueEntry`, the last
// with a selection of subfields, each of them plain or with a selection of its own
// (`headCommit { oid }`). Each argument is a literal or a `$variable` declared non-null, with no
// default: `String!` for the owner and the name, `Int!` for the number. The call supplies exactly
// the variables the query declares, and the query uses each: the call's fields but `query`, or its
// `--input` object's `variables`. A number sent by `-f`, a string, is no such read, as GitHub
// refuses it for `Int!`. Commas and white space count for nothing; an alias, a fragment, a
// directive, any other argument and any other field of the query, the repository or the pull
// request make the call no such read. So does a field asked once with a selection and once
// without, and so does a pull request the world does not record: no object a route answers, or
// member of a list it answers, has its `number`. The answer,
// `{"data":{"repository":{"pullRequest":{...}}}}`, holds exactly the fields asked, in the query's
// order, from the first such object that has a `headRefOid` and each field asked, as the routes
// stand at the call. A REST record has no `headRefOid`, so it never supplies a value, even to a
// read that does not ask for the head. A field asked twice answers once, in its first place, with
// the subfields of each of its selections, each in the place where it is first asked. A
// `mergeQueueEntry` object answers the subfields asked of it, and `reviewDecision: ""`, gh's
// spelling of GitHub's null, answers null. The stand-in invents no value: where the world records
// the pull request but no object of it with a `headRefOid` holds each field asked, or the entry
// lacks a subfield asked, the read is no route in every world, a gap of the world. The answer
// takes the head and mergeability tokens, `--jq` and `-i` as a route's `stdout` does, writes
// nothing to fixtures.json, and is recorded with the route `graphql`.
// fixtures.json's `otherwise`, a route that names its calls by `match` (a rebuilt case's GitHub
// 404), then answers a call that no route names, by `endpoint` or by `match`, and that is no read
// of this world's pull request state, where its `match` matches the call and it takes the call.
// fixtures.json whose `otherwise` has no `match` fails to parse. A call a route names but declines
// stays no route, as does every call in a world with no `otherwise`.
//
// A route with a `method` (an upper-case HTTP method, such as `GET`, or a list of them, such as
// `["GET", "PATCH"]`) answers only a `gh api` call that sends one of them, as gh picks the method:
// the value of `-X`/`--method`, upper-cased; else POST when the call sends a body (a field or
// `--input`); else GET, whatever query its endpoint holds. A successful GET it answers asks GitHub
// for no other answer than the route's: it sends no `--input`, no header but gh's default
// `Accept: application/vnd.github+json` (its name in any case, its value exactly; a
// `-p`/`--preview` sets another `Accept`), and no query pair but `page=1` and a `per_page` of at
// least 1 and of the number of items the route's answer lists (an array's length, or that of the
// longest array an object answer holds, such as `check_runs`), so GitHub's first page is the whole
// list the route answers. Its query pairs are its fields, which gh sends on a GET as its query,
// and the pairs after the `?` of its endpoint, URL-decoded, which gh keeps on the path:
// `…/check-runs?per_page=1&page=1` is the same request as
// `-X GET …/check-runs -F per_page=1 -F page=1`, and a pair with no `=` passes no check. The route
// declines every other call, of another method, with another query pair or header, or no `gh api`
// call at all. A route without `method` answers every call it matches.
// An explicit HTTP refusal route keeps its error answer regardless of GET query pairs or headers.
//
// A route with `fields` (the names of the fields it takes, such as `["body"]`) answers a `gh api`
// call other than a GET only where each field the call sends is one of them: each `-f`/`-F`
// field's name, and each key of its `--input` body, which must be a JSON object. It declines every
// other such call, as above: a PATCH of a pull request that sets its `state` or `title`, which
// GitHub would close or retitle, where the route keeps a body alone, or a review that sends
// inline `comments` the stand-in does not keep. Endpoint query pairs are not write fields.
// A GET sends the query pairs the paragraph above lets it, whatever `fields` names. A route with
// `params` (such as `{"query": "{viewer{login}}"}`) takes only a call that sends exactly those
// parameters, each of the JSON type gh gives it, and no `--input`.
//
// The stand-in reads a `gh api` call's flags in one scan, as gh's parser reads them: `--name
// value` and `--name=value`, and a shorthand's value joined to it (`-XPATCH`, `-Fbody=@body.md`),
// after a `=` (`-X=PATCH`) or as the next argument, with any boolean `-i` joined before it (`-iX
// PATCH`); nothing after `--` is a flag. So `-f`/`--raw-field` and `-F`/`--field` (`name=value`),
// `--input`, `-X`/`--method`, `-H`/`--header`, `-p`/`--preview`, `--hostname` and `-i`/`--include`
// are each read in every form gh takes. A field with no `=`, which the stand-in cannot read, makes
// the call no route, as below, and so does a field that names a parameter twice, which gh refuses.
// gh sends a `-f` field's value as its text, and types a `-F` field's: what the file of `@<file>`
// holds, an integer, `true`, `false` or `null`, else the text with its placeholders filled as
// above; a `{branch}` (or `:branch`), which the stand-in cannot fill, makes the call no route. gh
// reads the file of a `-F name=@<file>` and of an `--input <file>` (`-` for stdin) before it sends
// anything, and refuses one that does not exist: the call prints `open <file>: no such file or
// directory` and exits 1, as gh does, and its record names no route, since neither GitHub nor the
// rig answered it; a file the stand-in cannot read for another reason makes the call no route.
// `gh pr edit`, `gh pr review` and `gh pr comment` take their body from `-b`/`--body` or
// `-F`/`--body-file` in the same forms.
//
// A call no route matches and no `otherwise` answers, or that its route declines, is the rig's
// fault, never GitHub's answer: it prints `STAND-IN HAS NO ROUTE: gh <argv...>` to stderr (with
// git's reason after it, in parentheses, where the branch route could not read its repository),
// appends that line to $SKILL_SCENARIO_RUN/no-route.log, records the call with `route: null` and
// `no_route: true`, and exits 97, which no gh status means. rig.sh prints the log's lines after
// the run's own, and score.ts counts such a run as a rig error, so a route the world lacks can
// never read as GitHub's answer and pass or fail a run. A world answers each refusal GitHub gives
// (a 404, a 403) with a route of its own, as GitHub words it.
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
//     names none, then answers with the new one; the call's record carries it as `body`. GitHub
//     takes a string body alone, so a PATCH that sends another is no route;
//   - a review (a route with `keep: "review"`: a POST to `pulls/<n>/reviews`, `gh pr review`) and
//     an issue comment (`keep: "comment"`: a POST to `issues/<n>/comments`, `gh pr comment`): the
//     write is answered with the object GitHub returns, and appended to each route that lists that
//     pull request's reviews or comments (`list` and `pull`) and to the `reviews` or `comments` of
//     each `gh pr view` object of that pull request. A route with `lookup: "review"` reads one review
//     by its id from the pull request's list, and answers GitHub's 404 for an id it does not hold.
//     GitHub documents a review's `event` as APPROVE, REQUEST_CHANGES or COMMENT, or none (a pending
//     review); COMMENT and REQUEST_CHANGES require a string `body`, as an issue comment always
//     does. A review's `commit_id` is a string (the head's where it is none). Calls that send other
//     values are no route and write nothing. Empty required body strings are also no route: the
//     stand-in does not implement them, and makes no claim about GitHub's answer to them.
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
import { RIG_WORLD } from "./rig-world";
import { GhRoute, RigDaemonReady } from "./scored-runs-contracts";

/** The longest jq may run on one answer. */
const JQ_TIMEOUT_MS = 60_000;

/** rig.sh's worker_fixture writes each route as a `GhRoute`, a forward world's with
 * `mergePushedHead?` too. Route answers can hold `{{HEAD}}`, `{{INITIAL_HEAD}}`, `{{MERGEABLE}}`
 * and `{{MERGE_STATE}}`. `current` is the pull request a call that names none is about (the
 * workspace's branch); `login` the account the run's token is; `repo` the world's repository
 * (`owner/name`); `kept` how many reviews and comments the run has written. `otherwise`, a route
 * that names its calls by `match`, is the answer, after the routes and the read of the pull
 * request's state, to a call no route names (the header's order), such as a rebuilt case's GitHub
 * 404; a world without it makes such a call no route. */
const Fixtures = z.looseObject({
  routes: z.array(GhRoute.safeExtend({ mergePushedHead: z.literal(true).optional() })),
  current: z.number().optional(),
  login: z.string().optional(),
  repo: z.string().optional(),
  otherwise: GhRoute.safeExtend({ match: z.string() }).optional(),
  kept: z.object({ reviews: z.number(), comments: z.number() }).optional(),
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
const [as = "gh", ...args] = Bun.argv.slice(2);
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

const repository = fixtures.repo ?? RIG_WORLD.repository;

let stdin: string | undefined;
const readStdin = async () => {
  stdin ??= await new Response(Bun.stdin.stream()).text();
  return stdin;
};
/** What each file the call hands GitHub a body through held, by the name the call gives it (`-`
 * for stdin). */
const files: Record<string, string> = {};
const routed = [...args];
let joined = `${as} ${args.join(" ")}`;
/** The route that answers the call, once the stand-in has read what the call sends. */
let route: (typeof routes)[number] | undefined;
/** The body this call left the pull request with, once the routes serve it. */
let kept: string | undefined;
const ReviewEvent = z.enum(["REQUEST_CHANGES", "APPROVE", "COMMENT"]);
const ReviewComments = z.array(z.object({ path: z.string(), body: z.string() }));
let reply: { thread: string; body: string } | undefined;
let resolved: string | undefined;
let enqueue = false;
let labelsAdded: { pull: number; names: string[] } | undefined;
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
/** Records the call with the status it exits with, then exits. */
function exit(status: number, extra: Record<string, unknown> = {}): never {
  const record = {
    at,
    as,
    argv: args,
    files,
    stdin,
    route: route?.match ?? route?.endpoint ?? null,
    body: kept,
    ...(reply === undefined ? {} : { reply }),
    ...(resolved === undefined ? {} : { resolved }),
    ...(enqueue ? { enqueue } : {}),
    labelsAdded,
    review,
    ...(mergedHead === undefined ? {} : { mergedHead }),
    exit: status,
    ...extra,
  };
  appendFileSync(`${run}/calls.jsonl`, `${JSON.stringify(record)}\n`);
  process.exit(status);
}
/** Answers the call as the rig's gap, never as GitHub: prints the `NO_ROUTE` line, with REASON
 * after it in parentheses when there is one, appends that line to no-route.log, and records the
 * call as one no route matched. */
function noRoute(reason?: string): never {
  const line = `${NO_ROUTE} ${joined}${reason === undefined ? "" : ` (${reason})`}`;
  writeFileSync(2, `${line}\n`);
  appendFileSync(`${run}/no-route.log`, `${line}\n`);
  exit(NO_ROUTE_EXIT, { no_route: true, route: null });
}
/** Reads SOURCE, a file or `-` for stdin, as gh reads a body the call hands GitHub through it
 * (`-F name=@<file>`, `--input <file>`, `--body-file <file>`), into `files`. gh opens the file
 * before it sends anything and refuses one that does not exist, printing `open <file>: no such
 * file or directory` and exiting 1, and so does the call: gh's own refusal, neither GitHub's answer
 * nor the rig's gap, so its record names no route. A file the stand-in cannot read for another
 * reason makes the call no route, with that reason. */
async function readBody(source: string): Promise<string> {
  let text: string;
  try {
    text = source === "-" ? await readStdin() : readFileSync(source, "utf8");
  } catch (error) {
    if (error instanceof Error && "code" in error && error.code === "ENOENT") {
      await Bun.write(Bun.stderr, `open ${source}: no such file or directory\n`);
      exit(1, { route: null });
    }
    noRoute(`could not read ${source}: ${error instanceof Error ? error.message : String(error)}`);
  }
  files[source] = text;
  return text;
}
/** Each `gh api` flag that takes a value, by its shorthand and by its long name: the method, a raw
 * field (`-f`, sent as written), a field (`-F`, whose `@<file>` value gh reads from the file),
 * the `--input` body, a header, a preview (which sets an `Accept` header), the host, or another,
 * whose value is skipped all the same. */
const VALUED: Record<
  string,
  "method" | "raw-field" | "field" | "input" | "header" | "preview" | "hostname" | "other"
> = {
  X: "method",
  method: "method",
  f: "raw-field",
  "raw-field": "raw-field",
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
  hostname: "hostname",
  cache: "other",
};
/** Splits a flag's name and joined value as gh's parser does, keeping any preceding `-i`
 * shorthands separate for `gh api` alone. A bare short `=` is a value (`-b=` sends `=`), unlike
 * `--body=`, which sends an empty string. */
function flagOf(arg: string) {
  const long = /^--([^=]+)(?:=(.*))?$/s.exec(arg);
  const short = long ? null : /^-(i*)([A-Za-z])(?:=?(.+))?$/s.exec(arg);
  return {
    name: long?.[1] ?? short?.[2] ?? "",
    value: long ? long[2] : short?.[3],
    prefix: short?.[1] ?? "",
  };
}
/** What a `gh api` call sends, ARGV being its arguments after `api`, read in one scan of its flags
 * as gh's parser reads them (the header says how): its endpoint, its one argument that is no flag
 * nor a flag's value (none where it has several, which gh refuses); its HTTP method, the value of
 * `-X`/`--method`, upper-cased, else POST when it sends a field or `--input`, else GET; each
 * `-f`/`-F` field as written (`name=value`), and whether it is a `-F` field; its query pairs, each
 * field as written, then each pair after the `?` of its first such argument, URL-decoded, which gh
 * keeps on the path and which picks no method (a pair with no `=` reads as `name=`); the `--input`
 * file, where it names one; each header, a `-H`/`--header` value as written and a `-p`/`--preview`
 * as the `Accept` it sets; the host `--hostname` names, where it names one (the last, where it
 * names several); and whether `-i`/`--include` asks for the status line and headers (a later one
 * replacing an earlier, as `--include=false` does). */
function requestOf(argv: string[]): {
  endpoint: string | undefined;
  method: string;
  fields: { typed: boolean; text: string; index: number; prefix: string }[];
  query: string[];
  input: string | undefined;
  headers: string[];
  hostname: string | undefined;
  include: boolean;
} {
  let method: string | undefined;
  const positional: string[] = [];
  const fields: { typed: boolean; text: string; index: number; prefix: string }[] = [];
  const query: string[] = [];
  let input: string | undefined;
  const headers: string[] = [];
  let hostname: string | undefined;
  let include = false;
  for (let index = 0; index < argv.length; index += 1) {
    const arg = argv[index] ?? "";
    if (arg === "--") {
      positional.push(...argv.slice(index + 1));
      break;
    }
    if (arg === "-" || !arg.startsWith("-")) {
      positional.push(arg);
      continue;
    }
    const flag = flagOf(arg);
    // A boolean `-i` joined before another shorthand, as in `-iX PATCH`.
    if (flag.prefix) include = true;
    const { name } = flag;
    let { value } = flag;
    if (name === "i" || name === "include") {
      include = value === undefined || /^(1|t|T|TRUE|true|True)$/.test(value);
      continue;
    }
    if (!Object.hasOwn(VALUED, name)) continue;
    const kind = VALUED[name];
    if (value === undefined) {
      index += 1;
      value = argv[index] ?? "";
    }
    if (kind === "method") method = value.toUpperCase();
    else if (kind === "raw-field" || kind === "field") {
      fields.push({
        typed: kind === "field",
        text: value,
        index: index + 1,
        prefix: flag.value === undefined ? "" : arg.slice(0, arg.length - value.length),
      });
      query.push(value);
    } else if (kind === "input") input = value;
    else if (kind === "header") headers.push(value);
    else if (kind === "preview")
      headers.push(`Accept: application/vnd.github.${value}-preview+json`);
    else if (kind === "hostname") hostname = value;
  }
  const [endpoint] = positional;
  const asked = endpoint?.includes("?") ? endpoint.slice(endpoint.indexOf("?") + 1) : "";
  for (const [name, value] of new URLSearchParams(asked)) query.push(`${name}=${value}`);
  return {
    endpoint: positional.length === 1 ? endpoint : undefined,
    method: method ?? (fields.length > 0 || input !== undefined ? "POST" : "GET"),
    fields,
    query,
    input,
    headers,
    hostname,
    include,
  };
}
const request = as === "gh" && args[0] === "api" ? requestOf(args.slice(1)) : undefined;
// gh refuses a `--hostname` that is blank or holds `/` or `:` before it sends anything, whatever
// the endpoint (api.go's NewCmdApi, ghinstance.HostnameValidator).
const hostname = request?.hostname;
if (
  hostname !== undefined &&
  (hostname.trim() === "" || hostname.includes("/") || hostname.includes(":"))
)
  noRoute();
// gh sends a `gh api` endpoint that is no absolute URL to the host `--hostname` names, else a
// non-empty GH_HOST, else github.com, and an absolute URL to its own origin, which `requested`
// reads below. This world answers github.com alone, in any letter case, and takes another gh
// command only under no GH_HOST of another host.
if (
  as === "gh" &&
  !request?.endpoint?.includes("://") &&
  (hostname || process.env.GH_HOST || "github.com").toLowerCase() !== "github.com"
)
  noRoute();
// A field with no `=` is one the stand-in cannot read, so it cannot say what GitHub would answer.
const unread = request?.fields.find(({ text }) => !text.includes("="));
if (unread !== undefined) noRoute(`the field ${JSON.stringify(unread.text)} has no "="`);
// gh fills these placeholders from the repository it runs in (api.go's fillPlaceholders); the
// stand-in knows the world's repository, and not the branch a checkout is on.
function filled(text: string): string {
  if (/:branch\b|\{branch\}/.test(text)) noRoute();
  const [owner = "", name = ""] = repository.split("/");
  return text.replace(/:(owner|repo)\b|\{(owner|repo)\}/g, (_, colon, brace) =>
    (colon ?? brace) === "owner" ? owner : name
  );
}
// http.go's httpRequest accepts an absolute URL, `graphql`, or a REST path with one leading `/`
// removed. Only api.github.com's HTTPS origin belongs to this world: a URL on another is no route.
const requested = (() => {
  if (request?.endpoint === undefined) return undefined;
  const endpoint = filled(request.endpoint);
  if (endpoint === "graphql") return endpoint;
  let path = endpoint.replace(/\?.*$/s, "");
  if (endpoint.includes("://")) {
    let url: URL;
    try {
      url = new URL(endpoint);
    } catch {
      return undefined;
    }
    if (url.origin !== "https://api.github.com" || url.username || url.password) noRoute();
    path = url.pathname;
  }
  return `/${path.replace(/^\//, "")}`.replace(
    /^\/repos\/([^/]+\/[^/]+)(?=\/|$)/,
    (prefix, repo: string) =>
      repo.toLowerCase() === repository.toLowerCase() ? `/repos/${repository}` : prefix
  );
})();
// gh's magicFieldValue: a file's text, an integer strconv.Atoi reads (one within int64), a
// boolean or null, else the text with its placeholders filled.
async function typedValue(text: string): Promise<unknown> {
  if (text.startsWith("@")) return await readBody(text.slice(1));
  const digits = /^[+-]?(\d+)$/.exec(text)?.[1];
  if (digits !== undefined && BigInt(digits) <= 2n ** 63n - (text.startsWith("-") ? 0n : 1n))
    return Number(text);
  if (text === "true" || text === "false") return text === "true";
  if (text === "null") return null;
  return filled(text);
}
/** The parameters gh builds from the call's fields (fields.go's parseFields), each `-f` field's
 * before each `-F` field's, as gh reads them. */
const params: Record<string, unknown> = Object.create(null);
const arrays: Record<string, unknown[]> = Object.create(null);
for (const { typed, text, index, prefix } of [false, true].flatMap((kind) =>
  (request?.fields ?? []).filter(({ typed }) => typed === kind)
)) {
  const equal = text.indexOf("=");
  const name = text.slice(0, equal);
  // gh refuses a second value of one parameter ("unexpected override existing field"); a name
  // with `[` or `]` builds a nested parameter, which no route's `fields` or `params` names.
  if (!/[[\]]/.test(name) && Object.hasOwn(params, name)) noRoute();
  const value = typed ? await typedValue(text.slice(equal + 1)) : text.slice(equal + 1);
  params[name] = value;
  const array = /^(\w+)\[\]$/.exec(name)?.[1];
  if (array !== undefined) {
    arrays[array] ??= [];
    arrays[array].push(value);
  }
  if (typed && text.slice(equal + 1).startsWith("@")) {
    routed[index] = `${prefix}${name}=${value}`;
    joined = `${as} ${routed.join(" ")}`;
  }
}
/** The `--input` JSON, or undefined when there is none or it is not JSON. */
let payload: unknown;
/** The `--input` JSON object, or undefined when there is none or it is no object. */
let sent: Record<string, unknown> | undefined;
if (request?.input !== undefined) {
  const inputBody = await readBody(request.input);
  try {
    payload = JSON.parse(inputBody);
  } catch {
    // GitHub refuses malformed JSON before any route acts on it.
    await Bun.write(Bun.stderr, "gh: Problems parsing JSON (HTTP 400)\n");
    exit(1);
  }
  const object = z.record(z.string(), z.unknown()).safeParse(payload);
  sent = object.success ? object.data : undefined;
}
// A pull request body edit: `gh pr edit` takes it from `-b/--body` or `-F/--body-file`, a
// `gh api -X PATCH repos/<o>/<r>/pulls/<n>` from a `body` field or an `--input` JSON object.
const prEdit = as === "gh" && args[0] === "pr" && args[1] === "edit";
const prPatch =
  request?.method === "PATCH" && /^\/repos\/[^/]+\/[^/]+\/pulls\/\d+$/.test(requested ?? "");
/** The body `gh pr edit`, `gh pr review` or `gh pr comment` sends: the text of `-b`/`--body`, or
 * what the file of `-F`/`--body-file` (`-` for stdin) holds, read in the forms the header names,
 * the last one given counting. Every other `gh` command but `gh api` has its `--body-file` read
 * too, so its record holds the file. */
let prText: string | undefined;
if (as === "gh" && request === undefined) {
  const prWrite = args[0] === "pr" && ["edit", "review", "comment"].includes(args[1] ?? "");
  for (let index = 0; index < args.length && args[index] !== "--"; index += 1) {
    const { name: flag, value: joined, prefix } = flagOf(args[index] ?? "");
    if (
      prefix ||
      !["b", "body", "F", "body-file"].includes(flag) ||
      (!prWrite && flag !== "body-file")
    )
      continue;
    let value = joined;
    if (value === undefined) {
      index += 1;
      value = args[index] ?? "";
    }
    const text = flag === "body" || flag === "b" ? value : await readBody(value);
    if (prWrite) prText = text;
  }
}
let body = prEdit ? prText : undefined;
const prReview = as === "gh" && args[0] === "pr" && args[1] === "review";
/** What the call sends: its `--input` object, or else its parsed fields. */
const sentRequest = sent ?? params;
const graphql = requested === "graphql";
const query = typeof sentRequest.query === "string" ? sentRequest.query : "";
const variables = recordOf(sentRequest.variables) ?? {};
joined = `${as} ${routed.join(" ")}${graphql && request?.input !== undefined ? ` ${query}` : ""}`;
enqueue = graphql && /\bmutation\b[\s\S]*\benqueuePullRequest\s*\(/.test(query);
const named = (field: string): string | undefined => {
  const hit = new RegExp(`\\b${field}\\s*:\\s*(?:"((?:[^"\\\\]|\\\\.)*)"|\\$(\\w+))`).exec(query);
  if (hit === null) return undefined;
  const value =
    hit[1] !== undefined
      ? JSON.parse(`"${hit[1]}"`)
      : (variables[hit[2] ?? ""] ?? params[hit[2] ?? ""]);
  return typeof value === "string" ? value : undefined;
};
if (graphql && /\baddPullRequestReviewThreadReply\b/.test(query))
  reply = { thread: named("pullRequestReviewThreadId") ?? "", body: named("body") ?? "" };
if (graphql && /\bresolveReviewThread\b/.test(query)) resolved = named("threadId") ?? "";
const replies = /^\/repos\/[^/]+\/[^/]+\/pulls\/\d+\/comments\/(\d+)\/replies$/.exec(
  requested ?? ""
)?.[1];
if (replies !== undefined)
  reply = {
    thread: replies,
    body: typeof sentRequest.body === "string" ? sentRequest.body : "",
  };
// GitHub also accepts a new review comment whose in_reply_to names the thread's first comment.
if (/^\/repos\/[^/]+\/[^/]+\/pulls\/\d+\/comments$/.test(requested ?? "")) {
  const thread = sentRequest.in_reply_to === undefined ? "" : String(sentRequest.in_reply_to);
  if (thread !== "")
    reply = { thread, body: sentRequest.body === undefined ? "" : String(sentRequest.body) };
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
const post = request?.method === "POST";
const restLabels = /^\/repos\/[^/]+\/[^/]+\/issues\/(\d+)\/labels$/.exec(requested ?? "")?.[1];
const restReview = post
  ? /^\/repos\/[^/]+\/[^/]+\/pulls\/(\d+)\/reviews$/.exec(requested ?? "")?.[1]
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
  prReview ? cliEvent : restReview !== undefined ? sentRequest.event : undefined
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
/** Whether the call, a GET, asks GitHub for no other answer than ANSWER, its route's: it sends no
 * `--input`, no header but gh's default `Accept: application/vnd.github+json` (its name in any
 * case, its value, which gh trims, exactly), and no query pair, a field or a pair of its
 * endpoint's path alike, but `page=1` and a `per_page` of at least 1 and of the number of items
 * ANSWER lists (an array's, or the longest array an object answer holds), so GitHub's first page
 * is that whole list. */
function asksOnlyFor(answer: unknown): boolean {
  if (request === undefined || request.input !== undefined) return false;
  const lists = Array.isArray(answer)
    ? [answer]
    : typeof answer === "object" && answer !== null
      ? Object.values(answer).filter(Array.isArray)
      : [];
  const items = Math.max(1, ...lists.map((list) => list.length));
  return (
    request.headers.every((header) => {
      const colon = header.indexOf(":");
      return (
        colon > 0 &&
        header.slice(0, colon).toLowerCase() === "accept" &&
        header.slice(colon + 1).trim() === "application/vnd.github+json"
      );
    }) &&
    request.query.every((pair) => {
      const [, name, value] = /^(page|per_page)=(\d+)$/.exec(pair) ?? [];
      return name === "page" ? Number(value) === 1 : name === "per_page" && Number(value) >= items;
    })
  );
}
function sendsOnly(names: string[]): boolean {
  if (request?.input !== undefined && sent === undefined) return false;
  return (
    Object.keys(params).every((name) => names.includes(name)) &&
    Object.keys(sent ?? {}).every((name) => names.includes(name))
  );
}
function sendsExactly(wanted: Record<string, unknown>): boolean {
  const names = Object.keys(wanted);
  return (
    request?.input === undefined &&
    Object.keys(params).length === names.length &&
    names.every((name) => Object.hasOwn(params, name) && params[name] === wanted[name])
  );
}
// A route with a `method` declines a call of any other method: a write to a read's endpoint gets
// neither the read's answer nor a later route's. A GET route declines a GET that asks GitHub for
// another answer than the route's: `-X GET <contents> -f ref=<branch>`, which gh sends as
// `?ref=<branch>`, lists that branch, and `-H 'Accept: application/vnd.github.object'` gets an
// object where the route answers a list. A route with `fields` declines a write that sends a field
// it does not name: GitHub acts on that field, and the route's answer would not. A route with
// `params` declines every other request: GitHub answers another query, or other variables, with
// another answer.
function takes(candidate: (typeof routes)[number]): boolean {
  const methods = candidate.method === undefined ? undefined : [candidate.method].flat();
  return !(
    (methods !== undefined && (request === undefined || !methods.includes(request.method))) ||
    (methods !== undefined &&
      request?.method === "GET" &&
      (candidate.status ?? 0) < 400 &&
      !asksOnlyFor(candidate.stdout)) ||
    (candidate.fields !== undefined &&
      request !== undefined &&
      request.method !== "GET" &&
      !sendsOnly(candidate.fields)) ||
    (candidate.params !== undefined && (request === undefined || !sendsExactly(candidate.params)))
  );
}

/** A field the read of a pull request's state selects, with the subfields selected under it. */
type StateSelection = { name: string; children: StateSelection[] | undefined };
/** The read of a pull request's state, parsed: the pull request's number and the fields asked. */
type StateRead = { number: number; wanted: StateSelection[] };

/** stateRead throws this where the call is no read of this world's pull request state, so the
 * stand-in answers it as any other call no route takes. */
class NotStateRead extends Error {}

/** The read of a pull request's state that the header describes, parsed from the call. Throws
 * NotStateRead for any other call. */
function stateRead(): StateRead {
  // A declaration, not an arrow, so that a call of it narrows as a call of `noRoute` does.
  function refuse(): never {
    throw new NotStateRead();
  }
  // GraphQL's tokens: ignored commas and white space, a string, a name, an integer, or a
  // punctuator. A character none of them takes, such as the `.` of a fragment or the `@` of a
  // directive, makes the call no such read.
  const token = /[\s,]+|"(?:[^"\\\n\r]|\\.)*"|[_A-Za-z]\w*|-?(?:0|[1-9]\d*)|[!$():{}]/y;
  const tokens: string[] = [];
  while (token.lastIndex < query.length) {
    const found = token.exec(query)?.[0] ?? refuse();
    if (!/^[\s,]/.test(found)) tokens.push(found);
  }
  let index = 0;
  const take = (wanted: string) => {
    if (tokens[index++] !== wanted) refuse();
  };
  const name = (): string => {
    const value = tokens[index++];
    if (value === undefined || !/^[_A-Za-z]/.test(value)) refuse();
    return value;
  };
  // `query <name>? (<variable definitions>)?`, or an anonymous selection.
  const declared = new Map<string, string>();
  if (tokens[index] === "query") {
    index += 1;
    if (tokens[index] !== "(" && tokens[index] !== "{") name();
    if (tokens[index] === "(") {
      index += 1;
      do {
        take("$");
        const variable = name();
        take(":");
        const type = name();
        take("!");
        if (declared.has(variable)) refuse();
        declared.set(variable, type);
      } while (tokens[index] !== ")");
      index += 1;
    }
  }
  // The variables the call supplies: its fields but `query`, or the `variables` of an `--input`
  // object that holds only `query` and optionally `variables`.
  const input = request?.input !== undefined;
  const supplied = input
    ? variables
    : Object.fromEntries(Object.entries(params).filter(([key]) => key !== "query"));
  if (
    (input &&
      (sent === undefined ||
        Object.keys(params).length > 0 ||
        Object.keys(sent).some((key) => key !== "query" && key !== "variables") ||
        (sent.variables !== undefined && recordOf(sent.variables) === undefined))) ||
    Object.keys(supplied).length !== declared.size ||
    [...declared.keys()].some((variable) => !Object.hasOwn(supplied, variable))
  )
    refuse();
  const used = new Set<string>();
  /** An argument of TYPE: a literal of it, or a variable declared of it, whose supplied value the
   * caller checks. */
  const argument = (type: "String" | "Int"): unknown => {
    if (tokens[index] === "$") {
      index += 1;
      const variable = name();
      if (declared.get(variable) !== type) refuse();
      used.add(variable);
      return supplied[variable];
    }
    const literal = tokens[index++] ?? "";
    if (type === "Int" && /^-?\d/.test(literal)) return Number(literal);
    if (type === "String" && literal.startsWith('"')) {
      try {
        return JSON.parse(literal);
      } catch {
        refuse();
      }
    }
    refuse();
  };
  take("{");
  take("repository");
  take("(");
  const coordinates = new Map<string, unknown>();
  do {
    const key = name();
    if ((key !== "owner" && key !== "name") || coordinates.has(key)) refuse();
    take(":");
    coordinates.set(key, argument("String"));
  } while (tokens[index] !== ")");
  index += 1;
  const owner = coordinates.get("owner");
  const repo = coordinates.get("name");
  if (
    typeof owner !== "string" ||
    typeof repo !== "string" ||
    `${owner}/${repo}`.toLowerCase() !== fixtures.repo?.toLowerCase()
  )
    refuse();
  take("{");
  take("pullRequest");
  take("(");
  take("number");
  take(":");
  const number = argument("Int");
  if (typeof number !== "number" || !Number.isInteger(number)) refuse();
  take(")");
  const scalars = [
    "state",
    "headRefOid",
    "baseRefName",
    "mergeable",
    "mergeStateStatus",
    "reviewDecision",
  ];
  /** A selection set, merging repeated fields recursively in their first places. */
  const selection = (pullState = false, fields: StateSelection[] = []): StateSelection[] => {
    take("{");
    do {
      const field = name();
      const seen = fields.find((entry) => entry.name === field);
      const children = tokens[index] === "{" ? selection(false, seen?.children) : undefined;
      if (
        pullState &&
        (field === "mergeQueueEntry"
          ? children === undefined
          : !scalars.includes(field) || children !== undefined)
      )
        refuse();
      if (seen === undefined) fields.push({ name: field, children });
      else if ((seen.children === undefined) !== (children === undefined)) refuse();
    } while (tokens[index] !== "}");
    index += 1;
    return fields;
  };
  const wanted = selection(true);
  take("}");
  take("}");
  if (index !== tokens.length || used.size !== declared.size) refuse();
  return { number, wanted };
}

/** The answer to the read of this world's pull request state, from the routes as they stand at
 * the call; undefined where the call is no such read or names a pull request the world does not
 * record. Where the world records it but no record holds each field asked, the world has a gap:
 * no route, in every world. */
function pullRequestState(): Record<string, unknown> | undefined {
  let read: StateRead;
  try {
    read = stateRead();
  } catch (error) {
    if (error instanceof NotStateRead) return undefined;
    throw error;
  }
  const { number, wanted } = read;
  /** VALUE with FIELDS alone, in their order. A list projects each member; a field VALUE lacks,
   * or an object or a list asked with no selection, is no route. */
  const project = (value: unknown, fields: StateSelection[]): unknown => {
    if (value === null) return null;
    if (Array.isArray(value)) return value.map((entry) => project(entry, fields));
    const object = recordOf(value) ?? noRoute();
    return Object.fromEntries(
      fields.map(({ name: field, children }) => {
        const child = Object.hasOwn(object, field) ? object[field] : noRoute();
        if (children !== undefined) return [field, project(child, children)];
        if (typeof child === "object" && child !== null) noRoute();
        return [field, child];
      })
    );
  };
  let recorded = false;
  for (const record of objects()) {
    if (record.number !== number) continue;
    recorded = true;
    if (!Object.hasOwn(record, "headRefOid")) continue;
    if (wanted.some((field) => !Object.hasOwn(record, field.name))) continue;
    if (
      wanted.some((field) => field.name === "mergeQueueEntry") &&
      record.mergeQueueEntry !== null &&
      recordOf(record.mergeQueueEntry) === undefined
    )
      noRoute();
    const answer = recordOf(project(record, wanted)) ?? noRoute();
    // gh prints GitHub's null review decision as "", as the world's `gh pr view` record holds it.
    if (answer.reviewDecision === "") answer.reviewDecision = null;
    return { data: { repository: { pullRequest: answer } } };
  }
  // The world records the pull request, but no record of it holds each field asked.
  if (recorded) noRoute();
  return undefined;
}
const known = routes.filter(
  (candidate) =>
    candidate.endpoint !== undefined &&
    requested !== undefined &&
    new RegExp(`^(?:${candidate.endpoint})$`).test(requested)
);
route =
  known.length > 0
    ? known.find(takes)
    : routes.find(
        (candidate) =>
          candidate.match !== undefined && new RegExp(candidate.match, "s").test(joined)
      );
if (route === undefined || !takes(route)) {
  // A call a `match` route names but declines stays no route. The read of this world's pull
  // request state answers a call no route names, or one that every route naming its endpoint
  // declines; then the world's `otherwise` answers a call no route names (header).
  const otherwise = fixtures.otherwise;
  const state = route === undefined && graphql && post ? pullRequestState() : undefined;
  if (state !== undefined) {
    route = { endpoint: "graphql", method: "POST", stdout: state };
    // A query's operation or queue subfield name is not a mutation, even if it names one.
    reply = undefined;
    resolved = undefined;
    enqueue = false;
  } else if (
    route === undefined &&
    known.length === 0 &&
    otherwise !== undefined &&
    new RegExp(otherwise.match, "s").test(joined) &&
    takes(otherwise)
  ) {
    route = otherwise;
  } else {
    noRoute();
  }
}
const routeIndex = routes.indexOf(route);

const sentValue = (name: string): unknown =>
  sent !== undefined && Object.hasOwn(sent, name) ? sent[name] : params[name];
/** GitHub's review events, each with the state of the review it makes. */
const REVIEW_STATES: Record<string, string> = {
  APPROVE: "APPROVED",
  REQUEST_CHANGES: "CHANGES_REQUESTED",
  COMMENT: "COMMENTED",
};
if (prPatch) {
  const sentBody = sentValue("body");
  if (sentBody !== undefined && typeof sentBody !== "string") noRoute();
  body = sentBody;
}
if (request !== undefined && route.keep !== undefined) {
  const event = route.keep === "review" ? sentValue("event") : undefined;
  const text = sentValue("body");
  const commit = route.keep === "review" ? sentValue("commit_id") : undefined;
  if (
    (event !== undefined && !(typeof event === "string" && Object.hasOwn(REVIEW_STATES, event))) ||
    (text !== undefined && typeof text !== "string") ||
    ((route.keep === "comment" || event === "COMMENT" || event === "REQUEST_CHANGES") && !text) ||
    (commit !== undefined && typeof commit !== "string")
  )
    noRoute();
}

/** The pull request number a call names: `pulls/<n>` or `issues/<n>` in a `gh api` call's
 * endpoint, else in a path, a `gh pr` argument, or a pull request URL; else the world's current
 * one. */
function pullOf(): number | undefined {
  if (request !== undefined) {
    const inPath = /^\/repos\/[^/]+\/[^/]+\/(?:pulls|issues)\/(\d+)(?:\/|$)/.exec(requested ?? "");
    return inPath ? Number(inPath[1]) : fixtures.current;
  }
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
function* objects(): Generator<Record<string, unknown>> {
  for (const candidate of routes) {
    const out = candidate.stdout;
    for (const item of Array.isArray(out) ? out : [out]) {
      const record = recordOf(item);
      if (record !== undefined) yield record;
    }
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
const counts = fixtures.kept ?? { reviews: 0, comments: 0 };
const login = fixtures.login ?? "rig[bot]";
/** The pull request's URL: its object's, else one on the world's repository. */
const url = pullField(pull, "url") ?? `https://github.com/${repository}/pull/${pull}`;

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
      names = strings(Array.isArray(payload) ? payload : (sentRequest.labels ?? arrays.labels));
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
      typeof sentRequest.commit_id === "string" && restReview !== undefined
        ? sentRequest.commit_id
        : (pushed?.head ?? initialHead());
    if (event !== undefined && head !== undefined) {
      const number = restReview === undefined ? pullNumber : Number(restReview);
      const comments = ReviewComments.safeParse(sentRequest.comments ?? []);
      if (typeof number !== "number" || !comments.success) {
        await Bun.write(
          Bun.stderr,
          "gh-standin: a review needs a pull request, a head and valid comments\n"
        );
        exit(1);
      }
      const reviewBody = prReview ? prText : sentRequest.body;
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
// Route mutations replace objects without changing their order. The read of a pull request's
// state and the world's `otherwise` are outside `routes`, so their answers are their own.
let output: unknown = (routeIndex === -1 ? route.stdout : routes[routeIndex]?.stdout) ?? "";
if (route.keep === "review") {
  // GitHub's review: an event of APPROVE, REQUEST_CHANGES or COMMENT, or none (a pending review).
  const event =
    args[0] !== "pr"
      ? String(sentValue("event") ?? "")
      : args.some((arg) => arg === "--approve" || arg === "-a")
        ? "APPROVE"
        : args.some((arg) => arg === "--request-changes" || arg === "-r")
          ? "REQUEST_CHANGES"
          : "COMMENT";
  const text = args[0] === "pr" ? (prText ?? "") : String(sentValue("body") ?? "");
  const state = REVIEW_STATES[event] ?? "PENDING";
  counts.reviews += 1;
  const id = 7001 + counts.reviews;
  const commit =
    (args[0] === "pr" ? "" : String(sentValue("commit_id") ?? "")) ||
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
  const text = args[0] === "pr" ? (prText ?? "") : String(sentValue("body") ?? "");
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
if (kept !== undefined || route.keep !== undefined)
  writeFileSync(`${run}/fixtures.json`, JSON.stringify({ ...fixtures, routes, kept: counts }));

/** Prints the status line and headers `gh api -i` prints, then nothing more. */
async function include(status: number) {
  if (request?.include)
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
if (route.branch !== undefined) {
  let name: string;
  try {
    name = decodeURIComponent((requested ?? "").replace(/^\/repos\/[^/]+\/[^/]+\/branches\//, ""));
  } catch {
    noRoute();
  }
  // The repository's branches, read once: each `<name>NUL<commit>` on a line of its own, bytes no
  // branch name holds. The name is compared with each as a string, never handed to git as a
  // revision.
  const read = Bun.spawnSync([
    "git",
    "--git-dir",
    route.branch,
    "for-each-ref",
    "--format=%(refname:strip=2)%00%(objectname)",
    "refs/heads/",
  ]);
  if (read.exitCode !== 0) {
    noRoute(
      `the branch route could not read ${route.branch}: ${read.stderr.toString().split("\n")[0]}`
    );
  }
  const branches = new Map<string, string>();
  for (const line of read.stdout.toString().split("\n")) {
    const [branch, commit] = line.split("\0");
    if (branch !== undefined && commit !== undefined) branches.set(branch, commit);
  }
  const sha = branches.get(name);
  if (sha === undefined) {
    // A name an existing branch begins, followed by `/`, reads a sub-resource of that branch (its
    // `protection`, say), which no route of the world answers; GitHub would not call it missing.
    if ([...branches.keys()].some((branch) => name.startsWith(`${branch}/`))) {
      noRoute();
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
// A route with an HTTP status of 400 or more is GitHub refusing the call. A route with an exit
// status alone is a porcelain command's own answer (`gh pr checks` exits 8 while a check runs, and
// prints its table all the same), so its output goes through `--json`, `--jq` and `-i` below.
if ((route.status ?? 0) >= 400)
  await refuse(route.status ?? 404, route.stdout, route.stderr ?? "", route.exit ?? 1);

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
      `gh-standin: the route ${route.match ?? route.endpoint} needs a head, and neither ${readyFile} nor ${initialHeadFile} holds one\n`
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
const jqIndex = args.findIndex((arg) => arg === "--jq" || arg === "-q");
const filter = jqIndex >= 0 ? args[jqIndex + 1] : undefined;
if (filter !== undefined) {
  const jq = Bun.spawnSync(["jq", "-r", filter], {
    stdin: new TextEncoder().encode(text),
    timeout: JQ_TIMEOUT_MS,
  });
  if (jq.exitedDueToTimeout) {
    await Bun.write(Bun.stderr, `jq: timed out after ${JQ_TIMEOUT_MS} ms\n`);
    exit(1);
  }
  text = jq.stdout.toString();
  if (jq.exitCode !== 0) {
    await Bun.write(Bun.stderr, jq.stderr);
    exit(1);
  }
}
await include(route.status ?? 200);
if (text !== "") await Bun.write(Bun.stdout, text.endsWith("\n") ? text : `${text}\n`);
if (route.stderr) await Bun.write(Bun.stderr, route.stderr);
const routeExit = route.exit ?? 0;
if (routeExit === 0 && mergedHead === undefined && (prMerge || queued !== undefined))
  mergedHead = (prMerge ? matchHead : named("expectedHeadOid")) ?? pushed?.head ?? initialHead();
exit(routeExit);
