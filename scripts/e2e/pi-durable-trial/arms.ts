import { randomUUID } from "node:crypto";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { createClient } from "rivetkit/client";
import { journalEntries, type StoredEntry, storedEntry } from "./conversation.ts";
import { type Machine, sleep, until } from "./machine.ts";
import { get, type Json, post } from "./server.ts";
import { dsn, rivetApi, type Services, sql } from "./services.ts";

/** What every run of the trial shares. */
export interface Setting {
  readonly key: string;
  readonly services: Services;
  readonly machines: Readonly<Record<"control" | "a" | "b" | "sandbox", Machine>>;
  readonly model: string;
  readonly thinking: string;
  readonly omp: string;
  readonly answerTrial: string;
  readonly legion: string;
  readonly gh: string;
  /** The trial's inputs on the machine of the driver; a program finds them at `../inputs` on its own. */
  readonly inputs: string;
}

/** One attempt of one run. */
export interface Attempt {
  readonly id: string;
  readonly answer: boolean;
  readonly text: string;
  /** Where each copy of the program reaches its tools. */
  readonly tools: Readonly<Record<"a" | "b", string>>;
  /** Whether a tool call that a program stops is stopped at once, or runs on as a slow command would. */
  readonly heedsStop: boolean;
}

/** How one send of the task ended for its sender. */
export type Reply = "accepted" | "busy";

/** One program under test. `a` and `b` name the machine that a copy of it runs on. */
export interface Arm {
  /** Prepares the run and starts the copy on `a`. */
  start(): Promise<void>;
  /** Sends the task once. With `lossy`, the reply is thrown away on its way, and the promise never resolves. */
  send(lossy: boolean): Promise<Reply>;
  /** Starts the standby copy that a move needs before the fault. */
  standby(): Promise<void>;
  /** Kills the copy on `a` with everything it started. */
  kill(): Promise<void>;
  /** Starts the program again on `a` after a kill, as its operator does. */
  restart(): Promise<void>;
  /** Cuts the copy on `a` off from its store and its control plane; it keeps the model and the tools. */
  cut(): Promise<void>;
  /** Does what the operator does to move the work to `b`. */
  move(): Promise<void>;
  /** Reads how the task ended, or undefined while it has not, without a request that could itself wake the program. */
  ended(): Promise<Json | undefined>;
  /** Stops every copy. */
  stop(): Promise<void>;
  /** Reads the conversation back from its store. */
  conversation(): Promise<StoredEntry[]>;
  /** The name of the program under test on `a` and on `b`. */
  readonly name: string;
  /** Each request that the program's own server refused as overloaded or unavailable, and that was then made again. */
  readonly refusals: string[];
}

const SELF_RECOVERY = 150_000;
const ASK_AGAIN = ["overloaded", "unavailable"];

const HERE = import.meta.dirname;
/** The stopped agent's session and the message it is asked by: equal in every run, since the model reads both. */
export const ANSWER_SESSION = "0a5a7b1c-6d2e-4f30-9b41-2c3d4e5f6071";
export const ANSWER_MESSAGE = "m-1";
const ISSUE = "LEGION-9";
const ROLE = "tester";

/** The stopped agent's conversation, which both arms hold before the question. */
export function seedOf(
  setting: Setting
): Array<{ readonly user: string; readonly assistant: string }> {
  return JSON.parse(readFileSync(join(setting.inputs, "answer", "conversation.json"), "utf8"));
}

function database(prefix: string, attempt: Attempt): string {
  return `${prefix}_${attempt.id.replaceAll(/[^a-z0-9]/g, "_")}`;
}

function script(name: string): string[] {
  return [process.execPath, join(HERE, name)];
}

function flags(values: Record<string, string>): string[] {
  return Object.entries(values).flatMap(([name, value]) => [`--${name}`, value]);
}

async function scriptSeed(setting: Setting, attempt: Attempt): Promise<void> {
  await post(`${setting.services.relay}/control/${attempt.id}/script`, {
    copy: "seed",
    answers: seedOf(setting).map((turn) => ({ text: turn.assistant })),
    whole: true,
  });
}

function listenHost(machine: Machine): string {
  return machine.address === "127.0.0.1" ? "127.0.0.1" : "0.0.0.0";
}

async function ompReady(machine: Machine, name: string, key: string): Promise<string> {
  const url = await machine.listening(name, key);
  const state = await until("Oh My Pi's start", 60, async () => {
    const read = await get(`${url}/state`);
    return read["ready"] === true || read["exited"] !== null ? read : undefined;
  });
  if (state["exited"] !== null)
    throw new Error(`Oh My Pi exited at its start (${String(state["exited"])})`);
  return url;
}

function readOmpSession(setting: Setting, attempt: Attempt, session: string): StoredEntry[] {
  const parts = `select coalesce(string_agg(p.content, '' order by p.start_offset), '') from omp_session_files_parts p where p.path like '%${session}.jsonl'`;
  const whole = `select coalesce(max(f.content), '') from omp_session_files f where f.path like '%${session}.jsonl'`;
  const { services, key } = setting;
  const stored = database("sessions", attempt);
  return journalEntries(
    [whole, parts].map((query) => sql(services, key, stored, query)).join("\n")
  );
}

/** Today's program for the issues: Oh My Pi, its sessions in PostgreSQL, with the daemon's own texts. */
export class OhMyPi implements Arm {
  readonly name: string;
  readonly refusals: string[] = [];
  readonly #setting: Setting;
  readonly #attempt: Attempt;
  readonly #session = randomUUID();
  readonly #links = new Map<Machine, number>();
  #machine: Machine;
  #lossy = "";
  #sends = 0;
  #waitsFor = "";

  constructor(setting: Setting, attempt: Attempt) {
    this.#setting = setting;
    this.#attempt = attempt;
    this.name = `omp-${attempt.id}`;
    this.#machine = setting.machines.a;
  }

  async #run(machine: Machine, copy: "a" | "b", resume: boolean): Promise<string> {
    const { services, key, model, thinking, omp } = this.#setting;
    const { id, tools, heedsStop } = this.#attempt;
    let port = this.#links.get(machine);
    if (port === undefined) {
      port = await machine.link(`store-${id}`, services.address, services.postgresPort);
      this.#links.set(machine, port);
    }
    await machine.start(this.name, [
      ...script("omp-worker.ts"),
      ...flags({
        host: listenHost(machine),
        port: "0",
        "port-file": "port",
        key,
        log: "log.jsonl",
        caller: copy,
        omp,
        model,
        thinking,
        session: this.#session,
        relay: `${services.relay}/runs/${id}/${copy}`,
        dsn: dsn(services, key, database("sessions", this.#attempt), port),
        destination: `${services.destination}/runs/${id}`,
        tools: tools[copy],
        "heeds-stop": String(heedsStop),
        "system-prompt": "../inputs/system-prompt.md",
        ...(resume ? { resume: this.#storedPath() } : {}),
      }),
    ]);
    return ompReady(machine, this.name, key);
  }

  #storedPath(): string {
    const query = `select path from omp_session_files where path like '%${this.#session}.jsonl'`;
    const { services, key } = this.#setting;
    return sql(services, key, database("sessions", this.#attempt), query).trim();
  }

  async #resume(machine: Machine, copy: "a" | "b"): Promise<void> {
    this.#machine = machine;
    const url = await until("a copy that holds the session", 300, async () => {
      try {
        return await this.#run(machine, copy, true);
      } catch {
        await sleep(5000);
        return undefined;
      }
    });
    const note = readFileSync(join(this.#setting.inputs, "relaunch-note.md"), "utf8").trimEnd();
    await this.#prompt(url, `${note}\n\n${this.#attempt.text}`);
  }

  async #prompt(url: string, text: string): Promise<Reply> {
    const id = `send-${++this.#sends}`;
    const answer = await post(`${url}/prompts/${id}`, { text });
    if (answer["success"] === true) {
      this.#waitsFor = id;
      return "accepted";
    }
    if (answer["code"] !== "session_busy")
      throw new Error(`Oh My Pi refused the prompt: ${JSON.stringify(answer)}`);
    return "busy";
  }

  async start(): Promise<void> {
    const { services, key, machines } = this.#setting;
    const { id } = this.#attempt;
    sql(services, key, "postgres", `create database ${database("sessions", this.#attempt)}`);
    const url = new URL(await this.#run(machines.a, "a", false));
    const port = await machines.control.link(`sender-${id}`, url.hostname, Number(url.port));
    this.#lossy = `http://127.0.0.1:${port}${url.pathname}`;
  }

  async send(lossy: boolean): Promise<Reply> {
    const { machines, key } = this.#setting;
    if (!lossy)
      return this.#prompt(await this.#machine.listening(this.name, key), this.#attempt.text);
    await machines.control.cut(`sender-${this.#attempt.id}`, "replies");
    this.#waitsFor = "send-1";
    return this.#prompt(this.#lossy, this.#attempt.text);
  }

  async standby(): Promise<void> {}

  kill(): Promise<void> {
    return this.#setting.machines.a.kill(this.name);
  }

  restart(): Promise<void> {
    return this.#resume(this.#setting.machines.a, "a");
  }

  cut(): Promise<void> {
    return this.#setting.machines.a.cut(`store-${this.#attempt.id}`, "both");
  }

  move(): Promise<void> {
    return this.#resume(this.#setting.machines.b, "b");
  }

  async ended(): Promise<Json | undefined> {
    const url = await this.#machine.listening(this.name, this.#setting.key);
    const { result } = await get(`${url}/prompts/${this.#waitsFor}`);
    if (result === null) return undefined;
    const { status } = result as Json;
    return { status, success: status === "completed" };
  }

  async stop(): Promise<void> {
    const { a, b } = this.#setting.machines;
    await Promise.all([a.kill(this.name), b.kill(this.name)]);
  }

  async conversation(): Promise<StoredEntry[]> {
    return readOmpSession(this.#setting, this.#attempt, this.#session);
  }
}

/** Today's program for a stopped agent's answer: the daemon's answer loop, its records in PostgreSQL. */
export class AnswerLoop implements Arm {
  readonly name: string;
  readonly refusals: string[] = [];
  readonly #setting: Setting;
  readonly #attempt: Attempt;
  readonly #links = new Map<Machine, number>();
  #machine: Machine;
  #lossy = "";

  constructor(setting: Setting, attempt: Attempt) {
    this.#setting = setting;
    this.#attempt = attempt;
    this.name = `daemon-${attempt.id}`;
    this.#machine = setting.machines.a;
  }

  async #run(machine: Machine, copy: "a" | "b"): Promise<string> {
    const { services, key, model, omp, answerTrial, legion, gh } = this.#setting;
    const { id } = this.#attempt;
    let port = this.#links.get(machine);
    if (port === undefined) {
      port = await machine.link(`store-${id}`, services.address, services.postgresPort);
      this.#links.set(machine, port);
    }
    const [store, sessions] = ["store", "sessions"].map((name) =>
      dsn(services, key, database(name, this.#attempt), port)
    );
    const write = `umask 077; printf %s '${store}' > store.dsn; printf %s '${sessions}' > sessions.dsn`;
    const files = `--dir "$PWD/state" --store-dsn-file "$PWD/store.dsn" --session-dsn-file "$PWD/sessions.dsn"`;
    await machine.start(this.name, [
      ...["/bin/sh", "-c", `${write}; exec "$@" ${files}`, "sh", answerTrial, "daemon"],
      ...flags({
        listen: `${listenHost(machine)}:0`,
        "port-file": "port",
        key,
        omp,
        model,
        "model-url": `${services.relay}/runs/${id}/${copy}`,
        legion,
        gh,
        destination: `${services.destination}/runs/${id}/copies/${copy}`,
      }),
    ]);
    const url = await machine.listening(this.name, key);
    await until("the daemon's loop", 60, () => get(`${url}/healthz`));
    return url;
  }

  async #seed(): Promise<void> {
    const { services, key, machines, omp, model, thinking } = this.#setting;
    const { id } = this.#attempt;
    const name = `seed-${id}`;
    sql(services, key, "postgres", `create database ${database("sessions", this.#attempt)}`);
    await scriptSeed(this.#setting, this.#attempt);
    await machines.control.start(name, [
      ...script("omp-worker.ts"),
      ...flags({
        host: "127.0.0.1",
        port: "0",
        "port-file": "port",
        key,
        log: "log.jsonl",
        caller: "seed",
        omp,
        model,
        thinking,
        session: ANSWER_SESSION,
        relay: `${services.relay}/runs/${id}/seed`,
        dsn: dsn(services, key, database("sessions", this.#attempt)),
      }),
    ]);
    const url = await ompReady(machines.control, name, key);
    for (const [index, turn] of seedOf(this.#setting).entries()) {
      await post(`${url}/prompts/seed-${index}`, { text: turn.user });
      await until("a scripted answer", 60, async () => {
        return (await get(`${url}/prompts/seed-${index}`))["result"] as Json | null;
      });
    }
    await machines.control.stop(name);
  }

  async start(): Promise<void> {
    const { services, key, machines, answerTrial } = this.#setting;
    const { id } = this.#attempt;
    await this.#seed();
    sql(services, key, "postgres", `create database ${database("store", this.#attempt)}`);
    const store = `umask 077; printf %s '${dsn(services, key, database("store", this.#attempt))}' > store.dsn`;
    const register = `"$1" register --store-dsn-file store.dsn --session ${ANSWER_SESSION} --issue ${ISSUE} --role ${ROLE}`;
    const setup = `${store}; "$1" migrate --store-dsn-file store.dsn && ${register}`;
    const name = `setup-${id}`;
    await machines.control.start(name, ["/bin/sh", "-c", setup, "sh", answerTrial]);
    const done = await until("the daemon's store", 120, async () => {
      const status = await machines.control.status(name);
      return status["running"] === true ? undefined : status;
    });
    if (done["code"] !== 0)
      throw new Error(`the daemon's store: ${await machines.control.file(`${name}/output.log`)}`);
    const url = new URL(await this.#run(machines.a, "a"));
    const port = await machines.control.link(`sender-${id}`, url.hostname, Number(url.port));
    this.#lossy = `http://127.0.0.1:${port}${url.pathname}`;
  }

  async send(lossy: boolean): Promise<Reply> {
    const { machines, key } = this.#setting;
    if (lossy) await machines.control.cut(`sender-${this.#attempt.id}`, "replies");
    const url = lossy ? this.#lossy : await this.#machine.listening(this.name, key);
    await post(`${url}/handoff`, {
      session: ANSWER_SESSION,
      message: ANSWER_MESSAGE,
      text: this.#attempt.text,
    });
    return "accepted";
  }

  async standby(): Promise<void> {}

  kill(): Promise<void> {
    return this.#setting.machines.a.kill(this.name);
  }

  async restart(): Promise<void> {
    await this.#run(this.#setting.machines.a, "a");
  }

  cut(): Promise<void> {
    return this.#setting.machines.a.cut(`store-${this.#attempt.id}`, "both");
  }

  async move(): Promise<void> {
    this.#machine = this.#setting.machines.b;
    await this.#run(this.#machine, "b");
  }

  async ended(): Promise<Json | undefined> {
    const url = await this.#machine.listening(this.name, this.#setting.key);
    const question = await get(`${url}/question?message=${ANSWER_MESSAGE}`);
    const { state, kind, reason } = question;
    if (!["posted", "passed_on", "dropped"].includes(String(state))) return undefined;
    const replied = state === "posted" || (state === "passed_on" && Boolean(kind));
    return { status: state, kind, reason, success: replied };
  }

  async stop(): Promise<void> {
    const { a, b } = this.#setting.machines;
    await Promise.all([a.kill(this.name), b.kill(this.name)]);
  }

  async conversation(): Promise<StoredEntry[]> {
    return readOmpSession(this.#setting, this.#attempt, ANSWER_SESSION);
  }
}

/** The candidate: Pi Durable in an actor of the trial's own Rivet server. */
export class PiDurable implements Arm {
  readonly name: string;
  readonly refusals: string[] = [];
  readonly #setting: Setting;
  readonly #attempt: Attempt;
  readonly #namespace: string;
  #link = 0;
  #sender = 0;
  #submission: number | undefined;
  #askFrom = 0;

  constructor(setting: Setting, attempt: Attempt) {
    this.#setting = setting;
    this.#attempt = attempt;
    this.name = `pi-${attempt.id}`;
    this.#namespace = `run-${attempt.id.replaceAll(/[^a-z0-9]/g, "-")}`;
  }

  async #act(name: string, args: readonly unknown[], port?: number): Promise<unknown> {
    const { services, key } = this.#setting;
    const at =
      port === undefined ? `${services.address}:${services.rivetPort}` : `127.0.0.1:${port}`;
    const client = createClient({
      endpoint: `http://${at}`,
      token: key,
      namespace: this.#namespace,
    }) as unknown as {
      readonly agent: {
        getOrCreate(key: string[]): {
          action(call: { name: string; args: readonly unknown[] }): Promise<unknown>;
        };
      };
    };
    const actor = client.agent.getOrCreate([this.#attempt.id]);
    for (let tries = 1; ; tries++) {
      try {
        return await actor.action({ name, args });
      } catch (error) {
        const { code } = error as { readonly code?: unknown };
        if (!ASK_AGAIN.includes(String(code)) || tries === 20) throw error;
        this.refusals.push(`${name}: ${code}`);
        await sleep(500);
      }
    }
  }

  async #run(machine: Machine, copy: "a" | "b" | "seed" | "reader", port?: number): Promise<void> {
    const { services, key, model, thinking, inputs } = this.#setting;
    const { id, tools, answer, heedsStop } = this.#attempt;
    const effort = answer ? readFileSync(join(inputs, "answer", "effort"), "utf8") : thinking;
    const at =
      port === undefined ? `${services.address}:${services.rivetPort}` : `127.0.0.1:${port}`;
    await machine.start(
      copy === "a" || copy === "b" ? this.name : `${copy}-${id}`,
      [
        ...script("pi-node.ts"),
        ...flags({
          log: "log.jsonl",
          caller: copy,
          tools: tools[copy === "b" ? "b" : "a"],
          destination: `${services.destination}/runs/${id}`,
          relay: `${services.relay}/runs/${id}/${copy}`,
          model,
          thinking: effort,
          "max-tokens": answer ? "4000" : "128000",
          "heeds-stop": String(heedsStop),
          message: ANSWER_MESSAGE,
          descriptors: `../inputs/${answer ? "answer/tools.json" : "worker-tools.json"}`,
          "system-prompt": `../inputs/${answer ? "answer-system-prompt.md" : "system-prompt.md"}`,
        }),
      ],
      {
        RIVET_ENDPOINT: `http://${at}`,
        RIVET_TOKEN: key,
        RIVET_NAMESPACE: this.#namespace,
        RIVET_POOL: "default",
        RIVET_NODE_VERSION: "1",
        RIVET_LOG_LEVEL: "INFO",
      }
    );
  }

  async #connected(count: number): Promise<void> {
    const { services, key } = this.#setting;
    const origin = `http://${services.address}:${services.rivetPort}`;
    const path = `/pools/default/nodes?namespace=${this.#namespace}`;
    await until(`${count} connected Rivet nodes`, 90, async () => {
      const nodes = (await rivetApi(origin, key, "GET", path))["nodes"] as Json[];
      return nodes.filter((node) => node["connected"] === true).length === count;
    });
  }

  async #seed(): Promise<void> {
    const { control } = this.#setting.machines;
    await scriptSeed(this.#setting, this.#attempt);
    await this.#run(control, "seed");
    await this.#connected(1);
    for (const [index, turn] of seedOf(this.#setting).entries())
      await this.#act("prompt", [turn.user, { requestId: `seed-${index}` }]);
    await control.stop(`seed-${this.#attempt.id}`);
    await this.#connected(0);
  }

  async start(): Promise<void> {
    const { services, key, machines } = this.#setting;
    const { id, answer } = this.#attempt;
    const origin = `http://${services.address}:${services.rivetPort}`;
    const namespace = `namespace=${this.#namespace}`;
    await until("the run's Rivet namespace", 60, () =>
      rivetApi(origin, key, "POST", `/namespaces?${namespace}`, { name: this.#namespace })
    );
    await until("the run's Rivet pool", 60, () =>
      rivetApi(origin, key, "PUT", `/pools/default?${namespace}`, {})
    );
    if (answer) await this.#seed();
    this.#link = await machines.a.link(`store-${id}`, services.address, services.rivetPort);
    this.#sender = await machines.control.link(
      `sender-${id}`,
      services.address,
      services.rivetPort
    );
    await this.#run(machines.a, "a", this.#link);
    await this.#connected(1);
    await until("the run's actor", 180, () => this.#act("harness.root", []));
  }

  async send(lossy: boolean): Promise<Reply> {
    this.#askFrom = Date.now() + SELF_RECOVERY;
    if (lossy) {
      await this.#act("harness.root", [], this.#sender);
      await this.#setting.machines.control.cut(`sender-${this.#attempt.id}`, "replies");
    }
    const call = [this.#attempt.text, { requestId: this.#attempt.id }];
    const answer = (await this.#act("submit", call, lossy ? this.#sender : undefined)) as {
      submissionId: number;
    };
    this.#submission = answer.submissionId;
    return "accepted";
  }

  async standby(): Promise<void> {
    await this.#run(this.#setting.machines.b, "b");
    await this.#connected(2);
  }

  kill(): Promise<void> {
    this.#askFrom = Date.now() + SELF_RECOVERY;
    return this.#setting.machines.a.kill(this.name);
  }

  restart(): Promise<void> {
    return this.#run(this.#setting.machines.a, "a", this.#link);
  }

  cut(): Promise<void> {
    this.#askFrom = Date.now() + SELF_RECOVERY;
    return this.#setting.machines.a.cut(`store-${this.#attempt.id}`, "both");
  }

  async move(): Promise<void> {}

  async #seenToEnd(): Promise<boolean> {
    const { services, machines } = this.#setting;
    if (this.#attempt.answer) {
      const url = `${services.destination}/runs/${this.#attempt.id}/effects?kind=dispatch.reply`;
      return ((await get(url))["effects"] as Json[]).length > 0;
    }
    for (const machine of [machines.a, machines.b]) {
      if ((await machine.file(`${this.name}/log.jsonl`))?.includes('"event":"answered"') === true)
        return true;
    }
    return false;
  }

  /**
   * A request to a lost actor can make the server move it sooner. So the submission itself is read only once the last
   * step was seen, or long after every recovery that the server makes by itself.
   */
  async ended(): Promise<Json | undefined> {
    const seen = await this.#seenToEnd();
    if (this.#submission === undefined) {
      if (!seen) return undefined;
      await this.#act("harness.waitForIdle", []);
      return { status: "idle", success: true };
    }
    if (!seen && Date.now() < this.#askFrom) return undefined;
    const { status } = (await this.#act("harness.submission", [this.#submission])) as Json;
    if (status !== "done" && status !== "unanswered") return undefined;
    return { status, success: status === "done" };
  }

  async stop(): Promise<void> {
    const { a, b } = this.#setting.machines;
    await Promise.all([a.kill(this.name), b.kill(this.name)]);
  }

  /** Reads through a node that runs no tool and gets no model answer, so the reading itself can do no work. */
  async conversation(): Promise<StoredEntry[]> {
    const { b } = this.#setting.machines;
    await this.#run(b, "reader");
    const root = (await until("the stored conversation", 180, () =>
      this.#act("harness.root", [])
    )) as { id: string };
    const query = [root.id, { order: "ascending" }, 1000];
    const page = (await until("the entries of the stored conversation", 180, () =>
      this.#act("conversation.entries", query)
    )) as { items: Array<{ model?: Json[] }> };
    await b.kill(`reader-${this.#attempt.id}`);
    return page.items
      .flatMap((entry) => (entry.model ?? []).map(storedEntry))
      .filter((entry) => entry.role !== "system");
  }
}
