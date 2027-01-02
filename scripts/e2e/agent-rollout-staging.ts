#!/usr/bin/env bun
import { existsSync, readFileSync, renameSync, writeFileSync } from "node:fs";
import { join } from "node:path";

const usage = `agent-rollout-staging.ts: the calls of agent-rollout.sh on staging, made with agent-staging.ts

  agent-rollout-staging.ts setting
  agent-rollout-staging.ts roles [ROLE...]|all
  agent-rollout-staging.ts immovable ROLE...|all
  agent-rollout-staging.ts hold on|off ISSUE
  agent-rollout-staging.ts restart AGENT N
  agent-rollout-staging.ts records AGENT DIR
  agent-rollout-staging.ts lose ISSUE [ROLE...]|all
  agent-rollout-staging.ts forget ISSUE
  agent-rollout-staging.ts pause on|off ISSUE
  agent-rollout-staging.ts end-pod ISSUE
  agent-rollout-staging.ts conversation ISSUE AGENT
  agent-rollout-staging.ts work ISSUE
  agent-rollout-staging.ts agents ISSUE...
  agent-rollout-staging.ts --self-test

agent-rollout.sh --help says what each call does, and scripts/e2e/docs/agent-rollout.md how.`;

const everyRole = [
  "architect",
  "planner",
  "implementer",
  "tester",
  "reviewer",
  "merger",
  "controller",
];

const rolesOf = (words: string[]) => (words[0] === "all" ? everyRole : words);

class Refused extends Error {
  constructor(readonly code: number) {
    super(`agent-staging.ts ended with ${code}`);
  }
}

function runDir(): string {
  const dir = process.env.AGENT_ROLLOUT_DIR;
  if (!dir) throw new Error("set AGENT_ROLLOUT_DIR");
  return dir;
}

function manifests(): { path: string; issue: string }[] {
  return ["busy", "report"]
    .map((name) => join(runDir(), name, "manifest.json"))
    .filter((path) => existsSync(path))
    .map((path) => ({ path, issue: JSON.parse(readFileSync(path, "utf8")).issue }));
}

async function staging(issue: string, ...args: string[]): Promise<unknown> {
  const made = manifests().find((each) => each.issue === issue);
  const program = process.env.AGENT_STAGING ?? join(import.meta.dir, "agent-staging.ts");
  const child = Bun.spawn(["bun", program, ...args], {
    stdin: "ignore",
    stdout: "pipe",
    stderr: "inherit",
    env: { ...process.env, STAGING_RUN_MANIFEST: made?.path },
  });
  const [out, code] = await Promise.all([new Response(child.stdout).text(), child.exited]);
  if (code !== 0) throw new Refused(code);
  return out === "" ? undefined : JSON.parse(out);
}

function issueOf(agent: string, issues: string[]): string {
  const found = agent.endsWith("-controller")
    ? issues[0]
    : issues.find((issue) => agent.includes(`-${issue.toLowerCase()}-`));
  if (!found) throw new Error(`${agent} is no agent of this run`);
  return found;
}

type Conversation = { id: string; first: string; entries: number };
type Start = {
  agent: string;
  role: string;
  generation: number;
  way: string;
  turn: boolean;
  conversation: Conversation | null;
};
type Agent = Start & { issue: string | null; living: boolean };
type Report = { issue: string; attempt: string; launch: number; answer: string | null };
type Daemon = { start: string; roles: string[] | null };
type Seen = { daemon: Daemon | null; agents: Agent[]; reports: Report[] };
type Reading = { issue: string; starts: Start[]; reports: Omit<Report, "issue">[] | null };

function keyed<One extends Start>(starts: One[]): [string, One][] {
  const met = new Map<string, number>();
  return starts.map((one) => {
    const start = `${one.agent} ${one.generation} ${one.way}`;
    const count = (met.get(start) ?? 0) + 1;
    met.set(start, count);
    return [`${start} ${count}`, one];
  });
}

function added(seen: Seen, daemon: Daemon, readings: Reading[]): Seen {
  const roles = daemon.roles ?? (seen.daemon?.start === daemon.start ? seen.daemon.roles : null);
  if (!roles) throw new Error("the daemon's log does not say which acp_roles it read");

  const agents = new Map(
    keyed(seen.agents).map(([key, one]) => [key, { ...one, living: false, turn: false }])
  );
  for (const { issue, starts } of readings)
    for (const [key, one] of keyed(starts))
      agents.set(key, {
        ...one,
        issue: one.role === "controller" ? null : issue,
        living: true,
        conversation: one.conversation ?? agents.get(key)?.conversation ?? null,
      });

  const reports = readings.flatMap(({ issue, reports: now }) => {
    const before = seen.reports.filter((one) => one.issue === issue);
    if (!now) return before;
    const gone = before.filter(
      (one) => !now.some(({ attempt, launch }) => attempt === one.attempt && launch === one.launch)
    );
    return [
      ...now.map((one) => ({ issue, ...one })),
      ...gone.map((one) => ({ ...one, answer: one.answer ?? "gone from the disk" })),
    ];
  });
  return { daemon: { start: daemon.start, roles }, agents: [...agents.values()], reports };
}

function seenSoFar(): Seen {
  const path = join(runDir(), "seen.json");
  if (!existsSync(path)) return { daemon: null, agents: [], reports: [] };
  return JSON.parse(readFileSync(path, "utf8"));
}

async function agents(issues: string[]) {
  const [daemon, ...readings] = await Promise.all([
    staging(issues[0], "read", issues[0], "daemon"),
    ...issues.map(async (issue) => {
      const [starts, reports] = await Promise.all([
        staging(issue, "read", issue, "starts"),
        staging(issue, "read", issue, "reports"),
      ]);
      return { issue, starts, reports } as Reading;
    }),
  ]);
  const seen = added(seenSoFar(), daemon as Daemon, readings);
  const path = join(runDir(), "seen.json");
  writeFileSync(`${path}.new`, JSON.stringify(seen));
  renameSync(`${path}.new`, path);
  return { ...seen, reports: seen.reports.map(({ issue: _issue, ...one }) => one) };
}

type Launch = { agent_key?: string; session?: string };
type Work = { attempts: { launches: Launch[] }[] };
function named(work: Work, issue: string, known: Seen["agents"]): Work {
  const [project] = known.flatMap(({ agent }) => /^legion-[^-]+-/.exec(agent) ?? []);
  const nameOf = (slot: string, session?: string) => {
    const holder = known.findLast((one) => session && one.conversation?.id === session);
    if (holder) return holder.agent;
    if (!project) throw new Error("no agent was seen, so the agents of the launches have no name");
    return `${project}${issue.toLowerCase()}-${slot}`;
  };
  const attempts = work.attempts.map((attempt) => ({
    ...attempt,
    launches: attempt.launches.map((launch) =>
      launch.agent_key ? { ...launch, agent_key: nameOf(launch.agent_key, launch.session) } : launch
    ),
  }));
  return { ...work, attempts };
}

function selfTest() {
  let faults = 0;
  const same = (what: string, got: unknown, want: unknown) => {
    if (JSON.stringify(got) === JSON.stringify(want)) return;
    faults++;
    console.error("FAIL self-test", what, "got", JSON.stringify(got), "want", JSON.stringify(want));
  };
  const refused = (what: string, act: () => unknown) => {
    let got = "taken";
    try {
      act();
    } catch {
      got = "refused";
    }
    same(what, got, "refused");
  };

  const talk = { id: "c", first: "e", entries: 2 };
  const start = (agent: string, generation: number, more: Partial<Start> = {}): Start => ({
    agent,
    role: agent.replace(/.*-/, ""),
    generation,
    way: "v1",
    turn: true,
    conversation: talk,
    ...more,
  });
  const read = (starts: Start[], reports: Reading["reports"] = []): Reading[] => [
    { issue: "X-1", starts, reports },
  ];
  const nothing: Seen = { daemon: null, agents: [], reports: [] };
  const implementer = "legion-x-x-1-implementer";
  const report = { attempt: "a", launch: 1, answer: null };
  const first = added(
    nothing,
    { start: "s1", roles: [] },
    read([start(implementer, 1), start("legion-x-controller", 4)], [report])
  );
  const agentsIn = ({ agents }: Seen) =>
    agents.map(({ issue, role, generation, way, living, turn, conversation }) => [
      issue,
      role,
      generation,
      way,
      living,
      turn,
      conversation?.entries,
    ]);
  same("the first look", agentsIn(first), [
    ["X-1", "implementer", 1, "v1", true, true, 2],
    [null, "controller", 4, "v1", true, true, 2],
  ]);
  const grown = { ...talk, entries: 5 };
  const second = added(
    first,
    { start: "s1", roles: null },
    read([start(implementer, 2, { way: "v2", turn: false, conversation: grown })], null)
  );
  same("a start that ended, and the next one", agentsIn(second), [
    ["X-1", "implementer", 1, "v1", false, false, 2],
    [null, "controller", 4, "v1", false, false, 2],
    ["X-1", "implementer", 2, "v2", true, false, 5],
  ]);
  same("the roles of the same daemon", second.daemon, { start: "s1", roles: [] });
  refused("the roles of another daemon", () =>
    added(first, { start: "s2", roles: null }, read([]))
  );
  same(
    "a conversation that cannot be read now",
    agentsIn(
      added(
        second,
        { start: "s1", roles: [] },
        read([start(implementer, 2, { way: "v2", conversation: null })])
      )
    )[2],
    ["X-1", "implementer", 2, "v2", true, true, 5]
  );
  const controller = start("legion-x-controller", 4);
  const pair = [start(implementer, 1), start(implementer, 1, { way: "v2" }), start(implementer, 1)];
  const twice = added(
    first,
    { start: "s1", roles: [] },
    ["X-1", "X-2"].map((issue, at) => ({
      issue,
      starts: at === 0 ? [...pair, controller] : [controller],
      reports: [],
    }))
  );
  const livingIn = ({ agents }: Seen) =>
    agents.map(({ role, generation, way, living }) => [role, generation, way, living]);
  same(
    "programs of one start that live at once, and one controller of two issues",
    livingIn(twice),
    [
      ["implementer", 1, "v1", true],
      ["controller", 4, "v1", true],
      ["implementer", 1, "v2", true],
      ["implementer", 1, "v1", true],
    ]
  );
  same(
    "the same start in the next reading",
    livingIn(added(twice, { start: "s1", roles: [] }, read([pair[1]]))),
    [
      ["implementer", 1, "v1", false],
      ["controller", 4, "v1", false],
      ["implementer", 1, "v2", true],
      ["implementer", 1, "v1", false],
    ]
  );
  const answersIn = (now: Reading["reports"]) =>
    added(first, { start: "s1", roles: [] }, read([], now)).reports.map((one) => one.answer);
  same(
    "a report without a pod, without an answer, with one, and gone",
    [null, [report], [{ ...report, answer: "settled" }], []].map(answersIn),
    [[null], [null], ["settled"], ["gone from the disk"]]
  );

  const issues = ["X-1", "X-12"];
  same(
    "the issue of an agent",
    ["legion-x-x-12-task-1f", implementer, "legion-x-controller"].map((agent) =>
      issueOf(agent, issues)
    ),
    ["X-12", "X-1", "X-1"]
  );
  refused("an agent of another issue", () => issueOf("legion-x-x-3-implementer", issues));

  const work = { attempts: [{ launches: [{ agent_key: "task-1f" }, {}] }] };
  same("the name of an agent in Dispatch's workflow", named(work, "X-1", first.agents), {
    attempts: [{ launches: [{ agent_key: "legion-x-x-1-task-1f" }, {}] }],
  });
  const inPlace = { ...first.agents[0], agent: "legion-x-x-1-place-2" };
  const launched = { attempts: [{ launches: [{ agent_key: "first", session: talk.id }] }] };
  same("an agent that has a place of the pod", named(launched, "X-1", [inPlace]), {
    attempts: [{ launches: [{ agent_key: inPlace.agent, session: talk.id }] }],
  });
  refused("a name before an agent was seen", () => named(work, "X-1", []));
  if (faults > 0) process.exit(1);
  console.log("ok self-test");
}

async function call([verb, ...words]: string[]): Promise<unknown> {
  const [one = "", two = ""] = words;
  const issues = manifests().map(({ issue }) => issue);
  switch (verb) {
    case "setting":
      return staging("", "project", "roles");
    case "roles":
      return staging("", "project", "roles", "set", ...rolesOf(words));
    case "immovable":
      return staging("", "project", "roles", "immovable", ...rolesOf(words));
    case "hold": {
      if (one === "off") return staging(two, "off", two);
      if (one !== "on") throw new Error(usage);
      const path = `^PUT /api/v2/issues/${two}/runs/[^/?]+/reports([?]|$)`;
      return staging(two, "on", two, "dispatch", "refuse", "--match", path);
    }
    case "restart": {
      const issue = issueOf(one, issues);
      return staging(issue, "do", issue, "restart", one, two);
    }
    case "records": {
      const issue = issueOf(one, issues);
      const records = await staging(issue, "read", issue, "records", one);
      const { older, launcher } = records as { older: string; launcher: string };
      writeFileSync(join(two, "older"), older);
      writeFileSync(join(two, "launcher"), launcher);
      return;
    }
    case "lose":
      return staging(one, "project", "roles", "set", ...rolesOf(words.slice(1)), "--lose", one);
    case "pause":
      return staging(two, "do", two, "daemon", one === "on" ? "pause" : "resume");
    case "end-pod":
      return staging(one, "do", one, "suspend-pod");
    case "forget":
      return staging(one, "do", one, "lose-conversations");
    case "conversation":
      return staging(one, "read", one, "conversation", two);
    case "work": {
      const work = (await staging(one, "read", one, "work")) as Work;
      return named(work, one, seenSoFar().agents);
    }
    case "agents":
      return agents(words);
    default:
      throw new Error(usage);
  }
}

const argv = process.argv.slice(2);
try {
  if (argv[0] === "--self-test") selfTest();
  else {
    const answer = await call(argv);
    if (answer !== undefined) console.log(JSON.stringify(answer));
  }
} catch (error) {
  console.error(`agent-rollout-staging: ${error instanceof Error ? error.message : String(error)}`);
  process.exit(error instanceof Refused ? error.code : 2);
}
