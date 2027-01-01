import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { existsSync, mkdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { marksOf } from "../../../packages/envoy-client/src/host/card-correlation";
import { follow, handled, interests } from "./host-records-claude-handled";
import { takesPromptsInATurn } from "./host-records-claude-version";
import { NatsGate } from "./host-records-codex-nats";
import { Host, type Rig } from "./host-records-host";
import type { Relay } from "./host-records-relay-wire";
import {
  eligible,
  type Json,
  jsonl,
  matching,
  Refusal,
  record,
  rowText,
  until,
} from "./host-records-runtime";
import type { Scenarios } from "./host-records-scenarios";
import { forgeNextEvent } from "./host-records-terminal";
import { firstHalf } from "./host-records-upgrade-boundary";

const tag = (name: string) => `HOST-RECORDS-${name}-${randomUUID()}`;

function readTurnState(file: string): {
  handled: string[];
  commands: [string, "queued" | "started" | "answered"][];
  rows: { row: string; message_id: string }[];
} {
  if (!existsSync(file)) return { handled: [], commands: [], rows: [] };
  const parsed = JSON.parse(readFileSync(file, "utf8"));
  return {
    handled: parsed.handled ?? [],
    commands: parsed.commands ?? [],
    rows: parsed.rows ?? [],
  };
}

function threadHasText(thread: Json, needle: RegExp): boolean {
  const texts: string[] = [];
  for (const list of [thread.replies, thread.message?.deliveries]) {
    if (!Array.isArray(list)) continue;
    for (const item of list) {
      if (typeof item?.body === "string") texts.push(item.body);
      if (typeof item?.error === "string") texts.push(item.error);
    }
  }
  return texts.some((value) => needle.test(value));
}

function modelRead(scenarios: Scenarios, words: string): boolean {
  return scenarios.model.requests.some((row) => JSON.stringify(row.input.messages).includes(words));
}

/** Sends the session a message of another session and a person's comment that mentions it, and returns their words. */
async function sendOthers(
  { relay }: Scenarios,
  host: Host,
  issueKey: string,
  name: string
): Promise<string[]> {
  const session = tag(`stop-${name}-other-session`);
  await relay.agent(host.id, session);
  const comment = tag(`stop-${name}-other-comment`);
  await relay.commentIssue(issueKey, `@${host.id} ${comment}`);
  return [session, comment];
}

async function othersKept(
  scenarios: Scenarios,
  host: Host,
  others: readonly string[]
): Promise<void> {
  if (host.terminal) await host.prompt(tag("after-the-stop"));
  for (const words of others) {
    await scenarios.relay.settled(host.id, words);
    await scenarios.shown(host, words);
  }
}

async function bridgeStops(scenarios: Scenarios, host: Host, issueKey: string): Promise<void> {
  const { model, relay } = scenarios;
  const reads = (words: string): Promise<true> =>
    until(`the model request with ${words}`, () =>
      modelRead(scenarios, words) ? true : undefined
    );
  const busyTurn = async (name: string): Promise<{ busy: string; turnId: string }> => {
    const busy = tag(`stop-bridge-busy-${name}`);
    model.hold(busy);
    await host.prompt(busy);
    await reads(busy);
    const { frame } = await relay.heldTurn(host);
    return { busy, turnId: frame.turnId };
  };
  const stop = async (turnId: string, held: string): Promise<string[]> => {
    const stopped = await relay.interrupt(host.id, turnId);
    model.release(held);
    assert.equal(stopped.outcome, "stopped", JSON.stringify(stopped));
    return stopped.withdrawn ?? [];
  };
  const rows = async (words: string): Promise<number> =>
    matching(await host.stored("transcript"), host.id, words).length;
  const outcomes = async (id: string): Promise<string[]> =>
    jsonl(await host.stored("records")).flatMap((row) =>
      row.kind === "completion" && row.payload.identity.person?.id === id
        ? [row.payload.outcome.kind]
        : []
    );
  const personSees = async (id: string, withdrawn: boolean): Promise<void> => {
    const thread = await relay.messageThread(id);
    assert.equal(
      thread.message.deliveries.at(-1).withdrawn_at != null,
      withdrawn,
      "Dispatch shows the person another outcome than the message had"
    );
    assert(
      !threadHasText(thread, /not known/i),
      "The person was told that a known outcome is not known"
    );
  };

  const queued = tag("stop-bridge-queued");
  const queuedTurn = await busyTurn("queued");
  const from = jsonl(await host.file("events")).length;
  const queuedSent = await relay.person(host.id, queued, "steer");
  const queuedDelivery = await relay.delivery(host.id, queued);
  await scenarios.boundary(host, "hand-over", from, JSON.parse(queuedDelivery.data).event_id);
  const queuedOthers = await sendOthers(scenarios, host, issueKey, "queued");
  for (const each of queuedOthers) await relay.delivery(host.id, each);
  relay.assertHeld(queuedDelivery);
  assert.deepEqual(
    await stop(queuedTurn.turnId, queuedTurn.busy),
    [queuedSent.id],
    "The Stop did not withdraw exactly the message that the plugin had handed to the bridge"
  );
  await relay.done(queuedDelivery);
  assert.deepEqual(
    await outcomes(queuedSent.id),
    ["withdrawn"],
    "The Stop named a withdrawal that the records do not hold"
  );
  await personSees(queuedSent.id, true);
  await othersKept(scenarios, host, queuedOthers);

  const waiting = tag("stop-bridge-in-envoy");
  const waitingTurn = await busyTurn("in-envoy");
  const releaseMail = await relay.holdMail(host.id);
  let waitingSent: Json;
  let waitingOthers: string[];
  try {
    waitingOthers = await sendOthers(scenarios, host, issueKey, "in-envoy");
    waitingSent = await relay.person(host.id, waiting, "steer");
    await relay.storedMail(host.id, waiting);
    assert.deepEqual(
      await stop(waitingTurn.turnId, waitingTurn.busy),
      [],
      "The Stop named a message that had not reached the host"
    );
    for (const words of [...waitingOthers, waiting])
      assert(
        !relay.deliveries.some((row) => row.session === host.id && row.data.includes(words)),
        "A message left Envoy before the Stop, so this run proves nothing about waiting mail"
      );
  } finally {
    await releaseMail();
  }
  const waitingDelivery = await relay.delivery(host.id, waiting);
  await scenarios.shown(host, waiting);
  await relay.done(waitingDelivery);
  assert.deepEqual(await outcomes(waitingSent.id), ["conversation"]);
  await personSees(waitingSent.id, false);
  await othersKept(scenarios, host, waitingOthers);

  const taken = tag("stop-bridge-taken");
  model.hold(taken);
  const takenSent = await relay.person(host.id, taken, "steer");
  const takenDelivery = await relay.delivery(host.id, taken);
  await reads(taken);
  const { frame } = await relay.heldTurn(host);
  const takenOthers = await sendOthers(scenarios, host, issueKey, "taken");
  for (const each of takenOthers) await relay.delivery(host.id, each);
  assert.deepEqual(
    await stop(frame.turnId, taken),
    [],
    "The Stop named a message that Claude Code already ran"
  );
  await relay.done(takenDelivery);
  assert.deepEqual(
    await outcomes(takenSent.id),
    ["conversation"],
    "The records call a message that Claude Code ran something else"
  );
  await personSees(takenSent.id, false);
  await othersKept(scenarios, host, takenOthers);

  await host.capture("stop-bridge-before-restart");
  await host.kill();
  await host.start(true);
  for (const delivery of [queuedDelivery, waitingDelivery, takenDelivery])
    await relay.done(await relay.deliverDirectly(host.id, delivery.data));
  const after = tag("stop-bridge-after-restart");
  await host.prompt(after);
  await reads(after);
  assert.deepEqual(
    [await rows(queued), await rows(waiting), await rows(taken)],
    [0, 1, 1],
    "A stopped message changed the conversation after the restart"
  );
  await othersKept(scenarios, host, [...queuedOthers, ...waitingOthers, ...takenOthers]);
  assert(!modelRead(scenarios, queued), "Claude Code read a message after a Stop had withdrawn it");

  const { delivery: retry } = await relay.retryDirectly(host.id, queuedSent.id, queuedDelivery);
  await scenarios.shown(host, queued);
  await relay.done(retry);
  await reads(queued);
  record(join(host.dir, "stop-bridge-verdict.jsonl"), {
    queued: queuedSent.id,
    waiting: waitingSent.id,
    taken: takenSent.id,
  });
}

export async function stopRetry(scenarios: Scenarios, host: Host): Promise<void> {
  const stopWatch = scenarios.relay.watchTurns(host.id);
  const issueKey = await scenarios.relay.ensureIssue("STOP", "Stop isolation proof");
  const issueTopic = `notifications.dispatch.issue.STOP.${issueKey}.>`;
  try {
    await follow(scenarios, host, issueTopic);

    const busy1 = tag("stop-busy-1");
    scenarios.model.hold(busy1);
    await host.prompt(busy1);
    await until("the busy turn model request", () =>
      scenarios.model.requests.some((row) => JSON.stringify(row.input.messages).includes(busy1))
        ? true
        : undefined
    );
    const turn1 = await scenarios.relay.heldTurn(host);

    const others = await sendOthers(scenarios, host, issueKey, "early");
    for (const each of others) await scenarios.relay.delivery(host.id, each);
    const earlyWords = tag("stop-early-person");
    const earlyFloor = scenarios.relay.deliveries.length;
    const earlySent = await scenarios.relay.person(host.id, earlyWords, "steer");
    const earlyDelivery = await scenarios.relay.delivery(host.id, earlyWords, earlyFloor);

    const stopped1 = await scenarios.relay.interrupt(host.id, turn1.frame.turnId);
    scenarios.model.release(busy1);
    assert.equal(
      stopped1.outcome,
      "stopped",
      `Early Stop did not stop the turn: ${JSON.stringify(stopped1)}`
    );
    assert(
      Array.isArray(stopped1.withdrawn) && stopped1.withdrawn.includes(earlySent.id),
      `Early Stop did not withdraw ${earlySent.id}: ${JSON.stringify(stopped1)}`
    );

    await scenarios.relay.done(earlyDelivery);
    await othersKept(scenarios, host, others);
    assert.equal(
      matching(await host.stored("transcript"), host.id, earlyWords).length,
      0,
      "Withdrawn person message appeared in transcript"
    );
    assert(
      jsonl(await host.stored("records")).some(
        (row) =>
          row.kind === "completion" &&
          row.payload?.identity?.person?.id === earlySent.id &&
          row.payload?.outcome?.kind === "withdrawn"
      ),
      "No durable withdrawn completion record"
    );

    await host.capture("early-stop-before-restart");
    await host.kill();
    await host.start(true);
    const directEarly = await scenarios.relay.deliverDirectly(host.id, earlyDelivery.data);
    await scenarios.relay.done(directEarly);
    assert.equal(
      matching(await host.stored("transcript"), host.id, earlyWords).length,
      0,
      "Withdrawn person message ran after restart replay"
    );
    const { delivery: retryEarlyDelivery } = await scenarios.relay.retryDirectly(
      host.id,
      earlySent.id,
      earlyDelivery,
      "steer"
    );
    await scenarios.shown(host, earlyWords);
    await scenarios.relay.done(retryEarlyDelivery);

    const busy2 = tag("stop-busy-2");
    scenarios.model.hold(busy2);
    await host.prompt(busy2);
    await until("the second busy turn model request", () =>
      scenarios.model.requests.some((row) => JSON.stringify(row.input.messages).includes(busy2))
        ? true
        : undefined
    );
    const turn2 = await scenarios.relay.heldTurn(host);
    await host.control("read", "unavailable");
    const envoyOnlyWords = tag("stop-envoy-only");
    const envoyOnlyFloor = scenarios.relay.deliveries.length;
    const envoyOnlySent = await scenarios.relay.person(host.id, envoyOnlyWords, "steer");
    const envoyOnlyDelivery = await scenarios.relay.delivery(
      host.id,
      envoyOnlyWords,
      envoyOnlyFloor
    );
    const stopped2 = await scenarios.relay.interrupt(host.id, turn2.frame.turnId);
    scenarios.model.release(busy2);
    assert.equal(stopped2.outcome, "stopped");
    assert(
      !stopped2.withdrawn?.includes(envoyOnlySent.id),
      "Stop named a withdrawal that it could not save"
    );
    await until(
      "Dispatch to say that the held message's outcome is not known while the records are down",
      async () =>
        threadHasText(await scenarios.relay.messageThread(envoyOnlySent.id), /not known/i)
          ? true
          : undefined,
      60_000
    );
    await host.clearControl();
    await scenarios.relay.done(envoyOnlyDelivery);
    const envoyOnlyOutcome = jsonl(await host.stored("records")).findLast(
      (row) => row.kind === "completion" && row.payload?.identity?.person?.id === envoyOnlySent.id
    )?.payload.outcome.kind;
    assert.equal(
      envoyOnlyOutcome,
      "stop-not-known",
      "The records do not say what the person was told"
    );
    assert.equal(
      matching(await host.stored("transcript"), host.id, envoyOnlyWords).length,
      0,
      "A stopped message ran by itself"
    );
    const { delivery: envoyOnlyRetry } = await scenarios.relay.retryDirectly(
      host.id,
      envoyOnlySent.id,
      envoyOnlyDelivery
    );
    await scenarios.shown(host, envoyOnlyWords);
    await scenarios.relay.done(envoyOnlyRetry);

    await bridgeStops(scenarios, host, issueKey);
  } finally {
    stopWatch();
  }

  const term = scenarios.host(join(host.dir, "terminal-stop"), true);
  await term.start();
  const stopTermWatch = scenarios.relay.watchTurns(term.id);
  try {
    await follow(scenarios, term, issueTopic);
    const btwWords = tag("stop-late-btw");
    scenarios.model.hold(btwWords);
    const btwFloor = scenarios.relay.deliveries.length;
    await scenarios.relay.person(term.id, btwWords, "btw");
    const btwDelivery = await scenarios.relay.delivery(term.id, btwWords, btwFloor);
    await until("the btw side-question model request", () =>
      scenarios.model.requests.some((row) => JSON.stringify(row.input.messages).includes(btwWords))
        ? true
        : undefined
    );
    await term.kill();
    scenarios.model.release(btwWords);
    await term.start(true);
    const btwLate = await scenarios.relay.deliverDirectly(term.id, btwDelivery.data);
    await scenarios.relay.done(btwLate);
    assert.equal(
      matching(await term.stored("transcript"), term.id, btwWords).length,
      0,
      "A late btw after kill showed a row on Claude Code"
    );

    const stopTurnAt = async (
      name: string,
      control: [operation: string, action: string],
      reached: (event: Json, sent: Json) => boolean,
      isInItsOwnTurn = false
    ) => {
      const busy = `notifications.team.${tag(`stop-term-busy-${name}`)}`;
      scenarios.model.holdAfterWork(busy);
      await term.prompt(`HOST-RECORDS-FOLLOW:${busy}`);
      await until("the model's work in the terminal's turn", () =>
        scenarios.model.hasWorked(busy) ? true : undefined
      );
      let turn = await scenarios.relay.heldTurn(term);
      const from = jsonl(await term.file("events")).length;
      await term.control(...control);
      const words = tag(`stop-${name}`);
      const sent = await scenarios.relay.person(term.id, words, "steer");
      const delivery = await scenarios.relay.delivery(term.id, sent.id);
      if (isInItsOwnTurn) {
        const { turnId } = turn.frame;
        scenarios.model.hold(words);
        scenarios.model.release(busy);
        await until("the model request of the message's own turn", () =>
          modelRead(scenarios, words) ? true : undefined
        );
        turn = await until("the message's own turn", async () => {
          const next = await scenarios.relay.heldTurn(term);
          return next.frame.turnId === turnId ? undefined : next;
        });
      }
      await until(
        `the terminal's ${control[0]} boundary (${name})`,
        async () =>
          jsonl(await term.file("events"))
            .slice(from)
            .find((event) => reached(event, sent)),
        60_000
      );
      const others = await sendOthers(scenarios, term, issueKey, name);
      for (const each of others) await scenarios.relay.delivery(term.id, each);
      const stopped = await scenarios.relay.interrupt(term.id, turn.frame.turnId);
      for (const held of [busy, words]) scenarios.model.release(held);
      assert.equal(
        stopped.outcome,
        "stopped",
        `The Stop (${name}) did not stop the terminal turn: ${JSON.stringify(stopped)}`
      );
      const rows = async (): Promise<Json[]> =>
        matching(await term.stored("transcript"), term.id, words).filter(
          (row) => !rowText(row).startsWith("The person withdrew ")
        );
      const outcomes = async (): Promise<string[]> =>
        jsonl(await term.stored("records")).flatMap((row) =>
          row.kind === "completion" && row.payload.identity.person?.id === sent.id
            ? [row.payload.outcome.kind]
            : []
        );
      return { sent, delivery, stopped, rows, outcomes, others };
    };
    const atStep =
      (operation: string) =>
      (event: Json, sent: Json): boolean =>
        event.operation === operation &&
        [event.dispatchMessageId, event.identity?.person?.id].includes(sent.id);
    const isPrompt = takesPromptsInATurn(scenarios.rig.claudeVersion);

    const unwritten = isPrompt
      ? await stopTurnAt("in-the-queue", ["mod-before-next", "hold"], atStep("hand-over"))
      : await stopTurnAt("before-write", ["mod-before-write", "hold"], atStep("mod-before-write"));
    assert(
      unwritten.stopped.withdrawn?.includes(unwritten.sent.id),
      `The Stop did not withdraw the unwritten note: ${JSON.stringify(unwritten.stopped)}`
    );
    await scenarios.relay.done(unwritten.delivery);
    assert.deepEqual(
      await unwritten.outcomes(),
      ["withdrawn"],
      "The records do not hold the withdrawal of the unwritten note"
    );
    assert.equal(
      (await unwritten.rows()).length,
      0,
      "The conversation holds a message that a Stop had taken back"
    );
    await scenarios.relay.done(
      await scenarios.relay.deliverDirectly(term.id, unwritten.delivery.data)
    );
    await term.clearControl();
    await othersKept(scenarios, term, unwritten.others);

    const unnamed = isPrompt
      ? await stopTurnAt(
          "in-its-own-turn",
          ["after-confirmRow", "hold"],
          atStep("after-confirmRow"),
          true
        )
      : await stopTurnAt("after-write", ["mod-row-written", "hold"], atStep("mod-row-written"));
    assert(
      !unnamed.stopped.withdrawn?.includes(unnamed.sent.id),
      "The Stop named a message that the agent already had"
    );
    assert.equal(
      (await unwritten.rows()).length,
      0,
      "The mod wrote a note that a Stop had taken back"
    );
    assert.equal((await unnamed.rows()).length, 1);
    scenarios.relay.assertHeld(unnamed.delivery);
    await term.clearControl();
    await scenarios.relay.done(unnamed.delivery);
    await othersKept(scenarios, term, unnamed.others);
    assert.deepEqual(await unnamed.outcomes(), ["conversation"]);
    await scenarios.relay.done(
      await scenarios.relay.deliverDirectly(term.id, unnamed.delivery.data)
    );
    assert.equal(
      (await unnamed.rows()).length,
      1,
      "A note that was written before the Stop showed again"
    );

    const unsaved = await stopTurnAt(
      "not-known-retry-attempt",
      ["append", "unavailable"],
      (event) => event.operation === "append"
    );
    assert(
      !unsaved.stopped.withdrawn?.includes(unsaved.sent.id),
      "The Stop named a withdrawal that the terminal could not save"
    );
    await until(
      "Dispatch to say that the terminal message's outcome is not known",
      async () =>
        threadHasText(await scenarios.relay.messageThread(unsaved.sent.id), /not known/i)
          ? true
          : undefined,
      60_000
    );
    await term.clearControl();
    await scenarios.relay.done(unsaved.delivery);
    assert.equal((await unsaved.outcomes()).at(-1), "stop-not-known");
    await othersKept(scenarios, term, unsaved.others);
    await term.capture("stop-terminal-before-restart");
    await term.kill();
    rmSync(join(term.root, "proof", "control.json"), { force: true });
    await term.start(true);
    for (const { delivery } of [unwritten, unnamed, unsaved])
      await scenarios.relay.done(await scenarios.relay.deliverDirectly(term.id, delivery.data));
    assert.deepEqual(
      [
        (await unwritten.rows()).length,
        (await unnamed.rows()).length,
        (await unsaved.rows()).length,
      ],
      [0, 1, 0],
      "A stopped message changed the conversation after the restart"
    );
    for (const { sent, delivery, rows } of [unwritten, unsaved]) {
      const { delivery: retry } = await scenarios.relay.retryDirectly(
        term.id,
        sent.id,
        delivery,
        "steer"
      );
      await scenarios.relay.done(retry);
      assert.equal((await rows()).length, 1, "A Retry of a stopped message did not run once");
    }
    record(join(host.dir, "stop-terminal-verdict.jsonl"), {
      unwritten: unwritten.sent.id,
      unnamed: unnamed.sent.id,
      unsaved: unsaved.sent.id,
    });
    await othersKept(
      scenarios,
      term,
      [unwritten, unnamed, unsaved].flatMap(({ others }) => others)
    );
    await term.capture("stop-terminal-final");
  } finally {
    stopTermWatch();
  }
}

export async function legacyTakeover(scenarios: Scenarios, host: Host): Promise<void> {
  if (!scenarios.rig.basePlugin)
    throw new Refusal(
      "upgrade/legacy-takeover requires --base <40-hex commit> packed by host-records-stack.sh"
    );

  const probeMarker = `HOST-RECORDS-LEGACY-CMD-RAN-${randomUUID()}`;
  const commandsDir = join(host.root, "config", "commands");
  mkdirSync(commandsDir, { recursive: true, mode: 0o700 });
  writeFileSync(
    join(commandsDir, "hr-probe.md"),
    `---\ndescription: The probe of the upgrade proof.\n---\nRespond with the exact text ${probeMarker}.\n`,
    { mode: 0o600 }
  );

  const topic = `notifications.team.host-records-upgrade-${randomUUID()}`;
  const issue = await scenarios.relay.ensureIssue("UPGR", "Forged before the upgrade");
  for (const each of [topic, `notifications.dispatch.issue.UPGR.${issue}.>`])
    await follow(scenarios, host, each);

  const oldCardWords = tag("legacy-old-card");
  const oldCardDelivery = await scenarios.send(host, oldCardWords);
  await scenarios.shown(host, oldCardWords);
  await scenarios.relay.done(oldCardDelivery);

  const oldPersonWords = tag("legacy-old-person");
  const oldPersonSent = await scenarios.relay.person(host.id, oldPersonWords, "steer");
  const oldPersonDelivery = await scenarios.relay.delivery(host.id, oldPersonWords);
  await scenarios.shown(host, oldPersonWords);
  await scenarios.relay.done(oldPersonDelivery);

  const forgedEventId = await forgeNextEvent(scenarios, host);

  await host.capture("base-plugin-before-upgrade");
  await host.kill();
  const forged = scenarios.relay.deliveries.find(
    ({ session, data }) => session === host.id && data.includes(`"${forgedEventId}"`)
  );
  assert(forged, "The session got no message under the forged id");
  const endsHere = await firstHalf(scenarios, host, [
    { words: oldCardWords, delivery: oldCardDelivery },
    { words: oldPersonWords, delivery: oldPersonDelivery },
    { words: JSON.parse(forged.data).payload_summary, delivery: forged },
  ]);
  if (endsHere) return;
  const genuineWords = tag("dispatch-after-forged");
  await scenarios.relay.commentIssue(issue, genuineWords);

  const pluginData = join(host.root, "config", "envoy-plugin-data");
  const replayPath = join(pluginData, `replay-${encodeURIComponent(host.id)}.json`);
  const turnsPath = join(pluginData, "turns", `${encodeURIComponent(host.id)}.json`);
  const takenDir = join(pluginData, "turns", `${encodeURIComponent(host.id)}.taken`);
  mkdirSync(takenDir, { recursive: true, mode: 0o700 });
  assert(existsSync(replayPath), "The real base plugin wrote no legacy replay state file");

  const attemptOnlyWords = tag("legacy-attempt-only");
  const attemptOnlySent = await scenarios.relay.person(host.id, attemptOnlyWords, "steer");
  const queuedCmdSent = await scenarios.relay.person(host.id, "/hr-probe queued-young", "steer");
  const startedCmdSent = await scenarios.relay.person(host.id, "/hr-probe started-old", "steer");
  const answeredCmdSent = await scenarios.relay.person(host.id, "/hr-probe answered-old", "steer");
  const missingCmdSent = await scenarios.relay.person(host.id, "/hr-probe never-recorded", "steer");

  const turns = readTurnState(turnsPath);
  const addHandled = (key: string) => {
    if (!turns.handled.includes(key)) turns.handled.push(key);
  };
  addHandled(`${oldPersonSent.id}#1`);
  addHandled(`${attemptOnlySent.id}#1`);
  addHandled(`${queuedCmdSent.id}#1`);
  addHandled(`${startedCmdSent.id}#1`);
  addHandled(`${answeredCmdSent.id}#1`);
  turns.commands.push([`${queuedCmdSent.id}#1`, "queued"]);
  turns.commands.push([`${startedCmdSent.id}#1`, "started"]);
  turns.commands.push([`${answeredCmdSent.id}#1`, "answered"]);
  writeFileSync(turnsPath, `${JSON.stringify(turns)}\n`, { mode: 0o600 });
  writeFileSync(join(takenDir, `${encodeURIComponent(oldPersonSent.id)}.taken`), "", {
    mode: 0o600,
  });

  const bareEventId = randomUUID();
  const bareDedupeKey = `host-records-bare-${bareEventId}`;
  const bareWords = tag("legacy-bare-key-must-show");
  const replay = JSON.parse(readFileSync(replayPath, "utf8"));
  replay.ledger = [
    ...(replay.ledger ?? []),
    { event_id: bareEventId, dedupe_key: bareDedupeKey, at: Date.now() },
  ];
  writeFileSync(replayPath, `${JSON.stringify(replay)}\n`, { mode: 0o600 });

  const turnsSnapshot = readFileSync(turnsPath, "utf8");
  const replaySnapshot = readFileSync(replayPath, "utf8");

  const backlogWords = tag("legacy-follow-backlog");
  await scenarios.relay.publish(host.id, backlogWords, {}, topic);

  const modelFloor = scenarios.model.requests.length;
  await host.start(true, scenarios.rig.plugin);

  await scenarios.shown(host, backlogWords, 1);
  await scenarios.shown(host, genuineWords, 1);
  assert.equal(
    JSON.parse((await scenarios.relay.delivery(host.id, genuineWords)).data).event_id,
    forgedEventId,
    "Another Dispatch event took the id that a session's message had before the upgrade"
  );

  const directCard = await scenarios.relay.deliverDirectly(host.id, oldCardDelivery.data);
  await scenarios.relay.done(directCard);
  assert.equal(matching(await host.stored("transcript"), host.id, oldCardWords).length, 1);

  const directPerson = await scenarios.relay.deliverDirectly(host.id, oldPersonDelivery.data);
  await scenarios.relay.done(directPerson);
  assert.equal(matching(await host.stored("transcript"), host.id, oldPersonWords).length, 1);

  const directRetry72h = await scenarios.relay.deliverDirectly(
    host.id,
    scenarios.relay.laterAttempt(oldPersonDelivery.data, 2)
  );
  await scenarios.relay.done(directRetry72h);
  assert.equal(
    matching(await host.stored("transcript"), host.id, oldPersonWords).length,
    1,
    "Retry within 72h handed directly to host was not suppressed"
  );

  const attemptRows = await scenarios.shown(host, attemptOnlyWords, 1);
  assert(
    JSON.stringify(attemptRows[0]).includes("envoy:"),
    "Attempt-only person message did not arrive as a card"
  );

  const bareFloor = scenarios.relay.deliveries.length;
  await scenarios.relay.publish(host.id, bareWords, {
    event_id: bareEventId,
    source_event_id: bareEventId,
    dedupe_key: bareDedupeKey,
  });
  const bareDelivery = await scenarios.relay.delivery(host.id, bareWords, bareFloor);
  await scenarios.shown(host, bareWords, 1);
  await scenarios.relay.done(bareDelivery);

  for (const cmd of [queuedCmdSent, startedCmdSent, answeredCmdSent, missingCmdSent]) {
    await until(
      `completion for pre-upgrade command ${cmd.id}`,
      async () =>
        jsonl(await host.stored("records")).find(
          (row) => row.kind === "completion" && row.payload?.identity?.person?.id === cmd.id
        ),
      90_000
    );
  }
  const probeRan = (): boolean =>
    scenarios.model.requests
      .slice(modelFloor)
      .some((row) => JSON.stringify(row).includes(probeMarker));
  assert.equal(probeRan(), false, "A pre-upgrade command executed after upgrade");
  const ranSent = await scenarios.relay.person(host.id, "/hr-probe after-upgrade", "steer");
  await until("a command sent after the upgrade to run", () => (probeRan() ? true : undefined));
  record(join(host.dir, "negative-controls.jsonl"), {
    name: "a-command-sent-after-the-upgrade-runs",
    probeMarker,
    executed: true,
  });
  for (const cmd of [queuedCmdSent, startedCmdSent, missingCmdSent]) {
    const thread = await scenarios.relay.messageThread(cmd.id);
    assert(
      threadHasText(thread, /not known/i),
      `Pre-upgrade command ${cmd.id} did not answer result-not-known on Dispatch`
    );
  }

  const freshWords = tag("post-upgrade-fresh");
  const freshDelivery = await scenarios.send(host, freshWords);
  await scenarios.shown(host, freshWords, 1);
  await scenarios.relay.done(freshDelivery);
  const older = JSON.parse(turnsSnapshot);
  const ownMark = `${ranSent.id}#1`;
  assert.deepEqual(
    JSON.parse(readFileSync(turnsPath, "utf8")),
    { ...older, commands: [...older.commands, [ownMark, "started"]], host_records: [ownMark] },
    "After the upgrade turns.json changed by more than the mark of the command that ran"
  );
  assert.equal(
    readFileSync(replayPath, "utf8"),
    replaySnapshot,
    "An active legacy replay writer modified replay.json after upgrade"
  );

  const noReplay = scenarios.host(join(host.dir, "card-without-replay"));
  await noReplay.start();
  const cardOnlyWords = tag("card-no-replay");
  const cardOnlyDelivery = await scenarios.send(noReplay, cardOnlyWords);
  await scenarios.shown(noReplay, cardOnlyWords, 1);
  await scenarios.relay.done(cardOnlyDelivery);
  await noReplay.kill();
  await noReplay.replaceStored("records");
  await noReplay.start(true);
  const cardOnlyReplay = await scenarios.relay.deliverDirectly(noReplay.id, cardOnlyDelivery.data);
  await scenarios.relay.done(cardOnlyReplay);
  assert.equal(
    matching(await noReplay.stored("transcript"), noReplay.id, cardOnlyWords).length,
    1,
    "Card line without replay file duplicated on replay"
  );
  await noReplay.capture("card-without-replay");
  await host.capture("legacy-takeover-complete");
}

export async function quotedNative(scenarios: Scenarios, host: Host): Promise<void> {
  const realWords = tag("quoted-real-card");
  const realDelivery = await scenarios.send(host, realWords);
  await scenarios.shown(host, realWords, 1);
  await scenarios.committed(host, realDelivery);
  await scenarios.relay.done(realDelivery);

  const quotedEventId = randomUUID();
  const quotedWords = tag("quoted-inner-event");
  const personWords = [
    tag("person-quoting-native"),
    "Quoting an earlier card and a native-looking line:",
    "envoy:",
    `  mark: ${marksOf({ sessionId: host.id, source: "dispatch", eventId: quotedEventId }, "another store's secret").join(" ")}`,
    `  id: ${quotedEventId}`,
    "  from: host-records-driver",
    `  message: ${quotedWords}`,
    `a:native:msg_${randomUUID()} sessionId=${host.id}`,
  ].join("\n");
  const personSent = await scenarios.relay.person(host.id, personWords, "steer");
  const personDelivery = await scenarios.relay.delivery(host.id, quotedWords);
  await scenarios.shown(host, quotedWords, 1);
  await scenarios.committed(host, personDelivery);
  await scenarios.relay.done(personDelivery);

  await host.capture("before-record-delete");
  await host.kill();
  await host.replaceStored("records");
  await host.start(true);

  const realReplay = await scenarios.relay.deliverDirectly(host.id, realDelivery.data);
  await scenarios.relay.done(realReplay);
  assert.equal(matching(await host.stored("transcript"), host.id, realWords).length, 1);

  const genuineFloor = scenarios.relay.deliveries.length;
  await scenarios.relay.publish(host.id, quotedWords, {
    event_id: quotedEventId,
    source_event_id: quotedEventId,
    dedupe_key: `host-records-${quotedEventId}`,
  });
  const genuineDelivery = await scenarios.relay.delivery(host.id, quotedWords, genuineFloor);
  await scenarios.shown(host, quotedWords, 2);
  await scenarios.relay.done(genuineDelivery);

  const heldWords = tag("unavailable-not-absent");
  await host.control("read", "unavailable");
  const heldDelivery = await scenarios.send(host, heldWords);
  await Bun.sleep(5_000);
  scenarios.relay.assertHeld(heldDelivery);
  assert.equal(matching(await host.stored("transcript"), host.id, heldWords).length, 0);
  await host.clearControl();
  await scenarios.shown(host, heldWords, 1);
  await scenarios.relay.done(heldDelivery);

  record(join(host.dir, "quoted-native-verdict.jsonl"), {
    personMessageId: personSent.id,
    quotedEventId,
    rebuiltRealCard: true,
    genuineAfterQuoteShown: true,
  });
  await host.capture("quoted-native-complete");
}

export async function rollback(scenarios: Scenarios, host: Host): Promise<void> {
  if (host.placement !== "pod")
    throw new Refusal("rollback/new-old-new runs only on the pod kind placement");
  if (!scenarios.selection.baseImage)
    throw new Refusal("rollback/new-old-new requires --base-image <image@sha256:digest>");

  const topic1 = `notifications.team.host-records-rb1-${randomUUID()}`;
  await host.prompt(`HOST-RECORDS-FOLLOW:${topic1}`);
  await until("topic1 followed on candidate", async () => {
    const interests = await scenarios.relay.get(scenarios.rig.listener, `/v1/interests/${host.id}`);
    return interests.topics?.includes(topic1) ? true : undefined;
  });
  const topic0 = `notifications.team.host-records-rb0-${randomUUID()}`;
  await follow(scenarios, host, topic0);
  const m1 = tag("rb-new-1");
  const d1 = await scenarios.send(host, m1);
  await scenarios.shown(host, m1, 1);
  await scenarios.committed(host, d1);
  await scenarios.relay.done(d1);
  await host.capture("new-before-rollback");
  await host.kill(true);

  const oldHost = scenarios.host(join(host.dir, "old-image"), false, host.id);
  oldHost.image = scenarios.selection.baseImage;
  await oldHost.start(true);
  assert.equal(
    matching(await oldHost.stored("transcript"), host.id, m1).length,
    1,
    "Pre-change image did not restore messages from original path row"
  );

  const topic2 = `notifications.team.host-records-rb2-${randomUUID()}`;
  await oldHost.prompt(`HOST-RECORDS-FOLLOW:${topic2}`);
  await until("topic2 followed on old image", async () => {
    const interests = await scenarios.relay.get(scenarios.rig.listener, `/v1/interests/${host.id}`);
    return interests.topics?.includes(topic2) ? true : undefined;
  });
  await follow(scenarios, oldHost, topic0, true);
  const m2 = tag("rb-old-2");
  const d2 = await scenarios.send(oldHost, m2);
  await until(
    "old image periodic save wrote m2 to SQL",
    async () =>
      matching(await oldHost.stored("transcript"), host.id, m2).length === 1 ? true : undefined,
    90_000
  );
  await oldHost.capture("old-image-active");

  const t2Backlog = tag("rb-t2-backlog");
  await scenarios.relay.publish(host.id, t2Backlog, {}, topic2);
  const t0Backlog = tag("rb-t0-left-on-the-old-image");
  await scenarios.relay.publish(host.id, t0Backlog, {}, topic0);

  await scenarios.stackCommand("listener-stop");
  const newHost = scenarios.host(join(host.dir, "reupgraded"), false, host.id, host.run);
  newHost.generation = host.generation + 1;
  await newHost.start(true, scenarios.rig.plugin, false);
  const initBeforeListener = jsonl(await newHost.stored("records")).filter(
    (row) => row.kind === "initialization"
  ).length;
  await Bun.sleep(8_000);
  const initDuringOutage = jsonl(await newHost.stored("records")).filter(
    (row) => row.kind === "initialization"
  ).length;
  assert.equal(
    initDuringOutage,
    initBeforeListener,
    "Rollback takeover completed while the listener was unavailable"
  );
  await scenarios.stackCommand("listener-start");
  await newHost.awaitRegistered();

  await scenarios.shown(newHost, t2Backlog, 1);
  await scenarios.again(newHost, d1, m1);
  await scenarios.again(newHost, d2, m2);
  assert.equal(
    matching(await newHost.stored("transcript"), host.id, t0Backlog).length,
    0,
    "A post showed on a topic that the agent left on the old image"
  );
  assert(
    !(await interests(scenarios, newHost)).includes(topic0),
    "The listener's row took a topic back that the agent left on the old image"
  );

  const staleOldWords = tag("rb-old-keeper-stale");
  await oldHost.prompt(staleOldWords);
  await Bun.sleep(3_500);
  assert(
    !(await newHost.stored("transcript")).includes(staleOldWords),
    "Still-alive old keeper wrote over the re-upgraded candidate's SQL"
  );
  await oldHost.kill(true);
  await newHost.capture("reupgraded-after-old");
  await newHost.kill(true);

  await scenarios.relay.deleteInterestRow(host.id);
  const t1Backlog = tag("rb-t1-absent-listener-row");
  await scenarios.relay.publish(host.id, t1Backlog, {}, topic1);
  const afterAbsent = scenarios.host(
    join(host.dir, "absent-listener-row"),
    false,
    host.id,
    host.run
  );
  afterAbsent.generation = newHost.generation + 1;
  await afterAbsent.start(true);
  await scenarios.shown(afterAbsent, t1Backlog, 1);
  await afterAbsent.capture("absent-listener-row-retained");
  await afterAbsent.kill(true);

  const cleanHost = scenarios.host(join(host.dir, "no-old-middle"));
  await cleanHost.start();
  const topic3 = `notifications.team.host-records-rb3-${randomUUID()}`;
  await cleanHost.prompt(`HOST-RECORDS-FOLLOW:${topic3}`);
  await until("topic3 followed on clean host", async () => {
    const interests = await scenarios.relay.get(
      scenarios.rig.listener,
      `/v1/interests/${cleanHost.id}`
    );
    return interests.topics?.includes(topic3) ? true : undefined;
  });
  await cleanHost.kill(true);
  const t3Backlog = tag("rb-t3-no-old-middle");
  await scenarios.relay.publish(cleanHost.id, t3Backlog, {}, topic3);
  await cleanHost.start(true);
  await scenarios.shown(cleanHost, t3Backlog, 1);
  await cleanHost.capture("no-old-middle-complete");
}

export function requireKeyedGaps({ listenerBinary }: Rig): void {
  if (!listenerBinary || !readFileSync(listenerBinary).includes("Envoy-Gap-Stream-Id")) {
    throw new Refusal(
      "The tested head's envoy-listener binary does not implement the keyed expiry gap wire (Envoy-Gap-Stream-Id / confirmed_gap); join the compatible expiry listener branch before running case expiry"
    );
  }
}

export async function lossesTold(host: Host, expected: number): Promise<void> {
  const gaps = jsonl(await host.stored("records")).filter((row) => row.kind === "gap");
  assert.equal(
    gaps.length,
    expected,
    `The session recorded ${gaps.length} losses, expected ${expected}`
  );
  const transcript = await host.stored("transcript");
  const bytes = Buffer.from(transcript);
  const told = gaps.map(({ payload }) => {
    const { startByte, endByteExclusive } = payload.effect.row.location;
    const row = JSON.parse(bytes.subarray(startByte, endByteExclusive).toString("utf8")) as Json;
    assert(
      eligible(row, host.id) && rowText(row).includes(payload.detail),
      "A loss's record names no complete row that tells it"
    );
    return row.uuid;
  });
  assert.equal(new Set(told).size, expected, "Two losses share one row");
  for (const { payload } of gaps)
    assert.equal(
      matching(transcript, host.id, payload.detail).length,
      expected,
      "The session was told of a loss that it did not record"
    );
}

export async function expiryLosses(scenarios: Scenarios, host: Host): Promise<void> {
  const quiet = scenarios.host(join(host.dir, "quiet-control"));
  await quiet.start();

  const m0 = tag("expiry-baseline");
  const d0 = await scenarios.send(host, m0);
  await scenarios.shown(host, m0, 1);
  await scenarios.relay.done(d0);
  const q0 = tag("expiry-quiet-baseline");
  const qd0 = await scenarios.send(quiet, q0);
  await scenarios.shown(quiet, q0, 1);
  await scenarios.relay.done(qd0);

  await host.kill();
  const l1 = await scenarios.relay.publish(host.id, tag("expiry-loss-1"));
  await scenarios.relay.expireStreamThrough("ENVOY_NOTIFICATIONS", l1.ack.seq);
  await host.start(true);
  await until(
    "the first durable gap record",
    async () => {
      const gaps = jsonl(await host.stored("records")).filter((row) => row.kind === "gap");
      return gaps.length === 1 ? gaps : undefined;
    },
    90_000
  );
  await host.capture("after-loss-1");
  await handled(scenarios, host, "after-the-first-loss");

  await host.kill();
  await host.start(true);
  await Bun.sleep(3_000);
  assert.equal(
    jsonl(await host.stored("records")).filter((row) => row.kind === "gap").length,
    1,
    "Confirmed first loss duplicated on ordinary restart"
  );

  await host.kill();
  const l2 = await scenarios.relay.publish(host.id, tag("expiry-loss-2"));
  await scenarios.relay.expireStreamThrough("ENVOY_NOTIFICATIONS", l2.ack.seq);
  await host.start(true);
  await until(
    "the second durable gap record",
    async () => {
      const gaps = jsonl(await host.stored("records")).filter((row) => row.kind === "gap");
      return gaps.length === 2 ? gaps : undefined;
    },
    90_000
  );
  await host.capture("after-loss-2");

  await quiet.kill();
  await quiet.start(true);
  await Bun.sleep(3_000);
  assert.equal(
    jsonl(await quiet.stored("records")).filter((row) => row.kind === "gap").length,
    0,
    "Quiet session showed a false gap"
  );
  await quiet.capture("quiet-control-complete");
}

export async function reconnectLosses(scenarios: Scenarios, quiet: Host): Promise<void> {
  const { relay } = scenarios;
  const gate = await NatsGate.open(scenarios.rig.nats);
  try {
    const host = new Host(
      { ...scenarios.rig, nats: gate.url },
      scenarios.model,
      join(quiet.dir, "losing"),
      "local"
    );
    scenarios.hosts.push(host);
    relay.recordFiles.push({ session: () => host.id, path: () => host.recordsPath() });
    await host.start();
    for (const each of [host, quiet]) await handled(scenarios, each, "before-the-loss");
    for (const losses of [1, 2]) {
      gate.cut();
      const lost = tag(`reconnect-loss-${losses}`);
      const { ack } = await relay.publish(host.id, lost);
      await relay.expireStreamThrough(ack.stream, ack.seq);
      gate.restore();
      await until(
        `the record of loss ${losses}`,
        async () =>
          jsonl(await host.stored("records")).filter((row) => row.kind === "gap").length === losses
            ? true
            : undefined,
        180_000
      );
      await lossesTold(host, losses);
      assert.equal(
        matching(await host.stored("transcript"), host.id, lost).length,
        0,
        "The expired message still came"
      );
      await host.capture(`told-of-loss-${losses}`);
      for (const each of [host, quiet]) {
        await each.kill();
        await each.start(true);
        await handled(scenarios, each, "after-an-ordinary-restart");
      }
      await lossesTold(host, losses);
      await lossesTold(quiet, 0);
      const [{ payload }] = jsonl(await host.stored("records")).filter(
        (row) => row.kind === "gap"
      ) as [Json];
      const falseNotices = matching(
        await quiet.stored("transcript"),
        quiet.id,
        payload.detail
      ).length;
      record(join(quiet.dir, "negative-controls.jsonl"), {
        name: "no-message-lost",
        losses,
        falseNotices,
      });
      assert.equal(falseNotices, 0, "A session that lost nothing was told of a loss");
    }
    await host.capture("final");
  } finally {
    gate.close();
  }
}

const BACKUP_START_GAP_MS = 180_000;
const LATEST_START_GAP_MS = 1_000;
const DRAWS_PER_SECOND = 500;

type RestoreHost = {
  readonly relay: Relay;
  readonly session: string;
  readonly dir: string;
  readonly project: string;
  stackCommand(operation: string): Promise<void>;
  dispatchSql(sql: string): Promise<Json[]>;
  follow(topic: string): Promise<void>;
  handled(words: string, delivery: Json): Promise<void>;
  rows(words: string): Promise<number>;
};

async function nextEventId(host: RestoreHost): Promise<{ at: number; next: number }> {
  const [row] = await host.dispatchSql(
    "select row_to_json(t) from (select (extract(epoch from clock_timestamp()) * 1000)::bigint as at, last_value + is_called::int as next from public.events_id_seq) t"
  );
  assert(row, "Scratch Dispatch has no event sequence");
  return { at: Number(row.at), next: Number(row.next) };
}

export async function newEventsAfterRestore(host: RestoreHost): Promise<void> {
  const { relay } = host;
  const issue = await relay.ensureIssue(host.project, "Event ID restore proof");
  const lastStartBy = await nextEventId(host);
  await host.follow(`notifications.dispatch.issue.${issue}.>`);
  const comment = async (name: string): Promise<{ words: string; delivery: Json; id: number }> => {
    const words = tag(name);
    const floor = relay.deliveries.length;
    await relay.commentIssue(issue, words);
    const delivery = await relay.delivery(host.session, words, floor);
    await host.handled(words, delivery);
    const id = Number(JSON.parse(delivery.data).source_event_id);
    assert(
      Number.isSafeInteger(id) && id > 0,
      `Expected an integer source_event_id, got ${delivery.data}`
    );
    return { words, delivery, id };
  };
  await comment("restore-kept");
  const backup = await nextEventId(host);
  await host.stackCommand("snapshot");
  const latestStartBy = await nextEventId(host);
  const lost = [
    await comment("restore-lost-1"),
    await comment("restore-lost-2"),
    await comment("restore-lost-3"),
  ];
  const newestLost = Math.max(...lost.map(({ id }) => id));

  const now = await nextEventId(host);
  await Bun.sleep(
    Math.max(
      0,
      lastStartBy.at + BACKUP_START_GAP_MS - now.at,
      latestStartBy.at + LATEST_START_GAP_MS - now.at
    ) + 1_000
  );
  const restoreFrom = await nextEventId(host);
  const limits = {
    sinceLastStartBeforeBackupMs: restoreFrom.at - lastStartBy.at,
    sinceLatestStartMs: restoreFrom.at - latestStartBy.at,
    drawnBeforeBackup: backup.next - lastStartBy.next,
    drawnAfterBackup: restoreFrom.next - latestStartBy.next,
  };
  assert(
    limits.sinceLastStartBeforeBackupMs >= BACKUP_START_GAP_MS &&
      limits.sinceLatestStartMs > LATEST_START_GAP_MS &&
      limits.drawnBeforeBackup <= DRAWS_PER_SECOND &&
      limits.drawnAfterBackup <= DRAWS_PER_SECOND,
    `This restore is outside the start repair's limits: ${JSON.stringify(limits)}`
  );
  await host.stackCommand("restore-head");
  const started = await nextEventId(host);
  record(join(host.dir, "event-id-restore.jsonl"), {
    lastStartBy,
    backup,
    latestStartBy,
    restoreFrom,
    started,
    limits,
    lost: lost.map(({ id }) => id),
  });
  assert(
    started.next > newestLost,
    `The restored Dispatch started at event id ${started.next}, which is not above the lost id ${newestLost}: its start has to raise the ids`
  );
  const fresh = [await comment("restore-new-1"), await comment("restore-new-2")];
  record(join(host.dir, "event-id-restore.jsonl"), { fresh: fresh.map(({ id }) => id) });
  const [first, second] = fresh;
  assert(
    first && second && first.id > newestLost && second.id > first.id,
    `The restored Dispatch used an event id again: ${fresh.map(({ id }) => id).join(", ")} after ${newestLost}`
  );

  await host.stackCommand("restore-head");
  const repaired = await nextEventId(host);
  const reused = tag("restore-reused-id");
  const [taken] = lost;
  assert(taken);
  try {
    await host.dispatchSql(
      `select row_to_json(t) from (select setval('public.events_id_seq', ${latestStartBy.next}, false)) t`
    );
    await relay.commentIssue(issue, reused);
    const drawn = await host.dispatchSql(
      `select row_to_json(t) from (select id from public.events where id >= ${latestStartBy.next} order by id) t`
    );
    assert(
      drawn.some(({ id }) => Number(id) === taken.id),
      `The comment did not draw the lost event id ${taken.id}, so this control shows nothing`
    );
    await Bun.sleep(10_000);
    const published = await host.rows(reused);
    await relay.done(
      await relay.deliverDirectly(
        host.session,
        taken.delivery.data.replaceAll(taken.words, reused),
        { subject: [taken.delivery.headers["Envoy-Subject"]].flat()[0] }
      )
    );
    const handed = await host.rows(reused);
    record(join(host.dir, "negative-controls.jsonl"), {
      name: "pre-repair-sequence-reset",
      resetTo: latestStartBy.next,
      collidedWith: taken.id,
      shown: published,
      shownWhenHanded: handed,
    });
    assert.deepEqual(
      { published, handed },
      { published: 0, handed: 0 },
      "An event with a used id showed, so this control proves nothing about the repair"
    );
  } finally {
    await host.dispatchSql(
      `select row_to_json(t) from (select setval('public.events_id_seq', ${repaired.next}, false)) t`
    );
  }
}

export async function databaseRestore(scenarios: Scenarios, host: Host): Promise<void> {
  await newEventsAfterRestore({
    relay: scenarios.relay,
    session: host.id,
    dir: host.dir,
    project: "REST",
    stackCommand: scenarios.stackCommand,
    dispatchSql: (sql) => host.dispatchSql(sql),
    follow: (topic) => follow(scenarios, host, topic),
    handled: async (words, delivery) => {
      await scenarios.shown(host, words);
      await scenarios.relay.done(delivery);
    },
    rows: async (words) => matching(await host.stored("transcript"), host.id, words).length,
  });
  await host.capture("database-restore-complete");
}
