import { afterEach, expect, test } from "bun:test";
import { createHash, randomUUID } from "node:crypto";
import { constants, createReadStream } from "node:fs";
import { access, chmod, mkdir, readdir, readFile, realpath, writeFile } from "node:fs/promises";
import path from "node:path";
import { legacyAgentSubject } from "@legion/contracts";
import { LegionContextRequest, LegionWakeContext } from "@legion/contracts/legion-api";
import {
  type Cleanup,
  deleteRelayCapturingStreams,
  deliveryFor,
  isSelfCheck,
  messageStream,
  newestMessage,
  ompRoot,
  ownMessages,
  type Request,
  type Rpc,
  resumeId,
  roleLaneEnvelope,
  sendRelayFrame,
  serveStandin,
  spawnRpc,
  writeStandinProfile,
} from "@legion/pi-shared/test/omp-harness";
import type { WakeContext } from "@legion/pi-shared/wake-context";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { completeLines } from "@legion/test-fixtures/transcript-lines";
import { span, until } from "@legion/test-fixtures/wait";
import { connect, headers, StringCodec } from "nats";
import { transcriptEntries } from "../test/transcript-entries";

const cleanup: Cleanup = [];
afterEach(async () => {
  for (const step of cleanup.splice(0).reverse()) await step();
});

interface ModelTurn {
  readonly request: Request;
  readonly id: string;
  readonly turnId: string;
  readonly cause: string | undefined;
  finish(): void;
}

interface ProofRecord {
  readonly kind: string;
  readonly id?: string;
  readonly turnId?: string;
  readonly error?: string;
  readonly branch?: readonly { readonly id?: string; readonly customType?: string }[];
}

async function digest(file: string): Promise<string> {
  const hash = createHash("sha256");
  for await (const chunk of createReadStream(file)) hash.update(chunk);
  return hash.digest("hex");
}

test("daemon context persists without a turn across busy delivery and prompt recovery", async () => {
  const binary = process.env.LEGION_TEST_OMP;
  const natsURL = process.env.LEGION_TEST_NATS_URL;
  if (!binary?.trim() || !path.isAbsolute(binary)) {
    throw new Error("LEGION_TEST_OMP must name the absolute pinned Oh My Pi executable");
  }
  if (!natsURL?.trim()) throw new Error("LEGION_TEST_NATS_URL must name an isolated disposable NATS server");
  if (process.getuid?.() === 0) throw new Error("the real transcript write-refusal proof requires a non-root user");
  await access(binary, constants.X_OK);
  const pinFile = path.resolve(import.meta.dir, "../../../.omp-pin");
  const pin = (await readFile(pinFile, "utf8")).trim();
  const version = Bun.spawnSync([binary, "--version"], { cwd: import.meta.dir });
  expect(version.exitCode).toBe(0);
  expect(version.stdout.toString()).toContain(pin.split("@")[1] ?? pin);
  const connection = await connect({ servers: natsURL });
  cleanup.push(async () => { await connection.close(); });
  await deleteRelayCapturingStreams(connection);
  const codec = StringCodec();
  const { root, home, workspace, sessions } = await ompRoot(binary, "legion-wake-context-", cleanup);
  const state = path.join(root, "state");
  await mkdir(state);
  const control = path.join(root, "journal-control.json");
  const proofFile = path.join(root, "native-events.jsonl");
  await writeFile(control, "{}\n");
  await writeFile(proofFile, "");
  const records = async (): Promise<ProofRecord[]> => completeLines(await readFile(proofFile, "utf8"))
    .map((line) => JSON.parse(line));
  const registration: Record<string, unknown> = JSON.parse(await readFile(
    path.resolve(import.meta.dir, "../../contracts/fixtures/daemon-api/register.json"), "utf8"
  ));
  const claimToken = "legion-wake-context-wake-1-reviewer";
  const secret = fixtureSecret("wake");
  const contexts = new Map<string, WakeContext>();
  const acknowledged = new Set<string>();
  const acknowledgements: { readonly ids: string[]; readonly journalIds: string[] }[] = [];
  const premature: string[] = [];
  const turns: ModelTurn[] = [];
  const unavailableRows: { readonly kind: string; readonly state: string; readonly contextId: string; readonly delivered: false }[] = [];
  const causes = new Map<string, string>();
  const observedCauses = new Set<string>();
  const events: { readonly eventId: string; readonly kind: string; readonly order: string; turnId?: string }[] = [];
  let sessionID = "";
  let ready = false;
  let ended = 0;
  let streaming = 0;
  let seq = 0;
  let relaySequence = 0;
  let rpc: Rpc;
  const proof = async (value: unknown) => { console.log(`wake-context-omp ${JSON.stringify(value)}`); };

  const { base } = serveStandin(cleanup, async (url, body) => {
    if (url.pathname === "/anthropic/v1/messages") {
      const request: Request = { path: url.pathname, body };
      if (isSelfCheck(request)) return new Response(messageStream([{ type: "text", text: "PROCEEDING" }], randomUUID()), {
        headers: { "content-type": "text/event-stream" },
      });
      const conversation = JSON.stringify(ownMessages(body));
      const cause = [...causes].find(([marker]) => conversation.includes(marker) && !observedCauses.has(marker));
      if (cause !== undefined) observedCauses.add(cause[0]);
      const id = `model-request-${turns.length + 1}`;
      const turnId = (await records()).findLast((record) => record.kind === "agent-start")?.turnId;
      if (turnId === undefined) throw new Error("a native model request has no independent agent-start turn ID");
      const full = messageStream([{ type: "text", text: `Answer ${id}.` }], id);
      const boundary = full.indexOf("event: message_delta");
      let finish: () => void = () => { throw new Error("the model stream has not opened"); };
      const stream = new ReadableStream<Uint8Array>({
        start(controller) {
          controller.enqueue(new TextEncoder().encode(full.slice(0, boundary)));
          finish = () => {
            controller.enqueue(new TextEncoder().encode(full.slice(boundary)));
            controller.close();
          };
        },
      });
      turns.push({ request, id, turnId, cause: cause?.[1], finish: () => finish() });
      return new Response(stream, { headers: { "content-type": "text/event-stream" } });
    }
    if (url.pathname.startsWith("/anthropic/")) return Response.json({ data: [] });
    if (url.pathname === "/legion/v1/claims/register") {
      sessionID = String(body.sessionId);
      return Response.json({ ...registration, claimToken, secret, tree: "WAKE-1", issue: "WAKE-1", role: "reviewer", generation: 1 });
    }
    if (url.pathname === "/legion/v1/claims/context") {
      const input = LegionContextRequest.parse(body);
      expect(input).toMatchObject({ claimToken, sessionId: sessionID, secret });
      const ids = input.saved ?? [];
      if (ids.length > 0) {
        const journal = await transcriptEntries(sessions, "legion-wake-context", "alive");
        const journalIds = journal.map((entry) => LegionWakeContext.parse(entry.data).id);
        acknowledgements.push({ ids: [...ids], journalIds });
        for (const id of ids) {
          if (!journalIds.includes(id)) premature.push(id);
          acknowledged.add(id);
          contexts.delete(id);
        }
      }
      const pending = [...contexts.values()];
      return Response.json({ contexts: pending.flatMap((context) => [context, context]) });
    }
    if (url.pathname === "/legion/v1/claims/ready") { ready = true; return new Response(null, { status: 204 }); }
    if (url.pathname === "/legion/v1/claims/owed") return Response.json({ owes: false, work: "" });
    if (url.pathname === "/legion/v1/claims/activity") return new Response(null, { status: 204 });
    if (url.pathname === "/legion/v1/claims/turn-outcome") return Response.json({ refusedRun: 0, failed: false });
    if (url.pathname.startsWith("/legion/")) return Response.json({ error: "no stand-in route" }, { status: 404 });
    return Response.json({
      session_id: body.session_id ?? sessionID, machine_id: "wake-context-machine", dir: workspace,
      topics: [], ...deliveryFor(url.pathname, body, sessionID),
    });
  }, { idleTimeout: 0 });
  await writeStandinProfile(home, base);
  const start = async (resume?: string) => {
    ready = false;
    const started = spawnRpc(binary, {
      home, workspace, sessions,
      extensions: [
        path.resolve(import.meta.dir, "../test/wake-context-proof.ts"),
        path.resolve(import.meta.dir, "../../pi-envoy/extensions/envoy.ts"),
        path.resolve(import.meta.dir, "legion.ts"),
      ],
      ...(resume === undefined ? {} : { args: ["--resume", resume] }),
      env: {
        ENVOY_URL: base, ENVOY_NATS_URL: natsURL, LEGION_DAEMON_URL: base,
        LEGION_TREE: "WAKE-1", LEGION_ISSUE: "WAKE-1", LEGION_ROLE: "reviewer",
        LEGION_GENERATION: "1", LEGION_BOOT_TOKEN: fixtureSecret("boot"),
        LEGION_STATE_DIR: state, LEGION_WORKSPACE: workspace,
        LEGION_CLAIM_FIRST_TURN_BOUND_MS: "0", LEGION_WORKSPACE_RECREATED: resume === undefined ? "true" : "false",
        LEGION_WAKE_PROOF_RECORD: proofFile, LEGION_WAKE_PROOF_CONTROL: control, TZ: "Etc/GMT+12",
      },
      onFrame(frame) {
        if ("type" in frame && frame.type === "agent_end" && !("isTerminal" in frame && frame.isTerminal === false)) ended += 1;
        if ("type" in frame && frame.type === "message_update") streaming += 1;
      },
    }, cleanup);
    await Promise.race([until("the native claim to become ready", () => ready), started.closed]);
    return started;
  };
  const quiet = async (before: number) => {
    await Promise.race([span(200, "non-turn context must not start or steer a native model request"), rpc.closed]);
    expect(turns).toHaveLength(before);
  };
  const next = async (before: number, cause: string): Promise<ModelTurn> => {
    const turn = await Promise.race([until("the original input's native model request", () => turns[before]), rpc.closed]);
    expect(turn.cause).toBe(cause);
    return turn;
  };
  const finish = async (turn: ModelTurn) => {
    const before = ended;
    turn.finish();
    await Promise.race([until("the original event turn to end", () => ended > before), rpc.closed]);
    await quiet(turns.length);
  };
  const prompt = async (label: string): Promise<ModelTurn> => {
    const marker = `INDEPENDENT-${label}-${randomUUID()}`;
    causes.set(marker, marker);
    const before = turns.length;
    rpc.send({ type: "prompt", message: marker });
    return await next(before, marker);
  };
  const save = async (context: WakeContext) => {
    contexts.set(context.id, context);
    await Promise.race([until("durable context acknowledgement", () => acknowledged.has(context.id)), rpc.closed]);
    expect(premature).toEqual([]);
  };
  const containsOnce = (turn: ModelTurn, context: WakeContext) => {
    const messages = JSON.stringify(ownMessages(turn.request.body));
    expect(messages.split(context.content).length - 1).toBe(1);
  };
  const deliver = async (kind: string, order: string, previous?: WakeContext): Promise<{ readonly turn: ModelTurn; readonly context: WakeContext }> => {
    const label = `${kind}-${order}-${randomUUID()}`;
    const eventId = `evt-${label}`;
    const marker = `ORIGINAL-${eventId}`;
    const context: WakeContext = previous ?? {
      id: String(++seq), wakeKind: kind, eventId,
      content: `Unavailable-message explanation ${label}. Review entry review-entry-${label}.`,
    };
    causes.set(marker, eventId);
    const event = { eventId, kind, order, turnId: undefined as string | undefined };
    events.push(event);
    if (previous === undefined && order !== "streaming" && order !== "ended") {
      const before = turns.length;
      await save(context);
      await quiet(before);
    }
    const topic = kind === "role_message" ? `notifications.role.${claimToken}`
      : kind === "agent_message" ? legacyAgentSubject(sessionID) : "notifications.wake-context-proof";
    const envelope = kind === "role_message" ? roleLaneEnvelope(topic, marker, label) : JSON.stringify({
      event_id: eventId, source: "envoy", source_event_id: label, topic,
      dedupe_key: label, issued_at: Date.now(), payload_summary: marker, trace_id: label,
    });
    const frame = { connection, newHeaders: headers, sessionID, subject: legacyAgentSubject(sessionID),
      payload: codec.encode(envelope), seq: ++relaySequence };
    const before = turns.length;
    const beforeStream = streaming;
    await sendRelayFrame(frame);
    const turn = await next(before, eventId);
    event.turnId = turn.turnId;
    if (order === "streaming") {
      await Promise.race([until("the event's real model stream to reach the host", () => streaming > beforeStream), rpc.closed]);
      await save(context);
      await quiet(before + 1);
    }
    await sendRelayFrame({ ...frame, delivered: 2 });
    await finish(turn);
    if (order === "ended") { await save(context); await quiet(before + 1); }
    const probe = await prompt(label);
    containsOnce(probe, context);
    await finish(probe);
    return { turn, context };
  };

  await proof({ binary: await realpath(binary), binarySHA256: await digest(binary), pin,
    pluginSHA256: await digest(path.resolve(import.meta.dir, "legion.ts")),
    journalSourceSHA256: await digest(path.resolve(import.meta.dir, "../src/wake-context.ts")),
    driverSHA256: await digest(path.resolve(import.meta.dir, "../test/wake-context-proof.ts")),
    natsVersion: connection.info?.version });
  rpc = await start();
  const all: WakeContext[] = [];
  for (const kind of ["role_message", "agent_message", "followed_topic"]) {
    for (const order of ["idle", "streaming", "ended"]) {
      const row = await deliver(kind, order);
      all.push(row.context);
      if (order === "idle") containsOnce(row.turn, row.context);
    }
  }
  for (const kind of ["role_message", "agent_message", "followed_topic"]) {
    for (const unavailable of ["absent", "skipped", "expired", "not-retained", "legacy-report"]) {
      const context = { id: String(++seq), wakeKind: kind, content: `Original ${kind} ${unavailable}; request a resend. review-entry-${kind}-${unavailable}.` };
      const before = turns.length;
      await save(context);
      await quiet(before);
      all.push(context);
      unavailableRows.push({ kind, state: unavailable, contextId: context.id, delivered: false });
    }
  }
  const absentProbe = await prompt("unavailable-originals");
  for (const context of all) containsOnce(absentProbe, context);
  await finish(absentProbe);
  for (const kind of ["role_message", "agent_message", "followed_topic"]) {
    const previous = all.find((context) => context.wakeKind === kind && context.content.includes(`${kind} not-retained;`));
    if (previous === undefined) throw new Error(`the ${kind} unavailable-original row did not run`);
    await deliver(kind, "later-resend", previous);
  }

  const failed: WakeContext = { id: String(++seq), wakeKind: "agent_message", eventId: "failed-journal-original",
    content: "Failed journal replay remains inert. review-entry-failed-journal." };
  await writeFile(control, JSON.stringify({ failId: failed.id }));
  contexts.set(failed.id, failed);
  const beforeFailure = turns.length;
  await Promise.race([until("the native journal write to fail without acknowledgement", async () =>
    (await records()).some((record) => record.kind === "journal-failed" && record.id === failed.id) || acknowledged.has(failed.id)
  ), rpc.closed]);
  expect(acknowledged.has(failed.id)).toBe(false);
  const failure = (await records()).find((record) => record.kind === "journal-failed" && record.id === failed.id);
  expect(failure?.error).toMatch(/EACCES|EBADF|EPERM|permission|denied/i);
  expect(premature).toEqual([]);
  await quiet(beforeFailure);
  const session = await resumeId(sessions);
  const files = await readdir(sessions, { recursive: true });
  const file = files.find((file) => file.endsWith(`_${session}.jsonl`));
  if (file === undefined) throw new Error(`the proof session ${session} has no transcript`);
  const sessionFile = path.join(sessions, file);
  await rpc.end();
  await chmod(sessionFile, 0o600);
  await chmod(path.dirname(sessionFile), 0o700);
  await writeFile(control, "{}\n");
  rpc = await start(session);
  await Promise.race([until("failed context replay after restart to be acknowledged", () => acknowledged.has(failed.id)), rpc.closed]);
  const afterRestart = await prompt("journal-replay");
  containsOnce(afterRestart, failed);
  for (const context of all) containsOnce(afterRestart, context);
  const disclosure = JSON.stringify(ownMessages(afterRestart.request.body));
  expect(disclosure.split("from what was pushed to legion/WAKE-1").length - 1).toBe(1);
  await finish(afterRestart);
  await rpc.end();

  const entries: Record<string, unknown>[] = completeLines(await readFile(sessionFile, "utf8")).map((line) => JSON.parse(line));
  const assistant = entries.findLast((entry) => entry.type === "message" &&
    typeof entry.message === "object" && entry.message !== null &&
    "role" in entry.message && entry.message.role === "assistant");
  if (assistant === undefined) throw new Error("the native session has no assistant turn for prompt recovery");
  const failedEntryId = String(assistant.id);
  assistant.message = { ...assistant.message as object, content: [], stopReason: "length" };
  const recoveryContext: WakeContext = { id: String(++seq), wakeKind: "followed_topic", content: "Prompt recovery must retain this review-entry-recovery context." };
  const recoveryId = randomUUID();
  entries.push({ type: "custom", customType: "legion-wake-context", id: recoveryId,
    parentId: entries.at(-1)?.id, timestamp: new Date().toISOString(), data: recoveryContext });
  await writeFile(sessionFile, `${entries.map((entry) => JSON.stringify(entry)).join("\n")}\n`);
  rpc = await start(session);
  const beforeRecoveryRecords = (await records()).length;
  rpc.send({ type: "prompt", message: "/wake-proof-zone" });
  await Promise.race([until("the host's local date to change without a turn", async () =>
    (await records()).some((record) => record.kind === "zone-changed")
  ), rpc.closed]);
  const recovered = await prompt("prompt-recovery");
  containsOnce(recovered, recoveryContext);
  containsOnce(recovered, failed);
  expect(JSON.stringify(ownMessages(recovered.request.body)).split("from what was pushed to legion/WAKE-1").length - 1).toBe(1);
  const recovery = (await records()).slice(beforeRecoveryRecords).find((record) => record.kind === "before-agent-start");
  expect(recovery?.branch?.some((entry) => entry.id === failedEntryId)).toBe(false);
  expect(recovery?.branch?.some((entry) => entry.id === recoveryId)).toBe(false);
  await finish(recovered);
  const secondRecovery = await prompt("second-request-after-recovery");
  containsOnce(secondRecovery, recoveryContext);
  await finish(secondRecovery);
  await rpc.end();

  const journal = await transcriptEntries(sessions, "legion-wake-context", "gone");
  const ids = journal.map((entry) => LegionWakeContext.parse(entry.data).id);
  expect(ids.length).toBe(new Set(ids).size);
  expect(premature).toEqual([]);
  expect(turns.every((turn) => turn.cause !== undefined)).toBe(true);
  for (const event of events) expect(turns.filter((turn) => turn.cause === event.eventId)).toHaveLength(1);
  await proof({ events, unavailableRows, requests: turns.map(({ id, turnId, cause, request }) => ({ id, turnId, cause, newest: newestMessage(request.body) })),
    journalIds: ids, acknowledgements, nativeEvents: await records(), recoveryOutput: ownMessages(recovered.request.body),
    transcriptFile: sessionFile });
});
