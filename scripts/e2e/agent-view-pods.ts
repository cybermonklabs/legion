#!/usr/bin/env bun
import {
  appendFileSync,
  chmodSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  writeFileSync,
} from "node:fs";
import { dirname, join, resolve } from "node:path";
import { parseArgs } from "node:util";
import { type Person, Refused, View } from "./agent-view-person";
import { serveModel } from "./lib/agent-view-model";

const usage = `agent-view-pods.ts: a person watches an agent of Legion in its real pod, with a real daemon

  agent-view-pods.ts run --binaries DIR --out DIR --program PROGRAM --part PART --case CASE [--control]
      starts a copy of the whole system (agent-system.ts) for one case, and ends it with the case
  agent-view-pods.ts play --out DIR --program PROGRAM --part PART --case CASE [--control]
      plays the case on the copy that AGENT_SYSTEM names, as the COMMAND of agent-system.ts

PROGRAM is omp, claude or codex. The agent is the architect of an issue that has no work.
PART is one of these, and CASE is a case of agent-view-cases.ts:
  daemon-down  the daemon of the project is stopped, and the case runs while it stays down (basic, message, stop, two)
  new-pod      what the case orders against the agent replaces the agent's pod (restart, long)
With --control the order of new-pod does nothing, and the case must not pass.

MODEL_GATEWAY_URL and MODEL_TOKEN_COMMAND are those of agent-system.ts.
Exit 0 is PASS, 1 is FAIL, and 2 is UNKNOWN. The last line says why.`;

const here = import.meta.dir;
const root = resolve(here, "../..");
const programs = { omp: "omp", claude: "claude-code", codex: "codex" } as const;
type Program = keyof typeof programs;
const cases = {
  "daemon-down": ["basic", "message", "stop", "two"],
  "new-pod": ["restart", "long"],
} as const;
type Part = keyof typeof cases;
type Settings = { out: string; program: Program; part: Part; name: string; control: boolean };

const now = () => new Date().toISOString();
const note = (...words: unknown[]) =>
  console.log(now(), ...words.map((each) => (typeof each === "string" ? each : JSON.stringify(each))));

class Unknown extends Error {}

async function output(argv: string[], env: Record<string, string> = {}): Promise<string> {
  const child = Bun.spawn(argv, {
    cwd: root,
    env: { ...process.env, ...env },
    stdio: ["ignore", "pipe", "pipe"],
  });
  const [out, err] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
  ]);
  if ((await child.exited) === 0) return out;
  throw new Error(`${argv.slice(1, 5).join(" ")}: ${(err.trim() || out.trim()).slice(-600)}`);
}

async function until<T>(what: string, seconds: number, met: () => Promise<T | undefined>) {
  const end = Date.now() + seconds * 1000;
  let why = "";
  while (Date.now() < end) {
    try {
      const got = await met();
      if (got !== undefined) return got;
      why = "";
    } catch (error) {
      why = `: ${error instanceof Error ? error.message : error}`;
    }
    await Bun.sleep(1000);
  }
  throw new Unknown(`${what} did not come within ${seconds} s${why}`);
}

type System = {
  person: string;
  dispatch: { url: string };
  daemon: { config: string; operatorTokenFile: string };
};
type Claim = { token: string; role: string; session: string; generation: number; state: string };
type Pod = { name: string; uid: string; phase: string; ending: number | null };

/** The processes of this machine that are a daemon: each pod is a tree of processes of this machine. */
function daemons(): number[] {
  return readdirSync("/proc")
    .filter((name) => /^\d+$/.test(name))
    .flatMap((pid) => {
      try {
        const [program, verb] = readFileSync(`/proc/${pid}/cmdline`, "utf8").split("\0");
        return /(^|\/)legion$/.test(program) && verb === "start" ? [Number(pid)] : [];
      } catch {
        return [];
      }
    });
}

type Live = { pid: number; name: string; role: string };
/** The programs of agents on this machine. This needs no daemon, and an agent whose role nobody can read has "?". */
function agents(): Live[] {
  return readdirSync("/proc")
    .filter((name) => /^\d+$/.test(name))
    .flatMap((pid) => {
      try {
        const name = readFileSync(`/proc/${pid}/comm`, "utf8").trim();
        if (!/^(omp|claude|codex)/.test(name)) return [];
        let role = "?";
        try {
          const env = readFileSync(`/proc/${pid}/environ`, "utf8").split("\0");
          role = env.find((each) => each.startsWith("LEGION_ROLE="))?.slice(12) || "none";
        } catch {}
        return [{ pid: Number(pid), name, role }];
      } catch {
        return [];
      }
    });
}

class Copy {
  issue = "";
  readonly system: System;

  constructor(readonly out: string) {
    const file = process.env.AGENT_SYSTEM;
    if (!file) throw new Unknown("AGENT_SYSTEM names no copy");
    this.system = JSON.parse(readFileSync(file, "utf8")) as System;
  }

  runner(...words: string[]) {
    const run = join(this.out, "run");
    return output([process.execPath, join(here, "staging-run.ts"), ...words, "--run-dir", run]);
  }

  async staging<T>(...words: string[]): Promise<T> {
    const said = await output([process.execPath, join(here, "agent-staging.ts"), ...words], {
      STAGING_RUN_MANIFEST: join(this.out, "run/manifest.json"),
    });
    return (said.trim() ? JSON.parse(said) : null) as T;
  }

  order = (...words: string[]) => this.staging<unknown>("do", this.issue, ...words);
  pods = () => this.staging<Pod[]>("read", this.issue, "pods");
  running = () => this.staging<unknown[]>("read", this.issue, "agents");

  async pod(): Promise<Pod | undefined> {
    return (await this.pods()).find(({ phase, ending }) => phase === "Running" && ending === null);
  }

  async claims(): Promise<Claim[]> {
    const { bind } = Bun.YAML.parse(readFileSync(this.system.daemon.config, "utf8")) as {
      bind: string;
    };
    const token = readFileSync(this.system.daemon.operatorTokenFile, "utf8").trim();
    const answer = await fetch(`http://${bind}:13370/legion/v1/operator/claims`, {
      headers: { authorization: `Bearer ${token}` },
    });
    if (!answer.ok) throw new Error(`the daemon's claims: HTTP ${answer.status}`);
    return ((await answer.json()) as { claims: Claim[] }).claims;
  }

  person(file: string, name: string): Person {
    const token = `user ${name}`;
    writeFileSync(join(this.out, file), `${token}\n`);
    return { dispatch: this.system.dispatch.url, token };
  }
}

/** Makes an issue whose architect waits for messages, and gives the session of that architect once it is idle. */
async function begin(copy: Copy, { program, part, name }: Settings): Promise<string> {
  const spec = join(here, "agent-view-texts/waits.md");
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
  await until("the end of the architect's first turn", 1200, async () => {
    const view = new View(person, own.session);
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
  note("the agents of the issue are", await copy.running());
  note("the processes of agents are", agents());
  const other = agents().filter(({ role, name }) => role === "architect" && !name.startsWith(program));
  if (other.length > 0) throw new Unknown(`the architect runs ${other[0].name}, not ${program}`);
  return own.session;
}

function program(file: string, words: string[]): string {
  const quoted = words.map((word) => `'${word.replaceAll("'", "'\\''")}'`).join(" ");
  writeFileSync(file, `#!/bin/sh\nexec ${quoted} "$@"\n`);
  chmodSync(file, 0o755);
  return file;
}

/** Runs one case of agent-view-cases.ts on the session and gives its exit code. */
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
  const old = agents();
  note("control: before the order that needs the daemon:", await state());
  if (old.length === 0) found.push("UNKNOWN control: nobody sees the program of the agent that runs");
  await copy.order("end-pod");
  await until("the end of the agents of the old pod", 120, async () =>
    agents().some(({ pid }) => old.some((each) => each.pid === pid)) ? undefined : true
  );
  note("control: the old pod ended:", await state());
  const end = Date.now() + 120_000;
  let early: Live[] = [];
  while (Date.now() < end && early.length === 0) {
    early = agents();
    await Bun.sleep(1000);
  }
  note("control: 120 s later, without the daemon:", await state());
  if (early.length > 0) found.push("UNKNOWN control: an agent started without the daemon");
  await copy.order("daemon", "start");
  const later = await until("an agent after the start of the daemon", 600, async () => {
    const live = agents();
    return live.length > 0 ? live : undefined;
  }).catch((error: Error) => error.message);
  note("control: after the start of the daemon:", await state());
  if (typeof later === "string") found.push(`UNKNOWN control: ${later}`);
  return found;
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

/** Ends the pod of the issue, as agent-view-cases.ts orders it, and prints which one. */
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
  let found: string[];
  try {
    const session = await begin(copy, settings);
    found =
      part === "daemon-down"
        ? await daemonDown(copy, session, name)
        : await newPod(copy, session, name, control);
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
  const file = join(out, "settings.yaml");
  const own = {
    controller: "daemon",
    acp_roles: [...roles, "controller"],
    worker_backends: { architect: backend, controller: backend },
  };
  writeFileSync(file, Bun.YAML.stringify(own, null, 2));
  const model = serveModel(gateway, out);
  const words = ["--out", out, "--program", program, "--part", part, "--case", name];
  const child = Bun.spawn(
    [
      ...[process.execPath, join(here, "agent-system.ts"), "--binaries", binaries],
      ...["--program", programs[program], "--mail", "listener", "--settings", file, "--"],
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

/** How many requests to the model hold each of the texts. */
function requests(out: string, texts: string[]): number {
  const bodies = join(out, "bodies");
  return readdirSync(bodies).filter((name) => {
    const body = readFileSync(join(bodies, name), "utf8");
    return texts.every((text) => body.includes(text));
  }).length;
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

if (verb === "requests" && out) console.log(requests(out, rest));
else if (verb === "order" && out) await order(out);
else if (verb === "run" && values.binaries && isCase)
  process.exit(await run(resolve(values.binaries), settings));
else if (verb === "play" && isCase) process.exit(await play(settings));
else {
  console.error(usage);
  process.exit(values.help ? 0 : 2);
}
