import { afterEach, expect, test } from "bun:test";
import { createHash, randomUUID } from "node:crypto";
import { mkdir, readdir, readFile, writeFile } from "node:fs/promises";
import * as path from "node:path";
import { ROLE_TOPIC_PREFIX } from "@legion/contracts";
import {
  bunOptionsPath,
  type Cleanup,
  deleteRelayCapturingStreams,
  deliveryFor,
  messageStream,
  ompRoot,
  type Request,
  sendRelayFrame,
  serveStandin,
  spawnRpc,
  writeStandinProfile,
} from "@legion/pi-shared/test/omp-harness";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { refusingOrigin } from "@legion/test-fixtures/refused-port";
import { completeLines } from "@legion/test-fixtures/transcript-lines";
import { settled, until } from "@legion/test-fixtures/wait";
import { connect, headers, StringCodec } from "nats";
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

const WORKER_EXTENSIONS = [
  path.resolve(import.meta.dir, "../../pi-envoy/extensions/envoy.ts"),
  path.resolve(import.meta.dir, "legion.ts"),
];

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
}

interface Worker {
  readonly turns: readonly Turn[];
  firstModelRequest(what?: string): Promise<Turn>;
  deliver(message: string): void;
  firstRunEnded(): Promise<void>;
  readonly kept: string;
  handedOver(what: string): Promise<void>;
  bootOrder(): readonly string[];
  roleClaimed(): Promise<void>;
  readonly initialRegistrationError?: () => Promise<string>;
  readonly exited: Promise<number>;
  readonly pid: number;
  holder(): string;
  claimCount(): number;
  claimPaths(): readonly string[];
  stderrAtExit(): Promise<string>;
}

async function startWorker(options: {
  readonly retryFirstDelayMs?: number;
  readonly registerRetryBudgetMs?: number;
  readonly resetFirst?: boolean;
  readonly takeover?: boolean;
  readonly predecessor?: string;
  readonly resetBeforeWrite?: boolean;
  readonly conditional503?: boolean;
  readonly firstRegistrationRefusedAt?: string;
  readonly daemonURL?: string;
  readonly onDeregister?: (session: string) => void;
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
  const registered: Record<string, unknown> = JSON.parse(
    await readFile(
      path.resolve(import.meta.dir, "../../contracts/fixtures/daemon-api/register.json"),
      "utf8"
    )
  );

  const kept = `KEPT-${randomUUID().slice(0, 8)}`;
  const connection = await connect({ servers: nats });
  cleanup.push(() => connection.close());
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
    receipt.catch(() => undefined);
  };

  const turns: Turn[] = [];
  const bootOrder: string[] = [];
  let roleHolder = options.predecessor ?? "";
  let grants = 0;
  let claimCount = 0;
  const claimPaths: string[] = [];
  const answer = async (url: URL, body: Record<string, unknown>, request: globalThis.Request) => {
    if (url.pathname === "/anthropic/v1/messages") {
      const index = turns.length;
      if (index === 0) bootOrder.push("turn");
      const answer = Promise.withResolvers<string>();
      turns.push({
        request: { path: url.pathname, body },
        reply: (text) => answer.resolve(messageStream([{ type: "text", text }], `msg_${index}`)),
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
    if (request.method === "DELETE" && url.pathname.startsWith("/v1/sessions/")) {
      options.onDeregister?.(url.pathname.slice("/v1/sessions/".length));
      return new Response(null, { status: 204 });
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
        setImmediate(() => handOver(sid));
      }
      roleHolder = sid;
    }
    if (url.pathname === `/v1/roles/${CLAIM_TOKEN}`) {
      return Response.json({ role: CLAIM_TOKEN, holder: roleHolder, last_seen: 1 });
    }
    return Response.json({
      session_id: sid === "" ? roleHolder : sid,
      machine_id: "claim-boot-order-machine",
      dir: workspace,
      topics: [],
      ...deliveryFor(url.pathname, body, roleHolder),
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

  const closed: { error?: unknown } = {};
  let runEnded = false;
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
        ...(options.retryFirstDelayMs === undefined
          ? {}
          : { LEGION_ROLE_CLAIM_RETRY_FIRST_DELAY_MS: String(options.retryFirstDelayMs) }),
        ...(options.registerRetryBudgetMs === undefined
          ? {}
          : { LEGION_REGISTER_RETRY_BUDGET_MS: String(options.registerRetryBudgetMs) }),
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
        if ("type" in frame && frame.type === "agent_end") runEnded = true;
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

  return {
    ...(preload === undefined
      ? {}
      : { initialRegistrationError: () => readFile(refusalFile, "utf8") }),
    turns,
    exited: rpc.exited,
    pid: rpc.pid,
    holder: () => roleHolder,
    claimCount: () => claimCount,
    claimPaths: () => claimPaths,
    firstModelRequest: (what = "the first model request") => waitFor(what, () => turns[0]),
    deliver(message) {
      rpc.send({ type: "prompt", id: randomUUID(), message });
    },
    async firstRunEnded() {
      await waitFor("the first run to end", () => (runEnded ? true : undefined));
    },
    kept,
    async handedOver(what) {
      const sent = await waitFor(what, () => receipt);
      await sent;
    },
    bootOrder: () => bootOrder,
    async roleClaimed() {
      await waitFor("the role claim's transcript entry", async () => {
        const files = (await readdir(sessions, { recursive: true })).filter((file) =>
          file.endsWith(".jsonl")
        );
        if (files.length !== 1) return undefined;
        return completeLines(await readFile(path.join(sessions, files[0] ?? ""), "utf8")).find(
          (line) => line.includes('"envoy-role-claim"')
        );
      });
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

test.skipIf(skip)(
  "a worker starting during a daemon restart offers legion on its first turn",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const worker = await startWorker({
      firstRegistrationRefusedAt: refusingOrigin(),
    });
    worker.deliver(TASK);
    const turn = await worker.firstModelRequest(
      "the worker's first model request after a refused connection"
    );
    const tools = z.array(z.object({ name: z.string() })).parse(turn.request.body.tools);
    expect(tools.map((tool) => tool.name)).toContain("legion");
    expect(await worker.initialRegistrationError?.()).toBe("ECONNREFUSED");
    turn.reply("The worker has Legion.");
  },
  300_000
);

test.skipIf(skip)(
  "a worker exits without a turn and deregisters when the daemon stays unreachable",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const deregistered: string[] = [];
    const registerRetryBudgetMs = 2_000;
    const worker = await startWorker({
      registerRetryBudgetMs,
      daemonURL: refusingOrigin(),
      onDeregister: (session) => deregistered.push(session),
    });
    worker.deliver(TASK);
    expect(await worker.exited).not.toBe(0);
    expect(deregistered).toHaveLength(1);
    expect(worker.turns).toEqual([]);
    expect(await worker.stderrAtExit()).toContain(
      `claims/register did not answer within ${registerRetryBudgetMs} ms`
    );
  },
  300_000
);

test.skipIf(skip)(
  "a worker offers legion after Oh My Pi times out startup with the ready reply pending",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const readyAccepted = Promise.withResolvers<void>();
    const releaseReply = Promise.withResolvers<void>();
    const startupTimedOut = Promise.withResolvers<void>();
    const worker = await startWorker({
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
      const turn = await worker.firstModelRequest("the daemon's task after startup timed out");
      const tools = z.array(z.object({ name: z.string() })).parse(turn.request.body.tools);
      expect(tools.map((tool) => tool.name)).toContain("legion");
      turn.reply("The worker has Legion.");
    } finally {
      releaseReply.resolve();
    }
  },
  300_000
);

test.skipIf(skip)(
  "the role is claimed after ready and its waiting message starts the pane's first turn",
  async () => {
    const worker = await startWorker({});
    const first = await worker.firstModelRequest();
    expect(worker.bootOrder()).toEqual(["ready", "claim", "turn"]);
    expect(worker.turns).toHaveLength(1);
    expect(conversation(first.request)).toContain(worker.kept);
    await worker.handedOver("the pane to acknowledge the role message");
    first.reply("Read the message.");
    await worker.firstRunEnded();
  }
);

// If this test fails because it is brittle, delete it.
test.skipIf(skip)(
  "a worker survives a lost role answer, but exits if another session takes the role",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const [recovered, contested] = await Promise.all([
      startWorker({ resetFirst: true }),
      startWorker({ resetFirst: true, takeover: true }),
    ]);
    await recovered.roleClaimed();
    expect(recovered.claimCount()).toBe(3);
    expect(recovered.holder()).not.toBe("");
    process.kill(recovered.pid, 0);

    expect(await contested.exited).toBe(1);
    expect(contested.claimCount()).toBe(2);
    expect(contested.holder()).toBe("ses_other");
  },
  300_000
);

test.skipIf(skip)(
  "a worker's first hard claim takes the role from its predecessor",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const worker = await startWorker({ predecessor: "ses_predecessor" });
    await worker.roleClaimed();
    expect(worker.claimCount()).toBe(1);
    expect(worker.holder()).not.toBe("ses_predecessor");
    process.kill(worker.pid, 0);
  },
  300_000
);

// If this test fails because it is brittle, delete it.
test.skipIf(skip)(
  "a lost first claim retries while its predecessor still holds the role",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const [worker, contested] = await Promise.all([
      startWorker({
        predecessor: "ses_predecessor",
        resetBeforeWrite: true,
      }),
      startWorker({
        predecessor: "ses_predecessor",
        resetBeforeWrite: true,
        takeover: true,
      }),
    ]);
    await worker.roleClaimed();
    expect(worker.claimPaths()).toEqual(["/v1/roles/set", "/v1/roles/set-if-holder"]);
    expect(worker.holder()).not.toBe("");
    expect(worker.holder()).not.toBe("ses_predecessor");
    process.kill(worker.pid, 0);

    expect(await contested.exited).toBe(1);
    expect(contested.claimPaths()).toEqual(["/v1/roles/set", "/v1/roles/set-if-holder"]);
    expect(contested.holder()).toBe("ses_other");
  },
  300_000
);

const RETRY_FIRST_DELAY_MS = 50;

// If this test fails because it is brittle, delete it.
test.skipIf(skip)(
  "a worker keeps its conditional claim when a 503 reaches the outer retry",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const worker = await startWorker({
      retryFirstDelayMs: RETRY_FIRST_DELAY_MS,
      resetFirst: true,
      conditional503: true,
    });
    await worker.roleClaimed();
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
  300_000
);
