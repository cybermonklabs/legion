import { afterEach, expect, test } from "bun:test";
import { createHash, randomUUID } from "node:crypto";
import { mkdir, readdir, readFile, writeFile } from "node:fs/promises";
import * as path from "node:path";
import { ROLE_TOPIC_PREFIX } from "@legion/contracts";
import { hasErrnoCode } from "@legion/envoy-client/errors";
import {
  type Block,
  bunOptionsPath,
  type Cleanup,
  call,
  messageStream,
  NATIVE_ENVOY_EXTENSION,
  natsConnection,
  ompRoot,
  type Request,
  serveStandin,
  spawnRpc,
  writeStandinProfile,
} from "@legion/pi-shared/test/omp-harness";
import {
  STAND_IN_END,
  STAND_IN_ROLES,
  sendMail,
} from "@legion/pi-shared/test/omp-native-mail";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { refusingOrigin } from "@legion/test-fixtures/refused-port";
import { completeLines } from "@legion/test-fixtures/transcript-lines";
import { settled, until } from "@legion/test-fixtures/wait";
import { connect } from "@nats-io/transport-node";
import { z } from "zod";

const omp = process.env.LEGION_TEST_OMP;
const natsUrl = process.env.LEGION_TEST_NATS_URL;
const onActions = process.env.GITHUB_ACTIONS === "true";
const skip = (omp === undefined || natsUrl === undefined) && !onActions;

function setup(): { readonly binary: string; readonly nats: string } {
  if (omp === undefined) throw new Error("LEGION_TEST_OMP is unset on GitHub Actions");
  if (natsUrl === undefined) throw new Error("LEGION_TEST_NATS_URL is unset on GitHub Actions");
  return { binary: omp, nats: natsUrl };
}

const WORKER_EXTENSIONS = [NATIVE_ENVOY_EXTENSION, path.resolve(import.meta.dir, "legion.ts")];

const ROLE = "implementer";
const TREE = "INFRA-1573";
const ISSUE = "INFRA-1573";
const CLAIM_TOKEN = "legion-claim-boot-order-infra-1573-implementer";

const REGISTRATION_SECRET = fixtureSecret("reg");
const BOOT_TOKEN = fixtureSecret("boot");

const TASK = "Legion task: implement INFRA-1573 and report.";

const COLD_PANE_GUARD_MS = 300_000;

const cleanup: Cleanup = [];
afterEach(async () => {
  useRowGuard(COLD_PANE_GUARD_MS);
  const failures: unknown[] = [];
  for (const step of cleanup.splice(0).reverse()) {
    try {
      await step();
    } catch (error) {
      failures.push(error);
    }
  }
  if (failures.length === 1) throw failures[0];
  if (failures.length > 1) {
    throw new AggregateError(failures, `${failures.length} cleanup steps failed`, {
      cause: failures[0],
    });
  }
}, 300_000);

interface Turn {
  readonly request: Request;
  reply(text: string): void;
  replyBlocks(blocks: readonly Block[]): void;
}

const CardEntrySchema = z.object({
  type: z.literal("custom_message"),
  customType: z.literal("envoy-message"),
  details: z.object({ handOver: z.string() }),
});

const RoleClaimEntrySchema = z.object({
  customType: z.literal("envoy-role-claim"),
  timestamp: z.string(),
});

const ClaimStepSchema = z.union([
  z.object({ armed: z.number(), boundMs: z.number() }),
  z.object({ claimedBy: z.enum(["bound", "first-turn"]), at: z.number() }),
]);

interface Worker {
  readonly turns: readonly Turn[];
  nextTurn(what: string): Promise<Turn>;
  deliver(message: string): void;
  refusal(): string | undefined;
  readonly kept: string;
  handedOver(what: string): Promise<void>;
  bootOrder(): readonly string[];
  armedBeforeReady(): boolean | undefined;
  runsEnded(): number;
  handOverOf(summary: string): Promise<string>;
  claimSteps(): Promise<z.infer<typeof ClaimStepSchema>[]>;
  roleClaimedAt(): Promise<number>;
  readonly initialRegistrationError?: () => Promise<string>;
  readonly exited: Promise<number>;
  readonly pid: number;
  holder(): string;
  readonly claims: readonly Record<string, unknown>[];
  stderrAtExit(): Promise<string>;
}

async function startWorker(options: {
  readonly boundMs: number;
  readonly registerRetryBudgetMs?: number;
  readonly predecessor?: string;
  readonly heldBy?: string;
  readonly firstClaimUnanswered?: { readonly takenBy?: string };
  readonly firstRegistrationRefusedAt?: string;
  readonly daemonURL?: string;
  readonly onEnd?: (session: unknown) => void;
  readonly onFirstReady?: () => Promise<void>;
  readonly onStartupTimeout?: () => void;
}): Promise<Worker> {
  const { binary, nats } = setup();
  const { root, home, workspace, sessions } = await ompRoot(
    binary,
    "claim-boot-order-omp-",
    cleanup
  );
  const state = path.join(root, "state");
  await mkdir(state, { recursive: true, mode: 0o700 });
  const claimRecord = path.join(state, "claim-record.jsonl");
  const registered: Record<string, unknown> = JSON.parse(
    await readFile(
      path.resolve(import.meta.dir, "../../contracts/fixtures/daemon-api/register.json"),
      "utf8"
    )
  );

  const kept = `KEPT-${randomUUID().slice(0, 8)}`;
  const connection = await natsConnection(connect, nats, "the kept message");
  cleanup.push(() => connection.close());
  let receipt: Promise<void> | undefined;
  const handOver = (sid: string): void => {
    const key = `kept-${randomUUID()}`;
    const minted = createHash("sha256").update(key).digest("hex").slice(0, 32);
    receipt = sendMail(
      connection,
      sid,
      {
        id: randomUUID(),
        raw: JSON.stringify({
          event_id: `evt-${key}`,
          source: "envoy",
          source_event_id: `source-${key}`,
          topic: `${ROLE_TOPIC_PREFIX}${CLAIM_TOKEN}`,
          dedupe_key: `envoy.role.forward.publish.${minted}`,
          issued_at: Date.now(),
          payload_summary: kept,
          trace_id: `trace-${key}`,
        }),
      },
      closed
    );
    receipt.catch(() => undefined);
  };

  const turns: Turn[] = [];
  const bootOrder: string[] = [];
  let armedBeforeReady: boolean | undefined;
  const readClaimSteps = async (): Promise<z.infer<typeof ClaimStepSchema>[]> => {
    const text = await readFile(claimRecord, "utf8").catch((error: unknown) => {
      if (hasErrnoCode(error, "ENOENT")) return "";
      throw error;
    });
    return completeLines(text).map((line) => ClaimStepSchema.parse(JSON.parse(line)));
  };
  let roleHolder = options.heldBy ?? options.predecessor ?? "";
  let grants = 0;
  const claims: Record<string, unknown>[] = [];
  let heldBy = options.heldBy;
  const answer = async (url: URL, body: Record<string, unknown>) => {
    if (url.pathname === "/anthropic/v1/messages") {
      const index = turns.length;
      const answer = Promise.withResolvers<string>();
      turns.push({
        request: { path: url.pathname, body },
        reply: (text) => answer.resolve(messageStream([{ type: "text", text }], `msg_${index}`)),
        replyBlocks: (blocks) => answer.resolve(messageStream(blocks, `msg_${index}`)),
      });
      return new Response(await answer.promise, {
        headers: { "content-type": "text/event-stream" },
      });
    }
    if (url.pathname.startsWith("/anthropic/")) return Response.json({ data: [] });
    if (url.pathname === "/legion/v1/claims/register") {
      return Response.json({
        ...registered,
        claimToken: CLAIM_TOKEN,
        tree: TREE,
        issue: ISSUE,
        role: ROLE,
        generation: 1,
        ...(options.predecessor ? { replaces: options.predecessor } : {}),
        secret: REGISTRATION_SECRET,
      });
    }
    if (url.pathname === "/legion/v1/claims/ready") {
      if (!bootOrder.includes("ready")) {
        bootOrder.push("ready");
        armedBeforeReady = (await readClaimSteps()).some((step) => "armed" in step);
        await options.onFirstReady?.();
      }
      return new Response(null, { status: 204 });
    }
    if (url.pathname === "/legion/v1/grants") {
      grants += 1;
      return Response.json({
        grantId: `claim-boot-order-grant-${grants}`,
        expiresAt: "2099-01-01T00:00:00Z",
      });
    }
    if (url.pathname.startsWith("/legion/")) {
      return Response.json({ error: `no stand-in route ${url.pathname}` }, { status: 404 });
    }
    if (url.pathname.startsWith("/api/")) return new Response("unavailable", { status: 503 });
    if (!url.pathname.startsWith("/v1/")) {
      return Response.json({ error: `no stand-in route ${url.pathname}` }, { status: 404 });
    }
    const sid = typeof body.session_id === "string" ? body.session_id : "";
    if (url.pathname === STAND_IN_END) options.onEnd?.(sid);
    if (url.pathname === STAND_IN_ROLES && body.ask !== "release") {
      if (claims.at(-1)?.ask !== body.ask) claims.push(body);
      if (options.firstClaimUnanswered !== undefined && claims.length === 1) {
        heldBy = options.firstClaimUnanswered.takenBy;
        return new Response("unavailable", { status: 503 });
      }
      if (heldBy !== undefined && (options.heldBy !== undefined || body.ask === "want")) {
        roleHolder = heldBy;
        return Response.json({ kind: "lost", holder: heldBy });
      }
      bootOrder.push("claim");
      if (roleHolder === "") setImmediate(() => handOver(sid));
      roleHolder = sid;
      return Response.json({ kind: "held" });
    }
    if (url.pathname === `/v1/roles/${CLAIM_TOKEN}`) {
      return Response.json({ role: CLAIM_TOKEN, holder: roleHolder, last_seen: 1 });
    }
    return Response.json({
      session_id: sid === "" ? roleHolder : sid,
      machine_id: "claim-boot-order-machine",
      dir: workspace,
      topics: [],
    });
  };
  const { base } = serveStandin(
    cleanup,
    answer,
    options.onFirstReady === undefined ? undefined : { idleTimeout: 60 }
  );
  cleanup.push(async () => {
    for (const turn of turns) turn.reply("Case over.");
  });
  await writeStandinProfile(home, base);
  const refusalFile = path.join(state, "registration-refusal");
  let preload: string | undefined;
  if (options.firstRegistrationRefusedAt !== undefined) {
    preload = bunOptionsPath(path.join(root, "refuse-first-registration.js"));
    await writeFile(
      preload,
      `const fetchOnWire = globalThis.fetch;
let first = true;
globalThis.fetch = async (input, init) => {
  if (!first || String(input) !== ${JSON.stringify(`${base}/legion/v1/claims/register`)})
    return fetchOnWire(input, init);
  first = false;
  try {
    return await fetchOnWire(${JSON.stringify(options.firstRegistrationRefusedAt)}, init);
  } catch (error) {
    await Bun.write(${JSON.stringify(refusalFile)}, String(error.code));
    throw error;
  }
};
`
    );
  }

  const responses = new Map<string, PromiseWithResolvers<Record<string, unknown>>>();
  const closed: { error?: unknown } = {};
  let runsEnded = 0;
  const rpc = spawnRpc(
    binary,
    {
      extensions: WORKER_EXTENSIONS,
      home,
      workspace,
      sessions,
      env: {
        LEGION_DAEMON_URL: options.daemonURL ?? base,
        ...(preload === undefined ? {} : { BUN_OPTIONS: `--preload ${preload}` }),
        LEGION_ROLE: ROLE,
        LEGION_TREE: TREE,
        LEGION_ISSUE: ISSUE,
        LEGION_GENERATION: "1",
        LEGION_BOOT_TOKEN: BOOT_TOKEN,
        LEGION_STATE_DIR: state,
        LEGION_WORKSPACE: workspace,
        LEGION_CLAIM_FIRST_TURN_BOUND_MS: String(options.boundMs),
        ...(options.registerRetryBudgetMs === undefined
          ? {}
          : { LEGION_REGISTER_RETRY_BUDGET_MS: String(options.registerRetryBudgetMs) }),
        LEGION_CLAIM_RECORD_FILE: claimRecord,
        LEGION_ROLE_CLAIM_RETRY_FIRST_DELAY_MS: "50",
        ENVOY_URL: base,
        ENVOY_NATS_URL: nats,
      },
      onFrame: (frame) => {
        if (
          "type" in frame &&
          frame.type === "extension_error" &&
          "extensionPath" in frame &&
          frame.extensionPath === WORKER_EXTENSIONS[1] &&
          "event" in frame &&
          frame.event === "session_start" &&
          "error" in frame &&
          typeof frame.error === "string" &&
          frame.error.includes("handler timed out")
        ) {
          options.onStartupTimeout?.();
        }
        if ("type" in frame && frame.type === "response" && "id" in frame) {
          responses.get(String(frame.id))?.resolve(frame as Record<string, unknown>);
        }
        if (
          "type" in frame &&
          frame.type === "agent_end" &&
          !("isTerminal" in frame && frame.isTerminal === false)
        ) {
          runsEnded += 1;
        }
      },
    },
    cleanup
  );
  rpc.closed.catch((error: unknown) => {
    closed.error = error;
  });

  const waitFor = async <T>(
    what: string,
    probe: () => T | undefined | Promise<T | undefined>
  ): Promise<T> => {
    const answered = await until(what, async () => {
      if (closed.error !== undefined) throw closed.error;
      const value = await probe();
      return value === undefined ? undefined : { value };
    });
    return answered.value;
  };

  let taken = 0;
  let prompt: Record<string, unknown> | undefined;
  return {
    ...(preload === undefined
      ? {}
      : { initialRegistrationError: () => readFile(refusalFile, "utf8") }),
    turns,
    exited: rpc.exited,
    pid: rpc.pid,
    holder: () => roleHolder,
    claims,
    async nextTurn(what) {
      const turn = await waitFor(what, () => turns[taken]);
      taken += 1;
      return turn;
    },
    deliver(message) {
      const id = randomUUID();
      const waiting = Promise.withResolvers<Record<string, unknown>>();
      responses.set(id, waiting);
      void waiting.promise.then((response) => {
        prompt = response;
      });
      rpc.send({ type: "prompt", id, message });
    },
    refusal: () =>
      prompt === undefined || prompt.success === true ? undefined : JSON.stringify(prompt),
    kept,
    async handedOver(what) {
      const sent = await waitFor(what, () => receipt);
      await sent;
    },
    bootOrder: () => bootOrder,
    armedBeforeReady: () => armedBeforeReady,
    runsEnded: () => runsEnded,
    async handOverOf(summary) {
      const files = (await readdir(sessions, { recursive: true })).filter((file) =>
        file.endsWith(".jsonl")
      );
      if (files.length !== 1) throw new Error(`want one transcript under ${sessions}: ${files}`);
      const written = (await readFile(path.join(sessions, files[0] ?? ""), "utf8"))
        .split("\n")
        .filter((line) => line.includes('"envoy-message"') && line.includes(summary));
      if (written.length !== 1) throw new Error(`want one card carrying ${summary}: ${written}`);
      return CardEntrySchema.parse(JSON.parse(written[0] ?? "")).details.handOver;
    },
    claimSteps: readClaimSteps,
    async roleClaimedAt() {
      const entry = await waitFor("the role claim's transcript entry", async () => {
        const files = (await readdir(sessions, { recursive: true })).filter((file) =>
          file.endsWith(".jsonl")
        );
        if (files.length !== 1) return undefined;
        return completeLines(await readFile(path.join(sessions, files[0] ?? ""), "utf8")).find(
          (line) => line.includes('"envoy-role-claim"')
        );
      });
      return Date.parse(RoleClaimEntrySchema.parse(JSON.parse(entry)).timestamp);
    },
    async stderrAtExit() {
      await rpc.end();
      const error = await rpc.closed.catch((closedOn: unknown) => closedOn);
      return error instanceof Error ? error.message : String(error);
    },
  };
}

function conversation(request: Request): string {
  return JSON.stringify(request.body.messages ?? null);
}

async function stepUntilRead(worker: Worker, text: string, steps: number): Promise<Turn> {
  for (let step = 0; step < steps; step += 1) {
    const turn = await worker.nextTurn(`the run's model request carrying ${text}`);
    if (conversation(turn.request).includes(text)) return turn;
    turn.replyBlocks([call("read", { path: "." })]);
  }
  throw new Error(`${text} reached no model request within ${steps} steps of the task's run`);
}

test.skipIf(skip)(
  "a worker starting during a daemon restart offers legion on its first turn",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const worker = await startWorker({
      boundMs: 120_000,
      firstRegistrationRefusedAt: refusingOrigin(),
    });
    worker.deliver(TASK);
    const turn = await worker.nextTurn(
      "the worker's first model request after a refused connection"
    );
    const tools = z.array(z.object({ name: z.string() })).parse(turn.request.body.tools);
    expect(tools.map((tool) => tool.name)).toContain("legion");
    expect(await worker.initialRegistrationError?.()).toBe("ECONNREFUSED");
    turn.reply("The worker has Legion.");
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip)(
  "a worker exits without a turn and ends its session at Envoy when the daemon stays unreachable",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const ended: unknown[] = [];
    const registerRetryBudgetMs = 2_000;
    const worker = await startWorker({
      boundMs: 120_000,
      registerRetryBudgetMs,
      daemonURL: refusingOrigin(),
      onEnd: (session) => ended.push(session),
    });
    worker.deliver(TASK);
    expect(await worker.exited).not.toBe(0);
    expect(ended).toHaveLength(1);
    expect(worker.turns).toEqual([]);
    expect(await worker.stderrAtExit()).toContain(
      `claims/register did not answer within ${registerRetryBudgetMs} ms`
    );
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip)(
  "a worker offers legion after Oh My Pi times out startup with the ready reply pending",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const readyAccepted = Promise.withResolvers<void>();
    const releaseReply = Promise.withResolvers<void>();
    const startupTimedOut = Promise.withResolvers<void>();
    const worker = await startWorker({
      boundMs: 120_000,
      firstRegistrationRefusedAt: refusingOrigin(),
      onFirstReady: () => {
        readyAccepted.resolve();
        return releaseReply.promise;
      },
      onStartupTimeout: startupTimedOut.resolve,
    });
    try {
      await settled("the daemon to accept ready", readyAccepted.promise);
      await settled("Oh My Pi to release the startup handler", startupTimedOut.promise);
      worker.deliver(TASK);
      const turn = await worker.nextTurn("the daemon's task after startup timed out");
      const tools = z.array(z.object({ name: z.string() })).parse(turn.request.body.tools);
      expect(tools.map((tool) => tool.name)).toContain("legion");
      turn.reply("The worker has Legion.");
    } finally {
      releaseReply.resolve();
    }
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip)(
  "the daemon's task is the session's first turn, and the message kept for its role arrives inside that turn",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const worker = await startWorker({ boundMs: 120_000 });
    worker.deliver(TASK);

    const task = await worker.nextTurn("the task's model request");
    expect(conversation(task.request)).toContain(TASK);
    expect(worker.refusal()).toBeUndefined();

    await worker.handedOver("the session to take the message kept for its role");
    task.replyBlocks([call("read", { path: "." })]);
    const read = await stepUntilRead(worker, worker.kept, 3);
    expect(worker.runsEnded()).toBe(0);
    expect(await worker.handOverOf(worker.kept)).toBe("run-active");
    expect(
      (await worker.claimSteps()).flatMap((step) => ("claimedBy" in step ? [step.claimedBy] : []))
    ).toEqual(["first-turn"]);
    expect(worker.armedBeforeReady()).toBe(false);
    read.reply("Read the task and the message.");
  },
  300_000
);

// If this test fails because it is brittle, delete it.
test.skipIf(skip)(
  "a role brought back with no task takes its name at the bound, and the message kept for it starts its turn",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const boundMs = 1_000;
    const worker = await startWorker({ boundMs });

    const woken = await worker.nextTurn("the turn the kept message started");
    expect(worker.bootOrder()).toEqual(["ready", "claim"]);
    expect(worker.armedBeforeReady()).toBe(false);
    const steps = await worker.claimSteps();
    const armed = steps.flatMap((step) => ("armed" in step ? [step] : []));
    expect(armed).toEqual([{ armed: expect.any(Number), boundMs }]);
    expect(steps.flatMap((step) => ("claimedBy" in step ? [step.claimedBy] : []))).toEqual([
      "bound",
    ]);
    expect((await worker.roleClaimedAt()) - (armed[0]?.armed ?? Number.NaN)).toBeGreaterThanOrEqual(
      boundMs
    );
    expect(conversation(woken.request)).toContain(worker.kept);
    expect(worker.turns).toHaveLength(1);
    woken.reply("Read the message.");
  },
  300_000
);

test.skipIf(skip)(
  "a worker whose role another session holds exits",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const worker = await startWorker({ boundMs: 0, heldBy: "ses_other" });
    expect(await worker.exited).toBe(1);
    expect(worker.claims).toHaveLength(1);
    expect(worker.turns).toEqual([]);
    expect(await worker.stderrAtExit()).toContain("ses_other");
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip)(
  "a worker's first hard claim takes the role from its predecessor",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const worker = await startWorker({ boundMs: 0, predecessor: "ses_predecessor" });
    await worker.roleClaimedAt();
    expect(worker.claims.map(({ ask }) => ask)).toEqual(["take"]);
    expect(worker.holder()).not.toBe("ses_predecessor");
    process.kill(worker.pid, 0);
  },
  300_000
);

test.skipIf(skip)(
  "a worker whose first claim Envoy leaves unanswered stays alive and claims again, and leaves the role with a session that took it meanwhile",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const [worker, contested] = await Promise.all([
      startWorker({ boundMs: 0, firstClaimUnanswered: {} }),
      startWorker({ boundMs: 0, firstClaimUnanswered: { takenBy: "ses_other" } }),
    ]);
    await worker.roleClaimedAt();
    expect(worker.claims.map(({ ask }) => ask)).toEqual(["take", "want"]);
    expect(worker.holder()).not.toBe("");
    process.kill(worker.pid, 0);

    expect(await contested.exited).toBe(1);
    expect(contested.claims.map(({ ask }) => ask)).toEqual(["take", "want"]);
    expect(contested.holder()).toBe("ses_other");
    for (const each of [worker, contested]) {
      expect(await each.stderrAtExit()).toContain(
        `claim of Envoy role ${CLAIM_TOKEN} did not land at attempt 1; claiming it again in 50 ms`
      );
    }
  },
  COLD_PANE_GUARD_MS
);
