import assert from "node:assert/strict";
import { Database } from "bun:sqlite";
import { generateKeyPairSync, randomUUID } from "node:crypto";
import {
  cpSync,
  existsSync,
  mkdirSync,
  readdirSync,
  realpathSync,
  writeFileSync,
} from "node:fs";
import { basename, join } from "node:path";
import { asSetup, premise, reached } from "./host-records-codex-code-mode";
import { CodexHost, marker } from "./host-records-codex-host";
import { QUEUE_LOOK_MS } from "./host-records-codex-pod";
import { shownRows } from "./host-records-codex-rollout";
import type { CodexScenarios } from "./host-records-codex-scenarios";
import { registeredProcess } from "./host-records-host";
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
class ClaimDaemon {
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
    await quiet(worker);
    const settled = look("after-the-quiet-time");
    await worker.capture("after-the-quiet-time");
    assert(
      settled.card.copies > 0,
      "A Legion worker's card that waited in Codex's own queue over a kill was lost: no conversation shows it after the resume"
    );
    assert.equal(
      settled.card.copies,
      1,
      `A Legion worker's card that waited in Codex's own queue over a kill showed ${settled.card.copies} times after the resume`
    );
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
