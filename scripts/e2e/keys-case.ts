#!/usr/bin/env bun
// keys-case.ts KIND --run-dir DIR: a real agent on the copy of the system takes its task with its confirmed key.
// A CASE_NAME with the word refused makes the broker refuse the first registration of each session.
//   wait         one task with a declared wait before its report
//   two          two tasks of one agent
//   roles        a task for an implementer, one for a tester and one for a reviewer
//   restart      the daemon starts again while Dispatch has not taken the confirmation with the key
//   restart-lost the same, and Dispatch has taken the confirmation, but its answer is lost
//   never        the broker refuses the key of the planned task for 40 minutes, and then takes it
//   unconfirmed  Dispatch takes no confirmation of the planned task for 40 minutes, and then takes it
import { appendFileSync, existsSync, mkdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { join } from "node:path";

const [kind] = process.argv.slice(2);
const runDir = process.argv[process.argv.indexOf("--run-dir") + 1];
const root = join(import.meta.dir, "../..");
const copy = JSON.parse(readFileSync(process.env.AGENT_SYSTEM ?? "", "utf8"));
const refusesFirst = /^keys-.*refused/.test(process.env.CASE_NAME ?? "");
const sql = new Bun.SQL(copy.postgres.databases.dispatch, { max: 2 });
const made = join(runDir, "run");
mkdirSync(runDir, { recursive: true });

const waiting = `# One line in one new file, and a wait before the report

This issue checks how an agent reports in the turn after a declared wait. The work is small on purpose.

Plan exactly one task, for an implementer, with \`agent="implementer"\`. Do not split it, and add no other task.

The implementer:

1. adds one new file, \`keys/<key of this issue>.txt\`, with one line: the key of this issue;
2. commits it on a branch of its own, pushes the branch and opens a pull request;
3. declares one wait with \`dispatch declare-wait --waiting-on "the end of the test wait" --wake-at <3 minutes from now, in RFC 3339> --no-own-job\`, and ends its turn. It does not report before the wait is over;
4. when it hears that the wait is over, reports the task as done, with that commit and that pull request, with the \`dispatch\` command.

Do nothing else. Nobody merges the pull request.
`;
const plain = `# One line in one new file

The work is small on purpose.

Plan exactly one task, for an implementer, with \`agent="implementer"\`. Do not split it, and add no other task.

The implementer adds one new file, \`keys/<key of this issue>.txt\`, with one line: the key of this issue. It commits the file on a branch of its own, pushes the branch, opens a pull request, and reports the task as done with that commit and that pull request, with the \`dispatch\` command.

Do nothing else. Nobody merges the pull request.
`;
const allRoles = `# One line in one new file, tested and reviewed

The work is small on purpose.

Plan exactly three tasks, one after the other: one for an implementer (\`agent="implementer"\`), one for a tester (\`agent="tester"\`) that depends on it, and one for a reviewer (\`agent="reviewer"\`) that depends on the tester's. Add no other task.

1. The implementer adds one new file, \`keys/<key of this issue>.txt\`, with one line: the key of this issue. It commits the file on a branch of its own, pushes the branch, opens a pull request, and reports the task as done with that commit and that pull request, with the \`dispatch\` command.
2. The tester reads that file at the commit of the implementer, checks that it has that one line, and reports that the test passed.
3. The reviewer reads the change of the pull request and reports its approval.

Do nothing else. Nobody merges the pull request.
`;
const planned = { roles: 3, two: 2 }[kind as "roles" | "two"] ?? 1;
const text = kind === "roles" ? allRoles : !["wait", "two"].includes(kind) ? plain : kind === "two" ? readFileSync(join(import.meta.dir, "agent-tasks-texts/busy.md"), "utf8") : waiting;
const spec = join(runDir, "spec.md");
writeFileSync(spec, text);

const began = Date.now();
function say(line: string) {
  console.log(`   ${new Date().toISOString()} ${line}`);
  appendFileSync(join(runDir, "steps.log"), `${new Date().toISOString()} ${line}\n`);
}
async function run(argv: string[], env: Record<string, string> = {}) {
  const child = Bun.spawn(argv, { env: { ...process.env, ...env }, stdout: "pipe", stderr: "pipe" });
  const [out, err, code] = await Promise.all([new Response(child.stdout).text(), new Response(child.stderr).text(), child.exited]);
  if (code !== 0) throw new Error(`${argv.slice(0, 4).join(" ")}: exit ${code}: ${err.slice(0, 800)}`);
  return out;
}
const runner = (...words: string[]) => run(["bun", join(root, "scripts/e2e/staging-run.ts"), words[0], "--run-dir", made, ...words.slice(1)]);
const staging = (...words: string[]) => run([process.env.AGENT_STAGING ?? "", ...words], { STAGING_RUN_MANIFEST: join(made, "manifest.json") });
async function within<T>(seconds: number, what: string, look: () => Promise<T | undefined | false>): Promise<T | undefined> {
  const until = Date.now() + seconds * 1000;
  while (Date.now() < until) {
    const found = await look().catch((error) => void appendFileSync(join(runDir, "look.log"), `${what}: ${error}\n`));
    if (found) {
      say(what);
      return found as T;
    }
    await Bun.sleep(2000);
  }
  say(`NOT WITHIN ${seconds} s: ${what}`);
}

type Row = Record<string, any>;
const red: string[] = [];
function step(name: string, good: unknown, detail: unknown) {
  const line = `STEP ${good ? "GREEN" : "RED"} [${name}] ${typeof detail === "string" ? detail : JSON.stringify(detail)}`;
  console.log(line.slice(0, 1500));
  appendFileSync(join(runDir, "steps.log"), `${line}\n`);
  if (!good) red.push(name);
}
const registrations = (): Row[] => {
  const file = join(copy.directory, "broker/registrations.jsonl");
  return existsSync(file) ? readFileSync(file, "utf8").trim().split("\n").filter(Boolean).map((line) => JSON.parse(line)) : [];
};
const requests = (issue: string): Row[] =>
  readFileSync(copy.dispatch.log, "utf8").split("\n").flatMap((line) => {
    if (!line.includes('"dispatch: request"') || !(line.includes(`/issues/${issue}/`) || /\/api\/internal\/agents\/[^/]+\/task"/.test(line))) return [];
    try {
      const { time, method, path, caller_kind, caller, user_agent, status, code } = JSON.parse(line);
      return [{ time, method, path, caller_kind, caller, user_agent, status, code }];
    } catch {
      return [];
    }
  });

async function rows(table: string, issue: string): Promise<Row[]> {
  const found = await sql.unsafe(`select row_to_json(t) as row from ${table} t where issue_key = $1`, [issue]);
  return found.map(({ row }: { row: unknown }) => (typeof row === "string" ? JSON.parse(row) : row));
}
// The launches of the planned tasks, oldest first. The case "roles" counts the planner's too.
async function launches(issue: string): Promise<Row[]> {
  const { attempts } = JSON.parse(await staging("read", issue, "work")) as { attempts: Row[] };
  const own = attempts.filter(({ definition }) => definition?.block_id || (kind === "roles" && definition?.role === "planner")).map(({ id }) => id);
  return (await rows("workflow_run_launches", issue)).filter(({ run_id }) => own.includes(run_id)).sort((a, b) => a.start_no - b.start_no);
}

async function plannedRuns(issue: string): Promise<string[]> {
  const { attempts } = JSON.parse(await staging("read", issue, "work")) as { attempts: Row[] };
  return attempts.filter(({ definition }) => definition?.block_id).map(({ id }) => id);
}

let code = 2;
try {
  const columns = await sql`select table_name, string_agg(column_name, ',' order by ordinal_position) as columns
    from information_schema.columns where table_schema = 'public' and table_name like 'workflow\_%' group by 1 order by 1`;
  writeFileSync(join(runDir, "columns.json"), JSON.stringify(columns, null, 1));
  await runner("create", "--case", `keys-${kind}-${refusesFirst ? "refused" : "accepted"}`, "--spec-file", spec);
  const { issue } = JSON.parse(readFileSync(join(made, "manifest.json"), "utf8"));
  await runner("start");
  say(`${issue} is started; the first registration of each session is ${refusesFirst ? "refused" : "accepted"}`);
  const wanted = planned;
  const said: Row = {};
  if (["restart", "restart-lost", "never", "unconfirmed"].includes(kind)) {
    const refuses = join(copy.directory, "broker/refuses-registrations");
    const confirms = `^PUT /api/v2/issues/${issue}/runs/[^/?]+/launches/`;
    await within(2400, "Dispatch has the launch of the planned task", async () => (await launches(issue)).length > 0);
    const from = Date.now();
    if (kind === "never") writeFileSync(refuses, "");
    else if (kind === "restart-lost") await staging("on", issue, "dispatch", "lose-answer", "--from", "daemon", "--match", confirms);
    else await staging("on", issue, "dispatch", kind === "restart" ? "hold" : "refuse", "--from", "daemon", "--match", confirms);
    const late = (each: Row) => Date.parse(each.at) >= from;
    if (kind === "never") await within(600, "the broker refused the key of the planned task", async () => registrations().some((each) => late(each) && each.status === 403));
    else {
      await within(600, "the broker took the key of the planned task", async () => registrations().some((each) => late(each) && each.status < 300));
      await Bun.sleep(8_000);
    }
    said.met = JSON.parse(await staging("met", issue).catch((error) => JSON.stringify(String(error))));
    if (kind.startsWith("restart")) {
      await staging("do", issue, "daemon", "restart");
      say("the daemon started again");
    } else {
      await Bun.sleep(40 * 60_000);
      const key = (await rows("workflow_run_launches", issue)).map(({ run_id, start_no, session, worker_key_thumbprint, ended_at }) => ({ run_id, start_no, session, worker_key_thumbprint, ended_at }));
      said.during = { launches: key, published: JSON.parse(await staging("read", issue, "published").catch((error) => JSON.stringify(String(error)))) };
      say("40 minutes are over");
    }
    if (kind === "never") rmSync(refuses, { force: true });
    else await staging("off", issue, "dispatch");
    writeFileSync(join(runDir, "fault.json"), JSON.stringify({ from: new Date(from).toISOString(), until: new Date().toISOString(), ...said }, null, 1));
    step("the fault met the start", kind === "never" || JSON.stringify(said.met) !== "[]", said.met ?? null);
  }
  const reports = () => rows("workflow_run_reports", issue);
  if (kind === "wait") await within(1800, "Dispatch has a declared wait", async () => {
    const runs = await plannedRuns(issue);
    return (await rows("workflow_task_waits", issue)).some(({ attempt }) => runs.includes(attempt));
  });
  await within(planned > 1 ? 3600 : 1500, `Dispatch has ${wanted} report(s) of the planned tasks`, async () => {
    const sent = requests(issue).filter(({ method, path, status }) => method === "PUT" && /\/runs\/[^/]+\/reports/.test(path) && status < 300);
    const paths = [...new Set(sent.map(({ path }) => path))];
    if (paths.length < wanted) return false;
    const runs = await plannedRuns(issue);
    return paths.filter((path) => runs.some((run) => path.includes(run))).length >= wanted;
  });
  await Bun.sleep(45_000);
  const all = { registrations: registrations(), requests: requests(issue), waits: await rows("workflow_task_waits", issue).catch(String), reports: await reports().catch(String), launches: await launches(issue).catch(String) };
  writeFileSync(join(runDir, "evidence.json"), JSON.stringify(all, null, 1));
  const conversation = await staging("read", issue, "conversation", "implementer").catch((error) => `"${String(error).slice(0, 300).replaceAll('"', "'")}"`);
  writeFileSync(join(runDir, "conversation.json"), conversation);
  await staging("read", issue, "log").then((log) => writeFileSync(join(runDir, "daemon-log.json"), log)).catch(() => {});

  const own = Array.isArray(all.launches) ? all.launches : [];
  const judged = kind === "never" ? own.slice(-1) : own;
  step("one launch for each task", kind === "never" ? own.length > 0 : own.length === wanted + (kind === "roles" ? 1 : 0), own.map((each) => ({ attempt: each.run_id, launch: each.launch, agent: each.agent_key, key: each.worker_key_thumbprint, session: each.session })));
  const session = judged[0]?.session;
  const of1 = (session: string) => all.registrations.filter((each) => each.session === session);
  const registered = of1(session);
  const order = registered.map(({ status }) => status);
  const refused = order.includes(403) || (own.slice(0, -1).some((each) => !each.session) && all.registrations.some(({ at, status }) => status === 403 && at < registered.at(-1)?.at));
  step("registration", kind === "never" ? refused && order.at(-1) < 300 : refusesFirst ? order[0] === 503 && order.slice(1).some((status) => status < 300) : order[0] < 300, registered);
  step("key at Dispatch", judged.length > 0 && judged.every((each) => each.worker_key_thumbprint && each.worker_key_thumbprint === of1(each.session).at(-1)?.thumbprint), own.map((each) => [each.agent_key, each.worker_key_thumbprint]));
  const of = (method: string, path: RegExp) => all.requests.filter((each) => each.method === method && path.test(each.path));
  const reads = of("GET", /\/agents\/[^/]+\/task$/).filter(({ caller }) => own.some((each) => each.session === caller));
  step("task read", judged.every((each) => reads.some(({ caller, status }) => caller === each.session && status === 200)) && !reads.some(({ status }) => status === 403), reads);
  const sent = of("PUT", /\/runs\/[^/]+\/reports/);
  const runs = await plannedRuns(issue);
  const ofPlan = (path: string) => runs.some((run) => path.includes(run));
  step("report accepted", new Set(sent.filter(({ status, path }) => status < 300 && ofPlan(path)).map(({ path }) => path)).size === wanted, sent);
  const counted = Array.isArray(all.reports) ? all.reports.filter(({ run_id }) => runs.includes(run_id)) : [];
  step("report counted once", counted.length >= wanted && new Set(counted.map(({ run_id }) => run_id)).size === counted.length, Array.isArray(all.reports) ? all.reports.map(({ id, run_id, launch, state, commit_id }) => ({ id, run_id, launch, state, commit_id })) : all.reports);
  if (kind === "wait") {
    const waits = Array.isArray(all.waits) ? all.waits.filter(({ attempt }) => runs.includes(attempt)) : [];
    const answers = of("PUT", /\/workflow\/waits\//);
    step("wait accepted", waits.length === 1 && answers.some(({ status }) => status === 200), { answers, waits });
    const ended = waits[0]?.ended_at;
    const ownSent = sent.filter(({ path }) => ofPlan(path));
    step("wait ended by its time", ended && waits[0].end_reason === "deadline", { ended, reason: waits[0]?.end_reason });
    step("report after the wait", ended && ownSent.every(({ time }) => Date.parse(time) > Date.parse(ended)), { ended, sent: ownSent.map(({ time }) => time) });
  }
  code = red.length === 0 ? 0 : 1;
  console.log(red.length === 0 ? `PASS keys-${kind} in ${Math.round((Date.now() - began) / 1000)} s` : `FAIL keys-${kind}: ${red.join(", ")}`);
} catch (error) {
  console.log(`UNKNOWN ${String(error).slice(0, 900)}`);
}
await runner("cleanup", "--abort").catch((error) => console.log(`cleanup: ${String(error).slice(0, 300)}`));
process.exit(code);
