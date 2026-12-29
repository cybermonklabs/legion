import assert from "node:assert/strict";
import { createHash, randomUUID } from "node:crypto";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import type { Host } from "./host-records-host";
import { baseLegion } from "./host-records-older-bridge";
import {
  bounded,
  command,
  DeadlineError,
  type Json,
  jsonl,
  matching,
  Refusal,
  record,
  rowText,
  text,
  until,
} from "./host-records-runtime";
import type { Scenarios } from "./host-records-scenarios";
import { startBusyTurn } from "./host-records-terminal";

const WAIT_MS = 120_000;
const BEFORE_RELEASE_MS = 3_000;
const COPY_WAIT_MS = 45_000;
const MAIN = "a8c6bf7fad6212c0382308ab2999b213a7b88ae2";
const PROMPT_TOKEN =
  /HOST-RECORDS-(?:CLAUDE-MAIN-STOP-(?:TARGET|FRESH)-(?:main-early|main-late)|TERMINAL-BUSY)-[0-9a-f-]{36}/g;
const DID_NOT_RUN =
  /\b(?:taken back|withdra(?:wn|wal)|did not run|didn't run|not run|not sent|not (?:been )?(?:received|delivered)|never (?:received|delivered)|(?:did not|didn't|has not|hasn't) (?:receive|reach))\b/i;

type StopCut = "main-early" | "main-late";
type Floors = { deliveries: number; requests: number; turns: number };
type Person = { id: string; words: string };

function floors({ relay, model }: Scenarios): Floors {
  return {
    deliveries: relay.deliveries.length,
    requests: model.requests.length,
    turns: relay.turns.length,
  };
}

function activeRequests(scenarios: Scenarios, words: string, floor: number): Json[] {
  return scenarios.model.requests.slice(floor).flatMap((request, offset) => {
    const messages: Json[] = request.input.messages ?? [];
    const last = messages.findLast((message) => message.role === "user");
    const tokens = [...text(last?.content).matchAll(PROMPT_TOKEN)];
    return tokens.at(-1)?.[0] === words
      ? [{ index: floor + offset, ...request }]
      : [];
  });
}

function requestsContaining(scenarios: Scenarios, words: string, floor: number): Json[] {
  return scenarios.model.requests.slice(floor).flatMap((request, offset) =>
    JSON.stringify(request.input.messages).includes(words)
      ? [{ index: floor + offset, ...request }]
      : []
  );
}

function targetFrames(scenarios: Scenarios, words: string, floor: number): Json[] {
  if (scenarios.relay.failure) throw scenarios.relay.failure;
  return scenarios.relay.deliveries.slice(floor).filter((row) => row.data.includes(words));
}

function latestTurn(scenarios: Scenarios, host: Host): Json | undefined {
  if (scenarios.relay.failure) throw scenarios.relay.failure;
  return scenarios.relay.turns.findLast(
    (row) => row.session === host.id && row.at >= host.launchedAt && row.frame.kind === "turn"
  );
}

function ownUserRow(rows: Json[], host: Host, words: string): void {
  assert.equal(rows.length, 1, "The target must have exactly one eligible conversation row");
  const row = rows[0]!;
  assert.equal(row.type, "user", "The target became a card, not the person's own user row");
  assert.equal(row.message?.role, "user");
  assert.equal(row.isMeta === true, false, "The target became a plugin note");
  assert.equal(row.sessionId, host.id, "The target reached a different session");
  assert.equal(rowText(row), words, "The target row does not hold the exact person's words");
  assert.equal(typeof row.uuid, "string", "The saved target row has no UUID");
}

function noFalseWithdrawal(thread: Json, person: Person): void {
  const attempts: Json[] | undefined = thread.message?.deliveries;
  assert(Array.isArray(attempts) && attempts.length > 0, "Dispatch kept no target attempt");
  for (const attempt of attempts) {
    assert.equal(attempt.withdrawn_at == null, true, "Dispatch falsely marked the target withdrawn");
    assert(
      !DID_NOT_RUN.test(attempt.error ?? ""),
      `Dispatch falsely says the target did not run: ${JSON.stringify(attempt)}`
    );
  }
  for (const reply of (thread.replies ?? []).filter((each: Json) => each.in_reply_to === person.id)) {
    assert(
      !DID_NOT_RUN.test(reply.body ?? ""),
      `Dispatch falsely says the target did not run: ${reply.body}`
    );
  }
}

async function snapshot(
  scenarios: Scenarios,
  host: Host,
  person: Person,
  from: Floors,
  phase: string,
  extra: Json = {}
): Promise<{ rows: Json[]; requests: Json[]; allRequests: Json[]; frames: Json[]; thread: Json; state: Json }> {
  const rows = matching(await host.stored("transcript"), host.id, person.words);
  const requests = activeRequests(scenarios, person.words, from.requests);
  const allRequests = requestsContaining(scenarios, person.words, from.requests);
  const frames = targetFrames(scenarios, person.words, from.deliveries);
  const thread = await scenarios.relay.messageThread(person.id);
  const state = await host.state();
  record(join(host.dir, "claude-main-stop.jsonl"), {
    phase,
    at: Date.now(),
    session: host.id,
    run: host.run,
    person,
    floors: from,
    rows,
    requests,
    allRequests,
    frames: frames.map((frame) => ({ ...frame, answers: scenarios.relay.answers(frame) })),
    turns: scenarios.relay.turns.slice(from.turns).filter((row) => row.session === host.id),
    thread,
    state,
    ...extra,
  });
  assert.equal(state.session, host.id);
  assert.equal(state.terminal, false, "This fixture requires the real local bridge");
  assert.equal(state.exited, null, "Stop ended the host instead of its turn");
  for (const frame of frames) assert.equal(frame.session, host.id, "The target frame was misrouted");
  return { rows, requests, allRequests, frames, thread, state };
}

async function preStopCut<T>(host: Host, label: string, read: () => Promise<T>): Promise<T> {
  try {
    return await read();
  } catch (error) {
    if (!(error instanceof DeadlineError)) throw error;
    record(join(host.dir, "claude-main-stop.jsonl"), {
      phase: "invalid-cut",
      at: Date.now(),
      session: host.id,
      prerequisite: label,
      error: error.message,
    });
    throw new Refusal(`Cannot establish ${label}; no Stop was sent: ${error.message}`);
  }
}

function requireActive(scenarios: Scenarios, host: Host, turn: Json, held: string): void {
  const latest = latestTurn(scenarios, host);
  const valid =
    scenarios.model.held.has(held) &&
    latest?.frame.running === true &&
    latest.frame.stoppable === true &&
    latest.frame.turnId === turn.frame.turnId &&
    typeof turn.frame.turnId === "string" &&
    turn.frame.turnId.length > 0;
  if (valid) return;
  record(join(host.dir, "claude-main-stop.jsonl"), {
    phase: "invalid-cut",
    at: Date.now(),
    session: host.id,
    expectedTurn: turn,
    latest,
    held,
    modelHeld: scenarios.model.held.has(held),
  });
  throw new Refusal("The exact observed turn is no longer active and held; no Stop was sent");
}

async function idle(scenarios: Scenarios, host: Host): Promise<void> {
  await until(
    "an explicit idle frame after Stop",
    () => (latestTurn(scenarios, host)?.frame.running === false ? true : undefined),
    WAIT_MS
  );
}

async function freshWork(scenarios: Scenarios, host: Host, cut: StopCut): Promise<void> {
  const words = `HOST-RECORDS-CLAUDE-MAIN-STOP-FRESH-${cut}-${randomUUID()}`;
  const from = floors(scenarios);
  const prompt = await bounded("the fresh bridge prompt to start", host.prompt(words), WAIT_MS);
  assert.equal(typeof prompt, "string", "The bridge named no fresh prompt ID");
  await until(
    "the fresh real prompt to complete",
    async () => {
      const result = jsonl(await host.file("output")).find(
        (row) => row.type === "prompt_result" && row.id === prompt
      );
      if (result === undefined) return undefined;
      assert.equal(result.agentInvoked, true, "Fresh work did not invoke Claude Code");
      assert.equal(result.status, "completed", "Fresh work did not complete normally");
      return result;
    },
    WAIT_MS
  );
  const rows = await scenarios.shown(host, words);
  ownUserRow(rows, host, words);
  const requests = activeRequests(scenarios, words, from.requests);
  assert.equal(requests.length, 1, "Fresh work did not reach the real scripted model once");
  await idle(scenarios, host);
  record(join(host.dir, "claude-main-stop.jsonl"), {
    phase: "fresh-work",
    at: Date.now(),
    session: host.id,
    words,
    prompt,
    floors: from,
    rows,
    requests,
  });
}

async function run(scenarios: Scenarios, dir: string, cut: StopCut): Promise<void> {
  if (
    scenarios.selection.host !== "claude" ||
    scenarios.selection.placement !== "local" ||
    scenarios.rig.claudeVersion !== "2.1.311"
  ) {
    throw new Refusal("main-early/main-late require Claude Code 2.1.311 and local bridge placement");
  }
  const host = scenarios.host(dir, false);
  const { model, relay } = scenarios;
  const watch = relay.watchTurns(host.id);
  const words = `HOST-RECORDS-CLAUDE-MAIN-STOP-TARGET-${cut}-${randomUUID()}`;
  let busy: string | undefined;
  let releaseMail: (() => Promise<void>) | undefined;
  let targetHeld = false;
  try {
    const reference = process.env.HOST_RECORDS_CLAUDE_MAIN_STOP_REFERENCE;
    if (reference !== undefined && reference !== "1") {
      throw new Refusal("HOST_RECORDS_CLAUDE_MAIN_STOP_REFERENCE must be unset or 1");
    }
    if (reference === "1" && (scenarios.selection.base !== MAIN || !scenarios.rig.basePlugin)) {
      throw new Refusal(`The main host reference requires --base ${MAIN} and its packed base plugin`);
    }
    const plugin = reference === "1" ? scenarios.rig.basePlugin! : scenarios.rig.plugin;
    if (reference === "1") host.legion = await baseLegion(scenarios.rig);
    const bridge = host.legion ?? scenarios.rig.legion;
    const driverSource = (
      await command(["git", "-C", scenarios.rig.root, "show", "-s", "--format=%H%n%P", "HEAD"])
    ).trim().split("\n");
    record(join(host.dir, "claude-main-stop.jsonl"), {
      phase: "host-inputs",
      at: Date.now(),
      role: reference === "1" ? "joined-main-host-reference" : "candidate",
      base: scenarios.selection.base,
      referenceMain: reference === "1" ? MAIN : undefined,
      session: host.id,
      plugin,
      pluginEntry: join(plugin, "dist", "envoy-channel.js"),
      pluginEntrySha256: createHash("sha256")
        .update(readFileSync(join(plugin, "dist", "envoy-channel.js")))
        .digest("hex"),
      bridge,
      bridgeSha256: createHash("sha256").update(readFileSync(bridge)).digest("hex"),
      runtimeServices: {
        driverCommit: driverSource[0],
        driverParents: driverSource[1]?.split(" ") ?? [],
        binariesSha256: readFileSync(join(scenarios.rig.work, "binaries.sha256"), "utf8"),
        origin: "driver product tree, unchanged for the joined-main host reference",
      },
    });
    await host.start(false, plugin);
    await idle(scenarios, host);
    const busyFrom = floors(scenarios);
    busy = await preStopCut(host, "the real held busy turn", () =>
      bounded("startBusyTurn", startBusyTurn(scenarios, host), WAIT_MS)
    );
    const busyTurn = await preStopCut(host, "the busy turn's stoppable ID", () => relay.heldTurn(host));
    const busyRequests = activeRequests(scenarios, busy, busyFrom.requests);
    assert.equal(busyRequests.length, 1, "The real busy turn has no unique current-input request");
    record(join(host.dir, "claude-main-stop.jsonl"), {
      phase: "busy-turn",
      at: Date.now(),
      session: host.id,
      busy,
      turn: busyTurn,
      floors: busyFrom,
      requests: busyRequests,
    });
    if (cut === "main-early") releaseMail = await relay.holdMail(host.id);
    else {
      model.hold(words);
      targetHeld = true;
    }
    const from = floors(scenarios);
    const sent = await relay.person(host.id, words, "steer");
    assert.equal(typeof sent.id, "string", "Dispatch named no message ID");
    const person: Person = { id: sent.id, words };
    record(join(host.dir, "claude-main-stop.jsonl"), {
      phase: "setup",
      at: Date.now(),
      cut,
      session: host.id,
      run: host.run,
      person,
      busy,
      busyTurn,
      busyFloors: busyFrom,
      floors: from,
      expectedStop: { outcome: "stopped", withdrawn: [] },
    });
    let turn: Json;
    let delivery: Json | undefined;
    if (cut === "main-early") {
      await relay.storedMail(host.id, words);
      const held = await snapshot(scenarios, host, person, from, "early-before-stop");
      if (held.frames.length !== 0 || held.rows.length !== 0 || held.allRequests.length !== 0) {
        throw new Refusal("The target reached the host before the mailbox hold; no early Stop was sent");
      }
      for (const attempt of held.thread.message.deliveries) {
        assert.equal(attempt.accepted_at == null, true, "The held target was already accepted");
      }
      noFalseWithdrawal(held.thread, person);
      turn = busyTurn;
      requireActive(scenarios, host, turn, busy);
    } else {
      delivery = await relay.delivery(host.id, words, from.deliveries);
      model.release(busy);
      busy = undefined;
      await preStopCut(host, "the target's saved user row and held model request", async () => {
        await until(
          "the exact target to be the current user input of a held model request",
          async () => {
            const rows = matching(await host.stored("transcript"), host.id, words);
            const requests = activeRequests(scenarios, words, from.requests);
            assert(rows.length <= 1, "The target repeated before Stop");
            assert(requests.length <= 1, "The target started twice before Stop");
            assert.equal((await host.state()).exited, null, "The host exited before the late cut");
            return rows.length === 1 && requests.length === 1 ? true : undefined;
          },
          WAIT_MS
        );
      });
      const held = await snapshot(scenarios, host, person, from, "late-before-stop");
      ownUserRow(held.rows, host, words);
      assert.equal(held.requests.length, 1);
      assert(held.frames.length > 0, "No relay frame reached the target host");
      noFalseWithdrawal(held.thread, person);
      turn = await preStopCut(host, "the target's exact active turn ID", () => relay.heldTurn(host));
      requireActive(scenarios, host, turn, words);
    }
    record(join(host.dir, "claude-main-stop.jsonl"), {
      phase: "stop-request",
      at: Date.now(),
      cut,
      session: host.id,
      messageId: person.id,
      turnId: turn.frame.turnId,
      validBoundary: true,
      targetModelHeld: model.held.has(words),
      busyModelHeld: busy !== undefined && model.held.has(busy),
    });
    const stop = await relay.interrupt(host.id, turn.frame.turnId);
    record(join(host.dir, "claude-main-stop.jsonl"), {
      phase: "stop",
      at: Date.now(),
      session: host.id,
      messageId: person.id,
      turnId: turn.frame.turnId,
      stop,
    });
    assert.equal(stop.outcome, "stopped", `The exact active turn was not stopped: ${JSON.stringify(stop)}`);
    assert.deepEqual(stop.withdrawn, [], "Stop falsely withdrew the target or other mail");
    if (busy !== undefined) {
      model.release(busy);
      busy = undefined;
    }
    if (targetHeld) {
      model.release(words);
      targetHeld = false;
    }
    await idle(scenarios, host);
    if (cut === "main-early") {
      await Bun.sleep(BEFORE_RELEASE_MS);
      const held = await snapshot(scenarios, host, person, from, "early-stopped-before-release");
      assert.equal(held.frames.length, 0, "The target left Envoy before explicit release");
      assert.equal(held.rows.length, 0, "The host saved mail still held in Envoy");
      assert.equal(held.allRequests.length, 0, "The model read mail still held in Envoy");
      noFalseWithdrawal(held.thread, person);
      for (const attempt of held.thread.message.deliveries) {
        assert.equal(attempt.accepted_at == null, true, "Stop accepted mail that never reached its host");
      }
      await releaseMail!();
      releaseMail = undefined;
      delivery = await relay.delivery(host.id, words, from.deliveries);
      await scenarios.shown(host, words);
      await until(
        "the released target to reach the real model",
        () => (activeRequests(scenarios, words, from.requests).length > 0 ? true : undefined),
        WAIT_MS
      );
    }
    assert(delivery, "The target has no observed relay delivery");
    await relay.done(delivery);
    await idle(scenarios, host);
    const delivered = await snapshot(scenarios, host, person, from, "target-settled");
    ownUserRow(delivered.rows, host, words);
    assert.equal(delivered.requests.length, 1, "The target did not start exactly one model request");
    noFalseWithdrawal(delivered.thread, person);
    const uuid = delivered.rows[0]!.uuid;
    await freshWork(scenarios, host, cut);
    await Bun.sleep(COPY_WAIT_MS);
    const final = await snapshot(scenarios, host, person, from, "after-fresh-work-and-copy-window", {
      copyWaitMs: COPY_WAIT_MS,
    });
    ownUserRow(final.rows, host, words);
    assert.equal(final.rows[0]!.uuid, uuid, "The original target row was replaced");
    assert.equal(final.requests.length, 1, "The stopped target spontaneously started again");
    noFalseWithdrawal(final.thread, person);
    await host.capture("claude-main-stop");
  } finally {
    try {
      if (busy !== undefined) model.release(busy);
      if (targetHeld) model.release(words);
      await releaseMail?.();
    } finally {
      watch();
    }
  }
}

export function claudeMainStop(scenarios: Scenarios, dir: string, cut: StopCut): Promise<void> {
  return run(scenarios, dir, cut);
}
