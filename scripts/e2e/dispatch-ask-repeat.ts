// The driver of dispatch-ask-repeat.sh: it drives a real envoy-dispatch as one agent session and
// one person, and proves that an agent session's ask whose question likely repeats an answered ask
// or a recorded decision is refused 409 POSSIBLE_REPEAT (askRepeatError,
// packages/envoy/internal/dispatch/api/ask_repeats.go), while a person's ask, a fresh question and
// the question of an open ask are created at once.
//
//   DISPATCH_ASK_REPEAT_E2E_AGENT_TOKEN=<token> \
//     [DISPATCH_ASK_REPEAT_E2E_DISPATCH_CLI=<bin/dispatch.ts>] \
//     bun scripts/e2e/dispatch-ask-repeat.ts <dispatch-url>
//
// The session writes every new ask through the `dispatch` command, run as a process: the
// bin/dispatch.ts DISPATCH_ASK_REPEAT_E2E_DISPATCH_CLI names, an absolute path the shell script
// made, else this checkout's packages/envoy-client/bin/dispatch.ts. The refusal's body, which that
// command prints only in its own words, is read by the same request the command makes, sent over
// HTTP with the session's token; a refused request writes nothing, so it leaves the counts the
// case compares as they were. The person (`alice`, through the dev sign-in cookie) answers every
// fixture ask, opens the one fixture ask an agent session could not open unforced (the second ask
// of the same question), and asks the repeated question in `person-asks-again`. The counts are the
// API's: the issue's asks (GET /api/v1/issues/{key}/asks), its ask.opened events (GET
// /api/v1/issues/{key}/events) and a project document's asks (GET /api/v1/artifacts/{id}/asks).
// The scores a refusal ranks its matches by, and whether the check ran on an ask it let in, are
// the project's near-copy record (GET /api/v1/near-copy-checks): `fresh-question` and
// `open-ask-not-a-match` pass only where the check ran and passed, never where it did not answer
// in time and let the ask in, and `person-asks-again` only where the check made no row at all.
//
// Each case prints `== <case>`, what it read, then `ok <case>` or `FAIL <case>: <why>`; a summary
// follows, and the exit status is 1 when any case failed. A step outside the cases that fails (the
// sign-in, the project, the issues, the documents, the first ask and its answer) exits 2 naming it.
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

const [dispatchUrl] = process.argv.slice(2);
const agentToken = process.env.DISPATCH_ASK_REPEAT_E2E_AGENT_TOKEN ?? "";
if (dispatchUrl === undefined || !agentToken) {
  process.stderr.write(
    "usage: DISPATCH_ASK_REPEAT_E2E_AGENT_TOKEN=<token> bun dispatch-ask-repeat.ts <dispatch-url>\n"
  );
  process.exit(2);
}
const origin = new URL(dispatchUrl).origin;

const person = "alice";
const session = "dispatch-ask-repeat-e2e";
const project = "ASKR";

/** The question every repeat case asks again. A copy of it whole scores 1.0, above any bar the
 *  check may be set to. */
const repeated =
  "Should the nightly weighbridge e2e cache keep the orchard build artifacts for thirty days or for seven days?";
/** The person's answer to the first ask. Its first line is what the refusal names; the second line
 *  is what no refusal may carry, since only the first line is named. */
const firstAnswer =
  "Keep the orchard artifacts thirty days.\nSeven days lost two bisects in the last quarter.";
/** The person's answer to the second ask of the same question (`two-matches-best-first`). */
const secondAnswer = "Keep them fourteen days instead.\nThe bucket's budget changed in November.";
/** The `##` section the decisions.md of another issue records, and the question its words make. */
const decisionHeading = "Rotate the quarry gateway signing key every ninety days";
const decisionQuestion = "Rotate the quarry gateway signing key every ninety days?";
/** A question that no answered ask and no decision of the run holds. */
const freshQuestion =
  "Which kiln telemetry dashboard does the observatory night shift open first on Mondays?";
/** The question of an ask that stays open and unanswered, asked a second time. */
const openQuestion =
  "Does the lighthouse ferry timetable change while the harbour dredger is moored at pier nine?";

type Json = Record<string, unknown>;

async function call(
  method: string,
  path: string,
  headers: Record<string, string>,
  body?: Json
): Promise<unknown> {
  const response = await fetch(new URL(path, dispatchUrl), {
    body: body === undefined ? undefined : JSON.stringify(body),
    headers: body === undefined ? headers : { ...headers, "Content-Type": "application/json" },
    method,
  });
  const text = await response.text();
  if (!response.ok) throw new Error(`${method} ${path}: ${response.status} ${text}`);
  return text === "" ? undefined : JSON.parse(text);
}

/** The session's request: the shared agent token, and on a write the session as its `actor`. */
function asSession(method: string, path: string, body?: Json): Promise<unknown> {
  const payload =
    body === undefined ? undefined : { ...body, actor: { id: session, kind: "session" } };
  return call(method, path, { Authorization: `Bearer ${agentToken}` }, payload);
}

async function signIn(login: string): Promise<string> {
  const path = `/auth/_dev/signin?login=${encodeURIComponent(login)}`;
  const response = await fetch(new URL(path, dispatchUrl), { redirect: "manual" });
  const cookie = response.headers
    .getSetCookie()
    .find((header) => header.startsWith("dsession="))
    ?.split(";")[0];
  if (response.status !== 302 || cookie === undefined) {
    throw new Error(`GET ${path}: ${response.status} ${await response.text()}`);
  }
  return cookie;
}

function setupFailed(step: string, error: unknown): never {
  process.stderr.write(`setup ${step} failed: ${error instanceof Error ? error.message : error}\n`);
  process.exit(2);
}

const personCookie = await signIn(person).catch((error: unknown) => setupFailed("sign-in", error));

/** The person's request: the session cookie, and the dashboard origin every cookie write needs. */
function asPerson(method: string, path: string, body?: Json): Promise<unknown> {
  return call(method, path, { Cookie: personCookie, Origin: origin }, body);
}

function issuePath(key: string, rest = ""): string {
  return `/api/v1/issues/${encodeURIComponent(key)}${rest}`;
}

// --- the dispatch command ------------------------------------------------------------------------

/** The `dispatch` command the session asks through: the bin/dispatch.ts the input names, else this
 *  checkout's. A negative control names another build's here, with no change to the checkout. */
const dispatchCommandInput = process.env.DISPATCH_ASK_REPEAT_E2E_DISPATCH_CLI ?? "";
const dispatchCommand =
  dispatchCommandInput === ""
    ? join(import.meta.dir, "../../packages/envoy-client/bin/dispatch.ts")
    : dispatchCommandInput;

interface DispatchRun {
  readonly code: number;
  readonly stdout: string;
  readonly stderr: string;
}

/** Runs the `dispatch` command with `argv` against the run's own server, as the run's session,
 *  with a home of its own, so no envoy.json, token file or session state of the caller's is read. */
async function runDispatch(argv: readonly string[]): Promise<DispatchRun> {
  const home = mkdtempSync(join(tmpdir(), "dispatch-ask-repeat-cli-"));
  try {
    const child = Bun.spawn([process.execPath, dispatchCommand, ...argv], {
      env: {
        DISPATCH_HOST: "omp",
        DISPATCH_SESSION_ID: session,
        DISPATCH_TOKEN: agentToken,
        DISPATCH_URL: dispatchUrl,
        HOME: home,
        PATH: process.env.PATH ?? "",
      },
      stderr: "pipe",
      stdin: "ignore",
      stdout: "pipe",
    });
    const [code, stdout, stderr] = await Promise.all([
      child.exited,
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
    ]);
    return { code, stderr, stdout };
  } finally {
    rmSync(home, { force: true, recursive: true });
  }
}

function shellWord(word: string): string {
  return /^[A-Za-z0-9_./:@%+=,-]+$/.test(word) ? word : `'${word.replaceAll("'", "'\\''")}'`;
}

/** What a run of the command answered, for a FAIL line: its command line, exit code, and every
 *  byte of its output as JSON strings. */
function runText(argv: readonly string[], run: DispatchRun): string {
  return [
    `dispatch ${argv.map(shellWord).join(" ")} exited ${run.code}`,
    `stdout ${JSON.stringify(run.stdout)}`,
    `stderr ${JSON.stringify(run.stderr)}`,
  ].join("\n   ");
}

function issueAskArgv(key: string, question: string, force = false): string[] {
  return ["ask", "--issue", key, "--question", question, ...(force ? ["--force"] : [])];
}

// --- what the cases read -------------------------------------------------------------------------

interface AskRow {
  readonly id: string;
  readonly question: string;
  readonly state: string;
  readonly answer: { readonly at: string; readonly text: string | null } | null;
}

interface RepeatCandidate {
  readonly kind: string;
  readonly ref: string;
  readonly heading?: string;
  readonly href: string;
  readonly question: string;
  readonly answer: string;
  readonly answered_at: string;
  readonly answered_by: string;
}

interface ForcedRecord {
  readonly past: readonly {
    readonly kind: string;
    readonly ref: string;
    readonly heading?: string;
  }[];
  readonly not_made?: boolean;
}

async function issueAsks(key: string): Promise<AskRow[]> {
  return (await asSession("GET", issuePath(key, "/asks"))) as AskRow[];
}

/** An issue's ask.opened events. One page of the route holds at most 200 events, more than any
 *  issue of the run gets, and a full page is refused rather than counted short. */
async function askOpenedEvents(key: string): Promise<{ id: number; payload: Json }[]> {
  const events = (await asSession("GET", issuePath(key, "/events?limit=200"))) as {
    id: number;
    type: string;
    payload: Json;
  }[];
  if (events.length >= 200)
    throw new Error(`${key} holds a full page of events, so they cannot be counted`);
  return events.filter((event) => event.type === "ask.opened");
}

/** An issue's ask count and ask.opened event count, in the words a case prints and compares. */
async function countsOf(key: string): Promise<string> {
  const [asks, opened] = await Promise.all([issueAsks(key), askOpenedEvents(key)]);
  return `${key}: ${asks.length} asks, ${opened.length} ask.opened`;
}

/** GET /api/v1/asks/{id}: the ask, and the `forced` record of an ask created past the check. */
async function askRead(id: string): Promise<{ ask: AskRow; forced?: ForcedRecord | null }> {
  return (await asSession("GET", `/api/v1/asks/${encodeURIComponent(id)}`)) as {
    ask: AskRow;
    forced?: ForcedRecord | null;
  };
}

/** The project's near-copy record of the ask check (GET /api/v1/near-copy-checks), oldest first:
 *  one row for each answer the check gave an agent session's ask create, naming the ask it let in
 *  (`ask`, null on a refusal) and each candidate with the score the check read. */
async function nearCopyAskRows(): Promise<
  {
    outcome: string;
    title: string;
    ask: string | null;
    candidates: { key: string; score: number }[];
  }[]
> {
  const page = (await asSession("GET", `/api/v1/near-copy-checks?project=${project}`)) as {
    checks: {
      kind: string;
      outcome: string;
      title: string;
      ask: string | null;
      candidates: { key: string; score: number }[];
    }[];
    next_after: string | null;
  };
  if (page.next_after !== null)
    throw new Error(`the near-copy record of ${project} runs past one page`);
  return page.checks.filter((check) => check.kind === "ask");
}

/** The answer time as every candidate writes it: RFC 3339 in UTC, to the second. */
function answeredAtOf(at: string): string {
  return new Date(at).toISOString().replace(/\.\d+Z$/, "Z");
}

/** What a create the session sends answered: a refusal's status, code, candidates and error text,
 *  or the ask the server created. */
interface CreateAnswer {
  readonly status: number;
  readonly code: string;
  readonly error: string;
  readonly candidates: readonly RepeatCandidate[];
  readonly body: string;
}

async function sessionCreate(path: string, question: string): Promise<CreateAnswer> {
  const response = await fetch(new URL(path, dispatchUrl), {
    body: JSON.stringify({ actor: { id: session, kind: "session" }, question }),
    headers: { Authorization: `Bearer ${agentToken}`, "Content-Type": "application/json" },
    method: "POST",
  });
  const body = await response.text();
  let parsed: Json = {};
  try {
    parsed = JSON.parse(body) as Json;
  } catch {
    // The status and the raw body say what came back.
  }
  return {
    body,
    candidates: Array.isArray(parsed.candidates) ? (parsed.candidates as RepeatCandidate[]) : [],
    code: String(parsed.code ?? ""),
    error: String(parsed.error ?? ""),
    status: response.status,
  };
}

/** One earlier answered ask a refusal must name: its reference, its web link's id, the first line
 *  of its answer, the line it must never carry, and when it was answered. */
interface Earlier {
  readonly id: string;
  readonly ref: string;
  readonly firstLine: string;
  readonly laterLine: string;
  readonly answeredAt: string;
}

/** Why `answer` is not the refusal that names exactly `earlier`, in that order, or undefined when
 *  it is: the code, each candidate's reference, link, first line and time, and the error text alone
 *  naming each of them and `dispatch ask --force`. */
function refusalProblem(answer: CreateAnswer, earlier: readonly Earlier[]): string | undefined {
  if (answer.status !== 409 || answer.code !== "POSSIBLE_REPEAT") {
    return `the create answered ${answer.status} ${answer.code}, want 409 POSSIBLE_REPEAT: ${answer.body}`;
  }
  const refs = answer.candidates.map((candidate) => candidate.ref);
  const want = earlier.map((ask) => ask.ref);
  if (JSON.stringify(refs) !== JSON.stringify(want)) {
    return `the candidates name ${JSON.stringify(refs)}, want ${JSON.stringify(want)}`;
  }
  for (const [index, ask] of earlier.entries()) {
    const candidate = answer.candidates[index] as RepeatCandidate;
    if (candidate.kind !== "ask")
      return `candidate ${ask.ref} is of kind ${candidate.kind}, want ask`;
    if (!candidate.href.includes(ask.id)) {
      return `candidate ${ask.ref} links ${candidate.href}, which names no ask ${ask.id}`;
    }
    if (candidate.answer !== ask.firstLine) {
      return `candidate ${ask.ref} answers ${JSON.stringify(candidate.answer)}, want the first line ${JSON.stringify(ask.firstLine)}`;
    }
    if (candidate.answered_at !== ask.answeredAt) {
      return `candidate ${ask.ref} was answered at ${candidate.answered_at}, want ${ask.answeredAt}`;
    }
    if (candidate.question !== repeated) {
      return `candidate ${ask.ref} asks ${JSON.stringify(candidate.question)}, want ${JSON.stringify(repeated)}`;
    }
    for (const [what, words] of [
      ["reference", ask.ref],
      ["answer's first line", ask.firstLine],
      ["answer time", ask.answeredAt],
    ] as const) {
      if (!answer.error.includes(words)) {
        return `the error text names no ${what} ${JSON.stringify(words)} of ${ask.ref}: ${JSON.stringify(answer.error)}`;
      }
    }
    if (answer.error.includes(ask.laterLine)) {
      return `the error text carries the answer's second line ${JSON.stringify(ask.laterLine)}: ${JSON.stringify(answer.error)}`;
    }
  }
  if (!answer.error.includes("dispatch ask --force")) {
    return `the error text says nothing of dispatch ask --force: ${JSON.stringify(answer.error)}`;
  }
  const order = earlier.map((ask) => answer.error.indexOf(ask.ref));
  if (order.some((at, index) => index > 0 && at < (order[index - 1] as number))) {
    return `the error text names the matches in another order than the candidates: ${JSON.stringify(answer.error)}`;
  }
  return undefined;
}

/** Why a run of the command is not a refusal that names `earlier`, in that order, or undefined
 *  when it is: exit 1, and its output names each match's reference, the first line of its answer
 *  and when it was answered, and `dispatch ask --force`. */
function commandRefusalProblem(
  argv: readonly string[],
  run: DispatchRun,
  earlier: readonly Earlier[]
): string | undefined {
  const printed = `${run.stdout}${run.stderr}`;
  if (run.code !== 1) return `${runText(argv, run)}, want 1`;
  for (const ask of earlier) {
    for (const words of [ask.ref, ask.firstLine, ask.answeredAt]) {
      if (!printed.includes(words))
        return `${runText(argv, run)}: its output names no ${JSON.stringify(words)}`;
    }
  }
  if (!printed.includes("dispatch ask --force")) {
    return `${runText(argv, run)}: its output says nothing of dispatch ask --force`;
  }
  const order = earlier.map((ask) => printed.indexOf(ask.ref));
  if (order.some((at, index) => index > 0 && at < (order[index - 1] as number))) {
    return `${runText(argv, run)}: it names the matches in another order than the refusal`;
  }
  return undefined;
}

function note(line: string): void {
  console.log(`   ${line}`);
}

const results: { name: string; ok: boolean }[] = [];

async function runCase(name: string, body: () => Promise<string | undefined>): Promise<void> {
  console.log(`== ${name}`);
  let failure: string | undefined;
  try {
    failure = await body();
  } catch (error) {
    failure = error instanceof Error ? error.message : String(error);
  }
  results.push({ name, ok: failure === undefined });
  console.log(failure === undefined ? `ok ${name}` : `FAIL ${name}: ${failure}`);
}

// --- setup ---------------------------------------------------------------------------------------

async function createIssue(title: string, parent?: string): Promise<string> {
  const issue = (await asPerson("POST", "/api/v1/issues", {
    force: true,
    parent,
    project,
    spec: `${title}.\n`,
    title,
  })) as Json;
  return String(issue.key);
}

/** Answers an ask of `key` as the person, on the wording it was opened with, and answers it as a
 *  refusal must name it: its reference, the first line of the answer and the line after it, and
 *  when Dispatch recorded the answer, as every candidate writes that time. */
async function answerAsPerson(key: string, id: string, text: string): Promise<Earlier> {
  const answered = (await asPerson("POST", `/api/v1/asks/${encodeURIComponent(id)}/answer`, {
    expected_edited_at: null,
    selected: [],
    text,
  })) as AskRow;
  if (answered.answer === null) throw new Error(`ask ${id} reads no answer after the person's`);
  const [firstLine, laterLine] = text.split("\n") as [string, string];
  return {
    answeredAt: answeredAtOf(answered.answer.at),
    firstLine,
    id,
    laterLine,
    ref: askRef(key, id),
  };
}

/** The asks of `rows` that `before` does not hold. */
function newAsks(before: readonly AskRow[], rows: readonly AskRow[]): AskRow[] {
  const held = new Set(before.map((row) => row.id));
  return rows.filter((row) => !held.has(row.id));
}

function askRef(key: string, id: string): string {
  return `dispatch://${key}/ask/${id}`;
}

await asPerson("POST", "/api/v1/projects", { key: project, name: "Ask repeat proof" }).catch(
  (error: unknown) => setupFailed(`project ${project}`, error)
);
const issueA = await createIssue("Nightly weighbridge cache retention").catch((error: unknown) =>
  setupFailed("the first issue", error)
);
const issueB = await createIssue("Weighbridge cache retention follow-up", issueA).catch(
  (error: unknown) => setupFailed(`child of ${issueA}`, error)
);
const issueC = await createIssue("Quarry gateway key rotation").catch((error: unknown) =>
  setupFailed("the decisions issue", error)
);
const projectDocument = (await asSession("POST", `/api/v1/projects/${project}/artifacts`, {
  content: "# Orchard build notes\n\nWhere the orchard builds keep their artifacts.\n",
  name: "orchard-notes.md",
}).catch((error: unknown) => setupFailed("project document", error))) as {
  artifact: { id: string; slug: string };
};
const documentID = projectDocument.artifact.id;
const documentSlug = projectDocument.artifact.slug;

// The first ask goes in through the command as every new ask of the session does; nothing answered
// matches it yet, so it is created.
const first: Earlier = await (async () => {
  const argv = issueAskArgv(issueA, repeated);
  const before = await issueAsks(issueA);
  const run = await runDispatch(argv);
  if (run.code !== 0) throw new Error(`${runText(argv, run)}, want 0`);
  const created = newAsks(before, await issueAsks(issueA));
  if (created.length !== 1) throw new Error(`${issueA} holds ${created.length} new asks, want 1`);
  return answerAsPerson(issueA, (created[0] as AskRow).id, firstAnswer);
})().catch((error: unknown) => setupFailed("the first ask and its answer", error));

console.log(
  `setup: project ${project}, issue ${issueA}, its child ${issueB}, issue ${issueC}, project document ${documentSlug}; first ask ${first.ref} answered ${first.answeredAt} by ${person}; command ${dispatchCommand}`
);

// --- cases ---------------------------------------------------------------------------------------

/** A repeat asked on an issue: the session's create is refused naming `earlier`, the command exits
 *  1 naming the same, and the issue's ask and ask.opened counts read before and after are equal. */
async function refusedOnIssue(
  key: string,
  earlier: readonly Earlier[]
): Promise<string | undefined> {
  const before = await countsOf(key);
  note(`before: ${before}`);
  const refusal = await sessionCreate(issuePath(key, "/asks"), repeated);
  note(`POST ${issuePath(key, "/asks")} answered ${refusal.status} ${refusal.code}`);
  for (const candidate of refusal.candidates) {
    note(
      `candidate ${candidate.kind} ${candidate.ref} answered ${candidate.answered_at} by ${candidate.answered_by}: ${candidate.answer}`
    );
  }
  note(`error text: ${JSON.stringify(refusal.error)}`);
  const problem = refusalProblem(refusal, earlier);
  if (problem !== undefined) return problem;
  const argv = issueAskArgv(key, repeated);
  const run = await runDispatch(argv);
  note(`dispatch ask --issue ${key} exited ${run.code}: ${JSON.stringify(run.stdout.trim())}`);
  const commandProblem = commandRefusalProblem(argv, run, earlier);
  if (commandProblem !== undefined) return commandProblem;
  const after = await countsOf(key);
  note(`after: ${after}`);
  return after === before ? undefined : `the counts moved from ${before} to ${after}`;
}

await runCase("repeat-same-issue", () => refusedOnIssue(issueA, [first]));

await runCase("repeat-child", async () => {
  const parentBefore = await countsOf(issueA);
  const problem = await refusedOnIssue(issueB, [first]);
  if (problem !== undefined) return problem;
  const parentAfter = await countsOf(issueA);
  return parentAfter === parentBefore
    ? undefined
    : `the parent's counts moved from ${parentBefore} to ${parentAfter}`;
});

await runCase("repeat-project-document", async () => {
  const path = `/api/v1/artifacts/${encodeURIComponent(documentID)}/asks`;
  const before = ((await asSession("GET", path)) as AskRow[]).length;
  note(`before: ${documentSlug} holds ${before} asks`);
  const refusal = await sessionCreate(path, repeated);
  note(`POST ${path} answered ${refusal.status} ${refusal.code}`);
  for (const candidate of refusal.candidates) {
    note(
      `candidate ${candidate.kind} ${candidate.ref} answered ${candidate.answered_at}: ${candidate.answer}`
    );
  }
  const problem = refusalProblem(refusal, [first]);
  if (problem !== undefined) return problem;
  const argv = ["ask", "--project", project, "--artifact", documentSlug, "--question", repeated];
  const run = await runDispatch(argv);
  note(
    `dispatch ask --project ${project} --artifact ${documentSlug} exited ${run.code}: ${JSON.stringify(run.stdout.trim())}`
  );
  const commandProblem = commandRefusalProblem(argv, run, [first]);
  if (commandProblem !== undefined) return commandProblem;
  const after = ((await asSession("GET", path)) as AskRow[]).length;
  note(`after: ${documentSlug} holds ${after} asks`);
  return after === before ? undefined : `the document's asks moved from ${before} to ${after}`;
});

await runCase("repeat-decision", async () => {
  const uploaded = (await asSession("POST", issuePath(issueC, "/artifacts"), {
    content: `## ${decisionHeading}\n\nRotate the quarry gateway signing key every ninety days, after each audit of the gateway.\n\n## Unrelated choice\n\nKeep the boiler pressure steady.\n`,
    name: "decisions.md",
  })) as { artifact: { slug: string } };
  note(
    `${issueC} holds decisions.md as ${uploaded.artifact.slug}, its section "## ${decisionHeading}"`
  );
  const before = await countsOf(issueA);
  const refusal = await sessionCreate(issuePath(issueA, "/asks"), decisionQuestion);
  note(`POST ${issuePath(issueA, "/asks")} answered ${refusal.status} ${refusal.code}`);
  for (const candidate of refusal.candidates) {
    note(
      `candidate ${candidate.kind} ${candidate.ref} heading ${JSON.stringify(candidate.heading)} decided ${candidate.answered_at}`
    );
  }
  note(`error text: ${JSON.stringify(refusal.error)}`);
  if (refusal.status !== 409 || refusal.code !== "POSSIBLE_REPEAT") {
    return `the create answered ${refusal.status} ${refusal.code}, want 409 POSSIBLE_REPEAT: ${refusal.body}`;
  }
  const decision = refusal.candidates.find((candidate) => candidate.kind === "decision");
  if (refusal.candidates.length !== 1 || decision === undefined) {
    return `the refusal names ${JSON.stringify(refusal.candidates)}, want the one decision`;
  }
  if (decision.heading !== decisionHeading) {
    return `the decision is headed ${JSON.stringify(decision.heading)}, want ${JSON.stringify(decisionHeading)}`;
  }
  if (!decision.ref.startsWith(`dispatch://${issueC}/`)) {
    return `the decision's reference ${decision.ref} is no document of ${issueC}`;
  }
  for (const words of [decision.ref, decisionHeading, "dispatch ask --force"]) {
    if (!refusal.error.includes(words)) return `the error text names no ${JSON.stringify(words)}`;
  }
  const argv = issueAskArgv(issueA, decisionQuestion);
  const run = await runDispatch(argv);
  note(`dispatch ask --issue ${issueA} exited ${run.code}: ${JSON.stringify(run.stdout.trim())}`);
  const printed = `${run.stdout}${run.stderr}`;
  if (run.code !== 1) return `${runText(argv, run)}, want 1`;
  for (const words of [decision.ref, `decision: ${decisionHeading}`, "dispatch ask --force"]) {
    if (!printed.includes(words))
      return `${runText(argv, run)}: its output names no ${JSON.stringify(words)}`;
  }
  const after = await countsOf(issueA);
  note(`before: ${before}; after: ${after}`);
  return after === before ? undefined : `the counts moved from ${before} to ${after}`;
});

/** The second answered ask of the repeated question, once `two-matches-best-first` made it. */
let second: Earlier | undefined;

await runCase("two-matches-best-first", async () => {
  // The person opens it: a session's ask of this question is what every case here refuses.
  const opened = (await asPerson("POST", issuePath(issueB, "/asks"), {
    question: repeated,
  })) as AskRow;
  second = await answerAsPerson(issueB, opened.id, secondAnswer);
  note(`second ask ${second.ref}, opened and answered ${second.answeredAt} by ${person}`);
  const before = await countsOf(issueA);
  const refusal = await sessionCreate(issuePath(issueA, "/asks"), repeated);
  note(
    `POST ${issuePath(issueA, "/asks")} answered ${refusal.status} ${refusal.code}: ${refusal.candidates.map((candidate) => candidate.ref).join(", ")}`
  );
  // The scores are the near-copy record's: the refusal's own row, the newest refused ask row of
  // the question that names two matches, holds each with the score the check read. Best first is
  // the higher score first, and of two equal scores the newer ask (settleAskRepeatCandidates).
  const row = (await nearCopyAskRows())
    .filter(
      (check) =>
        check.outcome === "refused" && check.title === repeated && check.candidates.length === 2
    )
    .at(-1);
  if (row === undefined)
    return `the project's near-copy record holds no refused row of the question naming two matches`;
  note(
    `near-copy record of the refusal: ${row.candidates.map((candidate) => `${candidate.key} score ${candidate.score.toFixed(3)}`).join(", ")}`
  );
  const openedOrder = [first.ref, second.ref];
  const bestFirst = [...row.candidates]
    .sort((a, b) => b.score - a.score || openedOrder.indexOf(b.key) - openedOrder.indexOf(a.key))
    .map((candidate) => candidate.key);
  const named = refusal.candidates.map((candidate) => candidate.ref);
  if (JSON.stringify(named) !== JSON.stringify(bestFirst)) {
    return `the refusal names ${JSON.stringify(named)}, want best first ${JSON.stringify(bestFirst)}`;
  }
  const earlier = named.map((ref) => [first, second as Earlier].find((ask) => ask.ref === ref));
  if (earlier.some((ask) => ask === undefined)) {
    return `the refusal names ${JSON.stringify(named)}, want ${first.ref} and ${second.ref}`;
  }
  const problem = refusalProblem(refusal, earlier as Earlier[]);
  if (problem !== undefined) return problem;
  const argv = issueAskArgv(issueA, repeated);
  const run = await runDispatch(argv);
  note(`dispatch ask --issue ${issueA} exited ${run.code}: ${JSON.stringify(run.stdout.trim())}`);
  const commandProblem = commandRefusalProblem(argv, run, earlier as Earlier[]);
  if (commandProblem !== undefined) return commandProblem;
  const after = await countsOf(issueA);
  note(`before: ${before}; after: ${after}`);
  return after === before ? undefined : `the counts moved from ${before} to ${after}`;
});

await runCase("force-records", async () => {
  const refusal = await sessionCreate(issuePath(issueA, "/asks"), repeated);
  const found = refusal.candidates.map((candidate) => candidate.ref);
  note(`unforced: ${refusal.status} ${refusal.code}, naming ${found.join(", ")}`);
  if (refusal.status !== 409 || found.length === 0) {
    return `the unforced create answered ${refusal.status} ${refusal.code}, want 409 POSSIBLE_REPEAT naming its matches: ${refusal.body}`;
  }
  const [asksBefore, openedBefore] = await Promise.all([
    issueAsks(issueA),
    askOpenedEvents(issueA),
  ]);
  const argv = issueAskArgv(issueA, repeated, true);
  const run = await runDispatch(argv);
  note(`dispatch ask --issue ${issueA} --force exited ${run.code}`);
  if (run.code !== 0) return `${runText(argv, run)}, want 0`;
  const created = newAsks(asksBefore, await issueAsks(issueA));
  if (created.length !== 1 || (created[0] as AskRow).question !== repeated) {
    return `${issueA} holds ${JSON.stringify(created)} new, want the one forced ask of the repeated question`;
  }
  const id = (created[0] as AskRow).id;
  const forced = (await askRead(id)).forced as ForcedRecord | undefined;
  note(`GET /api/v1/asks/${id} forced: ${JSON.stringify(forced)}`);
  const past = (forced?.past ?? []).map((match) => match.ref);
  if (
    forced === undefined ||
    forced.not_made === true ||
    JSON.stringify(past) !== JSON.stringify(found)
  ) {
    return `the forced ask records ${JSON.stringify(forced)}, want past ${JSON.stringify(found)}`;
  }
  const held = new Set(openedBefore.map((event) => event.id));
  const opened = (await askOpenedEvents(issueA)).filter((event) => !held.has(event.id));
  note(
    `ask.opened events: ${openedBefore.length} before, ${openedBefore.length + opened.length} after; the new one's forced ${JSON.stringify(opened[0]?.payload.forced ?? null)}`
  );
  if (opened.length !== 1) return `the forced ask added ${opened.length} ask.opened events, want 1`;
  const eventPast = ((opened[0]?.payload.forced as ForcedRecord | undefined)?.past ?? []).map(
    (match) => match.ref
  );
  return JSON.stringify(eventPast) === JSON.stringify(found)
    ? undefined
    : `its ask.opened records past ${JSON.stringify(eventPast)}, want ${JSON.stringify(found)}`;
});

/** Runs the command for an ask the check must let in at once: exit 0, one new ask of `question`
 *  on the issue, no `forced` record on its read, and the check's own row of that ask `passed`, so
 *  the ask went in because nothing matched and not because the check never answered. Answers the
 *  problem, or undefined. */
async function createdAtOnce(key: string, question: string): Promise<string | undefined> {
  const before = await issueAsks(key);
  const argv = issueAskArgv(key, question);
  const run = await runDispatch(argv);
  note(`dispatch ask --issue ${key} exited ${run.code}`);
  if (run.code !== 0) return `${runText(argv, run)}, want 0`;
  const created = newAsks(before, await issueAsks(key));
  if (created.length !== 1 || (created[0] as AskRow).question !== question) {
    return `${key} holds ${JSON.stringify(created)} new, want one ask of ${JSON.stringify(question)}`;
  }
  const id = (created[0] as AskRow).id;
  const read = await askRead(id);
  const checked = (await nearCopyAskRows())
    .filter((row) => row.ask === id)
    .map((row) => row.outcome);
  note(
    `created ${askRef(key, id)}, ${read.ask.state}, forced ${JSON.stringify(read.forced ?? null)}, the check's row ${checked.join(", ") || "absent"}`
  );
  if (read.forced !== undefined && read.forced !== null) {
    return `the ask records forced ${JSON.stringify(read.forced)}, want none`;
  }
  return JSON.stringify(checked) === JSON.stringify(["passed"])
    ? undefined
    : `the check's rows of the ask are ${JSON.stringify(checked)}, want one passed`;
}

await runCase("fresh-question", () => createdAtOnce(issueA, freshQuestion));

await runCase("open-ask-not-a-match", async () => {
  const opened = await createdAtOnce(issueA, openQuestion);
  if (opened !== undefined) return `the first ask of the question: ${opened}`;
  const again = await createdAtOnce(issueA, openQuestion);
  if (again !== undefined) return `the question asked again: ${again}`;
  const states = (await issueAsks(issueA))
    .filter((row) => row.question === openQuestion)
    .map((row) => row.state);
  note(`${issueA} holds ${states.length} asks of the question, ${states.join(", ")}`);
  return states.length === 2 && states.every((state) => state === "open")
    ? undefined
    : `the question's asks are ${JSON.stringify(states)}, want two open`;
});

await runCase("person-asks-again", async () => {
  const before = await countsOf(issueA);
  const created = (await asPerson("POST", issuePath(issueA, "/asks"), {
    question: repeated,
  })) as Json;
  const id = String(created.id);
  const read = await askRead(id);
  const checked = (await nearCopyAskRows()).filter((row) => row.ask === id).length;
  note(
    `the person's POST ${issuePath(issueA, "/asks")} created ${askRef(issueA, id)}, forced ${JSON.stringify(read.forced ?? null)}, ${checked} rows of the check`
  );
  const after = await countsOf(issueA);
  note(`before: ${before}; after: ${after}`);
  if (read.forced !== undefined && read.forced !== null) {
    return `the person's ask records forced ${JSON.stringify(read.forced)}, want none`;
  }
  if (checked !== 0)
    return `the check holds ${checked} rows of the person's ask, want none: a person's ask is never checked`;
  return after === before
    ? `the counts stayed at ${before}, want one more ask and ask.opened`
    : undefined;
});

const failed = results.filter((result) => !result.ok).map((result) => result.name);
console.log(
  `summary: ${results.length - failed.length} ok, ${failed.length} FAIL${failed.length === 0 ? "" : ` (${failed.join(", ")})`}`
);
process.exit(failed.length === 0 ? 0 : 1);
