#!/usr/bin/env bun
import {
  appendFileSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  writeFileSync,
} from "node:fs";
import { dirname, join, resolve } from "node:path";
import { parseArgs } from "node:util";
import { type Person, Refused, View } from "./agent-view-person";
import {
  agents,
  Copy,
  daemons,
  type Live,
  note,
  now,
  program,
  Unknown,
  until,
} from "./lib/agent-view-copy";
import { asked, neverWaited } from "./lib/agent-view-asked";
import { inside, type Place } from "./lib/agent-view-inside";
import { serveModel } from "./lib/agent-view-model";

const usage = `agent-view-pods.ts: a person watches an agent of Legion in its real pod, with a real daemon

  agent-view-pods.ts run --binaries DIR --out DIR --program PROGRAM --part PART --case CASE [--control]
      starts a copy of the whole system (agent-system.ts) for one case, and ends it with the case
  agent-view-pods.ts play --out DIR --program PROGRAM --part PART --case CASE [--control]
      plays the case on the copy that AGENT_SYSTEM names, as the COMMAND of agent-system.ts

PROGRAM is omp, claude or codex. The agent is the architect of an issue that has no work.
PART is one of these, and CASE is a case of agent-view-cases.ts:
  daemon-down  the daemon of the project is stopped, and the case runs while it stays down (basic, message, stop, two)
  new-pod      what the case orders against the agent replaces the agent's pod (restart, long).
               The case asked is not in that file: the architect has finished its task, so only a message starts it
               again. A person writes while the pod is replaced, until one such start had to wait for the pod.
  inside       CASE is no case of that file but a pod, issue or controller. A command of the agent there tries the
               launcher's socket, and a stop and a ! command that do not come from Dispatch; each must be refused.
               Each way is also tried by somebody who may, and must then work.
The controller's pod on omp has no plugins of Legion and Envoy: with them Oh My Pi ends at the controller's start.
The case basic on codex runs with the model gpt-6.1-sol, which sends a summary of its reasoning at about every second
turn: gpt-6.2-sol-daybreak sends none. A run without one is UNKNOWN.
With --control the order of new-pod does nothing, and the case must not pass.
In restart and long on omp, what the earlier rows lack of their writer, message and time is named and fails no case:
they need release 7 of the program.

MODEL_GATEWAY_URL and MODEL_TOKEN_COMMAND are those of agent-system.ts.
Exit 0 is PASS, 1 is FAIL, and 2 is UNKNOWN. The last line says why.`;

const here = import.meta.dir;
const root = resolve(here, "../..");
const programs = { omp: "omp", claude: "claude-code", codex: "codex" } as const;
type Program = keyof typeof programs;
const cases = {
  "daemon-down": ["basic", "message", "stop", "two"],
  "new-pod": ["restart", "long", "asked"],
  inside: ["issue", "controller"],
} as const;
type Part = keyof typeof cases;
type Settings = { out: string; program: Program; part: Part; name: string; control: boolean };

async function begin(copy: Copy, { program, part, name }: Settings): Promise<string> {
  const spec = join(here, "agent-view-texts", name === "asked" ? "hands-over.md" : "waits.md");
  await copy.runner("create", "--case", `agent-view-${part}-${name}-${program}`, "--spec-file", spec);
  const manifest = readFileSync(join(copy.out, "run/manifest.json"), "utf8");
  copy.issue = JSON.parse(manifest).issue;
  await copy.runner("start");
  note("the issue is", copy.issue);
  const own = await until("the architect's session", 900, async () =>
    (await copy.claims()).findLast(({ role, session }) => role === "architect" && session)
  );
  note("the architect is", { session: own.session, generation: own.generation });
  const person = copy.person("first", copy.system.person);
  copy.person("second", "grace@example.com");
  await idle(person, own.session);
  note("the agents of the issue are", await copy.running());
  note("the processes of agents are", agents());
  const other = agents().filter(({ role, name }) => role === "architect" && !name.startsWith(program));
  if (other.length > 0) throw new Unknown(`the architect runs ${other[0].name}, not ${program}`);
  return own.session;
}

function idle(person: Person, session: string) {
  return until(`the end of the turn of ${session}`, 1200, async () => {
    const view = new View(person, session);
    try {
      await view.opened();
      const rests = () => view.rows.size > 0 && view.turn?.running !== true;
      if (!(await view.until(rests, 60_000))) return undefined;
      return (await view.until(() => !rests(), 20_000)) ? undefined : true;
    } catch (error) {
      if (!(error instanceof Refused)) throw error;
      throw new Error(`the view: ${error.message}`);
    } finally {
      view.close();
    }
  });
}

async function view(copy: Copy, session: string, name: string): Promise<number> {
  const own = [process.execPath, import.meta.path];
  const child = Bun.spawn(
    [process.execPath, join(here, "agent-view-cases.ts"), name, session, "--run-dir", copy.out],
    {
      cwd: root,
      env: {
        ...process.env,
        AGENT_VIEW_DISPATCH_URL: copy.system.dispatch.url,
        AGENT_VIEW_TOKEN_FILE: join(copy.out, "first"),
        AGENT_VIEW_SECOND_TOKEN_FILE: join(copy.out, "second"),
        AGENT_VIEW_MODEL_REQUESTS: program(join(copy.out, "requests.sh"), [
          ...own,
          "requests",
          "--out",
          copy.out,
          "--",
        ]),
        AGENT_VIEW_ORDER: process.env.AGENT_VIEW_ORDER ?? "",
      },
      stdio: ["ignore", "inherit", "inherit"],
    }
  );
  return child.exited;
}

const verdictOf = (code: number) => (code === 0 ? "PASS" : code === 1 ? "FAIL" : "UNKNOWN");

const ofIssue = () => agents().filter(({ role }) => role !== "controller");

async function daemonDown(copy: Copy, session: string, name: string): Promise<string[]> {
  const before = daemons();
  note("the daemon's processes before the stop:", before);
  if (before.length === 0) throw new Unknown("nobody sees the process of the daemon that runs");
  await copy.order("daemon", "stop");
  const gone = { processes: daemons(), pods: await copy.staging<string[]>("read", copy.issue, "daemon-pods") };
  note("after the stop:", gone);
  if (gone.processes.length + gone.pods.length > 0) throw new Unknown("the daemon was not stopped");
  let looks = 0;
  let seen = 0;
  const look = setInterval(() => {
    const left = daemons();
    looks++;
    seen += left.length;
    appendFileSync(join(copy.out, "daemon.jsonl"), `${JSON.stringify({ at: now(), left })}\n`);
  }, 2000);
  const code = await view(copy, session, name);
  clearInterval(look);
  note(`${verdictOf(code)} the case ${name}, while the daemon was down`);
  note(`a daemon was there in ${seen} of ${looks} looks during the case`);
  const found = code === 0 ? [] : [`${code === 1 ? "" : "UNKNOWN "}the case ${name} did not pass`];
  if (looks === 0 || seen > 0) found.push("UNKNOWN the daemon was not down for the whole case");

  const state = async () => ({
    pods: (await copy.pods()).map(({ uid, phase }) => `${uid} ${phase}`),
    agents: agents(),
  });
  const old = ofIssue();
  note("control: before the order that needs the daemon:", await state());
  if (old.length === 0) found.push("UNKNOWN control: nobody sees the program of the agent that runs");
  await copy.order("end-pod");
  await until("the end of the agents of the old pod", 120, async () =>
    ofIssue().some(({ pid }) => old.some((each) => each.pid === pid)) ? undefined : true
  );
  note("control: the old pod ended:", await state());
  const end = Date.now() + 120_000;
  let early: Live[] = [];
  while (Date.now() < end && early.length === 0) {
    early = ofIssue();
    await Bun.sleep(1000);
  }
  note("control: 120 s later, without the daemon:", await state());
  if (early.length > 0) found.push("UNKNOWN control: an agent started without the daemon");
  await copy.order("daemon", "start");
  const later = await until("an agent after the start of the daemon", 600, async () => {
    const live = ofIssue();
    return live.length > 0 ? live : undefined;
  }).catch((error: Error) => error.message);
  note("control: after the start of the daemon:", await state());
  if (typeof later === "string") found.push(`UNKNOWN control: ${later}`);
  return found;
}

async function askedStart(copy: Copy, person: Person, session: string, control: boolean) {
  const found = await asked(copy, person, session, control, () => idle(person, session));
  if (!control) return found;
  if (neverWaited(found)) return [];
  return [`without a new pod the case gives: ${found.join("; ") || "PASS"}`];
}

async function newPod(copy: Copy, session: string, name: string, control: boolean) {
  const own = [process.execPath, import.meta.path, "order", "--out", copy.out];
  process.env.AGENT_VIEW_ORDER = program(
    join(copy.out, "order.sh"),
    control ? ["/usr/bin/true"] : own
  );
  const before = await copy.pod();
  note("the pod before the case:", before);
  const code = await view(copy, session, name);
  const after = await copy.pod();
  note("the pod after the case:", after);
  note(`${verdictOf(code)} the case ${name}`);
  const replaced = before !== undefined && after !== undefined && before.uid !== after.uid;
  if (control)
    return code === 2 && !replaced
      ? []
      : [`the case ${name} gives ${verdictOf(code)} for a pod that was not replaced`];
  const claim = (await copy.claims()).findLast(({ role }) => role === "architect");
  note("the architect is now", claim);
  const found = code === 0 ? [] : [`${code === 1 ? "" : "UNKNOWN "}the case ${name} did not pass`];
  if (!replaced) found.push("UNKNOWN the pod was not replaced");
  if (claim?.session !== session) found.push("the agent has another session after the new pod");
  return found;
}

async function order(out: string) {
  const copy = new Copy(out);
  copy.issue = JSON.parse(readFileSync(join(out, "run/manifest.json"), "utf8")).issue;
  const pod = await copy.pod();
  if (!pod) throw new Unknown("the issue has no pod");
  await copy.order("end-pod");
  console.log(`pod ${pod.uid} ended`);
}

async function play(settings: Settings): Promise<number> {
  const { out, program, part, name, control } = settings;
  mkdirSync(out, { recursive: true });
  const title = `${part} ${name} on ${program}${control ? ", control" : ""}`;
  const copy = new Copy(out);
  if (program === "omp") process.env.AGENT_VIEW_ROWS_WAIT_FOR = "release 7";
  let found: string[];
  try {
    const session = await begin(copy, settings);
    const person = copy.person("first", copy.system.person);
    found =
      part === "daemon-down"
        ? await daemonDown(copy, session, name)
        : part === "new-pod"
          ? name === "asked"
            ? await askedStart(copy, person, session, control)
            : await newPod(copy, session, name, control)
          : await inside(copy, person, name as Place, program, (of) => idle(person, of));
  } catch (error) {
    found = [`UNKNOWN ${error instanceof Error ? error.message : error}`];
  }
  await copy.runner("capture", "--label", "end").catch((error) => note(String(error)));
  await copy.runner("cleanup", "--abort").catch((error) => note(String(error)));
  const wrong = found.filter((line) => !line.startsWith("UNKNOWN"));
  const verdict = wrong.length > 0 ? "FAIL" : found.length > 0 ? "UNKNOWN" : "PASS";
  console.log(`${verdict} ${title}${found.length > 0 ? `: ${found.join("; ")}` : ""}`);
  return { PASS: 0, FAIL: 1, UNKNOWN: 2 }[verdict];
}

async function run(binaries: string, settings: Settings): Promise<number> {
  const { out, program, part, name, control } = settings;
  mkdirSync(out, { recursive: true });
  const gateway = process.env.MODEL_GATEWAY_URL;
  if (!gateway) throw new Unknown("MODEL_GATEWAY_URL is not set");
  const backend = { omp: "omp", claude: "claude", codex: "codex" }[program];
  const roles = ["architect", "planner", "implementer", "tester", "reviewer", "merger"];
  const controlled = part === "inside";
  const file = join(out, "settings.yaml");
  const own = {
    controller: controlled ? "daemon" : "operator",
    acp_roles: controlled ? [...roles, "controller"] : roles,
    worker_backends: { architect: backend, ...(controlled ? { controller: backend } : {}) },
  };
  writeFileSync(file, Bun.YAML.stringify(own, null, 2));
  const model = serveModel(gateway, out);
  const words = ["--out", out, "--program", program, "--part", part, "--case", name];
  const bare = program === "omp" && part === "inside" && name === "controller";
  const summarizes = program === "codex" && name === "basic" ? ["--codex-model", "gpt-6.1-sol:medium"] : [];
  const child = Bun.spawn(
    [
      ...[process.execPath, join(here, "agent-system.ts"), "--binaries", binaries],
      ...["--program", programs[program], "--mail", "listener", "--settings", file],
      ...(bare ? ["--without-plugins"] : []),
      ...summarizes,
      "--",
      ...[process.execPath, import.meta.path, "play", ...words, ...(control ? ["--control"] : [])],
    ],
    {
      cwd: root,
      env: { ...process.env, MODEL_GATEWAY_URL: model.url.origin },
      stdio: ["ignore", "inherit", "inherit"],
    }
  );
  process.on("SIGTERM", () => child.kill("SIGTERM"));
  const code = await child.exited;
  await model.stop(true);
  return code;
}

function requestsWith(out: string, texts: string[]): string[] {
  const bodies = join(out, "bodies");
  return readdirSync(bodies).filter((name) => {
    const body = readFileSync(join(bodies, name), "utf8");
    return texts.every((text) => body.includes(text));
  });
}

const askedByBasic = "This is a test of the live view.";
const firstBy = 500;

type Answer = { status?: number; reasoned?: number; wentOn?: number };

function reasoned(out: string, first: boolean): number {
  const answers = new Map(requestsWith(out, [askedByBasic]).map((n) => [Number(n), {} as Answer]));
  for (const line of readFileSync(join(out, "model.jsonl"), "utf8").split("\n")) {
    const { n, ...news } = line ? (JSON.parse(line) as Answer & { n: number }) : { n: 0 };
    if (answers.has(n)) answers.set(n, { ...answers.get(n), ...news });
  }
  const given = [...answers].filter(([, { status = 0 }]) => status < 400);
  const blank = given.filter(([, answer]) => !answer.reasoned && !answer.wentOn);
  if (given.length === 0 || blank.length > 0)
    throw new Unknown(`the model's answers are not known: ${blank.map(([n]) => n).join(", ") || "none came"}`);
  return given.filter(
    ([, { reasoned: at, wentOn = Number.POSITIVE_INFINITY }]) =>
      at && (!first || wentOn - at >= firstBy)
  ).length;
}

const text = { type: "string" } as const;
const flag = { type: "boolean" } as const;
const { values, positionals } = parseArgs({
  options: { binaries: text, out: text, program: text, part: text, case: text, control: flag, help: flag },
  allowPositionals: true,
});
const [verb, ...rest] = positionals;
const out = values.out ? resolve(values.out) : "";
const part = values.part as Part;
const settings: Settings = {
  out,
  part,
  program: values.program as Program,
  name: values.case ?? "",
  control: values.control === true,
};
const isCase =
  out !== "" &&
  settings.program in programs &&
  part in cases &&
  (cases[part] as readonly string[]).includes(settings.name);

if (verb === "requests" && out)
  console.log(
    rest[0]?.startsWith("--reasoned")
      ? reasoned(out, rest[0] === "--reasoned-first")
      : requestsWith(out, rest).length
  );
else if (verb === "order" && out) await order(out);
else if (verb === "run" && values.binaries && isCase)
  process.exit(await run(resolve(values.binaries), settings));
else if (verb === "play" && isCase) process.exit(await play(settings));
else {
  console.error(usage);
  process.exit(values.help ? 0 : 2);
}
