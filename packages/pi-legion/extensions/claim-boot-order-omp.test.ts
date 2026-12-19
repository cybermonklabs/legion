import { afterEach, expect, test } from "bun:test";
import { createHash, randomUUID } from "node:crypto";
import { mkdir, readdir, readFile } from "node:fs/promises";
import * as path from "node:path";
import { ROLE_TOPIC_PREFIX } from "@legion/contracts";
import { hasErrnoCode } from "@legion/envoy-client/errors";
import {
  type Block,
  type Cleanup,
  call,
  deleteRelayCapturingStreams,
  deliveryFor,
  messageStream,
  type OmpNatsRun,
  ompRoot,
  type Request,
  sendRelayFrame,
  serveStandin,
  spawnRpc,
  writeStandinProfile,
} from "@legion/pi-shared/test/omp-harness";
import { observeAction } from "@legion/test-fixtures/action-observation";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { completeLines } from "@legion/test-fixtures/transcript-lines";
import { until } from "@legion/test-fixtures/wait";
import { connect, headers, StringCodec } from "nats";
import { z } from "zod";

// INFRA-1573 on the real binary: a phase worker takes its Envoy name once its first turn has
// started, so a message the listener kept for a role no session held is handed over inside a turn
// that is already running rather than ahead of the daemon's task.
//
// The worker is the pinned Oh My Pi in RPC mode, as the daemon launches a phase worker, with both
// plugin entries from this checkout. One stand-in is the model gateway — each Messages request
// held until the case answers it — the daemon's claim routes and the Envoy listener; the Envoy
// role claim and the delivery that follows it run over the real NATS server. The stand-in
// listener does what the real one does with a message published to a role no session holds: it
// keeps it, records the session that takes the role, and hands the kept message over the moment
// the claim is granted, as a card forwarded on the role's lane to the session's agent subject.
// LEGION_TEST_OMP names the binary and LEGION_TEST_NATS_URL the NATS server, as in this package's
// other real-binary tests. A run without both skips, except on GitHub Actions, where ci.yaml's
// test-x86_64 leg supplies both (GITHUB_ACTIONS, not CI: agent harnesses on the devbox export
// CI=true).
const omp = process.env.LEGION_TEST_OMP;
const natsUrl = process.env.LEGION_TEST_NATS_URL;
const onActions = process.env.GITHUB_ACTIONS === "true";
const skip = (omp === undefined || natsUrl === undefined) && !onActions;

/** The binary and NATS server a case runs against; throws on GitHub Actions without them. */
function setup(): { readonly binary: string; readonly nats: string } {
  if (omp === undefined) throw new Error("LEGION_TEST_OMP is unset on GitHub Actions");
  if (natsUrl === undefined) throw new Error("LEGION_TEST_NATS_URL is unset on GitHub Actions");
  return { binary: omp, nats: natsUrl };
}

/**
 * The extensions every Legion pane loads. The Envoy entry is the sibling plugin's: a pane loads
 * both, and the Legion entry refuses to run without it.
 */
const WORKER_EXTENSIONS = [
  path.resolve(import.meta.dir, "../../pi-envoy/extensions/envoy.ts"),
  path.resolve(import.meta.dir, "legion.ts"),
];

/** The claim the stand-in daemon registers: a phase worker of one issue, whose Envoy role is its
 * claim token. */
const ROLE = "implementer";
const TREE = "INFRA-1573";
const ISSUE = "INFRA-1573";
const CLAIM_TOKEN = "legion-claim-boot-order-infra-1573-implementer";

/** The registration secret the stand-in daemon answers, and the boot token the worker starts with. */
const REGISTRATION_SECRET = fixtureSecret("reg");
const BOOT_TOKEN = fixtureSecret("boot");

/** The daemon's assignment, written to the worker as one RPC `prompt`, as the shim writes it
 * (packages/daemon/internal/shimwire `Prompt`). */
const TASK = "Legion task: implement INFRA-1573 and report.";

// Each case starts a cold Oh My Pi worker (its startup, which loads both extensions before it reads
// any RPC command, took about 27 s of wall time in a slow but normal pod) and then waits on it, so
// it needs more than Bun's 5000 ms default in every mode: `bun run test`'s workers declare 300000 ms
// (`test-timeout-preload.ts`), but a run of this file alone takes no worker and keeps 5000 ms. Each
// case therefore takes a guard of its own, as the cases of `legion-stall-watchdog-omp.test.ts` do:
// the case calls `useRowGuard` for the shared wait's deadline and passes the same value as
// `test`'s third argument for Bun's row kill, and the afterEach, whose cleanup kills a real Oh My
// Pi, passes it as its own hook timeout.
const COLD_PANE_GUARD_MS = 300_000;

const cleanup: Cleanup = [];
afterEach(async () => {
  for (const step of cleanup.splice(0).reverse()) await step();
}, COLD_PANE_GUARD_MS);

/** One Messages request the stand-in holds until the case answers it. */
interface Turn {
  readonly request: Request;
  /** Answers it with one text block. */
  reply(text: string): void;
  /** Answers it with `blocks` (a tool call among them), so the run takes another step. */
  replyBlocks(blocks: readonly Block[]): void;
}

/** The fields of a transcript card entry the cases read; the rest is passed through. */
const CardEntrySchema = z.object({
  type: z.literal("custom_message"),
  customType: z.literal("envoy-message"),
  details: z.object({ handOver: z.string() }),
});

/** The role claim's transcript entry, which pi-envoy writes once the listener granted the name
 *  (`ROLE_CLAIM_ENTRY`), with the timestamp the host stamped it with. */
const RoleClaimEntrySchema = z.object({
  customType: z.literal("envoy-role-claim"),
  timestamp: z.string(),
});

/** The claim boot's own record of its deferred step (`ClaimStep`, written to
 *  LEGION_CLAIM_RECORD_FILE): the bound armed, and the path that took the name. */
const ClaimStepSchema = z.union([
  z.object({ armed: z.number(), boundMs: z.number() }),
  z.object({ claimedBy: z.enum(["bound", "first-turn"]), at: z.number() }),
]);

/** A running worker session, the stand-in it runs against, and the message kept for its role. */
interface Worker {
  /** Every Messages request so far, in arrival order. */
  readonly turns: readonly Turn[];
  /** The next Messages request after the ones already taken, once it arrives. */
  nextTurn(what: string): Promise<Turn>;
  /**
   * Writes the daemon's delivery of `message` as the shim writes it to Oh My Pi's stdin: one RPC
   * `prompt`. Its response is not awaited here, as the daemon's delivery reads only the turn it
   * starts.
   */
  deliver(message: string): void;
  /**
   * Oh My Pi's own refusal of that prompt, once it has answered with one, else undefined: a
   * prompt the host takes is answered only when its turn ends, a prompt it refuses at once.
   */
  refusal(): string | undefined;
  /** The summary of the message the stand-in listener kept for this worker's role. */
  readonly kept: string;
  /** Resolves once the session has taken that message: the word it answers the relay frame with
   * (`sendRelayFrame`, which refuses a `nak` by name, so this resolves on a take alone). */
  handedOver(what: string): Promise<void>;
  /** The boot's two daemon-facing events in the order the stand-in took them: the boot's own
   * `claims/ready` ("ready") and the role claim reaching the listener ("claim"). */
  bootOrder(): readonly string[];
  /** Whether the claim boot's record already held the bound's arming when the stand-in took the
   * boot's own `claims/ready`, read before it answered; undefined before that ready came. */
  armedBeforeReady(): boolean | undefined;
  /** How many runs of this session have ended: a message read inside a turn that is already
   * running arrives with none of them over. */
  runsEnded(): number;
  /**
   * How the session's own host handed the card carrying `summary` over, read off the transcript
   * Oh My Pi wrote rather than any record of the extension's: `run-active` is a card the session
   * took while a run of its own was running, `startup` one it took while it was idle and still
   * starting (`CardHandOver`, packages/pi-envoy/src/card-wake.ts).
   */
  handOverOf(summary: string): Promise<string>;
  /** The claim boot's own record of its deferred step, in the order it wrote it. */
  claimSteps(): Promise<z.infer<typeof ClaimStepSchema>[]>;
  /** When the host stamped the role claim's transcript entry, in `Date.now()` time. */
  roleClaimedAt(): Promise<number>;
  readonly exited: Promise<number>;
  readonly pid: number;
  holder(): string;
  claimCount(): number;
  claimPaths(): readonly string[];
  /** Ends the worker, its stdin closed as `runLegionPane` ends a pane, and answers what it wrote
   *  to stderr once it exited, the claim boot's own `[legion]` log lines among them: omp closes
   *  its RPC stream as it exits, and the stream's close names its whole stderr (`spawnRpc`). */
  stderrAtExit(): Promise<string>;
}

/**
 * Starts one phase worker against its stand-in: the daemon's claim routes, the Envoy listener
 * that keeps one message for the worker's role, and the model gateway, with `boundMs` as the
 * claim boot's first-turn bound (LEGION_CLAIM_FIRST_TURN_BOUND_MS), so a case drives that bound
 * rather than waiting out the 30 seconds a deployment runs on. `retryFirstDelayMs`, where a case
 * names one, is the first wait before a role claim the listener answered 503 is made again
 * (LEGION_ROLE_CLAIM_RETRY_FIRST_DELAY_MS), so a case that meets a 503 waits less than the 1 s a
 * deployment runs on.
 */
async function startWorker(
  run: OmpNatsRun,
  options: {
    readonly boundMs: number;
    readonly retryFirstDelayMs?: number;
    readonly resetFirst?: boolean;
    readonly takeover?: boolean;
    readonly predecessor?: string;
    readonly resetBeforeWrite?: boolean;
    readonly conditional503?: boolean;
  }
): Promise<Worker> {
  const { binary, nats } = run;
  const { root, home, workspace, sessions } = await ompRoot(
    binary,
    "claim-boot-order-omp-",
    cleanup
  );
  const state = path.join(root, "state");
  await mkdir(state, { recursive: true, mode: 0o700 });
  const claimRecord = path.join(state, "claim-record.jsonl");
  // The daemon's golden registration answer (packages/daemon/internal/api), so a field the daemon
  // adds to it reaches this stand-in's `claims/register` too.
  const registered: Record<string, unknown> = JSON.parse(
    await readFile(
      path.resolve(import.meta.dir, "../../contracts/fixtures/daemon-api/register.json"),
      "utf8"
    )
  );

  // The message the listener kept while no session held the role, and the connection it is handed
  // over on. A session takes its messages from its own consumer alone (dispatch://INFRA-771), so
  // the hand-over is a relay frame of that consumer on the session's deliver subject, as the
  // listener's relay sends it; the session answers the frame, which is the receipt a case waits
  // for.
  const kept = `KEPT-${randomUUID().slice(0, 8)}`;
  const connection = await connect({ servers: nats });
  cleanup.push(() => connection.close());
  // No stream another suite left on this server may answer the frames
  // (`deleteRelayCapturingStreams`).
  await deleteRelayCapturingStreams(connection);
  const codec = StringCodec();
  let receipt: Promise<unknown> | undefined;
  let relayedSeq = 0;
  const handOver = (sid: string): void => {
    const key = `kept-${randomUUID()}`;
    const minted = createHash("sha256").update(key).digest("hex").slice(0, 32);
    relayedSeq += 1;
    receipt = sendRelayFrame({
      connection,
      newHeaders: headers,
      sessionID: sid,
      subject: `notifications.agent.${sid}`,
      seq: relayedSeq,
      payload: codec.encode(
        JSON.stringify({
          event_id: `evt-${key}`,
          source: "envoy",
          source_event_id: `source-${key}`,
          topic: `${ROLE_TOPIC_PREFIX}${CLAIM_TOKEN}`,
          dedupe_key: `envoy.role.forward.publish.${minted}`,
          issued_at: Date.now(),
          payload_summary: kept,
          trace_id: `trace-${key}`,
        })
      ),
      stopped: closed,
    });
    // A case that never waits for the receipt (the hand-over is the proposition, not the ack)
    // leaves no rejection unhandled.
    receipt.catch(() => undefined);
  };

  const turns: Turn[] = [];
  const bootOrder: string[] = [];
  let armedBeforeReady: boolean | undefined;
  /** The claim boot's own record of its deferred step as it stands: only its finished lines, since
   * the pane may still be writing it, and none while the boot has written none. */
  const readClaimSteps = async (): Promise<z.infer<typeof ClaimStepSchema>[]> => {
    const text = await readFile(claimRecord, "utf8").catch((error: unknown) => {
      if (hasErrnoCode(error, "ENOENT")) return "";
      throw error;
    });
    return completeLines(text).map((line) => ClaimStepSchema.parse(JSON.parse(line)));
  };
  let roleHolder = options.predecessor ?? "";
  let grants = 0;
  let claimCount = 0;
  const claimPaths: string[] = [];
  const { base } = serveStandin(cleanup, async (url, body) => {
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
      // The boot's own, which the deferred claim's bound is armed after; a capability report
      // later in the session's life is a ready of its own and moves nothing. The boot awaits this
      // answer before it arms the bound, so the record holds no arming yet, by no clock.
      if (!bootOrder.includes("ready")) {
        bootOrder.push("ready");
        armedBeforeReady = (await readClaimSteps()).some((step) => "armed" in step);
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
    // An unavailable Dispatch arms no run-end self-check, so every Messages request is a turn.
    if (url.pathname.startsWith("/api/")) return new Response("unavailable", { status: 503 });
    // The Envoy listener, which serves `/v1/` and nothing else: the role claim records its
    // holder and hands the kept message over, the role read names the holder, and registration
    // and any other `/v1/` read answer with an interest. A path outside it is a route this
    // stand-in does not serve, and it is refused.
    if (!url.pathname.startsWith("/v1/")) {
      return Response.json({ error: `no stand-in route ${url.pathname}` }, { status: 404 });
    }
    const sid = typeof body.session_id === "string" ? body.session_id : "";
    if (url.pathname === "/v1/roles/set" || url.pathname === "/v1/roles/set-if-holder") {
      claimCount++;
      claimPaths.push(url.pathname);
      if (
        url.pathname === "/v1/roles/set-if-holder" &&
        roleHolder !== "" &&
        roleHolder !== sid &&
        roleHolder !== body.previous_session_id
      ) {
        return Response.json(
          { error: "role held", role: CLAIM_TOKEN, holder: roleHolder },
          { status: 409 }
        );
      }
      if (options.conditional503 && claimCount === 2) {
        return Response.json({ error: "service starting" }, { status: 503 });
      }
      if (
        (options.resetFirst && claimCount <= 2) ||
        (options.resetBeforeWrite && claimCount === 1)
      ) {
        if (!options.resetBeforeWrite) {
          roleHolder = options.takeover && claimCount === 1 ? "ses_other" : sid;
        } else if (options.takeover) {
          roleHolder = "ses_other";
        }
        return new Response(
          new ReadableStream({
            start(controller) {
              controller.error(new Error("connection reset"));
            },
          })
        );
      }
      if (body.role === CLAIM_TOKEN && roleHolder === "") {
        bootOrder.push("claim");
        // The next turn of the stand-in's event loop, so the grant goes out before the lane it
        // hands over, as the listener grants a claim and then forwards what it kept.
        setImmediate(() => handOver(sid));
      }
      roleHolder = sid;
    }
    if (url.pathname === `/v1/roles/${CLAIM_TOKEN}`) {
      return Response.json({ role: CLAIM_TOKEN, holder: roleHolder, last_seen: 1 });
    }
    // Every registration asks for a consumer and is refused without one in the client
    // (`parseSubscribeAnswer`), which would leave this session deaf and end its claim boot
    // (dispatch://INFRA-771), so the stand-in answers the consumer the client asked for.
    return Response.json({
      session_id: sid === "" ? roleHolder : sid,
      machine_id: "claim-boot-order-machine",
      dir: workspace,
      topics: [],
      ...deliveryFor(url.pathname, body, roleHolder),
    });
  });
  // A request still held at the end is answered, so the server stops at once.
  cleanup.push(async () => {
    for (const turn of turns) turn.reply("Case over.");
  });
  await writeStandinProfile(home, base);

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
        LEGION_DAEMON_URL: base,
        LEGION_ROLE: ROLE,
        LEGION_TREE: TREE,
        LEGION_ISSUE: ISSUE,
        LEGION_GENERATION: "1",
        LEGION_BOOT_TOKEN: BOOT_TOKEN,
        LEGION_STATE_DIR: state,
        LEGION_WORKSPACE: workspace,
        LEGION_CLAIM_FIRST_TURN_BOUND_MS: String(options.boundMs),
        ...(options.retryFirstDelayMs === undefined
          ? {}
          : { LEGION_ROLE_CLAIM_RETRY_FIRST_DELAY_MS: String(options.retryFirstDelayMs) }),
        LEGION_CLAIM_RECORD_FILE: claimRecord,
        ENVOY_URL: base,
        ENVOY_NATS_URL: nats,
      },
      onFrame: (frame) => {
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

  /** Waits through the shared wait until `probe` answers, and fails at once with the error the RPC
   * stream closed on. What the cases wait on — a request reaching the stand-in, a frame omp
   * prints — has no event of its own to await. */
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
    turns,
    exited: rpc.exited,
    pid: rpc.pid,
    holder: () => roleHolder,
    claimCount: () => claimCount,
    claimPaths: () => claimPaths,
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
      // pi-envoy writes the entry once the listener granted the claim, which can follow the
      // relay frame the listener hands over then. The pane is still writing its transcript, so
      // only its finished lines are read (`completeLines`).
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

/** A Messages request's conversation, as one string to find texts in. */
function conversation(request: Request): string {
  return JSON.stringify(request.body.messages ?? null);
}

/**
 * The request of the running turn that carries `text`, the run kept going meanwhile: each
 * request before it is answered with a tool call the host runs to its end, so a message the
 * session took while a request was in flight reaches the model at one of the steps that follow.
 * An aside the host never put into this run reaches none of them, and the search ends with the
 * sentence that says so, which the case fails on where it reads the turn.
 */
async function stepUntilRead(
  worker: Worker,
  text: string,
  steps: number
): Promise<Turn | { readonly missed: string }> {
  for (let step = 0; step < steps; step += 1) {
    const turn = await worker.nextTurn(`the run's model request carrying ${text}`);
    if (conversation(turn.request).includes(text)) return turn;
    turn.replyBlocks([call("read", { path: "." })]);
  }
  return { missed: `${text} reached no model request within ${steps} steps of the task's run` };
}

/** This file as a timing driver names its rows, from the repository's root. Each case hands
 * `observeAction` its own title, the full name the driver selects it by, and asserts on what the
 * action returned once the action's time is recorded. */
const THIS_FILE = "packages/pi-legion/extensions/claim-boot-order-omp.test.ts";

/** What the first case's worker showed, each part read where the case reads it: what the case
 * asserts on, and all it asserts on. */
interface TaskTurn {
  /** The session's first model request. */
  readonly task: Request;
  /** Oh My Pi's own refusal of the daemon's prompt, as it stood once that request had come. */
  readonly refusal: string | undefined;
  /** Undefined once a model request of the task's run carried the kept message; otherwise the
   * sentence that says none within the search's steps did (`stepUntilRead`). */
  readonly missed: string | undefined;
  /** How many runs of the session had ended once the search ended. */
  readonly runsEnded: number;
  /** How the host handed the kept card over (`handOverOf`), or the error that read threw. */
  readonly handOver: { readonly value: string } | { readonly error: unknown };
  /** The claim boot's own record of its deferred step, read after the hand-over. */
  readonly claimSteps: readonly z.infer<typeof ClaimStepSchema>[];
  /** Whether the record held the bound's arming when the boot's own ready came, read last. */
  readonly armedBeforeReady: boolean | undefined;
}

/**
 * The whole action of the first case: starts the worker with a bound past every wait of the case,
 * delivers the daemon's task, takes the task's model request, waits for the session to take the
 * kept message, steps the run until a request carries it, and reads the runs ended, the host's
 * hand-over of the card, the boot's record and its arming before ready. It asserts nothing.
 */
async function observeTaskTurn(run: OmpNatsRun): Promise<TaskTurn> {
  // Past every wait of this case, so only the first turn can take the name.
  const worker = await startWorker(run, { boundMs: 120_000 });
  worker.deliver(TASK);

  const task = await worker.nextTurn("the task's model request");
  const refusal = worker.refusal();

  await worker.handedOver("the session to take the message kept for its role");
  task.replyBlocks([call("read", { path: "." })]);
  const read = await stepUntilRead(worker, worker.kept, 3);
  const runsEnded = worker.runsEnded();
  const handOver = await worker.handOverOf(worker.kept).then(
    (value) => ({ value }),
    (error: unknown) => ({ error })
  );
  const claimSteps = await worker.claimSteps();
  const armedBeforeReady = worker.armedBeforeReady();
  if (!("missed" in read)) read.reply("Read the task and the message.");
  return {
    task: task.request,
    refusal,
    missed: "missed" in read ? read.missed : undefined,
    runsEnded,
    handOver,
    claimSteps,
    armedBeforeReady,
  };
}

/** What the second case's worker showed, each part read where the case reads it: what the case
 * asserts on, and all it asserts on. */
interface BoundClaim {
  /** The summary of the message the stand-in listener kept for the worker's role. */
  readonly kept: string;
  /** The model request of the turn the kept message started. */
  readonly woken: Request;
  /** The boot's two daemon-facing events in the order the stand-in took them, once that turn
   * came. */
  readonly bootOrder: readonly string[];
  /** Whether the record held the bound's arming when the boot's own ready came. */
  readonly armedBeforeReady: boolean | undefined;
  /** The claim boot's own record of its deferred step. */
  readonly claimSteps: readonly z.infer<typeof ClaimStepSchema>[];
  /** When the host stamped the role claim's transcript entry, in `Date.now()` time. */
  readonly roleClaimedAt: number;
  /** The model request of every turn the stand-in took, once all of the above was read. */
  readonly turns: readonly Request[];
}

/**
 * The whole action of the second case: starts the worker with `boundMs` as its first-turn bound
 * and sends it no task, takes the turn the kept message starts, and reads the boot's order, its
 * arming before ready, its record, the moment the host stamped the role claim and every turn so
 * far. It asserts nothing.
 */
async function observeBoundClaim(run: OmpNatsRun, boundMs: number): Promise<BoundClaim> {
  const worker = await startWorker(run, { boundMs });

  const woken = await worker.nextTurn("the turn the kept message started");
  const bootOrder = [...worker.bootOrder()];
  const armedBeforeReady = worker.armedBeforeReady();
  const claimSteps = await worker.claimSteps();
  const roleClaimedAt = await worker.roleClaimedAt();
  const turns = worker.turns.map((turn) => turn.request);
  woken.reply("Read the message.");
  return {
    kept: worker.kept,
    woken: woken.request,
    bootOrder,
    armedBeforeReady,
    claimSteps,
    roleClaimedAt,
    turns,
  };
}

// The first state the issue's third check names: the stand-in daemon answers `claims/ready` and
// then sends the task, as the daemon does. The session's first turn is the task's, the task is
// not refused, and the message kept for the role reaches the session inside that turn, because
// the name is taken as that turn starts and the lane is handed over then. The case holds the
// task's model request until the session has acknowledged the kept message, then keeps the run
// going with tool calls: the aside the host took reaches the model at one of the run's next
// steps, with no run of this session ended, and the host's own record of the hand-over says the
// session took it with a run of its own active.
//
// At the commit before this change the boot claims the role before it calls ready, so the
// stand-in listener hands the kept message over inside Oh My Pi's startup, where it is a startup
// card whose wake starts the session's first turn. **The first assertion, that the session's
// first model request carries the daemon's task, is the one that fails there**: that request is
// the wake's, "1 Envoy message above arrived with no turn to read it". The daemon's prompt,
// written once ready answered and read only when the startup drain is over, is refused with Oh
// My Pi's own words — "Agent is already processing. Use steer() or followUp() to queue messages,
// or wait for completion." — which the second assertion would name had the first one held (both
// measured at 0c803aaa9 on 2026-11-09).
test.skipIf(skip)(
  "the daemon's task is the session's first turn, and the message kept for its role arrives inside that turn",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = setup();
    const { task, refusal, missed, runsEnded, handOver, claimSteps, armedBeforeReady } =
      await observeAction(
        {
          file: THIS_FILE,
          name: "the daemon's task is the session's first turn, and the message kept for its role arrives inside that turn",
        },
        () => observeTaskTurn(run)
      );

    expect(conversation(task)).toContain(TASK);
    expect(refusal).toBeUndefined();

    // The run's requests after the task's: one of them carried the kept message.
    if (missed !== undefined) throw new Error(missed);
    // Inside the task's own turn: no run of this session has ended since it started, and the
    // host wrote the card as one taken while a run was active.
    expect(runsEnded).toBe(0);
    if ("error" in handOver) throw handOver.error;
    expect(handOver.value).toBe("run-active");
    // The boot's own record: the first turn took the name, not the bound, and the bound was not
    // armed before the boot's own `claims/ready` reached the stand-in.
    expect(claimSteps.flatMap((step) => ("claimedBy" in step ? [step.claimedBy] : []))).toEqual([
      "first-turn",
    ]);
    expect(armedBeforeReady).toBe(false);
  },
  COLD_PANE_GUARD_MS
);

// The second state: the stand-in daemon sends no task at all, which is a role brought back with
// none. No turn starts of its own accord, so the claim boot takes the name at its bound, the
// stand-in listener hands the kept message over then, and that message starts the session's turn
// — a worker that is only brought back still hears what waited for it.
//
// At the commit before this change the name is taken during the boot, before `claims/ready`, so
// the first assertion — the claim reached the listener after the ready, in the order the
// stand-in took the two — fails there (the claim came 4 ms before the ready at 0c803aaa9 on
// 2026-11-09).
test.skipIf(skip)(
  "a role brought back with no task takes its name at the bound, and the message kept for it starts its turn",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const boundMs = 5_000;
    const run = setup();
    const {
      kept,
      woken,
      bootOrder,
      armedBeforeReady,
      claimSteps: steps,
      roleClaimedAt,
      turns,
    } = await observeAction(
      {
        file: THIS_FILE,
        name: "a role brought back with no task takes its name at the bound, and the message kept for it starts its turn",
      },
      () => observeBoundClaim(run, boundMs)
    );

    expect(bootOrder).toEqual(["ready", "claim"]);
    // The bound counts from the boot's own `claims/ready`: when the stand-in took it, the boot's
    // record held no arming of the bound yet, so it was armed after that ready, by no clock.
    expect(armedBeforeReady).toBe(false);
    // At the bound, by the program's own records of when it acted, never the test's clock: the
    // boot recorded the moment it armed the bound and that the bound's timer took the name, and
    // the host stamped the role claim's transcript entry once the listener granted it. A timer
    // fires no sooner than its delay, and both moments are the pane's own clock, so no load can
    // bring the two closer than `boundMs`; load only pushes the claim later.
    const armed = steps.flatMap((step) => ("armed" in step ? [step] : []));
    expect(armed).toEqual([{ armed: expect.any(Number), boundMs }]);
    expect(steps.flatMap((step) => ("claimedBy" in step ? [step.claimedBy] : []))).toEqual([
      "bound",
    ]);
    expect(roleClaimedAt - (armed[0]?.armed ?? Number.NaN)).toBeGreaterThanOrEqual(boundMs);
    expect(conversation(woken)).toContain(kept);
    // This session was sent nothing, so the turn it ran is the kept message's own.
    expect(turns).toHaveLength(1);
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip)(
  "a worker survives a lost role answer, but exits if another session takes the role",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    // The two workers share nothing — each has its own stand-in, scratch root and session — so
    // they start together, and each one's checks read only its own.
    const run = setup();
    const [recovered, contested] = await Promise.all([
      startWorker(run, { boundMs: 0, resetFirst: true }),
      startWorker(run, { boundMs: 0, resetFirst: true, takeover: true }),
    ]);
    await recovered.roleClaimedAt();
    expect(recovered.claimCount()).toBe(3);
    expect(recovered.holder()).not.toBe("");
    process.kill(recovered.pid, 0);

    expect(await contested.exited).toBe(1);
    expect(contested.claimCount()).toBe(2);
    expect(contested.holder()).toBe("ses_other");
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip)(
  "a worker's first hard claim takes the role from its predecessor",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const worker = await startWorker(setup(), { boundMs: 0, predecessor: "ses_predecessor" });
    await worker.roleClaimedAt();
    expect(worker.claimCount()).toBe(1);
    expect(worker.holder()).not.toBe("ses_predecessor");
    process.kill(worker.pid, 0);
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip)(
  "a lost first claim retries while its predecessor still holds the role",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    // The two workers share nothing — each has its own stand-in, scratch root and session — so
    // they start together, and each one's checks read only its own.
    const run = setup();
    const [worker, contested] = await Promise.all([
      startWorker(run, {
        boundMs: 0,
        predecessor: "ses_predecessor",
        resetBeforeWrite: true,
      }),
      startWorker(run, {
        boundMs: 0,
        predecessor: "ses_predecessor",
        resetBeforeWrite: true,
        takeover: true,
      }),
    ]);
    await worker.roleClaimedAt();
    expect(worker.claimPaths()).toEqual(["/v1/roles/set", "/v1/roles/set-if-holder"]);
    expect(worker.holder()).not.toBe("");
    expect(worker.holder()).not.toBe("ses_predecessor");
    process.kill(worker.pid, 0);

    expect(await contested.exited).toBe(1);
    expect(contested.claimPaths()).toEqual(["/v1/roles/set", "/v1/roles/set-if-holder"]);
    expect(contested.holder()).toBe("ses_other");
  },
  COLD_PANE_GUARD_MS
);

/** The first wait before the claim the listener answered 503 is made again, in the case below:
 *  short, so the case does not wait out the 1 s a deployment runs on. */
const RETRY_FIRST_DELAY_MS = 50;

// The listener's 503 to the conditional claim reaches the claim boot's outer retry
// (`claimRoleAgainOnBusy`), which makes the claim again after its first wait, read from the pane's
// environment (LEGION_ROLE_CLAIM_RETRY_FIRST_DELAY_MS). The boot's own log line of that wait names
// the wait it took, so the case reads that the pane took the wait it was given.
test.skipIf(skip)(
  "a worker keeps its conditional claim when a 503 reaches the outer retry",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const worker = await startWorker(setup(), {
      boundMs: 0,
      retryFirstDelayMs: RETRY_FIRST_DELAY_MS,
      resetFirst: true,
      conditional503: true,
    });
    await worker.roleClaimedAt();
    expect(worker.claimCount()).toBe(3);
    expect(worker.claimPaths()).toEqual([
      "/v1/roles/set",
      "/v1/roles/set-if-holder",
      "/v1/roles/set-if-holder",
    ]);
    expect(worker.holder()).not.toBe("");
    process.kill(worker.pid, 0);
    expect(await worker.stderrAtExit()).toContain(
      `claim of Envoy role ${CLAIM_TOKEN} was answered 503 at attempt 1; claiming it again in ${RETRY_FIRST_DELAY_MS} ms`
    );
  },
  COLD_PANE_GUARD_MS
);
