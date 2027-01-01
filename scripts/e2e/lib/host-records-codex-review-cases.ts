import assert from "node:assert/strict";
import { Database } from "bun:sqlite";
import { createHash, generateKeyPairSync, randomUUID } from "node:crypto";
import {
  cpSync,
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  realpathSync,
  renameSync,
  rmSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { createConnection, createServer, type Server, type Socket } from "node:net";
import { basename, dirname, join } from "node:path";
import { jetstreamManager } from "@nats-io/jetstream";
import { asSetup, premise, reached } from "./host-records-codex-code-mode";
import { CodexHost, type CodexPack, marker } from "./host-records-codex-host";
import {
  AFTER_THE_RUN_SECS,
  isQueued,
  isUnloaded,
  QUEUE_LOOK_MS,
  SOON_SECS,
  unloadThreadsAfter,
} from "./host-records-codex-pod";
import { freeze, signal } from "./host-records-codex-process";
import { engineOf } from "./host-records-codex-role-new";
import { rolloutThreads, shownRows } from "./host-records-codex-rollout";
import type { CodexScenarios } from "./host-records-codex-scenarios";
import { newRegistration, registeredProcess } from "./host-records-host";
import { claimedRole } from "./host-records-role";
import { ListenerGate } from "./host-records-listener-gate";
import { legionRoleStays } from "./host-records-role-moves";
import {
  DeadlineError,
  type Json,
  Process,
  present,
  record,
  saveFinal,
  until,
} from "./host-records-runtime";

/** How long a row waits for the listener's own copy before it sends the same frame again itself. */
const COPIES_MS = 45_000;
/** The plugin says `received` when it takes a frame, and places it at once where nothing holds it. */
const TAKEN_MS = 20_000;
const SHOWN_MS = 120_000;
const MODEL_MS = 90_000;
/** A repeat that the plugin sends back comes again from the listener, which can take a minute and more. */
const SETTLED_MS = 180_000;

interface Line {
  readonly thread: string;
  readonly path: string;
  readonly start: number;
  readonly at: string;
  readonly route: "user" | "hook";
  readonly occurrences: number;
}

function linesOf(host: CodexHost, words: string): readonly Line[] {
  return shownRows(host.allRollouts(), words).map(({ rollout, start, row, route, text }) => ({
    thread: rollout.thread,
    path: basename(rollout.path),
    start,
    at: String(row.timestamp),
    route,
    occurrences: text.split(words).length - 1,
  }));
}

/** Every showing of the words in every conversation of the host, two in one line included. */
const copiesOf = (lines: readonly Line[]): number =>
  lines.reduce((total, { occurrences }) => total + occurrences, 0);

/** Waits for a state that the caller judges next, so that a wait in vain ends in the caller's words. */
async function waitFor(what: string, holds: () => boolean, ms: number): Promise<void> {
  try {
    await until(what, () => (holds() ? true : undefined), ms);
  } catch (error) {
    if (!(error instanceof DeadlineError)) throw error;
  }
}

/** Long enough for a late second copy: Codex looks into a free thread's queue every 10 seconds. */
async function quiet(host: CodexHost): Promise<void> {
  await asSetup(host.idle());
  await Bun.sleep(2 * QUEUE_LOOK_MS);
  await asSetup(host.idle());
}

/**
 * Finishes a step of the run that can refuse. Where the product has failed by then, the row ends in the product's
 * sentence and not in the refusal.
 */
async function judgedFirst<T>(judge: () => void, step: Promise<T>): Promise<T> {
  try {
    return await step;
  } catch (error) {
    judge();
    throw error;
  }
}

const requireOrdinaryLayout = (): void =>
  premise(
    process.env.HOST_RECORDS_CODEX_LAYOUT_FILE === undefined,
    "The run needs a Codex home of its own: unset HOST_RECORDS_CODEX_LAYOUT_FILE"
  );

const WORKER_ISSUE = "HOSTRECORDS-1";
/** Longer than the run, so that the role's reminder starts no turn of its own. */
const NO_REMINDER_MS = "3600000";
/** The bridge gives its own start 90 seconds. */
const BRIDGE_MS = 120_000;
/** The words of `codexMarketplace` in packages/daemon/internal/runtime/codex.go. */
const MARKETPLACE = {
  name: "legion",
  plugins: [
    {
      name: "codex-envoy",
      policy: { authentication: "ON_INSTALL", installation: "AVAILABLE" },
      source: { source: "local", path: "./plugins/codex-envoy" },
    },
  ],
};

/**
 * Answers the claim routes that the worker's role program asks, as a daemon does for a live claim that owes work. The
 * real daemon needs an issue store and a workflow. None of these answers says anything about a card.
 */
export class ClaimDaemon {
  readonly bootToken = randomUUID();
  readonly claimToken = `legion-host-records-${randomUUID().slice(0, 8)}-implementer`;
  generation = 0;
  private readonly secret = randomUUID();
  private readonly server;
  constructor(private readonly evidence: string) {
    this.server = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      fetch: (request) => this.answer(request),
    });
  }
  get url(): string {
    return `http://127.0.0.1:${this.server.port}`;
  }
  stop(): void {
    void this.server.stop(true);
  }
  /** Notes no body: a body holds the claim's secret. */
  private async answer(request: Request): Promise<Response> {
    const { pathname } = new URL(request.url);
    const body = (await request.json().catch(() => ({}))) as Json;
    const response = this.route(pathname, body);
    record(this.evidence, {
      at: Date.now(),
      path: pathname,
      generation: body.generation ?? null,
      sequence: body.sequence ?? null,
      status: response.status,
    });
    return response;
  }
  private route(path: string, body: Json): Response {
    switch (path) {
      case "/legion/v1/claims/register":
        if (body.bootToken !== this.bootToken)
          return Response.json(
            { code: "HOST_RECORDS_BOOT_TOKEN", error: "another launch's boot token" },
            { status: 403 }
          );
        return Response.json({
          claimToken: this.claimToken,
          tree: WORKER_ISSUE,
          issue: WORKER_ISSUE,
          role: "implementer",
          generation: this.generation,
          secret: this.secret,
          promptAgents: [],
        });
      case "/legion/v1/claims/ready":
      case "/legion/v1/claims/activity":
        return new Response(null, { status: 204 });
      case "/legion/v1/claims/owed":
        return Response.json({ owes: true, work: "the work of the host records proof" });
      case "/legion/v1/claims/task":
        return Response.json({ task: "" });
      case "/legion/v1/claims/wait-news":
        return Response.json({ ended: false });
      case "/legion/v1/claims/turn-outcome":
        return Response.json({ refusedRun: 0, failed: false });
      default:
        return Response.json(
          { code: "HOST_RECORDS_ROUTE", error: `the proof's daemon has no ${path}` },
          { status: 404 }
        );
    }
  }
}

/**
 * A Codex app server that the real `legion codex-bridge` runs as a Legion implementer. The bridge installs the packed
 * plugin, opens or resumes the thread, writes the thread marker and runs the real role program, which writes the claim
 * and the role receipt. The home, its config, the marketplace directory, the key and the boot token come from here: in
 * a pod the launch script of packages/daemon/internal/runtime/codex.go and the launcher make them before the bridge runs.
 */
class Worker extends CodexHost {
  private bridge: Process | undefined;
  private launchEnvironment: NodeJS.ProcessEnv = {};

  /** The bridge asks for `<claim>/<generation>`, and every later launch keeps the home of the first. */
  override get codexHome(): string {
    return join(this.root, "claim", "1");
  }
  private get keyDir(): string {
    return join(this.root, "k");
  }
  private get bootTokenFile(): string {
    return join(this.root, "boot-token");
  }
  private get marketplaceFile(): string {
    return join(this.codexHome, "marketplace", ".agents", "plugins", "marketplace.json");
  }
  private markerOf(launch: number): string {
    return join(this.codexHome, `thread-${launch}.json`);
  }
  get roleReceipt(): string {
    return `${this.markerOf(this.generation)}.role`;
  }
  override env(): NodeJS.ProcessEnv {
    return { ...super.env(), ...this.launchEnvironment };
  }

  prepare(daemon: ClaimDaemon): void {
    premise(
      realpathSync(this.codexHome) === this.codexHome,
      "The worker's home has a symbolic link in its path, which the bridge refuses"
    );
    const plugins = join(this.codexHome, "marketplace", "plugins");
    mkdirSync(join(this.codexHome, "marketplace", ".agents", "plugins"), {
      recursive: true,
      mode: 0o700,
    });
    mkdirSync(plugins, { mode: 0o700 });
    cpSync(
      join(this.install.head.work, "codex-market", "plugins", "codex-envoy"),
      join(plugins, "codex-envoy"),
      { recursive: true }
    );
    writeFileSync(this.marketplaceFile, JSON.stringify(MARKETPLACE), { mode: 0o600 });
    this.market = MARKETPLACE.name;
    // The bridge makes this directory only where it also guards a worker's shell.
    mkdirSync(join(this.codexHome, ".legion-phase-news"), { mode: 0o700 });
    mkdirSync(this.keyDir, { mode: 0o700 });
    const { privateKey } = generateKeyPairSync("ec", { namedCurve: "P-256" });
    writeFileSync(
      join(this.keyDir, "key.pem"),
      privateKey.export({ type: "pkcs8", format: "pem" }),
      { mode: 0o600 }
    );
    writeFileSync(this.bootTokenFile, `${daemon.bootToken}\n`, { mode: 0o600 });
  }

  /** Starts the bridge: the first launch opens a thread, and each later one resumes the thread that the first recorded. */
  async launch(daemon: ClaimDaemon): Promise<void> {
    premise(this.bridge === undefined, "The worker's bridge still runs");
    this.generation += 1;
    daemon.generation = this.generation;
    const kept =
      this.generation === 1 ? undefined : (JSON.parse(present(this.markerOf(1))) as Json);
    this.launchEnvironment = {
      LEGION_ROLE: "implementer",
      LEGION_ISSUE: WORKER_ISSUE,
      LEGION_GENERATION: String(this.generation),
      LEGION_DAEMON_URL: daemon.url,
      LEGION_BOOT_TOKEN_FILE: this.bootTokenFile,
      LEGION_CODEX_FRESH_GENERATION: "1",
      LEGION_CODEX_THREAD_FILE: this.markerOf(this.generation),
      LEGION_CODEX_BUN: process.execPath,
      LEGION_CODEX_ROLE_ENTRY: join(
        this.rig.root,
        "packages/claude-envoy/src/legion/codex-role-server.ts"
      ),
      LEGION_CODEX_MARKETPLACE: this.marketplaceFile,
      LEGION_STALL_REMINDER_MS: NO_REMINDER_MS,
      LEGION_STALL_RESUME_MS: NO_REMINDER_MS,
      AGENT_SECRETS_KEY_DIR: this.keyDir,
      ...(kept === undefined
        ? {}
        : {
            LEGION_CODEX_RESUME_MARKER: this.markerOf(1),
            LEGION_CODEX_RESUME_THREAD_ID: kept.threadId,
            LEGION_CODEX_RESUME_TRANSCRIPT: kept.transcriptPath,
          }),
    };
    this.bridge = new Process(
      [this.rig.legion, "codex-bridge", "--", this.install.binary, "app-server"],
      join(this.dir, `bridge-${this.generation}`),
      this.env(),
      this.cwd
    );
    this.active = true;
    this.bridge.write({ type: "negotiate_protocol", id: "ready", protocolVersion: 2 });
    await this.answered("ready");
    this.thread = JSON.parse(present(this.markerOf(this.generation))).threadId;
  }

  /** Starts a turn as the daemon does, over the bridge, and returns once Codex runs it. */
  async ask(message: string): Promise<void> {
    const id = randomUUID();
    this.bridge?.write({ type: "prompt", id, deliveryId: randomUUID(), message });
    await this.answered(id);
  }

  private async answered(id: string): Promise<void> {
    const { bridge } = this;
    premise(bridge, "The worker's bridge does not run");
    const answer = await until(
      `the Codex bridge to answer ${id}`,
      () => {
        const row = bridge.rows.find((each) => each.type === "response" && each.id === id);
        if (row === undefined && (bridge.child.exitCode ?? bridge.child.signalCode) !== null)
          throw new Error(`The Codex bridge ended: ${JSON.stringify(bridge.observed())}`);
        return row;
      },
      BRIDGE_MS,
      () => bridge.observed()
    );
    premise(answer.success === true, `The Codex bridge refused ${id}: ${answer.error}`);
  }

  override async kill(): Promise<void> {
    await super.kill();
    await this.bridge?.exited;
    this.bridge = undefined;
  }
}

/** What stands in Codex's own queue for the thread, in the order in which Codex runs it. */
function queueOf(host: CodexHost): readonly string[] {
  const file = readdirSync(host.codexHome).find((name) => /^queue_\d+\.sqlite$/.test(name));
  if (file === undefined) return [];
  const database = new Database(join(host.codexHome, file), { readonly: true });
  try {
    database.run("PRAGMA busy_timeout = 2000");
    return database
      .query<Json, [string]>(
        "SELECT payload_json FROM queued_items WHERE thread_id = ? ORDER BY queue_order"
      )
      .all(host.thread)
      .map(({ payload_json }) => String(payload_json));
  } finally {
    database.close();
  }
}

interface WorkerCard {
  readonly name: "ahead" | "card";
  readonly words: string;
  readonly delivery: Json;
}

/**
 * A Legion worker's card waits in Codex's own queue when the whole Codex app server is killed. Codex keeps the item and
 * runs it at the resume. The relay brings the card again before that: a card ahead of it runs first, and the model's
 * answer to that one is held until the plugin has the repeat. The card must show once.
 */
export async function codexWorkerPluginRestart(
  scenarios: CodexScenarios,
  dir: string
): Promise<void> {
  const { relay, model, install, rig } = scenarios;
  requireOrdinaryLayout();
  premise(existsSync(rig.legion), "The stack built no legion binary for the Codex bridge");
  const worker = new Worker(relay, install, model, join(dir, "worker"), "shared");
  const daemon = new ClaimDaemon(join(worker.dir, "daemon-requests.jsonl"));
  const heldTurn = marker("worker-held-turn");
  const aheadWords = marker("worker-card-ahead");
  const cardWords = marker("worker-card");
  const cards: WorkerCard[] = [];
  let hasFailed = true;

  const note = (step: string, value: Json): void =>
    record(join(worker.dir, "worker-restart.jsonl"), { at: Date.now(), step, ...value });
  const inQueue = (words: string): number =>
    queueOf(worker).filter((payload) => payload.includes(words)).length;
  /** The queue by the names of its cards, so that an item of another kind shows as itself. */
  const queueNames = (): readonly string[] =>
    queueOf(worker).map(
      (payload) => cards.find(({ words }) => payload.includes(words))?.name ?? "another item"
    );
  const look = (step: string) => {
    const seen = cards.map(({ name, words }) => {
      const lines = linesOf(worker, words);
      return {
        name,
        lines,
        copies: copiesOf(lines),
        frames: relay.deliveries
          .filter((frame) => frame.session === worker.thread && frame.data.includes(words))
          .map((frame) => ({
            at: frame.at,
            answers: relay.answers(frame).map(({ data }) => String(data)),
          })),
      };
    });
    const queue = queueNames();
    note(step, { launch: worker.generation, queue, seen });
    const of = (name: WorkerCard["name"]) => {
      const found = seen.find((each) => each.name === name);
      premise(found, `The row sent no ${name}`);
      return found;
    };
    return { queue, ahead: of("ahead"), card: of("card"), seen };
  };

  try {
    worker.prepare(daemon);
    await asSetup(worker.launch(daemon));
    const { thread } = worker;
    relay.recordFiles.push({ session: () => thread, path: () => worker.recordsPath });
    const firstTurn = marker("worker-first-turn");
    await asSetup(worker.ask(firstTurn));
    await asSetup(worker.awaitRegistered());
    premise(existsSync(worker.roleReceipt), "The role program wrote no receipt for the thread");
    await reached(
      "the worker's first turn to show",
      () => (worker.shown(firstTurn).length === 1 ? true : undefined),
      SHOWN_MS
    );
    await asSetup(worker.idle());

    const ordinary = marker("worker-ordinary-card");
    await asSetup(relay.publish(thread, ordinary));
    const ordinaryFrame = await asSetup(relay.delivery(thread, ordinary));
    await asSetup(relay.done(ordinaryFrame));
    await asSetup(worker.idle());
    const ordinaryLines = linesOf(worker, ordinary);
    note("ordinary-card", { thread, lines: ordinaryLines });
    premise(
      copiesOf(ordinaryLines) === 1 && ordinaryLines[0]?.route === "user",
      "The worker did not show an ordinary card once from Codex's own queue"
    );

    // The bridge clears its own turn a moment after the conversation shows its end.
    await Bun.sleep(1_000);
    model.hold(heldTurn);
    await asSetup(worker.ask(heldTurn));
    await reached(
      "the held turn to reach the model",
      () => (model.requests.some(({ latest }) => latest.includes(heldTurn)) ? true : undefined),
      MODEL_MS
    );
    for (const [name, words] of [
      ["ahead", aheadWords],
      ["card", cardWords],
    ] as const) {
      await asSetup(relay.publish(thread, words));
      cards.push({ name, words, delivery: await asSetup(relay.delivery(thread, words)) });
      await reached(
        `Codex's own queue to hold ${name}`,
        () => (inQueue(words) > 0 ? true : undefined),
        TAKEN_MS
      );
    }
    const before = look("before-the-kill");
    premise(
      before.queue.join(", ") === "ahead, card",
      `Codex's own queue does not hold just the two cards in their order: ${before.queue.join(", ")}`
    );
    premise(
      before.seen.every(({ lines }) => lines.length === 0),
      "A card already stood in the conversation before the kill"
    );
    premise(
      before.seen.every(({ frames }) => frames.every(({ answers }) => !answers.includes("done"))),
      "The plugin settled a card that no conversation shows, so the relay does not repeat it"
    );
    await worker.capture("before-the-kill");

    const killed = await asSetup(registeredProcess(rig.listener, thread));
    model.hold(aheadWords);
    await asSetup(worker.kill());
    model.release(heldTurn);
    const cut = look("after-the-kill");
    premise(
      cut.queue.join(", ") === "ahead, card" && cut.seen.every(({ lines }) => lines.length === 0),
      `The two cards did not stay in Codex's own queue over the kill: ${cut.queue.join(", ")}`
    );

    const since = relay.deliveries.length;
    const asked = model.requests.length;
    await asSetup(worker.launch(daemon));
    premise(worker.thread === thread, "The bridge resumed another thread");
    await reached(
      "Codex to run the card ahead by itself after the resume",
      () =>
        model.requests.slice(asked).some(({ latest }) => latest.includes(aheadWords))
          ? true
          : undefined,
      MODEL_MS
    );
    await asSetup(worker.awaitRegistered(killed));
    const resumed = look("after-the-resume");
    premise(
      resumed.queue.includes("card") && resumed.card.lines.length === 0,
      "The card did not wait in Codex's own queue once the resumed worker was registered"
    );

    const repeats = (): readonly Json[] =>
      relay.deliveries
        .slice(since)
        .filter((frame) => frame.session === thread && frame.data.includes(cardWords));
    /** A copy that the listener sent while no plugin lived has no answer, and proves nothing. */
    const isTaken = (): boolean => repeats().some((frame) => relay.answers(frame).length > 0);
    await waitFor("the plugin to take the listener's own repeat of the card", isTaken, COPIES_MS);
    const isListenersOwn = isTaken();
    const card = cards.find(({ name }) => name === "card");
    premise(card, "The row sent no card");
    if (!isListenersOwn) await asSetup(relay.redeliver(card.delivery));
    await reached(
      "the resumed plugin to take the repeat of the card",
      () => (isTaken() ? true : undefined),
      TAKEN_MS
    );
    // A plugin that knows of the waiting item gives neither sign, and the wait then ends by itself.
    await waitFor(
      "the repeat to be queued or settled",
      () =>
        inQueue(cardWords) > 1 ||
        repeats().some((frame) =>
          relay.answers(frame).some(({ data }) => data === "done" || data === "nak")
        ),
      TAKEN_MS
    );
    const wasSentBack = (): boolean =>
      repeats()
        .flatMap((frame) => relay.answers(frame).map(({ data }) => String(data)))
        .at(-1) === "nak";
    for (let tries = 0; tries < 2 && inQueue(cardWords) === 1 && wasSentBack(); tries += 1) {
      const sent = repeats().length;
      await asSetup(relay.redeliver(card.delivery));
      await waitFor(
        "the repeat that was sent back to be queued or settled",
        () =>
          inQueue(cardWords) > 1 ||
          repeats()
            .slice(sent)
            .some((frame) =>
              relay.answers(frame).some(({ data }) => data === "done" || data === "nak")
            ),
        TAKEN_MS
      );
    }
    const offered = look("repeat-offered");
    note("the-repeat", { isListenersOwn, frames: repeats().length, inQueue: inQueue(cardWords) });
    await worker.capture("repeat-offered");
    premise(
      offered.card.lines.length === 0,
      "The card stood in the conversation before the plugin had its repeat"
    );

    model.release(aheadWords);
    await waitFor(
      "the card to show after the resume",
      () => linesOf(worker, cardWords).length > 0,
      SHOWN_MS
    );
    await waitFor(
      "Codex's own queue to give out every copy of the card",
      () => inQueue(cardWords) === 0,
      SHOWN_MS
    );
    const judge = (): void => {
      const copies = copiesOf(linesOf(worker, cardWords));
      assert(
        copies > 0,
        "A Legion worker's card that waited in Codex's own queue over a kill was lost: no conversation shows it after the resume"
      );
      assert.equal(
        copies,
        1,
        `A Legion worker's card that waited in Codex's own queue over a kill showed ${copies} times after the resume`
      );
    };
    look("after-the-wait");
    judge();
    await judgedFirst(judge, quiet(worker));
    const settled = look("after-the-quiet-time");
    judge();
    assert(
      !settled.queue.includes("card"),
      "A Legion worker's card showed after the resume, and one more copy of it still waits in Codex's own queue"
    );
    assert.equal(
      settled.ahead.copies,
      1,
      `The card that Codex ran first after the resume showed ${settled.ahead.copies} times`
    );
    await waitFor(
      "the resumed worker to settle the card",
      () => relay.answered(thread, cardWords, since) !== undefined,
      SETTLED_MS
    );
    assert(
      relay.answered(thread, cardWords, since),
      "The resumed worker showed the card and settled no copy of it"
    );
    await worker.capture("after-the-quiet-time");
    hasFailed = false;
  } finally {
    model.release(heldTurn);
    model.release(aheadWords);
    try {
      await saveFinal([worker], hasFailed);
    } finally {
      try {
        await worker.dispose();
      } catch (error) {
        if (!hasFailed) throw error;
        note("dispose-failed", { error: String(error) });
      } finally {
        daemon.stop();
      }
    }
  }
}

/** A Legion worker on Codex asks for a second role. */
export async function codexLegionRoleStays(scenarios: CodexScenarios, dir: string): Promise<void> {
  const { relay, model, install, rig } = scenarios;
  requireOrdinaryLayout();
  premise(existsSync(rig.legion), "The stack built no legion binary for the Codex bridge");
  const worker = new Worker(relay, install, model, join(dir, "worker"), "shared");
  const daemon = new ClaimDaemon(join(worker.dir, "daemon-requests.jsonl"));
  const gate = await ListenerGate.open(rig.listener, worker.dir, {
    host: "127.0.0.31",
    port: Number(new URL(rig.listener).port),
  });
  let hasFailed = true;
  /** The bridge clears its own turn a moment after the conversation shows its end, and refuses a prompt until then. */
  const ask = async (message: string): Promise<void> => {
    for (let tries = 0; ; tries += 1)
      try {
        await worker.ask(message);
        return;
      } catch (error) {
        if (tries === 10 || !String(error).includes("already running a turn")) throw error;
        await Bun.sleep(1_000);
      }
  };
  const comeBack = async (): Promise<void> => {
    const ended = worker.generation === 0 ? undefined : await registeredProcess(rig.listener, worker.thread);
    await asSetup(worker.launch(daemon));
    await asSetup(ask(marker("worker-start")));
    await asSetup(worker.awaitRegistered(ended));
    await asSetup(worker.idle());
  };
  try {
    worker.prepare(daemon);
    worker.reachListenerBy(gate.url);
    await comeBack();
    await legionRoleStays(
      {
        relay,
        gate,
        session: worker.thread,
        dir: worker.dir,
        takes: async (role) => {
          await ask(`HOST-RECORDS-ROLE:${role}`);
          await worker.idle();
        },
        shown: async (words) => {
          await scenarios.shown(worker, words);
          await worker.idle();
        },
        rows: async (words) => worker.shown(words).length,
        requests: () => model.requests.map(({ whole }) => JSON.parse(whole)),
        leave: () => worker.kill(),
        comeBack,
      },
      daemon.claimToken
    );
    await worker.capture("legion-role-stays");
    hasFailed = false;
  } finally {
    try {
      await saveFinal([worker], hasFailed);
    } finally {
      await worker.dispose().finally(() => {
        daemon.stop();
        gate.close();
      });
    }
  }
}

/** The release that people run today. */
const BASE = "a42a01bc43a6fd2a63a8c226335e6c8e3605a841";

function requireBase({ install, context }: CodexScenarios): CodexPack {
  const { base } = install;
  premise(
    base !== undefined && context.selection.base === BASE,
    `The upgrade needs today's release: run it with --base ${BASE}`
  );
  return base;
}

/** Whether the listener names a plugin process other than `ended` for the session in time. */
async function isRegistered(
  { rig }: CodexHost,
  session: string,
  ended: string | undefined,
  ms: number
): Promise<boolean> {
  const end = Date.now() + ms;
  for (;;) {
    try {
      const left = Math.max(1, end - Date.now());
      await newRegistration(rig.listener, session, ended, `the registration of ${session}`, left);
      return true;
    } catch (error) {
      if (error instanceof DeadlineError) return false;
      // One poll has 3 seconds. A slow answer says nothing yet about the registration.
      if (!(error instanceof Error && error.name === "TimeoutError"))
        return asSetup(Promise.reject(error));
      if (Date.now() >= end) return false;
    }
  }
}

interface Again {
  readonly session: string;
  readonly words: string;
  readonly delivery: Json;
  /** The number of deliveries before the plugin that must take the copy was started. */
  readonly since: number;
}

/**
 * Waits until the plugin has taken a further copy of a message. The listener's own copy counts. Where the plugin took
 * none in time, the row sends the same frame once more, at its own place in the stream.
 */
async function comesAgain(
  { relay }: CodexScenarios,
  { session, words, delivery, since }: Again
): Promise<{ readonly isListenersOwn: boolean }> {
  const isTaken = (): boolean =>
    relay.deliveries
      .slice(since)
      .some(
        (frame) =>
          frame.session === session && frame.data.includes(words) && relay.answers(frame).length > 0
      );
  await waitFor("the plugin to take the listener's own repeat", isTaken, COPIES_MS);
  const isListenersOwn = isTaken();
  if (!isListenersOwn) await asSetup(relay.redeliver(delivery));
  await reached(
    `the plugin to take a repeat of ${words}`,
    () => (isTaken() ? true : undefined),
    TAKEN_MS
  );
  return { isListenersOwn };
}

/**
 * Waits until a repeat is settled or shows as one copy more than `copies`, whichever comes first. A repeat that the
 * plugin sends back with `nak` proves nothing, so the row sends it again.
 */
async function settledOrShown(
  { relay }: CodexScenarios,
  host: CodexHost,
  { session, words, delivery, since }: Again,
  copies: number
): Promise<void> {
  const isOver = (): boolean =>
    relay.answered(session, words, since) !== undefined ||
    copiesOf(linesOf(host, words)) > copies;
  const sentBack = (): number =>
    relay.deliveries
      .slice(since)
      .filter((frame) => frame.session === session && frame.data.includes(words))
      .flatMap((frame) => relay.answers(frame))
      .filter(({ data }) => data === "nak").length;
  let known = 0;
  for (let tries = 0; tries < 3; tries += 1) {
    await waitFor(
      "the repeat to be settled, to show or to be sent back",
      () => isOver() || sentBack() > known,
      SETTLED_MS
    );
    if (isOver() || sentBack() === known) return;
    known = sentBack();
    await asSetup(relay.redeliver(delivery));
  }
  await waitFor("the last repeat to be settled or to show", isOver, SETTLED_MS);
}

/** Waits until the thread's own queue holds no further copy, then for the quiet time, and says whether one stays. */
async function quietQueue(host: CodexHost, words: string): Promise<{ readonly waits: boolean }> {
  await waitFor(
    "Codex's own queue to give out every copy",
    () => !isQueued(host, host.thread, words),
    SHOWN_MS
  );
  await quiet(host);
  return { waits: isQueued(host, host.thread, words) };
}

interface FollowedEvent {
  readonly source: "github" | "slack";
  readonly topic: string;
  readonly words: string;
  readonly sourceEvent: string;
}

const followedEvent = (
  { source, topic }: Pick<FollowedEvent, "source" | "topic">,
  name: string
): FollowedEvent => ({
  source,
  topic,
  words: marker(`${source}-${name}`),
  sourceEvent: randomUUID(),
});

/**
 * Today's release shows a GitHub event and a Slack event of followed topics. After the upgrade each comes in another
 * envelope that names the same source event under the same key. Neither may show again, and a new event must show.
 */
export async function codexSourceEventUnderAnotherEnvelope(
  scenarios: CodexScenarios,
  dir: string
): Promise<void> {
  const { relay, install } = scenarios;
  const base = requireBase(scenarios);
  requireOrdinaryLayout();
  const host = scenarios.host(join(dir, "source-event"));
  const note = (step: string, value: Json): void =>
    record(join(host.dir, "source-event.jsonl"), { at: Date.now(), step, ...value });
  const run = randomUUID().replaceAll("-", "");
  const topics = [
    { source: "github", topic: `notifications.github.hostrecords.upgrade${run}.pr.7` },
    { source: "slack", topic: `notifications.slack.Thostrecords.C${run}.message` },
  ] as const;

  /** Publishes the event in a new envelope, on the topic that the session follows. */
  const send = async ({ source, topic, words, sourceEvent }: FollowedEvent) => {
    const since = relay.deliveries.length;
    const { envelope } = await relay.publish(
      host.id,
      words,
      {
        source,
        source_session: undefined,
        source_event_id: sourceEvent,
        dedupe_key: `${source}.${sourceEvent}`,
      },
      topic
    );
    const delivery = await relay.delivery(host.id, words, since);
    premise(
      JSON.parse(delivery.data).event_id === envelope.event_id,
      `The ${source} event did not come in the envelope that the row published`
    );
    return { eventId: String(envelope.event_id), delivery, since };
  };

  await asSetup(host.start(base));
  for (const { topic } of topics) await asSetup(host.follow(topic));
  const earlier = topics.map((each) => followedEvent(each, "shown-by-todays-release"));
  for (const event of earlier) {
    const { eventId, delivery } = await asSetup(send(event));
    await asSetup(scenarios.shown(host, event.words));
    await asSetup(relay.done(delivery));
    await asSetup(host.idle());
    const { ledger } = JSON.parse(
      present(join(host.stateDir, `replay-${encodeURIComponent(host.id)}.json`)) || "{}"
    ) as Json;
    const kept = (ledger as Json[] | undefined)?.find(({ event_id }) => event_id === eventId);
    const lines = linesOf(host, event.words);
    note("shown-by-todays-release", { event, eventId, kept: kept ?? null, lines });
    premise(copiesOf(lines) === 1, `Today's release did not show the ${event.source} event once`);
    premise(
      kept?.dedupe_key === `${event.source}.${event.sourceEvent}`,
      `Today's release did not write the ${event.source} event into its ledger`
    );
  }
  premise(present(host.recordsPath) === "", "The older release already wrote the new records");
  await host.capture("todays-release");

  await asSetup(host.kill());
  await asSetup(host.installPlugin(install.head, "upgrade"));
  await asSetup(host.resume());

  const counted = (events: readonly FollowedEvent[]) =>
    events.map(({ source, words }) => ({ source, copies: copiesOf(linesOf(host, words)) }));
  const say = (counts: ReturnType<typeof counted>): string =>
    counts.map(({ source, copies }) => `${source} ${copies} times`).join(", ");
  const judge = (): void => {
    const counts = counted(earlier);
    assert(
      counts.every(({ copies }) => copies === 1),
      `An event that today's release had shown came in another envelope after the upgrade and showed again: ${say(counts)}`
    );
  };
  /** The sources of those events of which Codex's own queue still holds a copy after the quiet time. */
  const stillWaiting = async (
    events: readonly FollowedEvent[],
    check: () => void
  ): Promise<readonly string[]> => {
    const waiting: string[] = [];
    for (const { source, words } of events)
      if ((await judgedFirst(check, quietQueue(host, words))).waits) waiting.push(source);
    return waiting;
  };

  const again: Again[] = [];
  for (const event of earlier) {
    const { eventId, delivery, since } = await judgedFirst(judge, asSetup(send(event)));
    const repeat = { session: host.id, words: event.words, delivery, since };
    await judgedFirst(judge, settledOrShown(scenarios, host, repeat, 1));
    note("came-in-another-envelope", { event, eventId, lines: linesOf(host, event.words) });
    again.push(repeat);
  }
  judge();
  const earlierLeft = await stillWaiting(earlier, judge);
  note("after-the-quiet-time", { earlier: counted(earlier), waiting: earlierLeft });
  judge();
  assert.deepEqual(
    earlierLeft,
    [],
    "A further copy of an event still waits in Codex's own queue after the upgrade"
  );
  for (const { session, words, since } of again)
    assert(
      relay.answered(session, words, since),
      "The upgraded session settled no copy of an event that came in another envelope"
    );

  const fresh = topics.map((each) => followedEvent(each, "new-after-the-upgrade"));
  for (const event of fresh) {
    const { eventId } = await asSetup(send(event));
    await waitFor("the new event to show", () => linesOf(host, event.words).length > 0, SHOWN_MS);
    note("new-event", { event, eventId, lines: linesOf(host, event.words) });
  }
  const judgeAll = (): void => {
    judge();
    const counts = counted(fresh);
    assert(
      counts.every(({ copies }) => copies === 1),
      `A new event on a followed topic did not show once after the upgrade: ${say(counts)}`
    );
  };
  judgeAll();
  const freshLeft = await stillWaiting(fresh, judgeAll);
  note("after-the-new-events", {
    earlier: counted(earlier),
    fresh: counted(fresh),
    waiting: freshLeft,
  });
  judgeAll();
  assert.deepEqual(
    freshLeft,
    [],
    "A further copy of a new event still waits in Codex's own queue after the upgrade"
  );
  await host.capture("after-the-upgrade");
}

/** What Codex's log holds of the plugin's own words that contain `needle`. */
function logsWith(
  host: CodexHost,
  needle: string
): readonly { readonly id: number; readonly text: string }[] {
  const file = readdirSync(host.codexHome).find((name) => /^logs_\d+\.sqlite$/.test(name));
  if (file === undefined) return [];
  const database = new Database(join(host.codexHome, file), { readonly: true });
  try {
    database.run("PRAGMA busy_timeout = 2000");
    return database
      .query<Json, [string]>(
        "SELECT id, feedback_log_body FROM logs WHERE instr(COALESCE(feedback_log_body, ''), ?) > 0 ORDER BY id"
      )
      .all(needle)
      .map(({ id, feedback_log_body }) => ({ id: Number(id), text: String(feedback_log_body) }));
  } finally {
    database.close();
  }
}

const STREAM = "ENVOY_NOTIFICATIONS";
const STREAM_MS = 60_000;

/** The stream's consumers that read the session's own mail, as the server lists them now. */
async function mailConsumers(
  { relay }: CodexScenarios,
  session: string
): Promise<readonly Json[]> {
  const { consumers } = await jetstreamManager(relay.connection);
  const found: Json[] = [];
  for await (const { name, created, config, paused, num_ack_pending } of consumers.list(STREAM)) {
    const subjects = config.filter_subjects ?? [config.filter_subject];
    if (config.ack_policy !== "none" && subjects.includes(`notifications.agent.${session}`))
      found.push({ name, created, paused: paused === true, unanswered: num_ack_pending });
  }
  return found.sort((one, other) => one.name.localeCompare(other.name));
}

interface MailHold {
  /** Refuses unless the consumers that the row paused are still there, and still paused. */
  readonly stands: (when: string) => Promise<void>;
  readonly letGo: () => Promise<void>;
}

/**
 * Holds the session's mail in the stream at a moment when the session owes no answer. The listener can make a consumer
 * that is owed one again at the next start, and the new one is not paused.
 */
async function holdMail(scenarios: CodexScenarios, session: string): Promise<MailHold> {
  await until(
    "the session to owe the stream no answer",
    async () => {
      const found = await mailConsumers(scenarios, session);
      return found.length > 0 && found.every(({ unanswered }) => unanswered === 0)
        ? true
        : undefined;
    },
    STREAM_MS
  );
  const letGo = await scenarios.relay.holdMail(session);
  const before = await mailConsumers(scenarios, session);
  premise(
    before.length > 0 && before.every(({ paused, unanswered }) => paused && unanswered === 0),
    `The stream does not hold the session's mail: ${JSON.stringify(before)}`
  );
  const named = (consumers: readonly Json[]): string =>
    JSON.stringify(consumers.map(({ name, created }) => [name, created]));
  return {
    letGo,
    stands: async (when) => {
      const now = await asSetup(mailConsumers(scenarios, session));
      premise(
        named(now) === named(before) && now.every(({ paused }) => paused),
        `The hold of the session's mail did not last until ${when}: ${JSON.stringify({ before, now })}`
      );
    },
  };
}

/** Gives the session the message that the stream holds, as the stream would: with its own subject, place and time. */
async function giveHeld(
  { relay }: CodexScenarios,
  session: string,
  words: string,
  ordinary: Json
): Promise<Json> {
  const subject = `notifications.agent.${session}`;
  const { streams } = await jetstreamManager(relay.connection);
  const stored = await until(
    "Envoy to store the person's message",
    async () => {
      const last = await streams.getMessage(STREAM, { last_by_subj: subject });
      return last?.string().includes(words) ? last : undefined;
    },
    STREAM_MS
  );
  const streamId: unknown = [ordinary.headers["Envoy-Stream-Id"]].flat()[0];
  premise(
    typeof streamId === "string" && streamId !== "",
    "An ordinary delivery does not name its stream"
  );
  return relay.deliverDirectly(session, stored.string(), {
    subject,
    streamId,
    streamSeq: stored.seq,
    storedAt: stored.time.toISOString(),
  });
}

/**
 * Today's release queues a person's message, and its plugin dies before it sees the line. The new build cannot read
 * the queue history of that message at its first start. The history can be read again when the message comes again.
 * The stream holds its own copy of the message from before it was sent until the history is back.
 */
export async function codexQueueHistoryUnreadableOnce(
  scenarios: CodexScenarios,
  dir: string
): Promise<void> {
  const { relay, install } = scenarios;
  const base = requireBase(scenarios);
  requireOrdinaryLayout();
  const host = scenarios.host(join(dir, "queue-history"));
  const note = (step: string, value: Json): void =>
    record(join(host.dir, "queue-history.jsonl"), { at: Date.now(), step, ...value });
  await asSetup(host.start(base));
  const ordinary = await asSetup(scenarios.send(host, marker("ordinary-before-the-hold")));
  await asSetup(scenarios.shown(host, ordinary.words));
  await asSetup(relay.done(ordinary.delivery));
  await asSetup(host.idle());

  const hold = await asSetup(holdMail(scenarios, host.id));
  let isHeld = true;
  let hasFailed = true;
  const release = async (): Promise<void> => {
    if (!isHeld) return;
    isHeld = false;
    await hold.letGo();
  };
  try {
    const words = marker("queued-by-todays-release");
    const runs = host.queues.runs.length;
    host.queues.freezeNext = 1;
    const id = String((await asSetup(relay.person(host.id, words))).id);
    const delivery = await asSetup(giveHeld(scenarios, host.id, words, ordinary.delivery));
    const run = await asSetup(host.queues.next(words, 1, runs));
    premise(run.frozen, "The row did not stop `codex queue` at its start");
    const plugins = host.pluginProcesses();
    premise(plugins.length > 0, "No plugin of today's release runs");
    // Only the plugin stands still from here. Codex takes the message from its queue and shows it without the plugin.
    for (const { pid } of plugins) await asSetup(freeze(pid));
    signal(run.pid, "SIGCONT");
    await asSetup(host.queues.ended(run));
    await reached(
      "Codex to show the queued message by itself",
      () => (linesOf(host, words).length > 0 ? true : undefined),
      SHOWN_MS
    );
    await asSetup(host.idle());

    const digest = createHash("sha256").update(run.message).digest("hex");
    const file = join(
      host.stateDir,
      "codex-inbox",
      encodeURIComponent(host.thread),
      "sent",
      `${digest}.json`
    );
    const turns = join(host.stateDir, "turns", encodeURIComponent(host.id));
    const takeMarker = join(`${turns}.taken`, `${encodeURIComponent(id)}.taken`);
    const history = present(file);
    const state = JSON.parse(present(`${turns}.json`) || "{}") as Json;
    const shownByBase = linesOf(host, words);
    note("queued-and-shown-by-todays-release", {
      id,
      file,
      history,
      handled: state.handled ?? null,
      hasTakeMarker: existsSync(takeMarker),
      lines: shownByBase,
      answers: relay.answers(delivery).map(({ data }) => data),
    });
    premise(
      copiesOf(shownByBase) === 1 && shownByBase[0]?.route === "user",
      "Today's release did not show the message once from Codex's own queue"
    );
    premise(
      history !== "" &&
        (JSON.parse(history).sent as Json[]).some(
          ({ take, dispatchMessageId }) => (take?.messageId ?? dispatchMessageId) === id
        ),
      "Today's release wrote no queue history that names the message"
    );
    premise(
      (state.handled as string[] | undefined)?.includes(`${id}#1`),
      "Today's release did not note that it accepted the message"
    );
    premise(
      !existsSync(takeMarker),
      "The older plugin saw the line before it stopped, so the new build can know it without the history"
    );
    premise(
      !relay.answers(delivery).some(({ data }) => data === "done"),
      "Today's release already settled the message"
    );
    await host.capture("todays-release");

    const killed = await asSetup(registeredProcess(host.rig.listener, host.id));
    await asSetup(host.kill());
    const since = relay.deliveries.length;
    const unreadable = () => ["EISDIR", digest].flatMap((needle) => logsWith(host, needle));
    const earlier = new Set(unreadable().map(({ id: row }) => row));
    const refusals = () => unreadable().filter(({ id: row }) => !earlier.has(row));
    /** The stream's copy waits, and the row sends none, so any copy here means that the hold did not work. */
    const requireNoCopyYet = (): void =>
      premise(
        !relay.deliveries.slice(since).some((frame) => frame.data.includes(words)),
        "The message came again while its queue history could not be read"
      );
    // A link to a directory is read as a directory. One rename puts the history back, so nothing reads half of it.
    const back = join(host.codexHome, "kept-queue-history.json");
    const directory = join(host.codexHome, "no-queue-history");
    writeFileSync(back, history, { mode: 0o600 });
    mkdirSync(directory, { mode: 0o700 });
    rmSync(file);
    symlinkSync(directory, file);
    await asSetup(host.installPlugin(install.head, "upgrade"));
    await asSetup(host.resume(false));
    await reached(
      "the new build to say that it cannot read the queue history",
      () => (refusals().length > 0 ? true : undefined),
      MODEL_MS
    );
    // A build that goes on without the file ends its takeover before it registers. Another one may wait for the file.
    const isUpWithoutIt = await isRegistered(host, host.id, killed, COPIES_MS);
    note("the-first-start-could-not-read-it", { isUpWithoutIt, refusals: refusals() });
    requireNoCopyYet();
    const judge = (): void => {
      const copies = copiesOf(linesOf(host, words));
      assert.equal(
        copies,
        1,
        `A person's message that today's release had queued and shown showed ${copies} times, because its queue history could not be read at the first start of the new build`
      );
    };
    // No copy came, so a second showing by now is the product's own.
    judge();
    await hold.stands("the new build had started");
    await host.capture("history-unreadable");

    renameSync(back, file);
    note("the-history-is-back", { isTheSame: present(file) === history });
    assert(
      isUpWithoutIt || (await isRegistered(host, host.id, killed, SHOWN_MS)),
      "The upgraded session did not register once its queue history could be read again"
    );
    await hold.stands("the history was back");
    requireNoCopyYet();
    await asSetup(release());

    const repeat = { session: host.id, words, delivery, since };
    const first = await judgedFirst(judge, comesAgain(scenarios, repeat));
    await judgedFirst(judge, settledOrShown(scenarios, host, repeat, 1));
    note("came-again-in-the-first-start", { ...first, lines: linesOf(host, words) });
    judge();
    const { waits } = await judgedFirst(judge, quietQueue(host, words));
    note("after-the-quiet-time", { waits, lines: linesOf(host, words) });
    judge();
    assert(
      !waits,
      "A person's message that today's release had shown waits in Codex's own queue once more after the upgrade"
    );
    assert(
      relay.answered(host.id, words, since),
      "The upgraded session settled no copy of the message that today's release had shown"
    );
    await host.capture("came-again");
    const { message } = await asSetup(relay.messageThread(id));
    note("dispatch", { deliveries: message?.deliveries ?? null });

    await asSetup(host.kill());
    const later = relay.deliveries.length;
    const judgeLater = (): void => {
      const copies = copiesOf(linesOf(host, words));
      assert.equal(
        copies,
        1,
        `A person's message that today's release had shown showed ${copies} times after a later restart`
      );
    };
    await judgedFirst(judgeLater, asSetup(host.resume()));
    await judgedFirst(judgeLater, asSetup(relay.redeliver(delivery)));
    const last = { session: host.id, words, delivery, since: later };
    await judgedFirst(judgeLater, comesAgain(scenarios, last));
    await judgedFirst(judgeLater, settledOrShown(scenarios, host, last, 1));
    judgeLater();
    const afterwards = await judgedFirst(judgeLater, quietQueue(host, words));
    note("came-again-after-a-restart", { ...afterwards, lines: linesOf(host, words) });
    judgeLater();
    assert(
      !afterwards.waits,
      "A person's message that today's release had shown waits in Codex's own queue once more after a later restart"
    );
    const next = marker("person-after-the-upgrade");
    await asSetup(scenarios.send(host, next, "person"));
    await waitFor("the next person's message", () => linesOf(host, next).length > 0, SHOWN_MS);
    const judgeNext = (): void => {
      const copies = copiesOf(linesOf(host, next));
      assert.equal(copies, 1, `A new person's message showed ${copies} times after the upgrade`);
    };
    await judgedFirst(judgeNext, quietQueue(host, next));
    note("next-person", { lines: linesOf(host, next) });
    judgeNext();
    hasFailed = false;
  } finally {
    try {
      await release();
    } catch (error) {
      if (!hasFailed) throw error;
      note("release-failed", { error: String(error) });
    }
  }
}

/** A plugin looks at both files four times a second, and registers with its next heartbeat. */
const MOVE_MS = 60_000;

/** One run of the plugin's prompt hook: what Codex gave it, and what it said on its error output. */
interface PromptHookRun {
  readonly session: string;
  readonly prompt: string;
  readonly said: string;
}

/**
 * Copies what each run of the plugin's prompt hook reads and says. Codex drops the words of a hook that ends well, and
 * this one always does. The hook's bundle stays as it is, and it keeps its process, its input and its outputs.
 */
async function hearPromptHook(
  host: CodexHost,
  { version }: CodexPack
): Promise<() => readonly PromptHookRun[]> {
  const root = join(host.codexHome, "plugins", "cache", host.market, "codex-envoy", version);
  const file = join(root, "hooks", "hooks.json");
  const declared = JSON.parse(readFileSync(file, "utf8")) as Json;
  const commands = (declared.hooks.UserPromptSubmit as Json[]).flatMap(
    ({ hooks }) => hooks as Json[]
  );
  const original = String(commands[0]?.command);
  const variable = /^bun [^;|&<>]*"\$\{(PLUGIN_ROOT|CLAUDE_PLUGIN_ROOT)\}\/dist\/[\w-]+\.js"[\w -]*$/.exec(
    original
  )?.[1];
  premise(
    commands.length === 1 && variable !== undefined,
    `The plugin's prompt hook is not the one command that the row can listen to: ${original}`
  );
  const heard = join(host.dir, "prompt-hook");
  mkdirSync(heard, { recursive: true });
  const quote = (value: string): string => `'${value.replaceAll("'", "'\\''")}'`;
  const listener = join(heard, "listen.sh");
  writeFileSync(
    listener,
    [
      "#!/usr/bin/env bash",
      "set -u",
      `export ${variable}=${quote(root)}`,
      `heard=${quote(heard)}`,
      `exec ${original} < <(exec tee "$heard/$$.input") 2> >(exec tee "$heard/$$.said" >&2)`,
      "",
    ].join("\n"),
    { mode: 0o700 }
  );
  commands[0]!.command = `bash ${quote(listener)}`;
  writeFileSync(file, JSON.stringify(declared, null, 2));
  // Codex runs a plugin's hook only while the plugin's files are the ones that were approved.
  await host["trustHooks"](version);
  return () =>
    readdirSync(heard)
      .filter((name) => name.endsWith(".input"))
      .map((name) => {
        const input = JSON.parse(present(join(heard, name)) || "{}") as Json;
        return {
          session: String(input.session_id),
          prompt: String(input.prompt),
          said: present(join(heard, name.replace(/input$/, "said"))),
        };
      });
}

/**
 * A person goes from one conversation back to an earlier one with `/resume` and types. The prompt hook writes that the
 * process now runs the earlier session, and cannot write that the plugin must follow. The next prompt must finish the
 * move.
 */
export async function codexResumeHookCut(scenarios: CodexScenarios, dir: string): Promise<void> {
  const { relay, model, rig, install } = scenarios;
  requireOrdinaryLayout();
  const host = scenarios.host(join(dir, "resume-hook-cut"));
  const note = (step: string, value: Json): void =>
    record(join(host.dir, "resume-hook-cut.jsonl"), { at: Date.now(), step, ...value });
  // The earlier thread must stay loaded: Codex then runs no SessionStart hook at the resume, only the prompt hook.
  unloadThreadsAfter(host, AFTER_THE_RUN_SECS);
  await asSetup(host.installPlugin(install.head, "first"));
  const heard = await asSetup(hearPromptHook(host, install.head));
  await asSetup(host.start());
  const back = host.id;
  const { engine } = engineOf(host);
  const backWords = (await asSetup(scenarios.handled(host, marker("in-the-earlier-session")))).words;
  const left = await asSetup(host.newSession());
  const leftWords = (await asSetup(scenarios.handled(host, marker("in-the-session-left")))).words;
  await asSetup(host.idle());

  const handoffDirectory = join(host.stateDir, "sessions", String(engine.pid));
  const blocker = join(handoffDirectory, "forked-from");
  const named = () => {
    const kept = present(join(host.stateDir, "codex-sessions", `${engine.pid}.json`));
    return {
      record: kept === "" ? null : String(JSON.parse(kept).session_id),
      handoff: present(join(handoffDirectory, "session-id")).trim(),
    };
  };
  const before = named();
  note("before-the-resume", { back, left, engine, named: before });
  premise(
    before.record === left && before.handoff === left,
    "The plugin's two files do not both name the session that the person is about to leave"
  );
  premise(!existsSync(blocker), "The session left already has a list of the sessions it came from");
  premise(
    (await asSetup(registeredProcess(rig.listener, back))) === undefined,
    "The listener still holds a registration of the earlier session"
  );

  await asSetup(host.type(`/resume ${back}`));
  await reached(
    "the terminal to show the earlier conversation",
    async () => {
      const screen = await host.screen();
      return screen.includes(backWords) && !screen.includes(leftWords) ? true : undefined;
    },
    MOVE_MS
  );
  host.thread = back;
  // The hook removes this file before it writes the handoff, and that removal fails on a directory.
  mkdirSync(blocker, { mode: 0o700 });
  const atThePrompt = named();
  note("before-the-first-prompt", { named: atThePrompt });
  premise(
    atThePrompt.record === left && atThePrompt.handoff === left,
    "One of the plugin's two files named another session before the first prompt, so its hook has nothing to write"
  );
  const firstPrompt = marker("first-prompt-after-the-resume");
  try {
    await asSetup(host.prompt(firstPrompt));
  } finally {
    rmSync(blocker, { recursive: true, force: true });
  }
  await Bun.sleep(2_000);
  const cut = named();
  const hook = heard().find(({ prompt }) => prompt.includes(firstPrompt));
  note("the-first-prompt-was-cut", {
    named: cut,
    hook: hook ?? null,
    registered: {
      back: (await asSetup(registeredProcess(rig.listener, back))) ?? null,
      left: (await asSetup(registeredProcess(rig.listener, left))) ?? null,
    },
  });
  await host.capture("cut");
  premise(
    hook?.session === back,
    "The first prompt's hook did not run for the session that the person went back to"
  );
  premise(cut.handoff === left, "The hook wrote its handoff, so nothing cut the move");
  // A hook that writes the handoff first fails here before its first write, so nothing cuts it. It needs its own cut.
  premise(
    cut.record === back,
    `The first prompt's hook did not write its record before it ended, so nothing cut the move: the record names ${cut.record === left ? "the session left" : "neither session"}`
  );

  await asSetup(host.prompt(marker("next-prompt")));
  const isMoved = await isRegistered(host, back, undefined, MOVE_MS);
  note("after-the-next-prompt", { isMoved, named: named(), hooks: heard() });
  assert(
    isMoved,
    "The session that a person went back to was not registered after the next prompt, because the first prompt's hook had ended between its two writes"
  );

  const mail = marker("mail-for-the-session-gone-back-to");
  await asSetup(relay.publish(back, mail));
  await waitFor("the mail to show", () => linesOf(host, mail).length > 0, MOVE_MS);
  const judge = (): void => {
    const lines = linesOf(host, mail);
    assert(lines.length > 0, "Mail for the session that a person went back to did not show there");
    assert(
      copiesOf(lines) === 1 && lines[0]?.thread === back,
      `Mail for the session that a person went back to showed ${copiesOf(lines)} times, in ${lines.map(({ thread }) => (thread === back ? "that session" : "another conversation")).join(", ")}`
    );
  };
  note("the-mail", { lines: linesOf(host, mail) });
  judge();
  const { waits } = await judgedFirst(judge, quietQueue(host, mail));
  note("after-the-quiet-time", { lines: linesOf(host, mail), waits });
  judge();
  assert(
    !waits,
    "Mail for the session that a person went back to waits in Codex's own queue once more"
  );

  const asked = `HOST-RECORDS-SIDE:${randomUUID()}`;
  // Dispatch may refuse a question to a session that no plugin serves any more. Nobody is asked then.
  const question = await relay
    .post(rig.dispatch, `/api/v1/agents/${left}/messages`, { body: asked, delivery: "btw" }, true)
    .then(
      ({ id }) => ({ id: String(id) }),
      (error: unknown) => ({ refused: String(error) })
    );
  const askedIn = () =>
    model.requests
      .filter(({ latest }) => latest.includes(asked))
      .map(({ whole }) => ({
        holdsTheEarlier: whole.includes(backWords),
        holdsTheLeft: whole.includes(leftWords),
      }));
  if ("id" in question)
    await waitFor("the side question to reach the model", () => askedIn().length > 0, MOVE_MS);
  const questions = askedIn();
  note("the-side-question", { question, questions });
  assert(
    !questions.some(({ holdsTheEarlier }) => holdsTheEarlier),
    "A side question to the session that the person left was asked in the conversation that the person went back to"
  );
  await host.capture("after-the-next-prompt");
}

/**
 * Two conversations follow the same topic. The later one shows an event, and then a person goes back to the earlier
 * one with `/resume`. The earlier one follows the topic itself, so it must show the event too. With a role, which
 * moves with the person, one event also comes on the role's topic first and on the followed topic second.
 */
export async function codexResumeSharedTopic(
  scenarios: CodexScenarios,
  dir: string,
  hasRole: boolean
): Promise<void> {
  const { relay, rig } = scenarios;
  requireOrdinaryLayout();
  const host = scenarios.host(join(dir, "resume-shared-topic"));
  const note = (step: string, value: Json): void =>
    record(join(host.dir, "resume-shared-topic.jsonl"), { at: Date.now(), step, ...value });
  // While the earlier thread is loaded, the later session has no tool to follow a topic with.
  unloadThreadsAfter(host, SOON_SECS);
  const topic = `notifications.team.host-records-shared-${randomUUID()}`;
  const shownIn = (thread: string, words: string): number =>
    copiesOf(linesOf(host, words).filter((line) => line.thread === thread));
  const sentTo = (session: string, words: string, since: number) =>
    relay.deliveries
      .slice(since)
      .filter((frame) => frame.session === session && frame.data.includes(words))
      .map((frame) => ({
        at: frame.at,
        subject: [frame.headers["Envoy-Subject"]].flat()[0],
        answers: relay.answers(frame).map(({ data }) => String(data).split("\n")[0]),
      }));

  await asSetup(host.start());
  const back = host.id;
  await asSetup(host.follow(topic));
  const baseline = marker("earlier-session-follows-the-topic");
  await asSetup(scenarios.send(host, baseline, "card", {}, "", topic));
  await asSetup(scenarios.shown(host, baseline));
  const role = hasRole ? await asSetup(claimedRole(host, relay, rig.listener)) : undefined;
  if (role !== undefined)
    await reached(
      "the plugin to save the role of the earlier session",
      () =>
        present(join(host.stateDir, "roles", `${encodeURIComponent(back)}.json`)).includes(role.name)
          ? true
          : undefined,
      MOVE_MS
    );
  const backWords = (await asSetup(scenarios.handled(host, marker("in-the-earlier-session")))).words;

  const left = await asSetup(host.newSession());
  if (role !== undefined) await asSetup(role.heldBy(left));
  await reached(
    "Codex to unload the earlier thread",
    () => (isUnloaded(host, back) ? true : undefined),
    SHOWN_MS
  );
  await reached(
    "the later session's own tools to start",
    async () => {
      // The model answers the same follow only once in a conversation.
      const probe = `notifications.team.host-records-probe-${randomUUID()}`;
      await host.prompt(`HOST-RECORDS-FOLLOW:${probe}`);
      await host.idle();
      return (await host.interests()).includes(probe) ? true : undefined;
    },
    SHOWN_MS
  );
  await asSetup(host.follow(topic));
  premise(
    (await asSetup(registeredProcess(rig.listener, back))) === undefined,
    "The listener still holds a registration of the earlier session"
  );
  /** The listener stores the copy of a role's message in the inbox of the role's holder, under the role's topic. */
  const subjectFor = (each: string, session: string): string =>
    each.startsWith("notifications.role.") ? `notifications.agent.${session}` : each;
  const events = new Map<string, Json>();
  /** One event, published on each topic in turn, that the later session shows once. */
  const shownByTheLater = async (label: string, topics: readonly string[]): Promise<string> => {
    const words = marker(label);
    const id = randomUUID();
    const same = {
      // An agent's event is known by its words too, and a card's words can name the topic.
      source: "github",
      source_session: undefined,
      event_id: id,
      source_event_id: id,
      dedupe_key: `host-records-${id}`,
      trace_id: id,
      issued_at: Date.now(),
    };
    events.set(words, same);
    const since = relay.deliveries.length;
    for (const each of topics) {
      const floor = relay.deliveries.length;
      await relay.publish(left, words, { ...same, topic: each }, subjectFor(each, left));
      await reached(
        `the later session to settle the copy on ${each}`,
        () => relay.answered(left, words, floor),
        SHOWN_MS
      );
      await scenarios.shown(host, words);
      await host.idle();
    }
    premise(
      shownIn(left, words) === 1 && shownIn(back, words) === 0,
      `The later session did not show the event ${label} once and alone`
    );
    note("shown-by-the-later-session", { label, words, topics, deliveries: sentTo(left, words, since) });
    return words;
  };
  const own = [{ name: "an event", words: await asSetup(shownByTheLater("shared-event", [topic])) }];
  let ofTheRole: string | undefined;
  const roleTopic = `notifications.role.${role?.name}`;
  if (role !== undefined) {
    ofTheRole = await asSetup(shownByTheLater("role-only", [roleTopic]));
    own.push({
      name: "an event that also came to its role",
      words: await asSetup(shownByTheLater("role-first-then-shared", [roleTopic, topic])),
    });
  }
  const leftWords = (await asSetup(scenarios.handled(host, marker("in-the-session-left")))).words;
  await asSetup(host.idle());
  await host.capture("before-the-resume");

  const follows = async (): Promise<boolean> => {
    const answer = await fetch(`${rig.listener}/v1/interests/${back}`, { signal: AbortSignal.timeout(5_000) });
    premise(answer.ok || answer.status === 404, `The listener answered ${answer.status} for the topics of ${back}`);
    const { topics } = answer.ok ? ((await answer.json()) as Json) : { topics: [] };
    return (topics as readonly string[]).includes(topic);
  };
  note("the-earlier-session-left", { followsTheTopic: await asSetup(follows()) });
  const since = relay.deliveries.length;
  await asSetup(host.type(`/resume ${back}`));
  await reached(
    "the terminal to show the earlier conversation",
    async () => {
      const screen = await host.screen();
      return screen.includes(backWords) && !screen.includes(leftWords) ? true : undefined;
    },
    MOVE_MS
  );
  host.thread = back;
  await asSetup(host.prompt(marker("first-prompt-after-the-resume")));
  assert(
    await isRegistered(host, back, undefined, MOVE_MS),
    "The session that a person went back to was not registered after its first prompt"
  );
  if (role !== undefined)
    try {
      await role.heldBy(back);
    } catch (error) {
      if (!(error instanceof DeadlineError)) await asSetup(Promise.reject(error));
      assert.fail("The role did not move to the session that a person went back to");
    }
  assert(
    await asSetup(follows()),
    "The session that a person went back to no longer follows the topic that it had followed itself"
  );

  const look = (step: string): void =>
    note(step, {
      events: [...new Set([...own.map(({ words }) => words), ...(ofTheRole === undefined ? [] : [ofTheRole])])].map(
        (words) => ({
          words,
          inTheEarlier: shownIn(back, words),
          inTheLater: shownIn(left, words),
          deliveries: sentTo(back, words, since),
        })
      ),
    });
  for (const { name, words } of own)
    await waitFor(`${name} to show`, () => shownIn(back, words) > 0, SHOWN_MS);
  look("own-events");
  const endOf = (words: string): string => {
    if (sentTo(back, words, since).length === 0) return "Envoy sent it no copy";
    if (isQueued(host, back, words)) return "it still waits in Codex's queue";
    return relay.answered(back, words, since) === undefined
      ? "the plugin has not settled it"
      : "the plugin settled it without showing it";
  };
  const missing = own.filter(({ words }) => shownIn(back, words) === 0);
  assert(
    missing.length === 0,
    `The session that a person went back to did not show what came on a topic that it follows itself, and the session left had shown: ${missing.map(({ name, words }) => `${name} (${endOf(words)})`).join(", ")}`
  );
  if (ofTheRole !== undefined) {
    const words = ofTheRole;
    const event = { name: "an event whose copy for the role came first", words };
    const again = async (each: string): Promise<void> => {
      const floor = relay.deliveries.length;
      await asSetup(
        relay.publish(back, words, { ...events.get(words), topic: each }, subjectFor(each, back))
      );
      await reached(
        `the session to settle its copy on ${each}`,
        () => relay.answered(back, words, floor),
        SETTLED_MS
      );
      note("the-roles-event-again", {
        on: each,
        inTheEarlier: shownIn(back, words),
        deliveries: sentTo(back, words, floor),
      });
    };
    await again(roleTopic);
    await again(topic);
    await waitFor(`${event.name} to show`, () => shownIn(back, words) > 0, SHOWN_MS);
    assert(
      shownIn(back, words) > 0,
      `The session that a person went back to did not show ${event.name}, and its own copy second (${endOf(words)})`
    );
    own.push(event);
  }
  const next = marker("shared-event-after-the-resume");
  await asSetup(scenarios.send(host, next, "card", {}, "", topic));
  await waitFor("the next event to show", () => shownIn(back, next) > 0, SHOWN_MS);
  const judge = (): void => {
    for (const { name, words } of [...own, { name: "the next event", words: next }]) {
      const copies = shownIn(back, words);
      assert.equal(copies, 1, `The session that a person went back to showed ${name} ${copies} times`);
    }
  };
  judge();
  const { waits } = await judgedFirst(judge, quietQueue(host, next));
  look("after-the-quiet-time");
  judge();
  assert(!waits, "A further copy of the next event waits in Codex's own queue");
  assert.equal(shownIn(left, next), 0, "The session that the person left showed an event that came after");
  await host.capture("after-the-resume");
}

/**
 * After `/new` Codex keeps the earlier thread for a while, and the later session's own Envoy tools start only once that
 * thread's server has exited. This measures how long an agent's follow and an agent's send are refused.
 */
export async function codexToolsAfterNew(scenarios: CodexScenarios, dir: string): Promise<void> {
  const host = scenarios.host(join(dir, "tools-after-new"));
  const note = (step: string, value: Json): void =>
    record(join(host.dir, "tools-after-new.jsonl"), { at: Date.now(), step, ...value });
  await asSetup(host.start());
  const back = host.id;
  await asSetup(scenarios.handled(host, marker("in-the-earlier-session")));
  await asSetup(host.idle());
  const began = Date.now();
  await asSetup(host.newSession());
  note("the-later-session", { afterMs: Date.now() - began });
  const waiting = new Map<string, () => string>([
    ["FOLLOW", () => `notifications.team.host-records-probe-${randomUUID()}`],
    ["SEND", () => `${back}.${randomUUID()}`],
  ]);
  const answerTo = (key: string): string | undefined => {
    const row = host
      .rollouts()
      .flatMap(({ rows }) => rows.map((each) => each.row as Json))
      .find((each) => each.payload?.type === "function_call_output" && each.payload.call_id === `call_${key}`);
    return row === undefined ? undefined : JSON.stringify(row.payload.output);
  };
  while (waiting.size > 0 && Date.now() - began < 4 * MOVE_MS) {
    for (const [asked, named] of [...waiting]) {
      const name = named();
      const askedAfterMs = Date.now() - began;
      await asSetup(host.prompt(`HOST-RECORDS-${asked}:${name}`));
      const answer = await reached("the tool's answer", () => answerTo(`${asked}_${name}`), TAKEN_MS);
      note("asked", { asked, askedAfterMs, isEarlierUnloaded: isUnloaded(host, back), answer });
      if (!answer.includes("Envoy is not ready")) waiting.delete(asked);
    }
    await Bun.sleep(1_000);
  }
  await host.capture("tools-after-new");
  assert.equal(waiting.size, 0, `Four minutes after /new this was still refused: ${[...waiting.keys()].join(", ")}`);
}

interface ClientFrame {
  readonly size: number;
  readonly text: string;
}

/** The first whole WebSocket frame of what a client sent, or nothing while it is not all there. */
function firstFrame(bytes: Buffer): ClientFrame | undefined {
  if (bytes.length < 2) return undefined;
  const second = bytes.readUInt8(1);
  let length = second & 0x7f;
  let at = 2;
  if (length === 126) {
    if (bytes.length < 4) return undefined;
    length = bytes.readUInt16BE(2);
    at = 4;
  } else if (length === 127) {
    if (bytes.length < 10) return undefined;
    length = Number(bytes.readBigUInt64BE(2));
    at = 10;
  }
  const isMasked = (second & 0x80) !== 0;
  const start = at + (isMasked ? 4 : 0);
  if (bytes.length < start + length) return undefined;
  const body = Buffer.from(bytes.subarray(start, start + length));
  if (isMasked)
    for (let index = 0; index < body.length; index += 1)
      body.writeUInt8(body.readUInt8(index) ^ bytes.readUInt8(at + (index % 4)), index);
  return { size: start + length, text: body.toString("utf8") };
}

const HEAD_END = "\r\n\r\n";

/**
 * Stands at the private socket by which a worker's plugin reaches Codex, and passes every byte on. It keeps back one
 * thing: the `thread/queue/add` of the message that `hold` names. The plugin writes `attempted` before it sends that,
 * so a kill of the worker now leaves what a plugin leaves that dies just before the add.
 */
class QueueGate {
  adds = 0;
  isHolding = false;
  private wanted: string | undefined;
  private readonly server: Server;
  private readonly sockets = new Set<Socket>();
  private constructor(private readonly codex: string) {
    this.server = createServer((plugin) => this.pass(plugin));
  }

  static async open(worker: CodexHost): Promise<QueueGate> {
    const [plugin] = worker.pluginProcesses();
    premise(plugin, "The worker has no plugin process");
    const prefix = "LEGION_CODEX_QUEUE_REMOTE=unix://";
    const socket = readFileSync(`/proc/${plugin.pid}/environ`, "utf8")
      .split("\0")
      .find((each) => each.startsWith(prefix))
      ?.slice(prefix.length);
    premise(socket !== undefined, "The worker's plugin has no private queue socket");
    // As long as `queue.sock`, because a Unix socket's path has a limit.
    const behind = join(dirname(socket), "codex.sock");
    premise(!existsSync(behind), "Another gate already stands at the worker's queue socket");
    const gate = new QueueGate(behind);
    const ready = Promise.withResolvers<void>();
    gate.server.once("error", ready.reject);
    renameSync(socket, behind);
    gate.server.listen(socket, () => ready.resolve());
    await ready.promise;
    return gate;
  }

  hold(words: string): void {
    this.wanted = words;
  }

  close(): void {
    for (const socket of this.sockets) socket.destroy();
    this.server.close();
  }

  private pass(plugin: Socket): void {
    const codex = createConnection(this.codex);
    for (const [socket, other] of [
      [plugin, codex],
      [codex, plugin],
    ] as const) {
      this.sockets.add(socket);
      socket.on("error", () => other.destroy());
      socket.on("close", () => {
        this.sockets.delete(socket);
        other.destroy();
      });
    }
    codex.pipe(plugin);
    let waiting = Buffer.alloc(0);
    let isPastHead = false;
    let isHeld = false;
    plugin.on("data", (chunk: Buffer) => {
      waiting = Buffer.concat([waiting, chunk]);
      if (isHeld) return;
      if (!isPastHead) {
        const end = waiting.indexOf(HEAD_END);
        if (end === -1) return;
        codex.write(waiting.subarray(0, end + HEAD_END.length));
        waiting = waiting.subarray(end + HEAD_END.length);
        isPastHead = true;
      }
      for (let frame = firstFrame(waiting); frame !== undefined; frame = firstFrame(waiting)) {
        const { size, text } = frame;
        if (text.includes('"thread/queue/add"')) {
          this.adds += 1;
          if (this.wanted !== undefined && text.includes(this.wanted)) {
            isHeld = true;
            this.isHolding = true;
            return;
          }
        }
        codex.write(waiting.subarray(0, size));
        waiting = waiting.subarray(size);
      }
    });
  }
}

/** How far the worker's plugin says that it got with giving a person's message to Codex. */
function handoffOf(worker: CodexHost, messageId: string): string | undefined {
  const file = join(worker.codexHome, ".legion-phase-news", worker.thread, "phase-inputs.sqlite");
  if (!existsSync(file)) return undefined;
  const database = new Database(file, { readonly: true });
  try {
    database.run("PRAGMA busy_timeout = 2000");
    const row = database
      .query<Json, [string]>("SELECT admission FROM managed_handoff WHERE message_id = ?")
      .get(messageId);
    return row === null ? undefined : String(row.admission);
  } finally {
    database.close();
  }
}

/**
 * A person's message comes to a Codex that runs as a Legion worker. The plugin has written that it attempts to give the
 * message to Codex, and dies before Codex has it. After Legion starts the worker again the message comes again. It must
 * show once, and Dispatch must hold it as delivered.
 */
export async function codexWorkerKilledBeforeTheAdd(
  scenarios: CodexScenarios,
  dir: string
): Promise<void> {
  const { relay, model, install, rig } = scenarios;
  requireOrdinaryLayout();
  premise(existsSync(rig.legion), "The stack built no legion binary for the Codex bridge");
  const worker = new Worker(relay, install, model, join(dir, "worker"), "shared");
  const daemon = new ClaimDaemon(join(worker.dir, "daemon-requests.jsonl"));
  const note = (step: string, value: Json): void =>
    record(join(worker.dir, "killed-before-the-add.jsonl"), { at: Date.now(), step, ...value });
  const inQueue = (words: string): number =>
    queueOf(worker).filter((payload) => payload.includes(words)).length;
  const deliveredAs = async (messageId: string) => {
    const { message } = await relay.messageThread(messageId);
    const attempt = (message?.deliveries as Json[] | undefined)?.at(-1);
    return {
      state: attempt?.state ?? null,
      error: attempt?.error ?? null,
      acceptedAt: attempt?.accepted_at ?? null,
      withdrawnAt: attempt?.withdrawn_at ?? null,
    };
  };
  const isDelivered = (held: Awaited<ReturnType<typeof deliveredAs>>): boolean =>
    (held.state === "sent" || held.state === "queued") &&
    held.acceptedAt !== null &&
    held.withdrawnAt === null;
  let gate: QueueGate | undefined;
  let hasFailed = true;
  try {
    worker.prepare(daemon);
    await asSetup(worker.launch(daemon));
    const { thread } = worker;
    relay.recordFiles.push({ session: () => thread, path: () => worker.recordsPath });
    await asSetup(worker.ask(marker("worker-first-turn")));
    await asSetup(worker.awaitRegistered());
    premise(existsSync(worker.roleReceipt), "The role program wrote no receipt for the thread");
    await asSetup(worker.idle());

    gate = await asSetup(QueueGate.open(worker));
    const passing = marker("worker-person-through-the-gate");
    const ordinary = await asSetup(relay.person(thread, passing));
    await reached(
      "an ordinary person's message to show",
      () => (linesOf(worker, passing).length > 0 ? true : undefined),
      SHOWN_MS
    );
    await asSetup(relay.settled(thread, passing));
    await asSetup(worker.idle());
    const ordinaryState = await asSetup(deliveredAs(ordinary.id));
    const passed = linesOf(worker, passing);
    note("ordinary-person", { lines: passed, adds: gate.adds, dispatch: ordinaryState });
    premise(copiesOf(passed) === 1, "The worker did not show an ordinary person's message once");
    premise(gate.adds > 0, "The plugin did not reach Codex through the gate");
    premise(isDelivered(ordinaryState), "Dispatch does not hold an ordinary message as delivered");

    const words = marker("worker-person-before-the-add");
    gate.hold(words);
    const { id } = await asSetup(relay.person(thread, words));
    const delivery = await asSetup(relay.delivery(thread, words));
    const holding = gate;
    await reached(
      "the plugin to send the add of the message",
      () => (holding.isHolding ? true : undefined),
      SHOWN_MS
    );
    const look = (step: string) => {
      const seen = {
        launch: worker.generation,
        admission: handoffOf(worker, id) ?? null,
        inQueue: inQueue(words),
        lines: linesOf(worker, words),
        answers: relay.deliveries
          .filter((frame) => frame.session === thread && frame.data.includes(words))
          .map((frame) => relay.answers(frame).map(({ data }) => String(data))),
      };
      note(step, seen);
      return seen;
    };
    const atTheAdd = look("at-the-add");
    premise(
      !atTheAdd.answers.flat().includes("done"),
      "The plugin settled the message before Codex had it"
    );
    // The plugin accepts a person's message on Dispatch before it gives it to Codex.
    note("dispatch-at-the-add", await asSetup(deliveredAs(id)));
    await worker.capture("at-the-add");

    const killed = await asSetup(registeredProcess(rig.listener, thread));
    await asSetup(worker.kill());
    gate.close();
    const cut = look("after-the-kill");
    premise(
      cut.admission === "attempted",
      `The plugin's handoff does not stand at "attempted" after the kill: ${cut.admission}`
    );
    premise(
      cut.inQueue === 0 && cut.lines.length === 0,
      "Codex already had the message when the worker was killed"
    );

    const since = relay.deliveries.length;
    await asSetup(worker.launch(daemon));
    premise(worker.thread === thread, "The bridge resumed another thread");
    await asSetup(worker.ask(marker("worker-turn-after-the-kill")));
    await asSetup(worker.awaitRegistered(killed));
    const repeat = { session: thread, words, delivery, since };
    /** While the row still waits for the message, only a double showing is already a failure. */
    const judgeNotTwice = (): void => {
      const copies = copiesOf(linesOf(worker, words));
      assert(
        copies <= 1,
        `A person's message to a Legion worker showed ${copies} times after a kill before the add`
      );
    };
    const judge = (): void => {
      assert(
        linesOf(worker, words).length > 0,
        "A person's message to a Legion worker never came after a kill before the add"
      );
      judgeNotTwice();
    };
    const again = await judgedFirst(judgeNotTwice, comesAgain(scenarios, repeat));
    note("came-again", again);
    await judgedFirst(judgeNotTwice, settledOrShown(scenarios, worker, repeat, 0));
    await waitFor("the message to show", () => linesOf(worker, words).length > 0, SHOWN_MS);
    look("after-the-wait");
    judge();
    const { waits } = await judgedFirst(judge, quietQueue(worker, words));
    look("after-the-quiet-time");
    judge();
    assert(
      !waits,
      "A person's message to a Legion worker showed after the kill, and one more copy of it still waits in Codex's own queue"
    );
    await waitFor(
      "the worker to settle the message",
      () => relay.answered(thread, words, since) !== undefined,
      SETTLED_MS
    );
    assert(
      relay.answered(thread, words, since),
      "The worker showed the person's message after the kill and settled no copy of it"
    );
    const dispatch = await asSetup(deliveredAs(id));
    note("dispatch", dispatch);
    assert(
      isDelivered(dispatch),
      `The worker showed the person's message, and Dispatch does not hold it as delivered: ${JSON.stringify(dispatch)}`
    );
    await worker.capture("after-the-quiet-time");
    hasFailed = false;
  } finally {
    gate?.close();
    try {
      await saveFinal([worker], hasFailed);
    } finally {
      try {
        await worker.dispose();
      } catch (error) {
        if (!hasFailed) throw error;
        note("dispose-failed", { error: String(error) });
      } finally {
        daemon.stop();
      }
    }
  }
}

/** A plugin counts a message as with Codex for this long after it gave it, whatever Codex's queue says. */
const GIFT_IS_OPEN_MS = 30_000;

/**
 * In a pod a message waits in the older thread's own Codex queue. That thread is archived or deleted, and a new thread
 * takes over the pod's session. The queue of such a thread counts as empty, so the message must show once, in the new
 * thread. The row does not bring the old thread back: the message may show there too once a person does.
 */
export async function codexPodQueueOfAThreadThatWent(
  scenarios: CodexScenarios,
  dir: string,
  how: "archive" | "delete"
): Promise<void> {
  const { relay } = scenarios;
  requireOrdinaryLayout();
  const went = how === "archive" ? "archived" : "deleted";
  const host = scenarios.host(
    join(dir, `${went}-queued`),
    undefined,
    undefined,
    undefined,
    Bun.randomUUIDv7()
  );
  const note = (step: string, value: Json): void =>
    record(join(host.dir, "thread-that-went.jsonl"), { at: Date.now(), step, how, ...value });
  await asSetup(host.start());
  const session = host.id;
  const older = host.thread;
  await asSetup(scenarios.handled(host, marker("before-the-interrupt")));
  // Codex runs nothing from the queue of an interrupted thread until a person's next prompt.
  await asSetup(scenarios.busyWithTool(host, 60));
  await asSetup(host.interrupt());
  const words = marker(`in-the-${went}-threads-queue`);
  const runs = host.queues.runs.length;
  const { delivery } = await asSetup(scenarios.send(host, words));
  await asSetup(host.queues.next(words, 1, runs).then((run) => host.queues.ended(run)));
  const waits = { isQueued: isQueued(host, older, words), lines: linesOf(host, words) };
  note("in-the-older-threads-queue", { session, older, ...waits });
  premise(
    waits.isQueued && waits.lines.length === 0,
    "The message does not wait in the older thread's own queue"
  );
  premise(
    !relay.answers(delivery).some(({ data }) => data === "done"),
    "The plugin settled the message while no conversation showed it"
  );
  await host.capture("waits-in-the-queue");

  await asSetup(host.kill());
  await asSetup(host.leaveThread(older, how));
  const olderFiles = host
    .allRollouts()
    .filter(({ thread }) => thread === older)
    .map(({ path }) => path);
  note("the-older-thread-went", {
    olderFiles: olderFiles.map((path) => basename(path)),
    isStillQueued: isQueued(host, older, words),
  });
  premise(
    how === "archive"
      ? olderFiles.length > 0 &&
          olderFiles.every((path) => path.startsWith(join(host.codexHome, "archived_sessions")))
      : !rolloutThreads(host.codexHome).has(older),
    `Codex did not ${how} the older thread`
  );

  const since = relay.deliveries.length;
  await asSetup(host.start());
  premise(
    host.id === session && host.thread !== older,
    "The pod's session did not go on in a new thread"
  );
  const repeat = { session, words, delivery, since };
  /** While the row still waits for the message, only a showing too many or in the wrong thread is already a failure. */
  const judgeNotTwice = (): void => {
    const lines = linesOf(host, words);
    assert(
      lines.every(({ thread }) => thread === host.thread),
      `A message that waited in the queue of a thread that a person ${went} showed outside the new thread`
    );
    assert(
      copiesOf(lines) <= 1,
      `A message that waited in the queue of a thread that a person ${went} showed ${copiesOf(lines)} times in the new thread`
    );
  };
  const judge = (): void => {
    assert(
      linesOf(host, words).length > 0,
      `A message that waited in the queue of a thread that a person ${went} was lost: the new thread does not show it`
    );
    judgeNotTwice();
  };
  const again = await judgedFirst(judgeNotTwice, comesAgain(scenarios, repeat));
  await judgedFirst(judgeNotTwice, settledOrShown(scenarios, host, repeat, 0));
  await waitFor(
    "the message to show in the new thread",
    () => linesOf(host, words).length > 0,
    GIFT_IS_OPEN_MS + SHOWN_MS
  );
  await waitFor(
    "the new thread to settle the message",
    () => relay.answered(session, words, since) !== undefined,
    SETTLED_MS
  );
  note("in-the-new-thread", { ...again, thread: host.thread, lines: linesOf(host, words) });
  judge();
  assert(
    relay.answered(session, words, since),
    "The new thread showed the message and settled no copy of it"
  );

  const later = { session, words, delivery, since: relay.deliveries.length };
  await judgedFirst(judge, asSetup(relay.redeliver(delivery)));
  await judgedFirst(judge, settledOrShown(scenarios, host, later, 1));
  const { waits: isLeft } = await judgedFirst(judge, quietQueue(host, words));
  const lines = linesOf(host, words);
  note("after-the-quiet-time", {
    lines,
    copies: copiesOf(lines),
    waitsInTheNewThread: isLeft,
    waitsInTheOlderThread: isQueued(host, older, words),
  });
  judge();
  assert(
    !isLeft,
    "The new thread showed the message, and one more copy of it still waits in that thread's own queue"
  );
  assert(
    relay.answered(session, words, later.since),
    "The new thread settled no copy of a later repeat of the message"
  );
  await host.capture("after-the-quiet-time");
}
