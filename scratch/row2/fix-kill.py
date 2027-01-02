import sys

base = sys.argv[1]


def edit(path, *pairs):
    text = open(base + path).read()
    for old, new in pairs:
        if text.count(old) != 1:
            sys.exit(f"{path}: {text.count(old)} times: {old[:90]}")
        text = text.replace(old, new)
    open(base + path, "w").write(text)


edit(
    "scripts/e2e/agent-staging.ts",
    (
        "  agent-staging.ts do ISSUE kill agent|envoy-agent|launcher [ROLE]\n",
        "  agent-staging.ts do ISSUE kill agent|envoy-agent|launcher [ROLE]\n"
        "  agent-staging.ts do ISSUE kill-after turn|message|start|wait|report|end agent|envoy-agent|launcher|daemon [ROLE]\n",
    ),
    (
        "async function kill(issue: string, who: string, role: string): Promise<unknown> {\n  const pod = await needPod(issue);\n",
        "async function targetsOf(pod: Pod, issue: string, who: string, role: string) {\n",
    ),
    (
        """  if (pids.length === 0) throw new Error(`no ${who} runs`);
  await inPod(pod, "sh", "-c", `kill -${signal} ${pids.join(" ")}`);
  return pids;
}
""",
        """  return { signal, pids };
}
async function kill(issue: string, who: string, role: string): Promise<unknown> {
  const pod = await needPod(issue);
  const { signal, pids } = await targetsOf(pod, issue, who, role);
  if (pids.length === 0) throw new Error(`no ${who} runs`);
  await inPod(pod, "sh", "-c", `kill -${signal} ${pids.join(" ")}`);
  return pids;
}

const writes = ["turn", "message", "start", "wait", "report", "end"];
type Watched = { dirs: string[]; step: string; signal: string; pids: number[]; seconds: number };
async function killAfterWrite({ dirs, step, signal, pids, seconds }: Watched) {
  const { readdirSync, readFileSync, writeSync } = require("node:fs") as typeof import("node:fs");
  const json = (path: string) => {
    try {
      return JSON.parse(readFileSync(path, "utf8"));
    } catch {}
  };
  const requests = new Map<string, string>();
  const marksIn = (dir: string): string[] => {
    if (step === "start") {
      const task = json(`${dir}/saved/task.json`);
      return task?.state === "started" ? [`${task.attempt} ${task.launch} ${task.at}`] : [];
    }
    if (step === "wait" || step === "report") {
      let names: string[] = [];
      try {
        names = readdirSync(`${dir}/saved`).filter((name) => /^(?!task\\.|.*\\.answer\\.).*\\.json$/.test(name));
      } catch {}
      for (const name of names)
        if (!requests.has(name)) {
          const kind = json(`${dir}/saved/${name}`)?.kind;
          if (kind) requests.set(name, kind);
        }
      return names.filter((name) => requests.get(name) === step);
    }
    const { open, messages = {}, ends = [] } = json(`${dir}/journal/state.json`) ?? {};
    if (step === "turn") return open ? [open.id] : [];
    if (step === "end") return ends.map((end: { turn: string }) => end.turn);
    return Object.keys(messages).filter((id) => messages[id].proof);
  };
  const marks = () => dirs.flatMap((dir) => marksIn(dir).map((mark) => `${dir} ${mark}`));
  const before = new Set(marks());
  const until = Date.now() + seconds * 1000;
  for (;;) {
    const write = marks().find((mark) => !before.has(mark));
    if (write) {
      writeSync(1, `${JSON.stringify({ at: Date.now() / 1000, step, write })}\\n`);
      for (const pid of pids) process.kill(pid, `SIG${signal}` as NodeJS.Signals);
      return;
    }
    if (Date.now() > until) throw new Error(`no ${step} was written within ${seconds} seconds`);
    await Bun.sleep(2);
  }
}

// The end of the launcher ends this call too, so its exit says nothing once the line is there.
async function killAfter(issue: string, step: string, who: string, role: string) {
  if (!writes.includes(step)) throw new Error(`nothing is written as ${step}`);
  const pod = await needPod(issue);
  const agents = agentsIn(await workOf(issue), role);
  const daemon = who === "daemon";
  const { signal, pids } = daemon ? { signal: "", pids: [] } : await targetsOf(pod, issue, who, role);
  const dirs = agents.map((agent) => `${stateDir}/${agent}/agent`);
  const watched: Watched = { dirs, step, signal, pids, seconds: 1800 };
  const line = await firstLine("exec", pod.name, "--container", "roles", "--", "bun", "-e", `(${killAfterWrite})(${JSON.stringify(watched)})`);
  const told = JSON.parse(line);
  if (daemon) await killDaemon();
  else if (pids.length === 0) {
    const until = Date.now() + 2 * 60 * 1000;
    for (;;)
      try {
        return { ...told, who, pids: await kill(issue, who, role), late: true };
      } catch (error) {
        if (Date.now() > until) throw error;
      }
  }
  return { ...told, who, pids };
}
""",
    ),
    (
        """function kubectlWith(input: string | undefined, ...args: string[]): Promise<string> {
  const context = process.env.AGENT_STAGING_CONTEXT;
  const cluster = context ? ["--context", context] : ["--kubeconfig", "/dev/null"];
  const namespace = ["--namespace", required("AGENT_STAGING_NAMESPACE")];
  return run(["kubectl", ...cluster, ...namespace, ...args], undefined, input);
}
""",
        """function kubectlArgv(...args: string[]): string[] {
  const context = process.env.AGENT_STAGING_CONTEXT;
  const cluster = context ? ["--context", context] : ["--kubeconfig", "/dev/null"];
  return ["kubectl", ...cluster, "--namespace", required("AGENT_STAGING_NAMESPACE"), ...args];
}
function kubectlWith(input: string | undefined, ...args: string[]): Promise<string> {
  return run(kubectlArgv(...args), undefined, input);
}
async function firstLine(...args: string[]): Promise<string> {
  const child = Bun.spawn(kubectlArgv(...args), { stdin: "ignore", stdout: "pipe", stderr: "pipe" });
  const [out, err] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  const [line] = out.split("\\n");
  if (!line) throw new Error(`the watch in the pod ended: ${err.trim().slice(0, 600)}`);
  return line;
}
""",
    ),
    (
        """      if (what === "kill") return kill(issue, who, role);
""",
        """      if (what === "kill") return kill(issue, who, role);
      if (what === "kill-after") return killAfter(issue, who, words[2] ?? "", words[3] ?? "implementer");
""",
    ),
    (
        """  const row = (type: string, uuid: string, content: unknown, more = {}) =>
""",
        """  const home = mkdtempSync(join(tmpdir(), "agent-staging-writes-"));
  try {
    for (const dir of ["journal", "saved"]) mkdirSync(join(home, dir));
    const write = (path: string, what: unknown) => writeFileSync(join(home, path), JSON.stringify(what));
    const state = { open: { id: "t1" }, messages: { m1: { proof: "p" }, m2: {} }, ends: [{ turn: "t0" }] };
    const started = { state: "started", attempt: "a", launch: 1, at: "1" };
    const after: [string, () => void, string][] = [
      ["turn", () => write("journal/state.json", { ...state, open: { id: "t2" } }), "t2"],
      ["message", () => write("journal/state.json", { ...state, messages: { m2: { proof: "p" } } }), "m2"],
      ["end", () => write("journal/state.json", { ...state, open: null, ends: [{ turn: "t1" }] }), "t1"],
      ["start", () => write("saved/task.json", { ...started, at: "2" }), "a 1 2"],
      ["wait", () => write("saved/w2.json", { kind: "wait" }), "w2.json"],
      ["report", () => write("saved/r2.json", { kind: "report" }), "r2.json"],
    ];
    for (const [step, happens, want] of after) {
      write("journal/state.json", state);
      write("saved/task.json", started);
      for (const kind of ["wait", "report"]) {
        rmSync(join(home, `saved/${kind[0]}2.json`), { force: true });
        write(`saved/${kind[0]}1.json`, { kind });
        write(`saved/${kind[0]}1.answer.json`, { kind });
      }
      const target = Bun.spawn(["sleep", "60"]);
      const watched: Watched = { dirs: [home], step, signal: "KILL", pids: [target.pid], seconds: 20 };
      const watch = Bun.spawn(["bun", "-e", `(${killAfterWrite})(${JSON.stringify(watched)})`], { stdout: "pipe" });
      await Bun.sleep(700);
      same(`before the ${step}`, target.exitCode, null);
      const ended = performance.now();
      happens();
      const said = JSON.parse(await new Response(watch.stdout).text());
      await target.exited;
      same(`after the ${step}`, [said.write, target.signalCode], [`${home} ${want}`, "SIGKILL"]);
      same(`soon after the ${step}`, performance.now() - ended < 1000, true);
    }
  } finally {
    rmSync(home, { recursive: true, force: true });
  }

  const row = (type: string, uuid: string, content: unknown, more = {}) =>
""",
    ),
)
edit(
    "scripts/e2e/docs/agent-staging.md",
    (
        "- `do ISSUE end-pod` deletes",
        """- `do ISSUE kill-after WRITE agent|envoy-agent|launcher|daemon [ROLE]` waits in the pod until the role's agent has a new write on its disk, and kills that process within milliseconds.
  The daemon runs in another pod, so its kill comes about a second later.
  `WRITE` is `turn` (a turn is open), `message` (a message is in the conversation), `start` (a task is started), `wait`, `report` or `end` (the end of a turn).
  A write that was there before counts for nothing, so the order must run before the write happens.
  It prints the time `at`, the `write` and the `pids`, and fails when nothing is written within 30 minutes.
  Where the agent has no program when the write comes, it kills the program as soon as one runs, and prints `late`.

- `do ISSUE end-pod` deletes""",
    ),
)
