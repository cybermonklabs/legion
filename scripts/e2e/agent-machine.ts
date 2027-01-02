#!/usr/bin/env bun
import {
  existsSync,
  mkdirSync,
  openSync,
  readdirSync,
  readFileSync,
  readlinkSync,
  writeFileSync,
} from "node:fs";
import { basename, dirname, join, resolve } from "node:path";
import { parseArgs } from "node:util";

const usage = `usage: bun scripts/e2e/agent-machine.ts --config LEGION_YAML --run-dir DIR [OPTIONS]

One issue on a machine whose daemon runs its agents in panes of tmux. It runs beside that daemon, as the
COMMAND of agent-system.ts --runtime tmux. Three implementers work at once. The script kills the daemon,
starts it again, and then stops the issue as a person. It passes when each agent goes on as the same
process in the same conversation, one of them reports once, and the stop ends every process of the issue.

  --program NAME     the program of each agent: omp, claude-code or codex (omp)
  --spec-file FILE   the text of the issue (agent-machine-texts/work.md)
  --down SECONDS     how long the daemon stays away (30)

Exit 0 is PASS, 1 is FAIL, and 2 is UNKNOWN: the script could not see what it judges.`;

const text = { type: "string" } as const;
const { values } = parseArgs({
  options: {
    config: text,
    "run-dir": text,
    program: { ...text, default: "omp" },
    "spec-file": { ...text, default: join(import.meta.dir, "agent-machine-texts/work.md") },
    down: { ...text, default: "30" },
    help: { type: "boolean", short: "h" },
  },
});
const command = { omp: "omp acp", "claude-code": "claude-agent-acp", codex: "codex-acp" }[
  values.program
];
if (values.help || !command || !values.config || !values["run-dir"]) {
  console.error(usage);
  process.exit(values.help ? 0 : 2);
}
const config = resolve(values.config);
const dir = resolve(values["run-dir"]);

class Unknown extends Error {}
class Wrong extends Error {}
const tell = (...words: unknown[]) => console.log(new Date().toISOString(), ...words);
const keep = (name: string, value: unknown) =>
  writeFileSync(
    join(dir, name),
    typeof value === "string" ? value : `${JSON.stringify(value, null, 2)}\n`
  );

type Process = { pid: number; start: string; argv: string[]; env: string[] };
type Attempt = {
  id: string;
  definition: { role: string; agent?: string };
  launches: { number: number; session?: string; ended_at?: string | null }[];
  report?: unknown;
};

function processes(): Process[] {
  const found = readdirSync("/proc")
    .filter((name) => /^\d+$/.test(name))
    .flatMap((pid) => {
      try {
        const read = (file: string) => readFileSync(`/proc/${pid}/${file}`, "utf8");
        const stat = read("stat");
        const fields = stat.slice(stat.lastIndexOf(")") + 2).split(" ");
        if (fields[0] === "Z" || fields[0] === "X") return [];
        return [
          {
            pid: Number(pid),
            start: fields[19],
            argv: read("cmdline").split("\0"),
            env: read("environ").split("\0"),
          },
        ];
      } catch {
        return [];
      }
    });
  if (!found.some(({ pid }) => pid === process.pid))
    throw new Unknown("the script does not see its own process");
  return found;
}
const ofIssue = (issue: string) =>
  processes().filter(({ env }) => env.includes(`LEGION_ISSUE=${issue}`));
const said = ({ argv }: Process) => argv.join(" ").trim();
const nameOf = ({ pid, start }: Process) => `${pid}:${start}`;
const writerOf = (all: Process[], name: string) =>
  all.find(({ argv }) => argv.includes(name) && argv.at(-2)?.startsWith("/"));
const daemons = () =>
  processes().filter(
    ({ pid, argv }) =>
      argv.some((word) => word === config || word === `--config=${config}`) &&
      basename(readlinkSync(`/proc/${pid}/exe`)) === "legiond"
  );

async function run(
  argv: string[],
  env: Record<string, string | undefined> = process.env
): Promise<string> {
  const child = Bun.spawn(argv, { env, stdin: "ignore", stderr: "pipe" });
  const [out, err] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
  ]);
  if ((await child.exited) !== 0)
    throw new Error(`${argv.slice(0, 3).join(" ")}: ${(err || out).trim().slice(-1500)}`);
  return out;
}
const runner = (verb: string, ...words: string[]) =>
  run([
    process.execPath,
    join(import.meta.dir, "staging-run.ts"),
    verb,
    "--run-dir",
    dir,
    ...words,
  ]);

async function within<T>(
  seconds: number,
  what: string,
  met: () => T | undefined | false | Promise<T | undefined | false>
): Promise<T> {
  let why = "";
  for (const end = Date.now() + seconds * 1000; Date.now() < end; await Bun.sleep(1000))
    try {
      const got = await met();
      if (got) {
        tell(what);
        return got;
      }
    } catch (error) {
      if (error instanceof Wrong) throw error;
      why = `: ${error}`;
    }
  throw new Unknown(`${what}: not within ${seconds} seconds${why}`);
}

async function attemptsOf(issue: string): Promise<Attempt[]> {
  const { DISPATCH_URL: _url, AGENT_SECRETS_URL: _broker, ...rest } = process.env;
  const env = {
    ...rest,
    DISPATCH_URL: process.env.STAGING_RUN_DISPATCH_URL,
    DISPATCH_TOKEN: process.env.STAGING_RUN_SCRATCH_TOKEN,
    DISPATCH_SESSION_ID: "staging-run-probe",
    DISPATCH_HOST: "omp",
  };
  const answer = await run(
    [
      process.env.STAGING_RUN_DISPATCH_BIN ?? "dispatch",
      "api",
      "--path",
      `/api/v2/issues/${issue}/workflow`,
    ],
    env
  );
  const { attempts } = JSON.parse(answer) as { attempts: Attempt[] };
  keep("workflow.json", attempts);
  return attempts.filter(({ definition }) => definition.role === "implementer");
}

const times = (file: string) =>
  readFileSync(file, "utf8")
    .split("\n")
    .filter((line) => /^\d+\.\d+$/.test(line))
    .map(Number);

async function main() {
  if (existsSync(dir)) throw new Unknown(`${dir} is there already`);
  mkdirSync(dirname(dir), { recursive: true });
  const spec = resolve(values["spec-file"]);
  await runner("create", "--case", `agent-machine-${values.program}`, "--spec-file", spec);
  const { issue } = JSON.parse(readFileSync(join(dir, "manifest.json"), "utf8")) as {
    issue: string;
  };
  await runner("start");
  tell(`${issue} is started`);

  const names = ["agent-machine-report", "agent-stop-turn", "agent-stop-job"];
  const files = names.map((name) => `/tmp/${name}.log`);
  const before = await within(2400, "three implementers run their commands", () => {
    const all = ofIssue(issue);
    return (
      names.every((name) => writerOf(all, name)) &&
      files.every((file) => times(file).length >= 10) &&
      all
    );
  });
  keep("before.txt", before.map((each) => `${nameOf(each)} ${said(each)}\n`).join(""));
  const programs = before.filter((each) => said(each).includes(command as string));
  if (programs.length < 3)
    throw new Wrong(
      `${programs.length} processes of ${issue} are "${command}", want one for each implementer`
    );
  const first = await attemptsOf(issue);
  const sessions = first.map(({ launches }) => launches.at(-1)?.session);
  if (sessions.length !== 3 || sessions.some((session) => !session))
    throw new Unknown(`the three implementers have the conversations ${JSON.stringify(sessions)}`);
  tell("the conversations are", sessions.join(", "));

  const [daemon, ...more] = daemons();
  if (!daemon || more.length > 0) throw new Unknown(`not one legiond runs with ${config}`);
  const legion = join(readlinkSync(`/proc/${daemon.pid}/exe`), "../legion");
  const cwd = readlinkSync(`/proc/${daemon.pid}/cwd`);
  process.kill(daemon.pid, "SIGKILL");
  const killed = Date.now() / 1000;
  tell(`the daemon ${daemon.pid} is killed`);
  await Bun.sleep(Number(values.down) * 1000);
  if (daemons().length > 0) throw new Unknown("a daemon runs again before the script started it");
  const log = openSync(join(dir, "daemon.log"), "a");
  Bun.spawn(["setsid", legion, ...daemon.argv.slice(1).filter((word) => word !== "")], {
    cwd,
    env: Object.fromEntries(
      daemon.env
        .filter(Boolean)
        .map((each) => [each.replace(/=.*/s, ""), each.replace(/^[^=]*=/, "")])
    ),
    stdio: ["ignore", log, log],
  }).unref();
  const port = (Bun.YAML.parse(readFileSync(config, "utf8")) as { port?: number }).port ?? 13370;
  await within(
    180,
    "the new daemon answers",
    async () => (await fetch(`http://127.0.0.1:${port}/healthz`)).ok
  );
  await Bun.sleep(60_000);

  const wrong: string[] = [];
  const alive = new Set(processes().map(nameOf));
  for (const each of before.filter(
    (one) =>
      programs.includes(one) ||
      names.some((name) => one.argv.includes(name)) ||
      said(one).includes(" launcher")
  ))
    if (!alive.has(nameOf(each)))
      wrong.push(
        `the process ${nameOf(each)} did not outlive the daemon: ${said(each).slice(0, 200)}`
      );
  for (const file of files) {
    const seen = [killed - 10, ...times(file).filter((at) => at > killed - 10), Date.now() / 1000];
    const gap = Math.max(...seen.slice(1).map((at, one) => at - seen[one]));
    if (gap > 10) wrong.push(`${file} got no line for ${gap.toFixed(1)} seconds`);
  }
  if (wrong.length > 0) throw new Wrong(wrong.join("; "));
  tell("every agent and every command went on without the daemon");

  writeFileSync(`${files[0]}.end`, "");
  const reported = () => attemptsOf(issue).then((all) => all.filter(({ report }) => report));
  await within(1800, "the report is accepted", async () => (await reported()).length > 0);
  await Bun.sleep(60_000);
  const last = await attemptsOf(issue);
  if (last.length !== 3) wrong.push(`the three tasks have ${last.length} attempts`);
  if ((await reported()).length !== 1)
    wrong.push(`${(await reported()).length} tasks have a report, want one`);
  for (const [at, { launches }] of last.entries())
    if (launches.length !== 1 || launches[0].session !== sessions[at])
      wrong.push(
        `the implementer of ${sessions[at]} has the launches ${JSON.stringify(launches)}, want its first alone`
      );
  if (wrong.length > 0) throw new Wrong(wrong.join("; "));
  tell("the report is accepted once, in the conversation that took the task");

  const stop = Bun.spawn(
    [
      "bash",
      join(import.meta.dir, "agent-stop.sh"),
      "--issue",
      issue,
      "--turn",
      files[1],
      "--job",
      files[2],
      "--quiet",
      "120",
    ],
    { stdio: ["ignore", "inherit", "inherit"] }
  );
  const code = await stop.exited;
  if (code === 2) throw new Unknown("agent-stop.sh could not see the stop");
  if (code !== 0) throw new Wrong("the stop of the person did not end the issue");
  const left = ofIssue(issue);
  if (left.length > 0)
    throw new Wrong(
      `${left.length} processes of ${issue} are left: ${said(left[0]).slice(0, 200)}`
    );
}

try {
  await main();
  console.log(
    "PASS: the agents outlived their daemon, one reported once, and the stop ended all of them"
  );
} catch (error) {
  const wrong = error instanceof Wrong;
  console.log(`${wrong ? "FAIL" : "UNKNOWN"}: ${(error as Error).message}`);
  process.exit(wrong ? 1 : 2);
}
