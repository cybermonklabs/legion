import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { join } from "node:path";
import { PiHttpGate } from "./host-records-pi-doors";
import type { PiHost } from "./host-records-pi-host";
import { untilHeld, whileHeld } from "./host-records-pi-kill-in-save";
import { piTag, saysItMayBeARepeat } from "./host-records-pi-rows";
import type { PiScenarios } from "./host-records-pi-scenarios";
import { type Json, record, rowText, until } from "./host-records-runtime";

const AT_ONCE_MS = 15_000;
const STAYS_AWAY_MS = 3_000;
const QUIET_MS = 15_000;
const PIXEL =
  "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==";

interface Sent {
  readonly words: string;
  readonly delivery: Json;
}

/** What the driver finds of a message that the program was killed with. */
interface Killed extends Sent {
  readonly mark: string;
  readonly later: readonly Sent[];
}

const eventOf = ({ data }: Json): string => (JSON.parse(data) as Json).event_id;

/** Requires that each message shows once, and that exactly those of `repeated` say that they may be a repeat. */
async function shownOnce(
  scenarios: PiScenarios,
  host: PiHost,
  sent: readonly Sent[],
  repeated: readonly Sent[]
): Promise<void> {
  for (const each of sent) {
    const says = (await scenarios.rows(host, each.words)).map((row) =>
      saysItMayBeARepeat(rowText(row))
    );
    assert.deepEqual(
      says,
      [repeated.includes(each)],
      repeated.includes(each)
        ? "The message did not come once more with the line that it may be a repeat"
        : "A message that the agent never had did not come once and without that line"
    );
  }
}

/** Sends a message that asks for a counted tool call, and later mail behind it, and kills the program with the save held. */
async function killedWith(
  scenarios: PiScenarios,
  host: PiHost,
  from: "session" | "person",
  isNoted: boolean
): Promise<Killed> {
  const { relay, door } = scenarios;
  const mark = randomUUID();
  const words = piTag(`${isNoted ? "after" : "before"}-the-note-${from}`);
  const body = `${words} ${door.counted(mark)}`;
  const note = from === "person" ? "acceptance-attempt" : "hand-over";
  const hold = await host.holdSave(
    isNoted ? [words] : ["envoy-host-record", `"kind":"${note}"`]
  );
  return whileHeld(hold, async () => {
    if (from === "person") await relay.person(host.id, body);
    else await relay.agent(host.id, body);
    const delivery = await relay.delivery(host.id, words);
    await untilHeld(hold);
    if (isNoted)
      await until("the agent to make the tool call", () => (door.ran(mark) > 0 ? true : undefined));
    const later: Sent[] = [];
    for (const isPerson of [false, true]) {
      const behind = piTag(`behind-it-${isPerson ? "person" : "session"}`);
      later.push({ words: behind, delivery: await scenarios.send(host, behind, isPerson) });
    }
    await Bun.sleep(STAYS_AWAY_MS);
    assert.equal(
      door.ran(mark),
      isNoted ? 1 : 0,
      "The agent did not get the message exactly when the program had noted it"
    );
    for (const each of [{ delivery }, ...later]) relay.assertHeld(each.delivery);
    await host.kill();
    return { words, delivery, mark, later };
  });
}

/** Starts the program again, and requires the later mail to show as soon as the message itself does. */
async function followsAtOnce(
  scenarios: PiScenarios,
  host: PiHost,
  { words, later }: Killed
): Promise<Json> {
  await host.start(true);
  await scenarios.shown(host, words);
  const shownAt = Date.now();
  await until(
    "the later mail to show at once",
    async () => {
      for (const each of later)
        if ((await scenarios.rows(host, each.words)).length === 0) return undefined;
      return true;
    },
    AT_ONCE_MS
  );
  return { laterMs: Date.now() - shownAt };
}

async function killedAroundTheNote(
  scenarios: PiScenarios,
  dir: string,
  isNoted: boolean
): Promise<void> {
  const { relay, door } = scenarios;
  const host = scenarios.pi(dir, { storage: "sql", tools: ["bash"] });
  await host.start();
  for (const from of ["session", "person"] as const) {
    const killed = await killedWith(scenarios, host, from, isNoted);
    const { words, delivery, mark, later } = killed;
    assert.equal(
      (await scenarios.rows(host, words)).length,
      0,
      "PostgreSQL kept the message's line, so nothing was lost"
    );
    const journal = await host.journal();
    for (const each of isNoted ? later : [killed, ...later])
      assert(
        !journal.includes(eventOf(each.delivery)),
        "PostgreSQL kept a note of a message that the agent never had"
      );
    const ranAtKill = door.ran(mark);
    const floor = relay.deliveries.length;
    const times = await followsAtOnce(scenarios, host, killed);
    const sent = [killed, ...later];
    for (const each of sent) await relay.settled(host.id, each.words, floor);
    await Bun.sleep(QUIET_MS);
    record(join(dir, "around-the-note.jsonl"), {
      words,
      from,
      isNoted,
      ranAtKill,
      ran: door.ran(mark),
      ...times,
    });
    await shownOnce(scenarios, host, sent, isNoted ? [killed] : []);
    assert.equal(door.ran(mark), 1, "The agent did not do what the message asks for exactly once");
    for (const each of sent) await scenarios.again(host, each.delivery, each.words);
    await host.capture(`${from}-restarted`);
  }
}

/** The program is killed after it noted that it hands a message over, while the agent works on it and its line is not saved. */
export async function killedAfterTheNote(scenarios: PiScenarios, dir: string): Promise<void> {
  await killedAroundTheNote(scenarios, dir, true);
}

/** The program is killed while it still saves its note, so the agent has not got the message. */
export async function killedBeforeTheNote(scenarios: PiScenarios, dir: string): Promise<void> {
  await killedAroundTheNote(scenarios, dir, false);
}

/** Uploads a small picture to the scratch Dispatch, and returns the words that show it in a message. */
async function uploadedPicture({ relay, rig }: PiScenarios): Promise<string> {
  const issue = await relay.ensureIssue("PICT", "A picture that loads slowly");
  const name = `pixel-${randomUUID()}.png`;
  const form = new FormData();
  form.set("name", name);
  form.set("file", new File([Buffer.from(PIXEL, "base64")], name, { type: "image/png" }));
  const answer = await fetch(`${rig.dispatch}/api/v1/issues/${issue}/artifacts`, {
    method: "POST",
    headers: { "X-Dispatch-User": "host-records-proof" },
    body: form,
    signal: AbortSignal.timeout(30_000),
  });
  const body = await answer.text();
  assert(answer.ok, `The picture's upload: HTTP ${answer.status}: ${body}`);
  const { artifact, version } = JSON.parse(body) as Json;
  return `![pixel](dispatch://${issue}/artifact/${artifact.slug}@v${version.number})`;
}

/** The program is killed while the picture of a person's message loads, so the agent has not got the message that is noted. */
export async function killedWhileAPictureLoads(scenarios: PiScenarios, dir: string): Promise<void> {
  const { relay, rig, door } = scenarios;
  const gate = new PiHttpGate(rig.dispatch, join(dir, "route-to-dispatch.jsonl"));
  const host = scenarios.pi(dir);
  host.dispatch = gate.url;
  await host.start();
  const words = piTag("with-a-picture");
  const picture = await uploadedPicture(scenarios);
  gate.hold(/\/artifacts\//);
  let sent: Awaited<ReturnType<PiScenarios["personMail"]>>;
  try {
    sent = await scenarios.personMail(host, `${words}\n\n${picture}`, "steer", words);
    await until("the program to ask for the picture", () =>
      gate.calls.some(({ held }) => held === true) ? true : undefined
    );
    await Bun.sleep(STAYS_AWAY_MS);
    assert.equal(door.requests(words).length, 0, "The agent got the message before its picture");
    assert.equal((await scenarios.rows(host, words)).length, 0, "The message showed too early");
    const { message } = await relay.messageThread(sent.id);
    assert(
      message.deliveries.some((each: Json) => each.accepted_at !== null),
      "The program loads the picture of a message that Dispatch has not given it"
    );
    relay.assertHeld(sent.delivery);
    await host.kill();
  } finally {
    gate.release();
  }
  const floor = relay.deliveries.length;
  await host.start(true);
  await scenarios.shown(host, words);
  await relay.settled(host.id, words, floor);
  await until("the agent to read the message", () =>
    door.requests(words).length > 0 ? true : undefined
  );
  const killed = { words, delivery: sent.delivery };
  await shownOnce(scenarios, host, [killed], [killed]);
  await scenarios.again(host, killed.delivery, words);
}
