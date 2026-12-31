import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { rm } from "node:fs/promises";
import { join } from "node:path";
import { takesPromptsInATurn } from "./host-records-claude-version";
import type { Host } from "./host-records-host";
import {
  hostRecords,
  inputUuid,
  isPluginNote,
  type Json,
  jsonl,
  matching,
  record,
  rowText,
  until,
} from "./host-records-runtime";
import type { Scenarios } from "./host-records-scenarios";

const PROMPT_WAITS_MS = 5_000;
const PIXEL =
  "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==";

export async function startBusyTurn(scenarios: Scenarios, host: Host): Promise<string> {
  const { model, relay } = scenarios;
  await relay.offers(host.id, "steer");
  const busy = `HOST-RECORDS-TERMINAL-BUSY-${randomUUID()}`;
  model.hold(busy);
  await host.prompt(busy);
  await until("the actual busy terminal model request", () =>
    model.requests.some((row) => JSON.stringify(row.input.messages).includes(busy))
      ? true
      : undefined
  );
  return busy;
}

async function restart(scenarios: Scenarios, host: Host, busy?: string): Promise<void> {
  await host.kill();
  if (busy !== undefined) scenarios.model.release(busy);
  await rm(join(host.root, "proof", "control.json"), { force: true });
  await host.start(true);
}

async function promptRoute(
  scenarios: Scenarios,
  host: Host,
  route: "idle-asUser" | "composer"
): Promise<void> {
  const words = `HOST-RECORDS-TERMINAL-${route}-${randomUUID()}`;
  let busy: string | undefined;
  if (route === "composer") {
    busy = await startBusyTurn(scenarios, host);
    const current = await scenarios.relay.heldTurn(host);
    const stopped = await scenarios.relay.interrupt(host.id, current.frame.turnId);
    assert.equal(
      stopped.outcome,
      "stopped",
      `The Stop before the composer route did not stop the turn: ${JSON.stringify(stopped)}`
    );
    scenarios.model.release(busy);
  } else {
    await until("the start's own turn to end and the terminal to be idle", async () => {
      const screen = await host.file("output");
      return screen.includes("❯") && !screen.includes("esc to interrupt") ? true : undefined;
    });
  }
  const from = jsonl(await host.file("events")).length;
  await host.control("after-confirmRow");
  const sent = await scenarios.relay.person(host.id, words, "steer");
  const delivery = await scenarios.relay.delivery(host.id, words);
  await scenarios.boundary(host, "after-confirmRow", from);
  const rows = matching(await host.stored("transcript"), host.id, words);
  assert.equal(rows.length, 1);
  const uuid = inputUuid(rows[0]!);
  const read = async (): Promise<Json[]> => jsonl(await host.file("events")).slice(from);
  const isAfter = (event: Json): boolean =>
    event.operation === "mod-after-next" && event.uuid === uuid;
  for (const end = Date.now() + 10_000; Date.now() < end && !(await read()).some(isAfter); )
    await Bun.sleep(100);
  const events = await read();
  const before = events.find(
    (event) => event.operation === "mod-before-next" && event.uuid === uuid
  );
  const after = events.find(isAfter);
  assert(
    before && after,
    `The retained production session handle did not emit both UUID-bound append boundaries for ${route}`
  );
  assert.equal(before.dispatchMessageId, sent.id);
  assert(before.at <= after.at);
  const attribution = jsonl(await host.stored("records")).find(
    (row) => row.kind === "person-row" && row.payload.identity.person.id === sent.id
  );
  assert(attribution, "The production before-next hook did not persist person attribution");
  assert.equal(
    attribution.payload.attribution?.uuid ?? attribution.payload.row?.person?.uuid,
    uuid
  );
  scenarios.relay.assertHeld(delivery);
  record(join(host.dir, "terminal-routes.jsonl"), {
    route,
    uuid,
    before,
    after,
    completionBeforeKill: false,
  });
  await host.capture(`${route}-before-kill`);
  const restarted = scenarios.relay.deliveries.length;
  await restart(scenarios, host, busy);
  await scenarios.committed(host, delivery);
  await scenarios.relay.settled(host.id, words, restarted);
  await scenarios.relay.replay(delivery);
  assert.equal(matching(await host.stored("transcript"), host.id, words).length, 1);
  await host.capture(`${route}-recovered`);
}

async function uploadPicture({ relay, rig }: Scenarios): Promise<string> {
  const issueKey = await relay.ensureIssue("PICT", "A picture beside a person's words");
  const form = new FormData();
  form.set("name", "pixel.png");
  form.set("file", new File([Buffer.from(PIXEL, "base64")], "pixel.png", { type: "image/png" }));
  const answer = await fetch(`${rig.dispatch}/api/v1/issues/${issueKey}/artifacts`, {
    method: "POST",
    headers: { "X-Dispatch-User": "host-records-proof" },
    body: form,
    signal: AbortSignal.timeout(30_000),
  });
  const raw = await answer.text();
  assert(answer.ok, `The picture's upload: HTTP ${answer.status}: ${raw}`);
  const { artifact, version } = JSON.parse(raw) as Json;
  return `![pixel](dispatch://${issueKey}/artifact/${artifact.slug}@v${version.number})`;
}

const BUSY_CUTS = [
  { name: "no-kill", hold: undefined },
  { name: "before-write", hold: "mod-before-write" },
  { name: "row-without-uuid", hold: "mod-row-written" },
  { name: "equal-words-without-uuid", hold: "mod-row-written" },
  { name: "uuid-without-completion", hold: "after-confirmRow" },
] as const;

async function busyNote(
  scenarios: Scenarios,
  host: Host,
  { name, hold }: (typeof BUSY_CUTS)[number]
): Promise<void> {
  const { model, relay } = scenarios;
  const marker = `HOST-RECORDS-TERMINAL-busy-${name}-${randomUUID()}`;
  const words = `${marker}   \n\n\tthe second line \n  the last line  \n`;
  const busy = await startBusyTurn(scenarios, host);
  const from = jsonl(await host.file("events")).length;
  if (hold !== undefined) await host.control(hold);
  const send = async (): Promise<{ id: string; delivery: Json }> => {
    const { id } = await relay.person(host.id, words, "steer");
    return { id, delivery: await relay.delivery(host.id, id) };
  };
  const sent = await send();
  const all = name === "equal-words-without-uuid" ? [sent, await send()] : [sent];
  const step = (operation: string): Promise<Json> =>
    until(
      `${operation} for the busy note (${name})`,
      async () =>
        jsonl(await host.file("events"))
          .slice(from)
          .find((event) => event.operation === operation && event.dispatchMessageId === sent.id),
      60_000
    );
  const attributions = async (id: string): Promise<Json[]> =>
    jsonl(await host.stored("records")).flatMap((row) =>
      row.kind === "person-row" && row.payload.identity.person.id === id
        ? [row.payload.attribution]
        : []
    );
  const completions = async (id: string): Promise<Json[]> =>
    hostRecords(await host.stored("records")).filter(
      (row) => row.kind === "completion" && row.payload.identity.person?.id === id
    );
  const rows = async (): Promise<Json[]> =>
    matching(await host.stored("transcript"), host.id, marker);

  const before = await step("mod-before-write");
  assert.equal(before.door, "note");
  assert.equal(
    before.uuid,
    undefined,
    "The save before the write named a UUID that no row has yet"
  );
  const attempt = (await attributions(sent.id))[0];
  assert(
    attempt?.runId &&
      attempt.uuid === attempt.runId &&
      attempt.contentDigest &&
      attempt.queueAt <= before.at,
    "The attempt was not saved before the write"
  );
  let written: Json | undefined;
  let after: Json | undefined;
  if (hold === "mod-before-write")
    assert.equal((await rows()).length, 0, "The note was written before its save was answered");
  else {
    written = await step("mod-row-written");
    const row = await until("the note's one row in the transcript", async () => {
      const found = await rows();
      assert(found.length <= 1, "The note was written twice");
      return found[0];
    });
    assert.equal(
      row.uuid,
      written.uuid,
      "The row does not carry the UUID that $.session.append answered"
    );
    assert(isPluginNote(row), "The row is no note of the plugin");
    assert(
      Date.parse(row.timestamp) >= attempt.queueAt,
      "The row is older than the save before its write"
    );
    const body = JSON.parse(JSON.parse(sent.delivery.data).payload).event.payload.body;
    record(join(host.dir, "note-words.jsonl"), {
      name,
      sent: words,
      delivered: body,
      stored: rowText(row),
    });
    assert.equal(
      rowText(row).slice(rowText(row).indexOf(marker)),
      body,
      "Claude Code changed the words on their way into the row"
    );
    if (hold === "mod-row-written")
      assert(
        (await attributions(sent.id)).every(({ uuid }) => uuid === attempt.runId),
        "The UUID was saved before the kill"
      );
    else {
      after = await step("mod-after-write");
      assert.equal(
        (await attributions(sent.id)).at(-1)!.uuid,
        row.uuid,
        "The UUID after the write was not saved"
      );
    }
  }
  if (hold === "after-confirmRow")
    await scenarios.boundary(host, hold, from, JSON.parse(sent.delivery.data).event_id);
  if (hold === undefined) {
    const answer = await relay.done(sent.delivery);
    assert(
      written &&
        after &&
        before.at <= written.at &&
        written.at <= after.at &&
        after.at <= answer.at,
      "The relay was answered before both saves"
    );
    const card = `HOST-RECORDS-TERMINAL-busy-card-${randomUUID()}`;
    await relay.done(await scenarios.send(host, card));
    const cards = matching(await host.stored("transcript"), host.id, card);
    assert.deepEqual(cards.map(isPluginNote), [true], "A card to a busy terminal is not one note");
    model.release(busy);
  } else {
    for (const { id, delivery } of all) {
      relay.assertHeld(delivery);
      assert.equal((await completions(id)).length, 0, "The completion preceded the kill");
    }
  }
  record(join(host.dir, "terminal-routes.jsonl"), {
    route: "busy-note",
    name,
    attempt,
    before,
    written,
    after,
  });
  await host.capture(`busy-${name}-before-kill`);
  const floor = relay.deliveries.length;
  await restart(scenarios, host, busy);

  for (const { id, delivery } of all) {
    const completion = await scenarios.committed(host, delivery);
    assert.equal(completion.payload.outcome.kind, "conversation");
    if (hold !== undefined) await relay.settled(host.id, id, floor);
    await relay.replay(delivery);
    assert.equal((await completions(id)).length, 1, "A repeat was recorded again");
  }
  const shown = await rows();
  assert.equal(
    shown.length,
    all.length,
    `The message showed ${shown.length} times in all (${name})`
  );
  if (written !== undefined) {
    assert.equal(shown[0]!.uuid, written.uuid);
    assert.equal(
      (await attributions(sent.id)).at(-1)!.uuid,
      written.uuid,
      "The row did not go to the message that wrote it"
    );
  }
  const starts = await Promise.all(
    all.map(
      async ({ id }) => (await completions(id))[0]!.payload.outcome.effect.row.location.startByte
    )
  );
  assert.equal(new Set(starts).size, all.length, "Two messages count one row as their own");
  await host.capture(`busy-${name}-recovered`);
}

const PROMPT_CUTS = [
  { name: "no-kill", hold: undefined },
  { name: "still-waiting", hold: undefined },
  { name: "before-the-row", hold: "mod-before-next" },
  { name: "equal-words-before-the-row", hold: "mod-before-next" },
  { name: "row-without-completion", hold: "after-confirmRow" },
] as const;

/** A person's message waits as a prompt of its own until the running turn takes it, and the host is killed at one step of that. */
async function busyPrompt(
  scenarios: Scenarios,
  host: Host,
  { name, hold }: (typeof PROMPT_CUTS)[number]
): Promise<void> {
  const { model, relay } = scenarios;
  const marker = `HOST-RECORDS-TERMINAL-prompt-${name}-${randomUUID()}`;
  const words = `${marker}   \n\n\tthe second line \n  the last line  \n`;
  const busy = await startBusyTurn(scenarios, host);
  const from = jsonl(await host.file("events")).length;
  if (hold !== undefined) await host.control(hold);
  const send = async (): Promise<{ id: string; delivery: Json }> => {
    const { id } = await relay.person(host.id, words, "steer");
    return { id, delivery: await relay.delivery(host.id, id) };
  };
  const sent = await send();
  const all = name === "equal-words-before-the-row" ? [sent, await send()] : [sent];
  const rows = async (): Promise<Json[]> =>
    matching(await host.stored("transcript"), host.id, marker);
  await Bun.sleep(PROMPT_WAITS_MS);
  assert.equal((await rows()).length, 0, "The message had left its queue while the turn was held");
  for (const { delivery } of all) relay.assertHeld(delivery);

  if (name !== "still-waiting") model.release(busy);
  if (hold === "after-confirmRow")
    await scenarios.boundary(host, hold, from, JSON.parse(sent.delivery.data).event_id);
  else if (hold !== undefined)
    await until(`${hold} for the message that waited (${name})`, async () =>
      jsonl(await host.file("events"))
        .slice(from)
        .find((event) => event.operation === hold && event.dispatchMessageId === sent.id)
    );
  const atTheCut = (await rows()).length;
  record(join(host.dir, "terminal-routes.jsonl"), { route: "busy-prompt", name, atTheCut });
  if (name === "no-kill") await relay.done(sent.delivery);
  else {
    assert.equal(
      atTheCut,
      hold === "after-confirmRow" ? 1 : 0,
      `The host was not at its step (${name})`
    );
    for (const { delivery } of all) relay.assertHeld(delivery);
  }
  await host.capture(`prompt-${name}-before-kill`);
  const floor = relay.deliveries.length;
  await restart(scenarios, host, busy);

  for (const { id, delivery } of all) {
    const completion = await scenarios.committed(host, delivery);
    assert.equal(completion.payload.outcome.kind, "conversation");
    if (name !== "no-kill") await relay.settled(host.id, id, floor);
    await relay.replay(delivery);
  }
  const shown = await rows();
  assert.deepEqual(
    shown.map((row) => rowText(row).startsWith("envoy:\n")),
    all.map(() => false),
    `The message did not show once each, as the person's own words (${name})`
  );
  await host.capture(`prompt-${name}-recovered`);
}

/** A person's message with a picture comes during a turn. A plugin can write no picture, so the message shows once, as its text. */
async function pictureInATurn(scenarios: Scenarios, host: Host): Promise<void> {
  const { model, relay } = scenarios;
  const marker = `HOST-RECORDS-TERMINAL-busy-picture-${randomUUID()}`;
  const words = `${marker}\n${await uploadPicture(scenarios)}`;
  const busy = await startBusyTurn(scenarios, host);
  const { id } = await relay.person(host.id, words, "steer");
  const delivery = await relay.delivery(host.id, id);
  if (takesPromptsInATurn(scenarios.rig.claudeVersion)) model.release(busy);
  const completion = await scenarios.committed(host, delivery);
  assert.equal(completion.payload.outcome.kind, "conversation");
  await relay.done(delivery);
  const texts = async (): Promise<string[]> =>
    matching(await host.stored("transcript"), host.id, marker).map(rowText);
  assert.deepEqual(await texts(), [words], "The message did not show once, as its own text");
  await host.capture("busy-picture-before-kill");
  await restart(scenarios, host, busy);
  await relay.done(await relay.deliverDirectly(host.id, delivery.data));
  assert.deepEqual(await texts(), [words], "The message showed again after a restart");
  record(join(host.dir, "terminal-routes.jsonl"), { route: "busy-picture", id });
  await host.capture("busy-picture-recovered");
}

export async function terminalRetained(scenarios: Scenarios, host: Host): Promise<void> {
  const stopWatch = scenarios.relay.watchTurns(host.id);
  try {
    await promptRoute(scenarios, host, "idle-asUser");
    if (takesPromptsInATurn(scenarios.rig.claudeVersion))
      for (const cut of PROMPT_CUTS) await busyPrompt(scenarios, host, cut);
    else for (const cut of BUSY_CUTS) await busyNote(scenarios, host, cut);
    await pictureInATurn(scenarios, host);
    await promptRoute(scenarios, host, "composer");
  } finally {
    stopWatch();
  }
}

export async function sourceCollisions(scenarios: Scenarios, host: Host): Promise<void> {
  const event = randomUUID();
  const first = `HOST-RECORDS-COLLISION-A-${randomUUID()}`;
  const second = `HOST-RECORDS-COLLISION-B-${randomUUID()}`;
  const third = `HOST-RECORDS-COLLISION-C-${randomUUID()}`;
  const base = {
    event_id: event,
    source_event_id: event,
    dedupe_key: `host-records-shared-${event}`,
  };
  await scenarios.relay.publish(host.id, first, { ...base, source_session: "sender-A" });
  await scenarios.shown(host, first);
  await scenarios.relay.publish(host.id, second, { ...base, source_session: "sender-A" });
  await scenarios.shown(host, second);
  await scenarios.relay.publish(host.id, third, { ...base, source_session: "sender-B" });
  await scenarios.shown(host, third);
  const floor = scenarios.relay.deliveries.length;
  await scenarios.relay.publish(host.id, first, { ...base, source_session: "sender-A" });
  await scenarios.relay.done(await scenarios.relay.delivery(host.id, first, floor));
  assert.equal(matching(await host.stored("transcript"), host.id, first).length, 1);
  const family = `HOST-RECORDS-SOURCE-FAMILY-${randomUUID()}`;
  await scenarios.relay.publish(host.id, family, {
    ...base,
    source: "github",
    source_session: undefined,
  });
  await scenarios.shown(host, family);
  const contentKey = `host-records-content-${randomUUID()}`;
  for (const name of ["content-key-a", "content-key-b"]) {
    const id = randomUUID();
    const words = `HOST-RECORDS-${name}-${randomUUID()}`;
    const since = scenarios.relay.deliveries.length;
    await scenarios.relay.publish(host.id, words, {
      event_id: id,
      source_event_id: id,
      dedupe_key: contentKey,
      source: "github",
      source_session: undefined,
    });
    await scenarios.shown(host, words);
    await scenarios.committed(host, await scenarios.relay.delivery(host.id, words, since));
    await scenarios.relay.done(await scenarios.relay.delivery(host.id, words, since));
  }
  await host.capture("source-sender-body-collisions");
}

/** Shows the session a message of another session with the ids of the event that Dispatch makes next, and returns the event id. */
export async function forgeNextEvent(scenarios: Scenarios, host: Host): Promise<string> {
  const { relay } = scenarios;
  const [sequence] = await host.dispatchSql(
    "select row_to_json(t) from (select last_value, is_called from public.events_id_seq) t"
  );
  assert(sequence, "Dispatch has no sequence of event ids");
  const next = Number(sequence.last_value) + (sequence.is_called ? 1 : 0);
  const eventId = `dispatch-${next}`;
  const words = `HOST-RECORDS-FORGED-BEFORE-DISPATCH-${randomUUID()}`;
  const floor = relay.deliveries.length;
  await relay.publish(host.id, words, {
    event_id: eventId,
    source: "agent",
    source_session: "unprivileged-session",
    source_event_id: String(next),
    dedupe_key: eventId,
    payload: words,
  });
  const delivery = await relay.delivery(host.id, words, floor);
  await scenarios.shown(host, words);
  await relay.done(delivery);
  return eventId;
}

export async function originCollision(scenarios: Scenarios, host: Host): Promise<void> {
  const issueKey = await scenarios.relay.ensureIssue("ORIG", "Origin authority proof");
  const topic = `notifications.dispatch.issue.ORIG.${issueKey}.>`;
  const done = await host.promptStarted(`HOST-RECORDS-FOLLOW:${topic}`);
  await until("the origin issue subscription", async () => {
    const interests = await scenarios.relay.get(scenarios.rig.listener, `/v1/interests/${host.id}`);
    return interests.topics?.includes(topic) ? true : undefined;
  });
  await done();
  const predictedEventId = await forgeNextEvent(scenarios, host);
  const genuineAfter = `HOST-RECORDS-DISPATCH-AFTER-FORGED-${randomUUID()}`;
  const commentFloor = scenarios.relay.deliveries.length;
  await scenarios.relay.commentIssue(issueKey, genuineAfter);
  const commentDelivery = await scenarios.relay.delivery(host.id, genuineAfter, commentFloor);
  assert.equal(
    JSON.parse(commentDelivery.data).event_id,
    predictedEventId,
    "The true Dispatch event did not claim the forged event_id"
  );
  await scenarios.shown(host, genuineAfter);
  await scenarios.relay.done(commentDelivery);
  await scenarios.relay.replay(commentDelivery, host.id);
  assert.equal(
    matching(await host.stored("transcript"), host.id, genuineAfter).length,
    1,
    "Same Dispatch event across topic and direct showed twice"
  );

  const genuine = `HOST-RECORDS-DISPATCH-ORIGIN-${randomUUID()}`;
  await scenarios.relay.person(host.id, genuine, "steer");
  const original = await scenarios.relay.delivery(host.id, genuine);
  await scenarios.shown(host, genuine);
  await scenarios.relay.done(original);
  const envelope = JSON.parse(original.data);
  const forged = `HOST-RECORDS-SESSION-ORIGIN-${randomUUID()}`;
  const malicious: Json = {
    ...envelope,
    source: "agent",
    source_session: "unprivileged-session",
    payload_summary: forged,
    payload: forged,
  };
  const floor = scenarios.relay.deliveries.length;
  await scenarios.relay.publish(host.id, forged, malicious);
  const copy = await scenarios.relay.delivery(host.id, forged, floor);
  await scenarios.shown(host, forged);
  await scenarios.relay.done(copy);
  await scenarios.relay.replay(original);
  assert.equal(matching(await host.stored("transcript"), host.id, genuine).length, 1);
  record(join(host.dir, "origin-verdict.jsonl"), {
    predictedEventId,
    genuineAfter,
    genuine,
    forged,
  });
  await host.capture("distinct-source-authority");
}
