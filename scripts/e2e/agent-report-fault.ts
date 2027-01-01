#!/usr/bin/env bun
// The fault behind agent-report.sh on staging, and the readings that its judge needs.
//
//   agent-report-fault.ts serve
//       the pass-through: a pod in front of staging's Dispatch, which hands every request on. `dispatch_url` of
//       the staging daemon names it while the slot runs. Its switch listens on the loopback address of its own pod.
//   agent-report-fault.ts VERB CASE ISSUE
//       one call of agent-report.sh, which names the verbs and what each prints
//   agent-report-fault.ts --self-test
//
// Which request is matched how:
//   pod      it comes from the address of a pod with the label of the issue. The pass-through reads the addresses
//            again when a request comes from one that it does not know or that is the issue's, and each second
//            while a case runs. So a new pod with the address of another issue's pod can be missed for a second
//   daemon   it does not come from the issue's pod, and its path or the first 4 MiB of its body name the issue
//   report   it writes a report of the issue
// Not cut: Envoy's own connection, so messages still arrive, the login of the pod at the broker, a read of the
// daemon that names only the project, and a stream that was open before the case started.
//
// It works in the namespace `legion` of a cluster where the pass-through stands before staging's Dispatch, and nowhere
// else, on one issue that staging-run.ts made in this run (STAGING_RUN_MANIFEST).
import { readFileSync } from "node:fs";
import * as http from "node:http";

const namespace = "legion";
const passThrough = "app=agent-report-fault";
const stagingDispatch = "dispatch-stg.dispatch.svc.cluster.local";
const daemon = "deployment/legion-infra-daemon";
const switchPort = 8767;
const largestBody = 4 << 20;
// Longer than any case, so a fault that nobody could end goes away by itself.
const longestCase = 3 * 60 * 60 * 1000;

type Rule = "pod" | "daemon" | "report";
const actions = ["hand on", "drop the answer", "refuse"] as const;
type Action = (typeof actions)[number];
type Seen = { method: string; path: string; body: string; fromPod: boolean };
type PodItem = {
  metadata: {
    name: string;
    uid: string;
    labels: Record<string, string>;
    deletionTimestamp?: string;
  };
  status?: { podIP?: string; phase?: string };
};
// One line of a Claude Code conversation, and one part of its message.
type Part = {
  type?: string;
  id?: string;
  text?: string;
  tool_use_id?: string;
  input?: { command?: string };
  content?: string | { text?: string }[];
};
type Entry = {
  type?: string;
  uuid?: string;
  isSidechain?: boolean;
  message?: { content?: string | Part[] };
  attachment?: { prompt?: string | Part[] };
};

// Away: nothing of Dispatch reaches the pod, and no report reaches Dispatch.
const away = (met: Set<Rule>): Action =>
  met.has("pod") || met.has("report") ? "refuse" : "hand on";
const cases: Record<string, { needs: Rule[]; act: (met: Set<Rule>) => Action }> = {
  through: { needs: ["pod", "daemon", "report"], act: () => "hand on" },
  other: { needs: ["pod", "daemon", "report"], act: () => "hand on" },
  "lost-answer": {
    needs: ["report"],
    act: (met) => (met.has("report") ? "drop the answer" : "hand on"),
  },
  killed: { needs: ["pod", "report"], act: away },
  refused: { needs: ["pod", "report"], act: away },
  replaced: { needs: ["pod", "report"], act: away },
};
const controls = ["through", "other"];

// One request can meet the cases of two issues.
const stronger = (a: Action, b: Action) => (actions.indexOf(a) > actions.indexOf(b) ? a : b);

function decoded(segment: string): string {
  try {
    return decodeURIComponent(segment);
  } catch {
    return segment;
  }
}

function rulesMet(issue: string, seen: Seen): Set<Rule> {
  const met = new Set<Rule>();
  const [path, query = ""] = seen.path.split("?");
  const segments = path.split("/").map(decoded);
  const named =
    segments.includes(issue) ||
    new RegExp(`(^|[^A-Z0-9])${issue}(?![0-9])`).test(`${query}\n${seen.body}`);
  if (seen.fromPod) met.add("pod");
  else if (named) met.add("daemon");
  const [, api, version, issues, key, runs, , reports] = segments;
  if (
    seen.method === "PUT" &&
    `${api}/${version}/${issues}/${runs}/${reports}` === "api/v2/issues/runs/reports" &&
    key === issue &&
    segments.length === 8
  )
    met.add("report");
  return met;
}

// decide says what happens to one request, and which rules it met. The fault of `other` is that of `killed`, for an
// issue that does not exist, so ours is only counted.
function decide(running: { case: string; issue: string }, seen: Seen) {
  const met = rulesMet(running.issue, seen);
  if (running.case === "other")
    return { met, action: away(rulesMet("NOBODY-1", { ...seen, fromPod: false })) };
  return { met, action: cases[running.case].act(met) };
}

type Met = { counts: Record<Rule, number>; sent: Map<string, number> };
// Of the reports it counts how often the same one came: each send of a saved report has the key of its file.
function count({ counts, sent }: Met, met: Set<Rule>, key: string) {
  for (const rule of met) {
    if (rule !== "report") {
      counts[rule]++;
      continue;
    }
    sent.set(key, (sent.get(key) ?? 0) + 1);
    counts.report = Math.max(...sent.values());
  }
}

async function serve() {
  const upstream = new URL(required("AGENT_REPORT_DISPATCH"));
  const running = new Map<string, Met & { case: string; until: number }>();
  // The controls that have passed since this pass-through started, so in this slot.
  const passed = new Set<string>();
  let pods = new Map<string, string>();
  let reading: Promise<void> | undefined;
  const readPods = () =>
    (reading ??= (async () => {
      const found = (await podsWith("legion.dev/issue")).filter((pod) => pod.ip !== "");
      // An ended pod keeps the address that a live one can have now, so the live ones come last.
      found.sort((a, b) => Number(a.live) - Number(b.live));
      pods = new Map(found.map((pod) => [pod.ip, pod.issue]));
    })().finally(() => {
      reading = undefined;
    }));
  setInterval(() => {
    for (const [issue, held] of running)
      if (Date.now() > held.until) {
        running.delete(issue);
        console.error(`the case of ${issue} is ended, because nobody ended it in time`);
      }
    if (running.size > 0)
      readPods().catch((error) => console.error("the pods cannot be read:", error));
  }, 1000);

  const proxy = http.createServer(async (request, response) => {
    const chunks: Buffer[] = [];
    let action: Action = "hand on";
    if (running.size > 0) {
      const address = (request.socket.remoteAddress ?? "").replace(/^::ffff:/, "");
      try {
        // The issue is looked for in what is read here. What is left of a larger body goes on as a stream.
        let size = 0;
        for await (const chunk of request.iterator({ destroyOnReturn: false })) {
          chunks.push(chunk);
          size += chunk.length;
          if (size > largestBody) break;
        }
        const issue = pods.get(address);
        // A new pod can have the address that the pod of a case had a moment ago.
        if (issue === undefined || running.has(issue)) await readPods();
      } catch (error) {
        console.error("a request is refused, because it or its pod cannot be read:", error);
        return void request.socket.destroy();
      }
      const seen = {
        method: request.method ?? "",
        path: request.url ?? "/",
        body: Buffer.concat(chunks).toString("utf8"),
      };
      for (const [issue, held] of running) {
        const decided = decide(
          { case: held.case, issue },
          { ...seen, fromPod: pods.get(address) === issue }
        );
        action = stronger(action, decided.action);
        count(held, decided.met, String(request.headers["idempotency-key"]));
      }
    }
    if (action === "refuse") return void request.socket.destroy();
    const onward = http.request(
      {
        host: upstream.hostname,
        port: upstream.port,
        method: request.method,
        path: request.url,
        headers: request.headers,
      },
      (answer) => {
        if (action === "drop the answer") {
          answer.resume();
          return void answer.on("end", () => request.socket.destroy());
        }
        response.writeHead(answer.statusCode ?? 502, answer.rawHeaders);
        answer.pipe(response);
        answer.on("error", () => request.socket.destroy());
      }
    );
    onward.on("error", () => request.socket.destroy());
    response.on("close", () => onward.destroy());
    for (const chunk of chunks) onward.write(chunk);
    if (request.readableEnded) onward.end();
    else request.pipe(onward);
  });
  proxy.on("upgrade", (_request, socket) => {
    console.error("an upgrade of a connection is not handed on");
    socket.destroy();
  });
  proxy.requestTimeout = 0;
  proxy.listen(Number(upstream.port || 80));

  Bun.serve({
    hostname: "127.0.0.1",
    port: switchPort,
    async fetch(request) {
      const asked = (await request.json()) as { case: string; issue: string };
      if (request.method === "PUT") {
        await readPods();
        running.set(asked.issue, {
          case: asked.case,
          until: Date.now() + longestCase,
          counts: { pod: 0, daemon: 0, report: 0 },
          sent: new Map(),
        });
      }
      if (request.method === "PATCH") passed.add(asked.case);
      const counts = running.get(asked.issue)?.counts ?? null;
      if (request.method === "DELETE") running.delete(asked.issue);
      return Response.json({ upstream: upstream.hostname, counts, passed: [...passed] });
    },
  });
  console.log(`hands requests on to ${upstream.origin}`);
}

function required(name: string): string {
  const value = process.env[name];
  if (!value) throw new Error(`set ${name}`);
  return value;
}

async function run(argv: string[], env?: Record<string, string | undefined>): Promise<string> {
  const child = Bun.spawn(argv, { stdin: "ignore", stdout: "pipe", stderr: "pipe", env });
  const [out, err, code] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  if (code !== 0)
    throw new Error(`${argv.slice(0, 6).join(" ")}: exit ${code}: ${err.trim().slice(0, 600)}`);
  return out;
}

// Without AGENT_REPORT_CONTEXT kubectl reads no settings file, so it reaches only the cluster that it runs in, and
// never one that a current context names.
function kubectl(...args: string[]): Promise<string> {
  const context = process.env.AGENT_REPORT_CONTEXT;
  const cluster = context === undefined ? ["--kubeconfig", "/dev/null"] : ["--context", context];
  return run(["kubectl", ...cluster, "--namespace", namespace, ...args]);
}

type Pod = {
  name: string;
  uid: string;
  ip: string;
  issue: string;
  live: boolean;
};
async function podsWith(selector: string): Promise<Pod[]> {
  const list = JSON.parse(await kubectl("get", "pods", "--selector", selector, "--output", "json"));
  return (list.items as PodItem[]).map((item) => ({
    name: item.metadata.name,
    uid: item.metadata.uid,
    ip: item.status?.podIP ?? "",
    issue: item.metadata.labels["legion.dev/issue"] ?? "",
    live:
      item.metadata.deletionTimestamp === undefined &&
      !["Succeeded", "Failed"].includes(item.status?.phase ?? ""),
  }));
}

async function podOf(issue: string): Promise<Pod | undefined> {
  const pods = await podsWith(`legion.dev/issue=${issue}`),
    live = pods.filter((pod) => pod.live && pod.issue === issue);
  if (live.length > 1) throw new Error(`${issue} has ${live.length} live pods`);
  return live[0];
}

async function needPod(issue: string): Promise<Pod> {
  const pod = await podOf(issue);
  if (!pod) throw new Error(`${issue} has no live pod`);
  return pod;
}

// turnSwitch asks the pass-through about the case of one issue. It is the first call of each verb: only staging has
// a pass-through in front of staging's Dispatch.
async function turnSwitch(
  method: "PUT" | "POST" | "PATCH" | "DELETE",
  about: { case: string; issue: string }
): Promise<{ counts: Record<Rule, number> | null; passed: string[] }> {
  const [pod, ...others] = (await podsWith(passThrough)).filter((found) => found.live);
  if (!pod || others.length > 0)
    throw new Error("the pass-through does not run here, so this is no slot of staging");
  const init = JSON.stringify({ method, body: JSON.stringify(about) });
  const call = `console.log(await (await fetch("http://127.0.0.1:${switchPort}", ${init})).text())`;
  const answer = JSON.parse(await kubectl("exec", pod.name, "--", "bun", "-e", call));
  if (answer.upstream !== stagingDispatch)
    throw new Error(`the pass-through stands before ${answer.upstream}, not before staging`);
  return answer;
}

// Each file that a find in the pod prints, as [path, content].
async function filesOf(pod: Pod, find: string): Promise<[string, string][]> {
  const script = `cd /legion/scratch/state && names=$(${find}) || exit 1
    [ -z "$names" ] || printf '%s\\n' "$names" | while IFS= read -r f; do
      if c=$(base64 -w0 "$f"); then printf '%s\\t%s\\n' "$f" "$c"; elif [ -e "$f" ]; then exit 1; fi; done || exit 1
    echo end`;
  const lines = (await kubectl("exec", pod.name, "--", "sh", "-c", script)).trimEnd().split("\n");
  if (lines.pop() !== "end") throw new Error("the pod's disk was not read to its end");
  return lines.map((line) => {
    const [path, content] = line.split("\t");
    return [path, Buffer.from(content, "base64").toString("utf8")];
  });
}

// What a report says, as Dispatch keeps it: with line feeds alone.
function factsOf(report: unknown): (string | number)[] {
  const said = (report ?? {}) as Record<string, string | undefined> & {
    pull_request?: { number?: number };
  };
  return [said.summary, said.body, said.commit, said.pull_request?.number].map((fact) =>
    typeof fact === "string" ? fact.replace(/\r\n?/g, "\n") : (fact ?? "")
  );
}

// Each saved report, in the order of its save, with the answer of Dispatch as it came, or null.
function savedReports(files: [string, string][]) {
  const answers = new Map(
    files
      .filter(([path]) => path.endsWith(".answer.json"))
      .map(([path, text]) => [path.replace(/\.answer\.json$/, ""), JSON.parse(text).body])
  );
  return files
    .filter(([path]) => !path.endsWith(".answer.json"))
    .map(([path, text]) => [path.replace(/\.json$/, ""), JSON.parse(text)] as const)
    .filter(([, request]) => request.kind === "report")
    .sort(([, one], [, other]) => Date.parse(one.saved_at) - Date.parse(other.saved_at))
    .map(([path, { key, attempt, launch, body }]) => ({
      key,
      attempt,
      launch,
      facts: factsOf(typeof body === "string" ? JSON.parse(body) : body),
      answer: answers.get(path) ?? null,
    }));
}

// The names of the implementer's agents. Each one has a directory of that name on the pod's disk.
let agents: string[] = [];

// Prints each process of these agents: its ID, whether it has Claude Code's settings directory, and its name. The
// last line is "end" when it could read processes at all.
function roleProcesses(): string {
  const each = (variable: string, end: string) =>
    agents.map((agent) => `*"${variable}=/legion/scratch/state/${agent}${end}"*`).join("|");
  return `n='\n'; seen=; for p in /proc/[0-9]*; do e=$(tr '\\0' '\\n' <"$p/environ" 2>/dev/null)$n; [ "$e" != "$n" ] && seen=1
  case $e in ${each("CLAUDE_CONFIG_DIR", "/")}) c=claude;; ${each("XDG_STATE_HOME", "$n")}) c=other;; *) continue;; esac
  echo "\${p#/proc/} $c $(cat "$p/comm")"; done; [ -n "$seen" ] && echo end`;
}

async function processesOf(pod: Pod): Promise<string[][]> {
  const lines = (await kubectl("exec", pod.name, "--", "sh", "-c", roleProcesses()))
    .trim()
    .split("\n");
  if (lines.pop() !== "end") throw new Error("no process of the pod can be read");
  return lines.map((line) => line.split(" "));
}

const claudePids = (processes: string[][]) =>
  processes.filter(([, kind]) => kind === "claude").map(([pid]) => Number(pid));

// programOf names the agent program by its processes. Of one that is not Claude Code it gives the names of the
// processes, and null when none runs.
function programOf(processes: string[][]): string | null {
  if (claudePids(processes).length > 0) return "claude-code";
  return [...new Set(processes.map(([, , name]) => name))].sort().join(", ") || null;
}

// The last line of a file that grows can be half a line: it is no entry yet.
function parsed(line: string): Entry | undefined {
  try {
    return JSON.parse(line);
  } catch {
    return undefined;
  }
}

// The daemon's last word on what holds the pod of an update round. `reportOwed` names each role whose launcher holds the
// end of a turn back, because Dispatch has not answered the report of that turn.
function whyHeld(log: string, uid: string): string | undefined {
  const last = log
    .split("\n")
    .filter(
      (line) =>
        line.includes("the pod of this update round is held") && line.includes(`"pod":"${uid}"`)
    )
    .at(-1);
  return last && `reportOwed: ${/"reportOwed":\[([^\]]*)\]/.exec(last)?.[1] ?? "nobody"}`;
}

// What the implementer's conversations show, each line once: each text about a refusal that came to it from the
// launcher or from its own `dispatch` command, and how many tasks its own `dispatch task start` gave it, which was
// `dispatch start-task` before. A message that comes while the agent works is no `user` row but an `attachment`.
function conversations(files: [string, string][]) {
  const worker: string[] = [],
    starts = new Set<string>();
  let tasks = 0;
  for (const [path, lines] of files) {
    if (!agents.includes(path.replace(/^\.\//, "").split("/")[0])) continue;
    const known = new Set<string>();
    for (const entry of lines.split("\n").map(parsed)) {
      if (!entry?.uuid || known.has(entry.uuid) || entry.isSidechain) continue;
      known.add(entry.uuid);
      const content = entry.message?.content ?? entry.attachment?.prompt ?? [];
      for (const part of typeof content === "string" ? [{ text: content }] : content) {
        if (
          part.type === "tool_use" &&
          /\bdispatch (task start|start-task)\b/.test(part.input?.command ?? "")
        )
          starts.add(part.id ?? "");
        if (part.type !== "tool_result") {
          const text = part.text ?? "";
          if (
            entry.type !== "assistant" &&
            /A report that you saved was refused\. The answer has the status \d+: /.test(text)
          )
            worker.push(text);
          continue;
        }
        const output = part.content ?? [];
        const text =
          typeof output === "string" ? output : output.map((piece) => piece.text ?? "").join("\n");
        if (starts.has(part.tool_use_id ?? "") && !/^dispatch (task start|start-task):/.test(text))
          tasks++;
        if (/dispatch report: refused \(\d+\): /.test(text)) worker.push(text);
      }
    }
  }
  return { worker, tasks };
}

async function call(verb: string, name: string, issue: string): Promise<unknown> {
  if (!(name in cases)) throw new Error(`there is no case ${name}`);
  if (!/^[A-Z][A-Z0-9]{0,9}-[1-9]\d*$/.test(issue)) throw new Error(`${issue} is no issue`);
  const made = JSON.parse(readFileSync(required("STAGING_RUN_MANIFEST"), "utf8"));
  if (made.issue !== issue) throw new Error(`${issue} is not the issue of this run`);
  agents = (process.env.AGENT_REPORT_AGENTS ?? "").split(" ").filter((agent) => agent !== "");
  if (agents.some((agent) => !/^[A-Za-z0-9][A-Za-z0-9._-]*$/.test(agent)))
    throw new Error("AGENT_REPORT_AGENTS holds something that is no name");
  if (agents.length === 0 && ["program", "kill", "disk", "told", "tasks"].includes(verb))
    throw new Error("AGENT_REPORT_AGENTS names no agent");
  const { counts, passed } = await turnSwitch("POST", { case: name, issue });
  switch (verb) {
    case "on":
      for (const control of controls)
        if (!controls.includes(name) && !passed.includes(control))
          throw new Error(`the control ${control} has not passed since the pass-through started`);
      return void (await turnSwitch("PUT", { case: name, issue }));
    case "off":
      return void (await turnSwitch("DELETE", { case: name, issue }));
    case "passed":
      return void (await turnSwitch("PATCH", { case: name, issue }));
    case "matched": {
      if (!counts) throw new Error(`no case of ${issue} runs`);
      return Object.fromEntries(cases[name].needs.map((rule) => [rule, counts[rule]]));
    }
    case "work": {
      const { DISPATCH_URL: _url, DISPATCH_TOKEN: _token, ...env } = process.env;
      const bin = required("STAGING_RUN_DISPATCH_BIN");
      const path = `/api/v2/issues/${issue}/workflow`;
      return JSON.parse(
        await run([bin, "api", "--path", path], {
          ...env,
          DISPATCH_URL: required("STAGING_RUN_DISPATCH_URL"),
          AGENT_SECRETS_URL: required("STAGING_RUN_BROKER_URL"),
        })
      );
    }
    case "disk": {
      // A pod on its way out shows no more whether the answer came before the order to replace it.
      const pod = await podOf(issue);
      if (!pod) return { pod: null, agent: false, reports: [] };
      const [files, processes] = await Promise.all([
        filesOf(pod, "find . -path '*/saved/*.json' -type f"),
        processesOf(pod),
      ]);
      const agent = claudePids(processes).length > 0;
      return { pod: pod.uid, agent, reports: savedReports(files) };
    }
    case "program":
      return programOf(await processesOf(await needPod(issue)));
    case "kill": {
      const pod = await needPod(issue),
        pids = claudePids(await processesOf(pod));
      if (pids.length === 0) throw new Error("no agent program runs");
      return void (await kubectl("exec", pod.name, "--", "sh", "-c", `kill -9 ${pids.join(" ")}`));
    }
    case "held": {
      const pod = await needPod(issue);
      const reason = whyHeld(await kubectl("logs", daemon, "--since=2h"), pod.uid);
      return reason ? { pod: pod.uid, reason } : null;
    }
    case "told":
    case "tasks": {
      // Of the implementer's agents alone: the conversations of the others stay in the pod.
      const paths = agents.map((agent) => `-path './${agent}/claude/projects/*.jsonl'`);
      const find = `find . \\( ${paths.join(" -o ")} \\) -type f`;
      const files = await filesOf(await needPod(issue), find);
      if (files.length === 0) throw new Error("no conversation is on the pod's disk");
      const { worker, tasks } = conversations(files);
      return verb === "told" ? { worker } : tasks;
    }
    default:
      throw new Error(`there is no verb ${verb}`);
  }
}

async function selfTest() {
  let faults = 0;
  const same = (what: string, got: unknown, want: unknown) => {
    if (JSON.stringify(got) === JSON.stringify(want)) return;
    faults++;
    console.error("FAIL self-test", what, "got", JSON.stringify(got), "want", JSON.stringify(want));
  };
  const report = { method: "PUT", path: "/api/v2/issues/T-1/runs/r/reports", body: "{}" };
  const read = { method: "GET", path: "/api/v2/issues/T-1/workflow", body: "" };
  // The case, the request, whether it comes from the pod, the rules that it meets and what happens to it.
  type Row = [string, Omit<Seen, "fromPod">, boolean, string, Action];
  const rows: Row[] = [
    ...Object.keys(cases).flatMap((name): Row[] => [
      [name, { ...report, path: report.path.replace("T-1", "T-12") }, false, "", "hand on"],
      [name, read, false, "daemon", "hand on"],
    ]),
    ...["killed", "refused", "replaced"].flatMap((name): Row[] => [
      [name, report, true, "pod+report", "refuse"],
      [name, read, true, "pod", "refuse"],
    ]),
    ["lost-answer", report, true, "pod+report", "drop the answer"],
    ["lost-answer", read, true, "pod", "hand on"],
    ["through", report, true, "pod+report", "hand on"],
    ["other", report, true, "pod+report", "hand on"],
    ["through", { ...read, path: "/x", body: '{"issue":"T-1"}' }, false, "daemon", "hand on"],
    ["through", { ...read, path: "/x?parent=T-1" }, false, "daemon", "hand on"],
    ["through", { ...read, path: "/api/v2/issues/%ZZ" }, false, "", "hand on"],
    ["killed", { ...report, method: "GET" }, false, "daemon", "hand on"],
    ["killed", { ...report, path: `${report.path}/x` }, false, "daemon", "hand on"],
  ];
  for (const [name, seen, fromPod, rules, action] of rows) {
    const { met, action: got } = decide({ case: name, issue: "T-1" }, { ...seen, fromPod });
    same(
      `${name} ${seen.method}${seen.path} ${fromPod}`,
      [[...met].sort().join("+"), got],
      [rules, action]
    );
  }
  same("two cases that meet one request", stronger("drop the answer", "refuse"), "refuse");
  const sweep = (uid: string, holds: string) =>
    `{"msg":"supervise: the pod of this update round is held; the replacement waits","pod":"${uid}",${holds}}`;
  const owes = '"unfinishedTask":["implementer a"],"reportOwed":["implementer a","tester b"]';
  same(
    "why the pod stays",
    [
      [sweep("p", '"working":["implementer a"]'), sweep("p", owes), sweep("q", '"deciding":["x"]')],
      [sweep("p", owes), sweep("p", '"unfinishedTask":["implementer a"]')],
      [sweep("q", owes), '{"msg":"another line","pod":"p"}'],
    ].map((lines) => whyHeld(lines.join("\n"), "p")),
    ['reportOwed: "implementer a","tester b"', "reportOwed: nobody", undefined]
  );
  const held: Met = { counts: { pod: 0, daemon: 0, report: 0 }, sent: new Map() };
  const times: number[] = [];
  for (const key of ["k", "l", "k", "m"]) {
    count(held, new Set<Rule>(["pod", "report"]), key);
    times.push(held.counts.report);
  }
  same("how often the same report came", [times, held.counts.pod], [[1, 1, 2, 2], 4]);

  // Real processes, each with the settings directories of one agent.
  agents = ["task-1f", "implementer"];
  const running = ["task-1f/claude", "implementer", "task-1f0", "architect"].map((dir) => {
    const [slot, claude] = dir.split("/");
    const home = `/legion/scratch/state/${slot}`;
    const env = claude ? { CLAUDE_CONFIG_DIR: `${home}/${claude}` } : {};
    return Bun.spawn(["sleep", "900"], { env: { XDG_STATE_HOME: home, ...env } });
  });
  for (const { pid } of running)
    while (readFileSync(`/proc/${pid}/comm`, "utf8") !== "sleep\n") await Bun.sleep(10);
  const listed = await run(["sh", "-c", roleProcesses()]);
  for (const process of running) process.kill();
  same(
    "the processes of the implementer's agents",
    running.map(({ pid }) => listed.match(new RegExp(`^${pid} (.*)$`, "m"))?.[1]),
    ["claude sleep", "other sleep", undefined, undefined]
  );
  const claude = ["7", "claude", "node"],
    codex = ["8", "other", "codex"];
  same("Claude Code", programOf([codex, claude]), "claude-code");
  same("its process", claudePids([codex, claude]), [7]);
  same("another program", programOf([codex, ["9", "other", "bash"], codex]), "bash, codex");
  same("no program", programOf([]), null);

  const saved = (key: string, launch: number, second: string) =>
    JSON.stringify({
      kind: "report",
      key,
      attempt: "a",
      launch,
      saved_at: `2027-01-01T00:00:${second}Z`,
      body: { commit: "c1", summary: "one\r\ntwo", pull_request: { repository: "o/r", number: 3 } },
    });
  same(
    "the saved reports",
    savedReports([
      ["./task-1f/agent/saved/k.json", saved("k", 1, "01.5")],
      ["./task-1f/agent/saved/k.answer.json", '{"status":201,"body":"{}"}'],
      ["./task-1f/agent/saved/l.json", saved("l", 2, "01.4")],
      ["./task-1f/agent/saved/w.json", '{"kind":"wait"}'],
    ]),
    [
      { key: "l", attempt: "a", launch: 2, facts: ["one\ntwo", "", "c1", 3], answer: null },
      { key: "k", attempt: "a", launch: 1, facts: ["one\ntwo", "", "c1", 3], answer: "{}" },
    ]
  );

  const row = (type: string, uuid: string, content: unknown, more = {}) =>
    JSON.stringify({ type, uuid, message: { content }, ...more });
  const command = (id: string, words: string, text: string) =>
    [
      row("assistant", `${id}-call`, [{ type: "tool_use", id, input: { command: words } }]),
      row("user", id, [{ type: "tool_result", tool_use_id: id, content: [{ text }] }]),
    ].join("\n");
  const refusal =
    'A report that you saved was refused. The answer has the status 400: {"code":"X"}';
  const answered = 'dispatch report: refused (400): {"code":"X"}';
  const conversation = [
    row("user", "1", refusal),
    row("user", "1", refusal),
    row("user", "2", refusal, { isSidechain: true }),
    row("assistant", "3", refusal),
    JSON.stringify({ type: "attachment", uuid: "4", attachment: { prompt: [{ text: refusal }] } }),
    row("user", "5", refusal.replace("refused", "taken")),
    command("6", "dispatch report x", answered),
    command("7", "dispatch report x", "dispatch report: saved"),
    command("8", "dispatch start-task", "dispatch start-task: wait: x"),
    command("9", "dispatch start-task", "Do it."),
    command("11", "dispatch task start", "dispatch task start: wait: x"),
    command("12", "dispatch task start", "Do it."),
    command("10", "ls", "Do it."),
    '{"type":"us',
  ].join("\n");
  same(
    "the implementer's conversations",
    conversations([
      ["./task-1f/claude/projects/p/1.jsonl", conversation],
      ["./architect/claude/projects/p/2.jsonl", conversation],
    ]),
    { worker: [refusal, refusal, answered], tasks: 2 }
  );
  if (faults > 0) process.exit(1);
  console.log("ok self-test");
}

const [verb, name, issue] = process.argv.slice(2);
try {
  if (verb === "serve") await serve();
  else if (verb === "--self-test") await selfTest();
  else {
    if (!verb || !name || !issue)
      throw new Error("usage: agent-report-fault.ts serve | --self-test | VERB CASE ISSUE");
    const answer = await call(verb, name, issue);
    if (answer !== undefined) console.log(JSON.stringify(answer));
  }
} catch (error) {
  console.error(`agent-report-fault: ${error instanceof Error ? error.message : String(error)}`);
  process.exit(2);
}
