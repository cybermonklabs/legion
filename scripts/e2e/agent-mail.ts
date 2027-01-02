#!/usr/bin/env bun
import { appendFileSync, mkdirSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { join, resolve } from "node:path";
import { parseArgs } from "node:util";
import { jetstreamManager } from "@nats-io/jetstream";
import { nkeyAuthenticator } from "@nats-io/nats-core";
import { connect } from "@nats-io/transport-node";

const usage = `agent-mail.ts: Envoy's messages to an agent, on the copy of the whole system

  agent-mail.ts run --binaries DIR --out DIR [--program PROGRAM,...] [--mail WAY,...] [--only CASE,...]
      starts one copy for each program and way, plays the cases there, and prints one table
  agent-mail.ts cases --out DIR --program PROGRAM --mail WAY [--only CASE,...]
      plays the cases on the copy that AGENT_SYSTEM names, as the COMMAND of agent-system.ts
  agent-mail.ts table DIR...
      one table of the rows in these directories
  agent-mail.ts --self-test

PROGRAM is omp, claude or codex. WAY is listener, mailbox or moves, as agent-system.ts --mail names it.
Each case needs its control, so a case whose control does not hold is UNKNOWN.
Exit: 0 when each case passed, 1 when one failed, else 2.`;

const programs = { omp: "omp", claude: "claude-code", codex: "codex" } as const;
type Program = keyof typeof programs;
type Result = "PASS" | "FAIL" | "UNKNOWN";
type Row = {
  case: string;
  program: string;
  mail: string;
  result: Result;
  reason: string;
  control: string;
  log: string;
  at: string;
};
type Line = {
  n: number;
  at: number | null;
  kind: string;
  text: string;
  input?: string;
  stop?: string;
};
type Talk = { program: string; session: string; log: string; lines: Line[] };
type Found = { wrong: string[]; control: string[]; counts: string };

const root = resolve(import.meta.dir, "../..");
const here = import.meta.dir;
const word = (name: string) => `${name}-${crypto.randomUUID().slice(0, 13)}`;
const now = () => new Date().toISOString();

const gives = (line: Line, text: string) => line.kind === "user" && line.text.includes(text);
/** How often the words came to the agent. */
function times(lines: Line[], text: string): number {
  return lines
    .filter((line) => gives(line, text))
    .reduce((sum, line) => sum + line.text.split(text).length - 1, 0);
}
/** The name of a word, without its random part. */
const nameOf = (text: string) => text.slice(0, -14);
/** How often each of the words came, and for words of one name how many words came so often. */
function countsOf(lines: Line[], all: string[]): string {
  const groups = Map.groupBy(all, (text) => `${nameOf(text)} ${times(lines, text)}`);
  return [...groups]
    .map(([key, { length }]) => (length > 1 ? `${key} (${length} messages)` : key))
    .join(", ");
}
const lost = (lines: Line[], all: string[]) => all.filter((text) => times(lines, text) === 0);
const doubled = (lines: Line[], all: string[]) => all.filter((text) => times(lines, text) > 1);
/** Whether both came to the agent with no end of a turn between them. */
function inOneTurn(lines: Line[], first: string, second: string): boolean {
  const from = lines.findIndex((line) => gives(line, first));
  const to = lines.findIndex((line) => gives(line, second));
  return from >= 0 && to >= from && !lines.slice(from, to).some(({ kind }) => kind === "turn");
}
/** How the turn ended in which the words came, or undefined while it runs. */
function endOf(lines: Line[], text: string): string | undefined {
  const from = lines.findIndex((line) => gives(line, text));
  if (from < 0) return undefined;
  const end = lines.slice(from).find(({ kind }) => kind === "turn");
  return end && (end.stop ?? "");
}
const isStopped = (lines: Line[], text: string) => endOf(lines, text) === "cancelled";
function hasOpenTurn(lines: Line[]): boolean {
  const last = lines.findLast(({ kind }) => ["user", "agent", "tool", "turn"].includes(kind));
  return last !== undefined && last.kind !== "turn";
}

function selfTest() {
  const line = (n: number, kind: string, text = "", stop?: string): Line => ({
    n,
    at: n,
    kind,
    text,
    stop,
  });
  const lines = [
    line(1, "user", "first"),
    line(2, "tool", "second"),
    line(3, "user", "third"),
    line(4, "turn", "", "end_turn"),
    line(5, "user", "twice"),
    line(6, "turn", "", "cancelled"),
    line(7, "user", "twice"),
  ];
  const answers: [string, unknown, unknown][] = [
    ["a word that came", times(lines, "first"), 1],
    ["a word in a tool's output", times(lines, "second"), 0],
    ["a word that came twice", times(lines, "twice"), 2],
    ["a word that came twice in one line", times([line(1, "user", "a a")], "a"), 2],
    ["the lost words", lost(lines, ["first", "never"]).join(), "never"],
    ["the doubled words", doubled(lines, ["first", "twice"]).join(), "twice"],
    [
      "the counts",
      countsOf(
        [line(1, "user", "a-1234567890123 ")],
        ["a-1234567890123", "b-1234567890123", "b-1234567890124"]
      ),
      "a 1, b 0 (2 messages)",
    ],
    ["a word in the same turn", inOneTurn(lines, "first", "third"), true],
    ["a word in a later turn", inOneTurn(lines, "first", "twice"), false],
    ["a word that never came", inOneTurn(lines, "first", "never"), false],
    ["a turn that was stopped", isStopped(lines, "twice"), true],
    ["a turn that went to its end", isStopped(lines, "first"), false],
    ["a turn that runs", endOf(lines.slice(6), "twice"), undefined],
    ["an agent in a turn", hasOpenTurn(lines), true],
    ["an agent without a turn", hasOpenTurn(lines.slice(0, 6)), false],
  ];
  const wrong = answers.filter(([, got, want]) => got !== want);
  for (const [what, got, want] of wrong) console.log(`FAIL ${what}: ${got}, want ${want}`);
  if (wrong.length > 0) process.exit(1);
  console.log(`ok, ${answers.length} answers of the judge`);
}

const rowsOf = (directory: string): Row[] =>
  (readdirSync(directory, { recursive: true }) as string[])
    .filter((name) => name.endsWith("rows.jsonl"))
    .flatMap((name) => readFileSync(join(directory, name), "utf8").trim().split("\n"))
    .filter(Boolean)
    .map((row) => JSON.parse(row));

function table(rows: Row[]): string {
  const cell = (text: string) => text.replaceAll("|", "/").replaceAll("\n", " ");
  const words = rows.map((row) =>
    [row.case, row.program, row.mail, row.result, row.reason, row.control, row.log].map(cell)
  );
  const head = ["Case", "Program", "Way", "Result", "Reason", "Control", "Log"];
  return [head, head.map(() => "---"), ...words].map((row) => `|${row.join("|")}|`).join("\n");
}

const codeOf = (rows: Row[]) =>
  rows.some(({ result }) => result === "FAIL")
    ? 1
    : rows.length > 0 && rows.every(({ result }) => result === "PASS")
      ? 0
      : 2;

async function run(argv: string[], stdin?: string): Promise<string> {
  const child = Bun.spawn(argv, {
    cwd: root,
    env: process.env,
    stdin: stdin === undefined ? "ignore" : Bun.file(stdin),
    stdout: "pipe",
    stderr: "pipe",
  });
  const [out, err] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
  ]);
  if ((await child.exited) !== 0)
    throw new Error(`${argv.slice(0, 6).join(" ")}: ${(err.trim() || out.trim()).slice(-600)}`);
  return out;
}

async function until<T>(
  what: string,
  seconds: number,
  met: () => Promise<T | undefined>,
  every = 1000
) {
  const end = Date.now() + seconds * 1000;
  let why = "";
  while (Date.now() < end) {
    try {
      const got = await met();
      if (got !== undefined && got !== false) return got;
      why = "";
    } catch (error) {
      why = `: ${error instanceof Error ? error.message : error}`;
    }
    await Bun.sleep(every);
  }
  throw new Error(`${what} did not come within ${seconds} s${why}`);
}

type Mail = {
  way: string;
  servers: string;
  seed_file: string;
  stores: string;
  admin: string;
  move_token_file: string;
};
type System = {
  person: string;
  dispatch: { url: string };
  listener: { url: string; token_file: string };
  broker: { url: string };
  postgres: { databases: { sessions: string } };
  hub?: Mail;
  services?: { url: string; names: string[] };
  kubernetes: { kubectl: string; namespace: string };
  daemon: { config: string; operatorTokenFile: string };
};
type Claim = {
  token: string;
  role: string;
  session: string;
  sessionFile?: string;
  generation: number;
  state: string;
};
type Process = { pid: number; began: number; words: string };

const shownProcesses = `for p in /proc/[0-9]*; do
  c=$(tr '\\0' ' ' <"$p/cmdline" 2>/dev/null) || continue
  [ -z "$c" ] || printf '%s\\t%s\\t%s\\n' "\${p#/proc/}" "$(cut -d' ' -f22 "$p/stat" 2>/dev/null)" "$c"
done`;

/** One agent of the copy: what came to it, and the ways to write to it. */
class Agent {
  constructor(
    private readonly system: System,
    readonly issue: string,
    readonly role: string,
    private readonly dir: string
  ) {}

  note(...words: unknown[]) {
    const text = words.map((each) => (typeof each === "string" ? each : JSON.stringify(each)));
    console.log(`${now()} ${text.join(" ")}`);
  }

  private kubectl(...words: string[]) {
    return [
      this.system.kubernetes.kubectl,
      "--namespace",
      this.system.kubernetes.namespace,
      ...words,
    ];
  }

  async pods(): Promise<{ name: string; uid: string }[]> {
    const label = `legion.dev/issue=${this.issue}`;
    const { items } = JSON.parse(
      await run(this.kubectl("get", "pods", "--selector", label, "--output", "json"))
    );
    return items
      .filter(
        (pod: { metadata: { deletionTimestamp?: string }; status: { phase: string } }) =>
          !pod.metadata.deletionTimestamp && pod.status.phase === "Running"
      )
      .map(({ metadata: { name, uid } }: { metadata: { name: string; uid: string } }) => ({
        name,
        uid,
      }));
  }
  async pod() {
    const live = await this.pods();
    if (live.length !== 1) throw new Error(`the ${this.role} has ${live.length} pods that run`);
    return live[0];
  }

  async inPod(words: string[], stdin?: string): Promise<string> {
    const { name } = await this.pod();
    return run(this.kubectl("exec", "-i", name, "-c", "roles", "--", ...words), stdin);
  }

  private client = async (verb: string, ...words: string[]) =>
    this.inPod(
      ["bun", "run", "-", verb, await this.place(), ...words],
      join(here, "agent-roles-client.ts")
    );
  /** Writes to the agent at Legion's launcher, without Envoy. */
  say = (text: string) => this.client("say", text);

  async read(): Promise<Talk> {
    const said = await this.client("read");
    writeFileSync(join(this.dir, `conversation-${this.role}.json`), said);
    return JSON.parse(said);
  }

  async processes(text: string): Promise<Process[]> {
    return (await this.inPod(["sh", "-c", shownProcesses]))
      .split("\n")
      .map((line) => line.split("\t"))
      .filter(([, , words]) => words?.includes(text) && !words.startsWith("sh -c"))
      .map(([pid, began, words]) => ({ pid: Number(pid), began: Number(began), words }));
  }
  /** The `envoy-agent` beside this agent: the pod has one for each role. */
  async programs(): Promise<Process[]> {
    const { token } = await this.claim();
    return (await this.processes(`-role ${token} `)).filter(({ words }) =>
      /^\S*envoy-agent /.test(words)
    );
  }

  /** The name of the agent's place in the pod, which ends the token of its claim. */
  private async place(): Promise<string> {
    const { token } = await this.claim();
    return token.slice(token.indexOf(`-${this.issue.toLowerCase()}-`) + this.issue.length + 2);
  }

  async claim(): Promise<Claim> {
    const { bind } = Bun.YAML.parse(readFileSync(this.system.daemon.config, "utf8")) as {
      bind: string;
    };
    const token = readFileSync(this.system.daemon.operatorTokenFile, "utf8").trim();
    const answer = await fetch(`http://${bind}:13370/legion/v1/operator/claims`, {
      headers: { authorization: `Bearer ${token}` },
    });
    if (!answer.ok) throw new Error(`the daemon's claims: HTTP ${answer.status}`);
    const { claims } = (await answer.json()) as { claims: (Claim & { issue?: string })[] };
    const own = claims.findLast(
      (each) => each.role === this.role && each.token.includes(`-${this.issue.toLowerCase()}-`)
    );
    if (!own?.session) throw new Error(`the ${this.role} has no session`);
    return own;
  }

  /** Waits until the agent is in no turn, twice in a row. */
  async idle(within = 900): Promise<Talk> {
    let before = -1;
    return until(`the end of the ${this.role}'s turn`, within, async () => {
      const talk = await this.read();
      const last = talk.lines.length;
      const same = last === before && last > 0 && !hasOpenTurn(talk.lines);
      before = last;
      if (same) return talk;
      await Bun.sleep(4000);
      return undefined;
    });
  }

  private async post(
    base: string,
    path: string,
    headers: Record<string, string>,
    body: unknown,
    method = "POST"
  ) {
    const answer = await fetch(`${base}${path}`, {
      method,
      headers: { "content-type": "application/json", ...headers },
      body: JSON.stringify(body),
      signal: AbortSignal.timeout(60_000),
    });
    const text = await answer.text();
    appendFileSync(
      join(this.dir, "sent.jsonl"),
      `${JSON.stringify({ at: now(), path, body, status: answer.status, answer: text.slice(0, 1500) })}\n`
    );
    if (!answer.ok)
      throw new Error(`${method} ${path}: HTTP ${answer.status}: ${text.slice(0, 400)}`);
    return JSON.parse(text);
  }
  asPerson(path: string, body: unknown, method?: string) {
    return this.post(
      this.system.dispatch.url,
      path,
      { "x-dispatch-user": this.system.person },
      body,
      method
    );
  }
  async isKnown(session: string): Promise<boolean> {
    const token = readFileSync(this.system.listener.token_file, "utf8").trim();
    const path = `/v1/registry/${session}?include=unresponsive`;
    const answer = await fetch(`${this.system.listener.url}${path}`, {
      headers: { authorization: `Bearer ${token}` },
    });
    if (answer.ok || answer.status === 404) return answer.ok;
    throw new Error(`the listener's registry: HTTP ${answer.status}: ${await answer.text()}`);
  }

  /** Moves the issue, as a person. */
  async setStatus(status: string) {
    const path = `/api/v2/issues/${this.issue}`;
    const headers = { "x-dispatch-user": this.system.person };
    await until(`the move to ${status}`, 60, async () => {
      const { last_seq } = (await (
        await fetch(`${this.system.dispatch.url}${path}`, { headers })
      ).json()) as { last_seq: number };
      await this.asPerson(path, { status, expected_sequence: last_seq }, "PATCH");
      return true;
    });
  }

  /** The ways in which others write to an agent. */
  async write(kind: Kind, text: string, to?: Claim): Promise<void> {
    const { session, token } = to ?? (await this.claim());
    if (kind === "person")
      await this.asPerson(`/api/v2/agents/${session}/messages`, { body: text, delivery: "steer" });
    else if (kind === "role")
      await this.asPerson(`/api/v2/issues/${this.issue}/comments`, {
        body: text,
        mentions: [{ target: `role:${token}`, delivery: "steer" }],
      });
    else
      await this.post(
        this.system.listener.url,
        "/v1/messages/send",
        {
          authorization: `Bearer ${readFileSync(this.system.listener.token_file, "utf8").trim()}`,
        },
        { target_session: session, source: "agent", source_session: "agent-mail", message: text }
      );
  }

  /** Writes one message of each kind at the same time, and says which ones were taken and which refused. */
  async writeAll(name: string, to?: Claim) {
    const sent: string[] = [];
    const refused: string[] = [];
    await Promise.all(
      kinds.map(async (kind) => {
        const text = word(`${name}-${kind}`);
        await this.write(kind, `${text}: answer OK.`, to).then(
          () => sent.push(text),
          (error) => {
            refused.push(text);
            this.note(`${text} is refused:`, String(error).slice(0, 300));
          }
        );
      })
    );
    return { sent: sent.sort(), refused };
  }

  /** Waits until each of the words came, and some time more, in which a second copy could come. */
  async gets(all: string[], within: number, longer = 15): Promise<Talk> {
    let missing = all;
    await until("the messages", within, async () => {
      missing = lost((await this.read()).lines, all);
      return missing.length === 0 ? true : undefined;
    }).catch((error) => this.note(`not all came (${missing.join(", ")}):`, String(error)));
    await Bun.sleep(longer * 1000);
    await this.idle().catch((error) => this.note(String(error)));
    return this.read();
  }

  /** How many messages the mailbox of the session holds, and undefined without a mailbox. */
  async inMailbox(): Promise<number | undefined> {
    const { hub } = this.system;
    if (!hub) return undefined;
    const seed = new TextEncoder().encode(readFileSync(hub.seed_file, "utf8").trim());
    const connection = await connect({
      servers: hub.servers.split(","),
      authenticator: nkeyAuthenticator(seed),
    });
    try {
      const { streams } = await jetstreamManager(connection);
      const { session } = await this.claim();
      const { state } = await streams.info("ENVOY_MAILBOXES", {
        subjects_filter: `notifications.envoy.mailbox.session.${session}.>`,
      });
      return Object.values(state.subjects ?? {}).reduce((sum, held) => sum + held, 0);
    } finally {
      await connection.close();
    }
  }
}

const kinds = ["role", "person", "agent"] as const;
type Kind = (typeof kinds)[number];

const named = (names: string[], text: string) =>
  names.length ? [`${text}: ${names.join(", ")}`] : [];
const once = (lines: Line[], all: string[]) => [
  ...named(lost(lines, all), "never came"),
  ...named(doubled(lines, all), "came more than once"),
];
const holds = (is: boolean, text: string) => (is ? [] : [text]);
/** A message that the script holds back is a lost one. */
function heldBack(lines: Line[], sent: string[]) {
  const text = word("held-back");
  const missing = lost(lines, [...sent, text]);
  return holds(missing.includes(text), "a message that was held back counts as there");
}

async function idle(agent: Agent): Promise<Found> {
  await agent.idle();
  const sent = kinds.map((kind) => word(`idle-${kind}`));
  const wrong: string[] = [];
  for (const [at, kind] of kinds.entries()) {
    await agent.idle();
    await agent.write(kind, `${sent[at]}: answer OK.`);
    const { lines } = await agent.gets([sent[at]], 240);
    wrong.push(
      ...once(lines, [sent[at]]),
      ...holds(endOf(lines, sent[at]) !== undefined, `no turn for ${sent[at]}`)
    );
  }
  const [said, twice, never] = ["idle-said", "idle-twice", "idle-never"].map(word);
  for (const text of [said, twice, twice]) {
    await agent.say(`${text}: answer OK.`);
    await agent.idle();
  }
  const { lines } = await agent.read();
  return {
    wrong,
    counts: countsOf(lines, sent),
    control: [
      ...holds(times(lines, said) === 1, `a word said once counts ${times(lines, said)}`),
      ...holds(times(lines, never) === 0, "a word that nobody sent is counted"),
      ...holds(times(lines, twice) === 2, `a word said twice counts ${times(lines, twice)}`),
    ],
  };
}

/** Gives the agent a command that runs for some time, and waits until it runs. */
async function works(
  agent: Agent,
  seconds: number,
  then = "",
  how = `in the foreground, with a time limit above ${seconds} seconds, and wait for its end`
): Promise<{ first: string; command: string }> {
  await agent.idle();
  const first = word("works");
  const command = `/bin/sleep ${seconds}.${1000 + Math.floor(Math.random() * 9000)}`;
  await agent.write(
    "person",
    `${first}: run this one command in your shell, ${how}: \`${command}${then}\`. Then answer DONE.`
  );
  await until("the agent's command", 300, async () =>
    (await agent.processes(command)).length > 0 ? true : undefined
  );
  return { first, command };
}

async function busy(agent: Agent): Promise<Found> {
  const { first, command } = await works(agent, 50);
  const sent = kinds.map((kind) => word(`busy-${kind}`));
  for (const [at, kind] of kinds.entries())
    await agent.write(kind, `${sent[at]}: no answer is needed.`);
  const ran = (await agent.processes(command)).length > 0;
  await agent.idle();
  const { lines } = await agent.gets(sent, 240);
  const later = word("busy-later");
  await agent.write("person", `${later}: answer OK.`);
  const after = await agent.gets([later], 240);
  return {
    wrong: [
      ...once(lines, sent),
      ...named(
        sent.filter((text) => times(lines, text) > 0 && !inOneTurn(lines, first, text)),
        "came in another turn"
      ),
    ],
    counts: countsOf(lines, sent),
    control: [
      ...holds(ran, "the command had ended before the messages were sent"),
      ...holds(times(after.lines, later) === 1, "the message after the turn did not come"),
      ...holds(!inOneTurn(after.lines, first, later), "a message after the turn counts as in it"),
    ],
  };
}

async function killed(agent: Agent): Promise<Found> {
  const talk = await agent.idle();
  const before = await agent.programs();
  if (before.length === 0) throw new Error("no envoy-agent runs beside the agent");
  await agent.inPod(["sh", "-c", `kill -KILL ${before.map(({ pid }) => pid).join(" ")}`]);
  const gone = Date.now();
  const { sent, refused } = await agent.writeAll("killed");
  const wrote = Date.now() - gone;
  const again = await until("the next envoy-agent", 120, async () => {
    const found = (await agent.programs()).filter(
      ({ pid }) => !before.some((old) => old.pid === pid)
    );
    return found.length > 0 ? found : undefined;
  });
  agent.note("killed", before, "then", again, `the messages were sent within ${wrote} ms`);
  const { lines } = await agent.gets(sent, 600, 30);
  return {
    wrong: [...named(refused, "refused"), ...once(lines, sent)],
    counts: countsOf(lines, sent),
    control: [
      ...holds(lost(talk.lines, sent).length === sent.length, "a word counts before it is sent"),
      ...holds(wrote < 5000, `the messages were sent ${wrote} ms after the kill`),
    ],
  };
}

async function pod(agent: Agent, staging: (...words: string[]) => Promise<string>): Promise<Found> {
  await agent.idle();
  const before = await agent.pod();
  await staging("do", agent.issue, "end-pod");
  const hasNone = await agent.pod().then(
    ({ uid }) => uid !== before.uid,
    () => true
  );
  const { sent, refused } = await agent.writeAll("pod");
  await until("the next pod", 900, async () =>
    (await agent.pod()).uid !== before.uid ? true : undefined
  );
  const { lines } = await agent.gets(sent, 900, 30);
  return {
    wrong: [...named(refused, "refused"), ...once(lines, sent)],
    counts: countsOf(lines, sent),
    control: [
      ...holds(hasNone, "the pod still ran when the messages were sent"),
      ...heldBack(lines, sent),
    ],
  };
}

type Early = { sent: string[]; refused: string[]; later: string; control: string[] };
async function writesEarly(agent: Agent): Promise<Early> {
  const claim = await until("the session of the launch", 900, () => agent.claim(), 100);
  const before = await agent.isKnown(claim.session);
  const { sent, refused } = await agent.writeAll("starting", claim);
  const after = await agent.isKnown(claim.session);
  const wrote = Date.now();
  agent.note("written to", claim.session, "in the state", claim.state, { before, after });
  for (const kind of kinds.filter((each) => refused.some((text) => text.includes(each))))
    await until(`a message of the kind ${kind} that is taken`, 180, async () => {
      const text = word(`again-${kind}`);
      refused.push(text);
      await agent.write(kind, `${text}: answer OK.`, claim);
      refused.pop();
      sent.push(text);
      return true;
    });
  const later = Math.round((Date.now() - wrote) / 100) / 10;
  const names = [...new Set(refused.map(nameOf))].join(", ");
  const isKnown = await until("the agent in Envoy's registry", 300, async () =>
    (await agent.isKnown(claim.session)) ? true : undefined
  ).catch(() => false);
  return {
    sent,
    refused,
    later: names ? `; refused to its sender: ${names}; one was taken after ${later} s` : "",
    control: [
      ...holds(!after, "Envoy knew the session when the messages were written"),
      ...holds(isKnown, "Envoy's registry never names the session"),
    ],
  };
}
async function starting(agent: Agent, { sent, refused, later, control }: Early): Promise<Found> {
  const { lines } = await agent.gets(sent, 600, 30);
  const came = refused.filter((text) => times(lines, text) > 0);
  return {
    wrong: [...once(lines, sent), ...named(came, "refused and came")],
    counts: `${countsOf(lines, sent)}${later}`,
    control: [...control, ...heldBack(lines, sent)],
  };
}

/** A person moves the issue to Backlog, so the daemon stops its agents, and back. */
async function stopped(agent: Agent): Promise<Found> {
  await agent.idle();
  const [claim, before] = [await agent.claim(), await agent.pod()];
  await agent.setStatus("backlog");
  await until("the end of the pod", 600, async () =>
    (await agent.pods()).length === 0 ? true : undefined
  );
  const { sent, refused } = await agent.writeAll("stopped", claim);
  await Bun.sleep(20_000);
  const isGone = (await agent.pods()).length === 0;
  await agent.setStatus("todo");
  await until("the next pod", 900, async () =>
    (await agent.pod()).uid !== before.uid ? true : undefined
  );
  const { session } = await until("the next agent", 600, async () => {
    const next = await agent.claim();
    return (await agent.read()).lines.length > 0 ? next : undefined;
  });
  agent.note("the session was", claim.session, "and is", session);
  const { lines } = await agent.gets(sent, 900, 30);
  return {
    wrong: [...named(refused, "refused"), ...once(lines, sent)],
    counts: countsOf(lines, sent),
    control: [...holds(isGone, "a pod ran when the messages were sent"), ...heldBack(lines, sent)],
  };
}

/** Envoy's NATS servers, its listener and the secrets broker stop and start again. */
async function server(agent: Agent, system: System): Promise<Found> {
  const { url, names } = system.services ?? { url: "", names: [] };
  const order = async (name: string, what: "stop" | "start") => {
    const answer = await fetch(`${url}/${name}/${what}`, { method: "POST" });
    if (!answer.ok) throw new Error(`${what} ${name}: ${(await answer.text()).slice(0, 500)}`);
  };
  const servers = names.filter((name) => /^nats/.test(name));
  const inOrder = [...servers, "broker", "listener"];
  await agent.idle();
  const claim = await agent.claim();
  for (const name of inOrder.toReversed()) await order(name, "stop");
  const away = [
    await fetch(`${system.listener.url}/readyz`).then(
      () => false,
      () => true
    ),
    await agent.inMailbox().then(
      () => false,
      () => true
    ),
  ];
  const during = await agent.writeAll("down", claim);
  await Bun.sleep(20_000);
  const others = names.filter((name) => !inOrder.includes(name));
  for (const name of [...inOrder, ...others]) await order(name, "start");
  const back = Date.now();
  const after: string[] = [];
  const tried = [...during.refused];
  for (const kind of kinds)
    await until(`a message of the kind ${kind} that is taken`, 180, async () => {
      const text = word(`up-${kind}`);
      tried.push(text);
      await agent.write(kind, `${text}: answer OK.`, claim);
      tried.pop();
      after.push(text);
      return true;
    });
  agent.note(`the messages after the start were taken within ${Date.now() - back} ms`);
  const sent = [...during.sent, ...after];
  const { lines } = await agent.gets(sent, 900, 60);
  return {
    wrong: [...once(lines, sent), ...named(doubled(lines, tried), "refused and came twice")],
    counts: `${countsOf(lines, sent)}; refused while the servers were away or started: ${tried.map(nameOf).join(", ") || "none"}`,
    control: [
      ...holds(away[0], "the listener answered after its stop"),
      ...holds(away[1], "the NATS servers answered after their stop"),
      ...heldBack(lines, sent),
    ],
  };
}

type Frame = { running?: boolean; turnId?: string; stoppable?: boolean };
/** The turns that Dispatch's page shows of the agent. */
async function watch(system: System, session: string, dir: string) {
  const turns: Frame[] = [];
  const look = (value: unknown) => {
    if (value === null || typeof value !== "object") return;
    const frame = value as Frame;
    if (typeof frame.running === "boolean" && "stoppable" in frame) turns.push(frame);
    for (const each of Object.values(value)) look(each);
  };
  const socket = new WebSocket(
    `${system.dispatch.url.replace(/^http/, "ws")}/ws/live?web_build=dev`,
    { headers: { "X-Dispatch-User": system.person } } as unknown as string[]
  );
  const { promise, resolve, reject } = Promise.withResolvers<void>();
  socket.addEventListener("open", () => {
    const view = { kind: "agent", session_id: session };
    socket.send(JSON.stringify({ type: "subscribe", sub: "turns", view }));
    resolve();
  });
  socket.addEventListener("error", () => reject(new Error("Dispatch's live view did not open")));
  socket.addEventListener("message", ({ data }) => {
    appendFileSync(join(dir, "live-view.jsonl"), `${String(data)}\n`);
    look(JSON.parse(String(data)));
  });
  await promise;
  return { turns, end: () => socket.close() };
}

type View = Awaited<ReturnType<typeof watch>>;
/** A person stops, on the page of the agent, the turn in which the words `first` came. */
async function interrupt(agent: Agent, view: View, from: number, first: string) {
  const turn = await until("the running turn in Dispatch's view", 60, async () =>
    view.turns.slice(from).findLast((each) => each.running && each.stoppable && each.turnId)
  );
  const { session } = await agent.claim();
  const asked = Date.now();
  const answer = await agent.asPerson(`/api/v2/agents/${session}/interrupts`, {
    turn_id: turn.turnId,
  });
  agent.note("the stop:", answer, `after ${Date.now() - asked} ms`);
  const ends = await until("the end of the turn", 60, async () =>
    endOf((await agent.read()).lines, first)
  ).catch(() => undefined);
  return [
    ...holds(answer.outcome === "stopped", `Dispatch answered ${answer.outcome}`),
    ...holds(
      isStopped((await agent.read()).lines, first),
      `the turn ended as ${ends ?? "nothing: it runs"}`
    ),
  ];
}
const notStopped = (lines: Line[], first: string) => [
  ...holds(endOf(lines, first) !== undefined, "the turn without a stop has no end"),
  ...holds(!isStopped(lines, first), "a turn without a stop counts as stopped"),
];

type Entry = {
  timestamp?: string;
  type: string;
  message?: { role?: string };
  payload?: { type?: string; role?: string };
};
/** Whether the model reads the entry of a program's own transcript, and did not write it. */
const isInput = ({ type, message, payload }: Entry) =>
  payload
    ? type === "response_item" &&
      (/_output$/.test(payload.type ?? "") ||
        (payload.type === "message" && payload.role !== "assistant"))
    : type !== "assistant" && type !== "queue-operation" && message?.role !== "assistant";

/**
 * What the transcript says, from the stop on, of a command whose result is `value`: whether it names the call that the
 * stop ended, and how often the result came to the model. Claude Code tells the end of a background command and where
 * its output lies, so there each notice of that call counts.
 */
function fromTranscript(
  program: Program,
  transcript: string,
  command: string,
  value: string,
  since: number
) {
  const said = transcript.split("\n").filter(Boolean);
  const call = said
    .find((each) => each.includes(command) && each.includes('"tool_use"'))
    ?.match(/"id":"(toolu_\w+)"/)?.[1];
  const inputs = said.filter((each) => {
    const entry = JSON.parse(each) as Entry;
    return Date.parse(entry.timestamp ?? "") >= since && isInput(entry);
  });
  const tells = (each: string) =>
    program === "claude"
      ? each.includes("<task-notification>") && each.includes(call ?? "no call")
      : each.includes(value);
  return {
    isNamed: inputs.some((each) => /abort|interrupt|cancel/i.test(each)),
    reached: inputs.filter(tells).length,
  };
}

/** How each program runs a command that outlives its call, in a turn that still runs. */
const inBackground = {
  omp: "in the background, with async true in that one call, and then run `/bin/sleep 500` in the foreground, with a time limit of 600 seconds, and wait for its end",
  claude:
    "in the background, with run_in_background true in that one call, and then run `/bin/sleep 500` in the foreground, with a time limit of 600 seconds, and wait for its end",
  codex:
    "with yield_time_ms 1000, so that the call returns a session while the command runs, then wait for its end with further calls",
};
const returned = {
  omp: /[Bb]ackground/,
  claude: /running in background with ID/,
  codex: /Process running with session ID/,
};
const isCall = (entry: string) => /"(tool_use|function_call|toolCall)"/.test(entry);
function hasReturned(program: Program, transcript: string, command: string): boolean {
  const said = transcript.split("\n");
  const call = said.findLastIndex((each) => each.includes(command) && isCall(each));
  return call >= 0 && said.slice(call + 1).some((each) => returned[program].test(each));
}

async function storedTalk(system: System, file: string): Promise<string> {
  const database = new Bun.SQL(system.postgres.databases.sessions, { max: 1 });
  try {
    const [row] = await database`select f.content || coalesce((
        select string_agg(p.content, '' order by p.start_offset)
        from public.omp_session_files_parts p where p.path = f.path), '') as text
      from public.omp_session_files f where f.path = ${file}`;
    if (!row) throw new Error(`the database of the conversations has no ${file}`);
    return row.text;
  } finally {
    await database.close();
  }
}

/**
 * A person stops a turn with a command in the foreground, and one with a command in the background. A command whose call
 * is stopped ends and the conversation says so, or it lives on and its result comes once. A command in the background
 * lives on and its result comes once, in a turn of its own or in the next one. A stop of the issue ends each command.
 */
async function stop(program: Program, agent: Agent, system: System, dir: string): Promise<Found> {
  await until("the end of the issue's other tasks", 300, async () =>
    (await agent.read()).lines.some(({ text }) => text.includes("waits for you: default/"))
      ? true
      : undefined
  ).catch((error) => agent.note(String(error)));
  const ran = await works(agent, 20);
  const { lines: whole } = await agent.gets([ran.first], 240);
  const view = await watch(system, (await agent.claim()).session, dir);
  const transcript = async (name: string) => {
    const { session, sessionFile = "" } = await agent.claim();
    const inFile = [
      "sh",
      "-c",
      `cat "$(find / /proc/[0-9]*/root/home/legion/.omp \\( -path /proc -o -path /sys \\) -prune -o -name '*${session}.jsonl' -exec ls -S {} + 2>/dev/null | head -1)"`,
    ];
    const text =
      program === "omp" ? await storedTalk(system, sessionFile) : await agent.inPod(inFile);
    writeFileSync(join(dir, `${name}.jsonl`), text);
    if (!text.includes("/bin/sleep ")) throw new Error("the transcript names no command");
    return text;
  };
  const inTheBackground = async (seconds: number, then: string) => {
    const started = await works(agent, seconds, then, inBackground[program]);
    await until("the return of the call that started the command", 120, async () => {
      const text = await transcript("background");
      return hasReturned(program, text, started.command) ? true : undefined;
    });
    return started;
  };
  const stopsA = async (form: "foreground" | "background") => {
    const [one, two] = [0, 0].map(() => 10_007 + Math.floor(Math.random() * 80_000));
    const then = `; echo $((${one} * ${two}))`;
    const from = view.turns.length;
    const { first, command } =
      form === "background" ? await inTheBackground(100, then) : await works(agent, 100, then);
    const began = (await agent.processes(command)).map((each) => `${each.pid} ${each.began}`);
    const since = Date.now();
    const wrong = await interrupt(agent, view, from, first);
    await Bun.sleep(10_000);
    const left = (await agent.processes(command)).map((each) => `${each.pid} ${each.began}`);
    const lives = left.some((each) => began.includes(each));
    const isNew = left.some((each) => !began.includes(each));
    await until("the end of the command", 200, async () =>
      (await agent.processes(command)).length === 0 ? true : undefined
    );
    await Bun.sleep(30_000);
    const after = word("stop-after");
    await agent.write("person", `${after}: answer OK.`);
    const { lines } = await agent.gets([after], 240);
    const text = await transcript(form);
    const { isNamed, reached } = fromTranscript(program, text, command, `${one * two}`, since);
    return {
      wrong: [
        ...wrong,
        ...once(lines, [after]),
        ...holds(lives || form === "foreground", "the command in the background is lost"),
        ...holds(lives || isNamed, `the command in the ${form} is gone and nothing says so`),
        ...holds(
          !lives || reached === 1,
          `the result of the command in the ${form} came ${reached} times`
        ),
      ],
      counts: `in the ${form}: lives on ${lives}, its call is named as stopped ${isNamed}, its result came ${reached} times${isNew ? ", the agent ran it again" : ""}`,
    };
  };
  try {
    const front = await stopsA("foreground");
    const back = await stopsA("background");
    const last = await inTheBackground(600, "");
    const ranAtTheMove = (await agent.processes(last.command)).length > 0;
    const moved = Date.now();
    await agent.setStatus("backlog");
    const left = async () =>
      (await agent.pods()).length === 0
        ? 0
        : (await agent.processes("/bin/sleep ")).filter(
            ({ words }) => words.includes(last.command) || / 500$/.test(words.trim())
          ).length;
    await until("the end of the commands after the move", 120, async () =>
      (await left().catch(() => 1)) === 0 ? true : undefined
    );
    const gone = Math.round((Date.now() - moved) / 100) / 10;
    return {
      wrong: [
        ...front.wrong,
        ...back.wrong,
        ...holds(gone <= 10, "the move to Backlog did not end the commands within 10 s"),
      ],
      counts: `${front.counts}; ${back.counts}; a move to Backlog ended the commands in ${gone} s`,
      control: [
        ...notStopped(whole, ran.first),
        ...holds(ranAtTheMove, "the command did not run when the issue moved"),
      ],
    };
  } finally {
    view.end();
  }
}

async function send(agent: Agent, other: Agent): Promise<Found> {
  await other.idle();
  const { session } = await other.claim();
  const [one, twice, never] = ["send-once", "send-twice", "send-never"].map(word);
  const orders = async (text: string) => {
    await agent.idle();
    const first = word("sends");
    await agent.write(
      "person",
      `${first}: run this one command in your shell, once: \`printf %s '${text}: no answer is needed.' | envoy session send ${session} --message-file -\`. Then answer DONE.`
    );
    await agent.gets([first], 300, 2);
  };
  await orders(one);
  const { lines } = await other.gets([one], 180);
  await orders(twice);
  await orders(twice);
  const after = await other.gets([twice], 180);
  return {
    wrong: once(lines, [one]),
    counts: countsOf(lines, [one]),
    control: [
      ...holds(times(after.lines, never) === 0, "a word that nobody sent is counted"),
      ...holds(
        times(after.lines, twice) === 2,
        `a word sent twice counts ${times(after.lines, twice)}`
      ),
    ],
  };
}

async function move(agent: Agent, system: System, dir: string): Promise<Found> {
  const { hub } = system;
  if (!hub) throw new Error("this copy has no servers with a sign-in");
  await agent.idle();
  const sent: string[] = [];
  const refused: string[] = [];
  const writes = async (kind: Kind, name: string) => {
    const text = word(`${name}-${kind}`);
    await agent.write(kind, `${text}: no answer is needed.`).then(
      () => sent.push(text),
      (error) => refused.push(`${text} (${String(error).slice(0, 160)})`)
    );
  };
  await until("a message that Envoy takes for the agent", 180, async () => {
    await agent.write("agent", `${word("begin")}: no answer is needed.`);
    return true;
  });
  for (const kind of kinds) await writes(kind, "before");
  const before = await agent.gets([...sent], 240);
  const mailBefore = await agent.inMailbox();
  const startedOld = sent.length === kinds.length && lost(before.lines, sent).length === 0;
  await run([hub.stores, "-servers", hub.servers, "-seed-file", hub.seed_file, "roles-to-service"]);
  await Bun.sleep(150_000);
  const { session } = await agent.claim();
  const argv = [
    ...[hub.admin, "session", "move", session, "--to", "native", "--servers", hub.servers],
    ...["--served-roles", "all", "--sign-in-url", system.broker.url],
    ...["--token-file", hub.move_token_file],
  ];
  const moves = async (...flags: string[]) => {
    for (let tries = 1; ; tries++) {
      const child = Bun.spawn([...argv, ...flags], { stdout: "pipe", stderr: "pipe" });
      const said = (
        await Promise.all([new Response(child.stdout).text(), new Response(child.stderr).text()])
      ).join("");
      const code = await child.exited;
      appendFileSync(
        join(dir, "move.log"),
        `${now()} ${flags.join(" ")} ended with ${code}\n${said}\n`
      );
      const isBusy = said.includes("is changing its consumer at this moment");
      if (tries >= 8 || (code !== 75 && !(code !== 0 && isBusy))) return { code, said };
      await Bun.sleep(code === 75 ? 30_000 : 5000);
    }
  };
  const check = await moves("--check");
  if (check.code !== 0) throw new Error(`the move cannot start: ${check.said.slice(-500)}`);
  const began = Date.now();
  let ended = false;
  const moving = moves().finally(() => {
    ended = true;
  });
  for (let at = 0; !ended; at++) {
    await writes(kinds[at % kinds.length], "during");
    await Bun.sleep(12_000);
  }
  const { code, said } = await moving;
  agent.note(`the move ended with ${code} after ${Math.round((Date.now() - began) / 1000)} s`);
  const during = sent.filter((text) => text.startsWith("during")).length;
  for (const kind of kinds) await writes(kind, "after");
  const { lines } = await agent.gets([...sent], 1500, 60);
  for (const kind of kinds) await writes(kind, "last");
  const last = await agent.gets([...sent], 600, 30);
  const mailAfter = await agent.inMailbox();
  return {
    wrong: [
      ...holds(code === 0, `the move ended with ${code}: ${said.slice(-300)}`),
      ...named(refused, "refused"),
      ...once(last.lines, sent),
      ...named(
        lost(lines, sent).filter((text) => !text.startsWith("last")),
        "late"
      ),
      ...holds((mailAfter ?? 0) > (mailBefore ?? 0), "the mailbox of the session took nothing"),
    ],
    counts: countsOf(last.lines, sent),
    control: [
      ...holds(startedOld, "the messages before the move did not come over the listener"),
      ...holds(mailBefore === 0, `the mailbox held ${mailBefore} messages before the move`),
      ...holds(during > 0, "nothing was sent during the move"),
      ...heldBack(last.lines, sent),
    ],
  };
}

const casesOf = {
  listener: ["starting", "idle", "busy", "stop", "send", "killed", "pod", "server", "stopped"],
  moves: ["move"],
};
const casesFor = (mail: string, only?: string) =>
  (mail === "moves" ? casesOf.moves : casesOf.listener).filter(
    (name) => !only || only.split(",").includes(name)
  );

async function playCases(program: Program, mail: string, out: string, only?: string) {
  const system = JSON.parse(readFileSync(process.env.AGENT_SYSTEM ?? "", "utf8")) as System;
  mkdirSync(out, { recursive: true });
  const runner = (...words: string[]) =>
    run([process.execPath, join(here, "staging-run.ts"), ...words, "--run-dir", join(out, "run")]);
  process.env.STAGING_RUN_MANIFEST = join(out, "run/manifest.json");
  const staging = (...words: string[]) =>
    run([process.execPath, join(here, "agent-staging.ts"), ...words]);
  const names = casesFor(mail, only);
  names.sort((a, b) => Number(a === "stop") - Number(b === "stop"));
  const rows: Row[] = [];
  const keepRow = (name: string, result: Result, reason: string, control: string) => {
    const row = { case: name, program, mail, result, reason, control, log: out, at: now() };
    rows.push(row);
    appendFileSync(join(out, "rows.jsonl"), `${JSON.stringify(row)}\n`);
    console.log(
      `${row.at} ${result} ${name} on ${program}, ${mail}: ${reason}; control: ${control}`
    );
  };
  let agent: Agent | undefined;
  let early: Early = { sent: [], refused: [], later: "", control: ["nothing was written"] };
  try {
    const spec = join(here, "agent-mail-texts/messages.md");
    await runner("create", "--case", `agent-mail-${program}-${mail}`, "--spec-file", spec);
    const { issue } = JSON.parse(readFileSync(join(out, "run/manifest.json"), "utf8"));
    await runner("start");
    const made = new Agent(system, issue, "architect", out);
    made.note(`the issue is ${issue}`);
    if (names.includes("starting")) early = await writesEarly(made);
    await until("the architect", 900, async () => (await made.read()).lines.length > 0);
    const talk = await made.idle(1800);
    made.note("the architect is", talk.program, await made.claim());
    made.note("beside it run", await made.programs().catch(String));
    agent = made;
  } catch (error) {
    for (const name of names) keepRow(name, "UNKNOWN", `the agent did not start: ${error}`, "-");
  }
  for (const name of agent ? names : []) {
    const dir = join(out, name);
    mkdirSync(dir, { recursive: true });
    const own = new Agent(system, agent?.issue ?? "", "architect", dir);
    try {
      const play = {
        starting: () => starting(own, early),
        idle: () => idle(own),
        busy: () => busy(own),
        stop: () => stop(program, own, system, dir),
        send: () => send(own, new Agent(system, own.issue, "planner", dir)),
        killed: () => killed(own),
        pod: () => pod(own, staging),
        server: () => server(own, system),
        stopped: () => stopped(own),
        move: () => move(own, system, dir),
      }[name as "idle"];
      const { wrong, control, counts } = await play();
      const way = await own.inMailbox().catch(() => undefined);
      if (mail === "mailbox" && !way) control.push("the mailbox of the session holds nothing");
      if (mail === "listener" && way) control.push(`the mailbox holds ${way} messages`);
      keepRow(
        name,
        control.length > 0 ? "UNKNOWN" : wrong.length > 0 ? "FAIL" : "PASS",
        [counts, ...wrong].join("; "),
        control.join("; ") || "ok"
      );
    } catch (error) {
      keepRow(name, "UNKNOWN", `the case broke off: ${error}`, "-");
    }
  }
  await runner("capture", "--label", "end").catch(() => "");
  await runner("cleanup", "--abort").catch((error) => console.log(String(error)));
  return rows;
}

async function playAll(
  options: { binaries: string; program: string; mail: string; only?: string },
  out: string
) {
  for (const program of options.program.split(",") as Program[])
    for (const mail of options.mail.split(",")) {
      const dir = join(out, `${program}-${mail}`);
      mkdirSync(dir, { recursive: true });
      const roles = "architect planner implementer tester reviewer merger controller".split(" ");
      const settings = {
        controller: "daemon",
        acp_roles: roles,
        worker_backends: { architect: program },
      };
      writeFileSync(join(dir, "settings.yaml"), Bun.YAML.stringify(settings, null, 2));
      const only = options.only ? ["--only", options.only] : [];
      const argv = [
        ...[process.execPath, join(here, "agent-system.ts"), "--binaries", options.binaries],
        ...["--program", programs[program], "--mail", mail],
        ...["--settings", join(dir, "settings.yaml"), "--", process.execPath, import.meta.path],
        ...["cases", "--out", dir, "--program", program, "--mail", mail, ...only],
      ];
      const copy = Bun.spawn(argv, { cwd: root, stdio: ["ignore", "inherit", "inherit"] });
      const code = await copy.exited;
      if (rowsOf(dir).length > 0) continue;
      const row = { program, mail, result: "UNKNOWN", control: "-", log: dir, at: now() };
      for (const name of casesFor(mail, options.only))
        appendFileSync(
          join(dir, "rows.jsonl"),
          `${JSON.stringify({ ...row, case: name, reason: `the copy ended with ${code}` })}\n`
        );
    }
  return rowsOf(out);
}

const text = { type: "string" } as const;
const { values, positionals } = parseArgs({
  options: {
    binaries: text,
    out: text,
    program: text,
    mail: text,
    only: text,
    "self-test": { type: "boolean" },
    help: { type: "boolean", short: "h" },
  },
  allowPositionals: true,
});
const [verb, ...rest] = positionals;
const isKnown =
  (values.program ?? "omp").split(",").every((name) => name in programs) &&
  (values.mail ?? "listener").split(",").every((way) => /^(listener|mailbox|moves)$/.test(way));
if (values["self-test"]) {
  selfTest();
  process.exit(0);
}
if (verb === "table" && rest.length > 0) {
  const rows = rest.flatMap(rowsOf);
  console.log(table(rows));
  process.exit(codeOf(rows));
}
const { binaries, out, only } = values;
if (verb === "run" && binaries && out && isKnown) {
  const { program = Object.keys(programs).join(), mail = "listener" } = values;
  const rows = await playAll({ binaries: resolve(binaries), program, mail, only }, resolve(out));
  console.log(table(rows));
  process.exit(codeOf(rows));
}
if (verb === "cases" && out && values.program && values.mail && isKnown) {
  const rows = await playCases(values.program as Program, values.mail, resolve(out), only);
  process.exit(codeOf(rows));
}
console.error(usage);
process.exit(values.help ? 0 : 2);
