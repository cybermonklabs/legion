import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import {
  appendFileSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { join } from "node:path";
import { delayedPerson, firstRowOnly, goBack, queueRefused } from "./host-records-codex-captures";
import {
  CodexHost,
  type CodexInstall,
  type CodexMode,
  marker,
  prepareCodex,
} from "./host-records-codex-host";
import { CodexModel } from "./host-records-codex-model";
import { backUpStream, restoreStream } from "./host-records-codex-nats";
import type { ShownRow } from "./host-records-codex-rollout";
import {
  databaseRestore,
  expiryLosses,
  follows,
  forkedCards,
  legacyTakeover,
  newSession,
  originCollision,
  quotedNative,
  reconnectLosses,
  recordDeleted,
  returned,
  unreadMail,
} from "./host-records-codex-transitions";
import type { Rig } from "./host-records-host";
import type { Schedule, Selection } from "./host-records-options";
import { outageLine } from "./host-records-outage-line";
import type { Relay } from "./host-records-relay-wire";
import { roleMessage } from "./host-records-role";
import {
  cannotOpen,
  chaos,
  cloneLines,
  copies,
  damaged,
  forgedCards,
  lastCard,
  type Probe,
  takeoverScale,
} from "./host-records-tester";
import { type Json, Refusal, record, until } from "./host-records-runtime";

export type CodexContext = {
  rig: Rig;
  relay: Relay;
  selection: Selection;
  evidence: string;
  stackCommand: (operation: string) => Promise<void>;
};
export type Sort = "card" | "person";
export type Sent = { words: string; delivery: Json; id: string };

const HOUR_MS = 60 * 60 * 1000;

export function names(identity: Json | undefined, delivery: Json): boolean {
  if (identity === undefined) return false;
  const envelope = JSON.parse(delivery.data);
  if (identity.source !== envelope.source) return false;
  if (identity.person) return delivery.data.includes(identity.person.id);
  if (identity.eventId !== envelope.event_id) return false;
  return (
    identity.source !== "agent" ||
    ((identity.sender === undefined || identity.sender === envelope.source_session) &&
      (identity.words === undefined || identity.words === envelope.payload_summary))
  );
}

export async function openCodexScenarios(context: CodexContext): Promise<CodexScenarios> {
  return new CodexScenarios(context, await prepareCodex(context.rig, context.selection.base));
}

export class CodexScenarios {
  readonly rig: Rig;
  readonly relay: Relay;
  readonly model: CodexModel;
  private readonly hosts: CodexHost[] = [];
  constructor(
    readonly context: CodexContext,
    readonly install: CodexInstall
  ) {
    this.rig = context.rig;
    this.relay = context.relay;
    this.model = new CodexModel(join(context.evidence, "codex-model-requests.jsonl"));
    writeFileSync(join(context.evidence, "codex-pins.json"), JSON.stringify(install, null, 2));
  }
  host(
    dir: string,
    mode: CodexMode = "no-daemon",
    parent?: CodexHost,
    natsUrl?: string
  ): CodexHost {
    const host = new CodexHost(this.relay, this.install, this.model, dir, mode, parent, natsUrl);
    this.hosts.push(host);
    return host;
  }
  async started(dir: string, mode: CodexMode = "no-daemon"): Promise<CodexHost> {
    const host = this.host(dir, mode);
    await host.start();
    return host;
  }
  async shown(host: CodexHost, words: string, expected = 1, ms = 120_000): Promise<ShownRow[]> {
    return until(
      `${expected} rows for ${words}`,
      () => {
        const rows = host.shown(words);
        assert(
          rows.length <= expected,
          `A message showed ${rows.length} times, expected ${expected}: ${words}`
        );
        return rows.length === expected ? rows : undefined;
      },
      ms
    );
  }
  completions(host: CodexHost, delivery: Json): Json[] {
    return host
      .records()
      .filter((row) => row.kind === "completion" && names(row.payload.identity, delivery));
  }
  async committed(host: CodexHost, delivery: Json): Promise<Json> {
    return until(
      "the host's completion record",
      () => {
        const found = this.completions(host, delivery);
        assert(found.length <= 1, "A message has two completion records");
        return found[0];
      },
      120_000
    );
  }
  async settled(host: CodexHost, words: string, since = 0, ms = 120_000): Promise<Json> {
    return until(
      `a done answer for ${words}`,
      () => {
        if (this.relay.failure) throw this.relay.failure;
        return this.relay.deliveries
          .slice(since)
          .find(
            (row) =>
              row.session === host.id &&
              row.data.includes(words) &&
              this.relay.answers(row).some(({ data }) => data === "done")
          );
      },
      ms
    );
  }
  async send(
    host: CodexHost,
    words: string,
    sort: Sort = "card",
    additions: Json = {},
    text = ""
  ): Promise<Sent> {
    const since = this.relay.deliveries.length;
    const body = `${words}${text}`;
    const id =
      sort === "person"
        ? (await this.relay.person(host.id, body)).id
        : (await this.relay.publish(host.id, body, additions)).envelope.event_id;
    return { words, id, delivery: await this.relay.delivery(host.id, words, since) };
  }
  async handled(
    host: CodexHost,
    words: string,
    sort: Sort = "card",
    additions: Json = {},
    text = ""
  ): Promise<Sent> {
    const sent = await this.send(host, words, sort, additions, text);
    await this.shown(host, words);
    await this.committed(host, sent.delivery);
    await this.settled(host, words);
    await host.idle();
    return sent;
  }
  async repeated(
    host: CodexHost,
    sent: Pick<Sent, "words" | "delivery">,
    expected = 1
  ): Promise<void> {
    const since = this.relay.deliveries.length;
    await this.relay.replay(sent.delivery, host.id);
    await this.relay.done(await this.relay.delivery(host.id, sent.words, since));
    await host.idle();
    assert.equal(
      host.shown(sent.words).length,
      expected,
      `A repeat at a new sequence changed the rows of ${sent.words}`
    );
  }
  async handed(host: CodexHost, data: string, words: string, expected: number): Promise<void> {
    const since = this.relay.deliveries.length;
    await this.relay.deliverDirectly(host.id, data);
    await this.settled(host, words, since);
    await host.idle();
    await this.shown(host, words, expected);
  }
  async boundary(host: CodexHost, operation: string, from: number, delivery: Json): Promise<Json> {
    return until(
      `the host's ${operation} boundary`,
      () =>
        host
          .events()
          .slice(from)
          .find((event) => event.operation === operation && names(event.identity, delivery)),
      120_000
    );
  }
  async busyWithTool(host: CodexHost, seconds: number): Promise<string> {
    const id = randomUUID();
    await host.type(`HOST-RECORDS-TOOL:${id}:${seconds}`);
    await until("the real tool call to start", () =>
      host
        .rollouts()
        .some(({ rows }) =>
          rows.some(
            ({ row }) =>
              row.payload?.type === "function_call" && row.payload.call_id === `call_${id}`
          )
        )
        ? true
        : undefined
    );
    return id;
  }
  async crash(
    host: CodexHost,
    operation: "findRow" | "after-confirmRow" | "after-append",
    sort: Sort = "card",
    route: "queue" | "hook" = "queue",
    text = ""
  ): Promise<Sent> {
    const words = marker(`${operation}-${sort}-${route}`);
    const from = host.events().length;
    const firstHold = operation === "findRow" ? "findRow" : "after-confirmRow";
    if (route === "hook") await this.busyWithTool(host, 8);
    host.control(firstHold);
    const sent = await this.send(host, words, sort, {}, text);
    await this.boundary(host, firstHold, from, sent.delivery);
    if (operation === "after-append") {
      host.control(operation);
      await until(
        "the completion before its answer",
        () => this.completions(host, sent.delivery)[0]
      );
      await until("the host's after-append boundary", () =>
        host
          .events()
          .slice(from)
          .findLast(
            (event) => event.operation === operation && names(event.identity, sent.delivery)
          )
      );
    }
    const rows = host.shown(words);
    assert.equal(
      rows.length,
      operation === "findRow" ? 0 : 1,
      `The host was not at its ${operation} boundary`
    );
    if (rows[0])
      assert.equal(
        rows[0].route,
        route === "hook" ? "hook" : "user",
        `The message took the ${rows[0].route} route`
      );
    assert.equal(
      this.completions(host, sent.delivery).length,
      operation === "after-append" ? 1 : 0,
      `The record did not match the ${operation} boundary`
    );
    this.relay.assertHeld(sent.delivery);
    await host.capture(`${words}-before-kill`);
    await host.kill();
    host.clearControl();
    await host.resume();
    await this.shown(host, words);
    await this.committed(host, sent.delivery);
    await host.idle();
    await this.repeated(host, { words, delivery: sent.delivery });
    await host.capture(`${words}-recovered`);
    return sent;
  }
  private async afterAnswer(host: CodexHost): Promise<void> {
    const card = await this.handled(host, marker("answered-card"));
    const person = await this.handled(host, marker("answered-person"), "person");
    await host.capture("answered");
    await host.kill();
    await host.resume();
    for (const sent of [card, person]) {
      await this.repeated(host, sent);
      await this.handed(host, sent.delivery.data, sent.words, 1);
    }
  }
  private async outage(
    host: CodexHost,
    operation: "read" | "findRow" | "confirmRow"
  ): Promise<void> {
    const exposed = operation === "confirmRow";
    const from = host.events().length;
    host.control(operation, "unavailable");
    const first = await this.send(host, marker(`outage-${operation}`));
    await until(`the unavailable ${operation}`, () =>
      host
        .events()
        .slice(from)
        .find((event) => event.operation === operation)
    );
    const later = await this.send(host, marker("outage-later-mail"));
    for (const end = Date.now() + 65_000; Date.now() < end; await Bun.sleep(250)) {
      this.relay.assertHeld(first.delivery);
      this.relay.assertHeld(later.delivery);
      assert(
        host.shown(first.words).length <= (exposed ? 1 : 0),
        "The outage showed the message again, or before its record could be read"
      );
      if (!exposed)
        assert.equal(
          host.shown(later.words).length,
          0,
          "Later mail showed while the records gave no answer"
        );
    }
    assert(
      this.relay.answers(first.delivery).some(({ data }) => data === "progress"),
      "The held message sent no progress"
    );
    await host.capture("outage-held");
    host.clearControl();
    for (const sent of [first, later]) {
      await this.shown(host, sent.words);
      await this.committed(host, sent.delivery);
      await this.relay.done(sent.delivery);
    }
    await host.idle();
    for (const sent of [first, later]) await this.repeated(host, sent);
    await host.capture("outage-recovered");
  }
  private async burst(host: CodexHost): Promise<void> {
    const tool = await this.busyWithTool(host, 9);
    const words = Array.from({ length: 16 }, (_, index) =>
      marker(`burst-${String(index).padStart(2, "0")}`)
    );
    const burst: Sent[] = [];
    for (const each of words) burst.push(await this.send(host, each));
    assert(
      !host
        .rollouts()
        .some(({ rows }) =>
          rows.some(
            ({ row }) =>
              row.payload?.type === "function_call_output" && row.payload.call_id === `call_${tool}`
          )
        ),
      "The tool ended before the whole burst came, so this run shows no burst"
    );
    for (const sent of burst) {
      await this.shown(host, sent.words);
      await this.committed(host, sent.delivery);
      await this.relay.done(sent.delivery);
    }
    const text = host
      .shown("HOST-RECORDS-burst-")
      .map((row) => row.text)
      .join("\n");
    const places = words.map((each) => text.indexOf(each));
    assert.deepEqual(
      places,
      places.toSorted((left, right) => left - right),
      "The burst showed out of its stored order"
    );
    const next = this.model.requests.find(({ whole }) => whole.includes(`finished-${tool}`));
    assert(
      next && words.every((each) => next.whole.includes(each)),
      "The agent's next step did not hold the whole burst"
    );
    await host.capture("burst-16");
  }
  private async collisions(host: CodexHost): Promise<void> {
    const event = randomUUID();
    const shared = {
      event_id: event,
      source_event_id: event,
      dedupe_key: `host-records-shared-${event}`,
    };
    const first = await this.handled(host, marker("sender-a"), "card", {
      ...shared,
      source_session: "sender-a",
    });
    await this.handled(host, marker("sender-a-other-words"), "card", {
      ...shared,
      source_session: "sender-a",
    });
    const twin = await this.send(host, first.words, "card", {
      ...shared,
      source_session: "sender-b",
    });
    await this.shown(host, first.words, 2);
    await this.committed(host, twin.delivery);
    await this.relay.done(twin.delivery);
    await this.handled(host, marker("github"), "card", {
      ...shared,
      source: "github",
      source_session: undefined,
    });
    for (const sent of [first, twin]) await this.repeated(host, sent, 2);
    const content = `host-records-content-${randomUUID()}`;
    for (const name of ["one-content-key-a", "one-content-key-b"]) {
      const id = randomUUID();
      await this.handled(host, marker(name), "card", {
        event_id: id,
        source_event_id: id,
        dedupe_key: content,
        source: "github",
        source_session: undefined,
      });
    }
    const topic = `notifications.team.host-records-${randomUUID()}`;
    await host.follow(topic);
    const both = randomUUID();
    const words = marker("topic-and-session");
    const envelope = {
      event_id: both,
      source_event_id: both,
      dedupe_key: `host-records-${both}`,
      source: "github",
      source_session: undefined,
      topic,
    };
    await this.relay.publish(host.id, words, envelope, topic);
    await this.relay.publish(host.id, words, envelope);
    await until("both routes of the one event to be answered", () =>
      this.relay.deliveries.filter(
        (row) =>
          row.session === host.id &&
          row.data.includes(words) &&
          this.relay.answers(row).some(({ data }) => data === "done")
      ).length === 2
        ? true
        : undefined
    );
    await this.shown(host, words);
    await host.capture("collisions");
  }
  private age(host: CodexHost, messageId: string, hours: number): void {
    let aged = 0;
    const rows = host.records().map((row) => {
      if (row.kind !== "completion" || row.payload.identity.person?.id !== messageId) return row;
      const { effect } = row.payload.outcome;
      assert(effect?.confirmedAt, "The person's completion names no confirmed row");
      aged += 1;
      return {
        ...row,
        recordedAt: row.recordedAt - hours * HOUR_MS,
        payload: {
          ...row.payload,
          outcome: {
            ...row.payload.outcome,
            effect: { ...effect, confirmedAt: effect.confirmedAt - hours * HOUR_MS },
          },
        },
      };
    });
    assert.equal(aged, 1);
    writeFileSync(host.recordsPath, rows.map((row) => `${JSON.stringify(row)}\n`).join(""));
    record(join(host.dir, "aged-records.jsonl"), { at: Date.now(), messageId, hours });
  }
  private async laterAttempts(host: CodexHost): Promise<void> {
    const early = await this.handled(host, marker("retry-at-71h"), "person");
    const late = await this.handled(host, marker("retry-at-73h"), "person");
    await host.kill();
    this.age(host, early.id, 71);
    this.age(host, late.id, 73);
    await host.resume();
    for (const [sent, expected] of [
      [early, 1],
      [late, 2],
    ] as const) {
      const { attempt } = await this.relay.retryPerson(sent.id);
      await this.handed(
        host,
        this.relay.laterAttempt(sent.delivery.data, attempt),
        sent.words,
        expected
      );
    }
    await host.capture("later-attempts");
  }
  private async manyRecords(host: CodexHost): Promise<void> {
    const first = await this.handled(host, marker("before-20000-records"));
    await host.kill();
    const [template] = this.completions(host, first.delivery);
    assert(template);
    const { identity } = template.payload;
    const filler = Array.from({ length: 20_001 }, () => {
      const id = randomUUID();
      return `${JSON.stringify({ ...template, id: randomUUID(), recordedAt: Date.now(), payload: { ...template.payload, identity: { ...identity, eventId: id, ...(identity.sourceEventId ? { sourceEventId: id } : {}), ...(identity.dedupeKey ? { dedupeKey: `host-records-${id}` } : {}) } } })}\n`;
    });
    appendFileSync(host.recordsPath, filler.join(""));
    host.hideCard(first.id);
    await host.resume();
    assert(host.records().filter((row) => row.kind === "completion").length > 20_000);
    await this.repeated(host, first);
    await this.handed(host, first.delivery.data, first.words, 1);
    const after = await this.handled(host, marker("after-20000-records"));
    await this.repeated(host, after);
    record(join(host.dir, "record-count.jsonl"), {
      at: Date.now(),
      records: host.records().length,
      fillerWrittenByDriver: filler.length,
    });
  }
  private async natsRestore(host: CodexHost): Promise<void> {
    const words = marker("in-the-backup");
    const from = host.events().length;
    host.control("after-confirmRow");
    const { ack, envelope } = await this.relay.publish(host.id, words);
    const delivery = await this.relay.delivery(host.id, words);
    await this.boundary(host, "after-confirmRow", from, delivery);
    const backup = await backUpStream(this.relay.connection, ack.stream);
    host.clearControl();
    await this.committed(host, delivery);
    await this.relay.done(delivery);
    const lost: Sent[] = [];
    for (const name of ["first", "second", "third", "fourth"])
      lost.push(await this.handled(host, marker(`lost-${name}`)));
    await host.kill();
    const since = this.relay.deliveries.length;
    await this.context.stackCommand("listener-stop");
    const restored = await restoreStream(this.relay.connection, backup);
    await this.context.stackCommand("listener-start");
    await host.resume();
    const fresh = await this.handled(host, marker("after-the-restore"));
    const sequence = (sent: { delivery: Json }): number =>
      Number([sent.delivery.headers["Envoy-Stream-Seq"]].flat()[0]);
    const again = this.relay.deliveries
      .slice(since)
      .filter((row) => row.session === host.id && row.data.includes(words));
    record(join(host.dir, "nats-restore.jsonl"), {
      at: Date.now(),
      stream: ack.stream,
      sequence: ack.seq,
      eventId: envelope.event_id,
      backup: backup.state,
      restored: restored.state,
      deliveredAgain: again.length,
      lost: lost.map(sequence),
      fresh: sequence(fresh),
    });
    assert(again.length > 0, "The restored stream did not deliver the unanswered message again");
    assert(
      sequence(fresh) <= Math.max(...lost.map(sequence)),
      "The restored stream reused no sequence of a handled message, so this run proves nothing about sequences"
    );
    for (const sent of [{ words, delivery }, ...lost])
      await this.handed(host, sent.delivery.data, sent.words, 1);
    assert.equal(host.shown(fresh.words).length, 1);
    await host.capture("nats-restored");
  }
  private async outageLine(host: CodexHost): Promise<void> {
    await outageLine({
      stack: this.context.stackCommand,
      handle: async (label) => (await this.handled(host, marker(label))).words,
      restart: async () => {
        await host.kill();
        await host.resume();
      },
      lines: async () => host.waitingItems(),
      shown: (words) => this.shown(host, words),
      records: async () => host.records(),
      requests: () => this.model.requests,
    });
    await host.capture("outage-line");
  }
  private async sideQuestion(host: CodexHost): Promise<void> {
    const asked = (id: string) =>
      this.model.requests.filter(({ latest }) => latest.includes(`HOST-RECORDS-SIDE:${id}`)).length;
    const answers = async (message: string, id: string) =>
      JSON.stringify(await this.relay.messageThread(message)).split(
        `HOST-RECORDS-SIDE-ANSWER-${id}`
      ).length - 1;
    const answered = randomUUID();
    const question = `HOST-RECORDS-SIDE:${answered}`;
    const { id } = await this.relay.person(host.id, question, "btw");
    const delivery = await this.relay.delivery(host.id, question);
    await until(
      "the side question's answer on Dispatch",
      async () => ((await answers(id, answered)) > 0 ? true : undefined),
      120_000
    );
    await this.relay.done(delivery);
    const posted = await answers(id, answered);
    await this.repeated(host, { words: question, delivery }, 0);
    await host.kill();
    await host.resume();
    await this.handed(host, delivery.data, question, 0);
    assert.equal(asked(answered), 1, "A repeat asked the side question again");
    assert.equal(await answers(id, answered), posted, "A repeat answered the side question again");

    const cut = randomUUID();
    const late = `HOST-RECORDS-SIDE:${cut}`;
    this.model.hold(late);
    const cutMessage = await this.relay.person(host.id, late, "btw");
    await this.relay.delivery(host.id, late);
    await until("the side question to reach the model", () =>
      asked(cut) === 1 ? true : undefined
    );
    await host.kill();
    this.model.release(late);
    const since = this.relay.deliveries.length;
    await host.resume();
    await this.settled(host, late, since);
    assert.equal(host.shown(late).length, 0, "A late side question showed in the conversation");
    assert.equal(asked(cut), 1, "A late side question was asked again after the kill");
    assert.equal(
      await answers(cutMessage.id, cut),
      0,
      "A side question that the kill cut was answered"
    );

    const command = `/host-records-${randomUUID()}`;
    const refused = await this.relay.person(host.id, command);
    const commandDelivery = await this.relay.delivery(host.id, command);
    const refusals = async () =>
      JSON.stringify(await this.relay.messageThread(refused.id)).split(
        "runs only the commands typed at its own terminal"
      ).length - 1;
    await until("the command's refusal on Dispatch", async () =>
      (await refusals()) > 0 ? true : undefined
    );
    const told = await refusals();
    await host.kill();
    await host.resume();
    await this.handed(host, commandDelivery.data, command, 0);
    assert.equal(await refusals(), told, "A repeat refused the command again");
    await host.capture("side-questions");
  }
  private async inMode(dir: string, mode: CodexMode): Promise<void> {
    const host = await this.started(dir, mode);
    await this.crash(host, "after-confirmRow", "card");
    await this.crash(host, "after-confirmRow", "person");
    await this.crash(host, "after-append", "person", "hook");
  }
  async run(schedule: Schedule, dir: string): Promise<void> {
    mkdirSync(dir, { recursive: true });
    const from = this.hosts.length;
    try {
      switch (`${schedule.case}/${schedule.name}`) {
        case "conformance/store-unavailable":
        case "outage/before-admission":
          await this.outage(await this.started(dir), "read");
          break;
        case "conformance/read-failure":
          await this.outage(await this.started(dir), "findRow");
          break;
        case "outage/after-exposure":
          await this.outage(await this.started(dir), "confirmRow");
          break;
        case "conformance/effect-before-record":
          await this.crash(await this.started(dir), "after-confirmRow");
          break;
        case "handled/effect-before-record": {
          const host = await this.started(dir);
          await this.crash(host, "after-confirmRow", "card");
          await this.crash(host, "after-confirmRow", "person");
          break;
        }
        case "handled/record-before-answer": {
          const host = await this.started(dir);
          await this.crash(host, "after-append", "card");
          await this.crash(host, "after-append", "person");
          break;
        }
        case "handled/before-effect": {
          const host = await this.started(dir);
          await this.crash(host, "findRow", "card");
          await this.crash(host, "findRow", "person");
          break;
        }
        case "handled/hook-context": {
          const host = await this.started(dir);
          await this.crash(host, "after-confirmRow", "card", "hook");
          await this.crash(host, "after-confirmRow", "person", "hook");
          break;
        }
        case "handled/spilled-message": {
          const host = await this.started(dir);
          const long = Array.from({ length: 5 }, () => "long words ".repeat(2_200)).join("\n\n");
          for (const sort of ["card", "person"] as const)
            await this.crash(host, "after-confirmRow", sort, "queue", `\n\n${long}`);
          assert(
            readdirSync(join(host.stateDir, "codex-long-messages")).length > 0,
            "No message was long enough to be saved in a file"
          );
          break;
        }
        case "handled/after-answer":
          await this.afterAnswer(await this.started(dir));
          break;
        case "handled/shared-server":
          await this.inMode(dir, "shared");
          break;
        case "handled/custom-endpoint":
          await this.inMode(dir, "custom");
          break;
        case "handled/burst-admission":
          await this.burst(await this.started(dir));
          break;
        case "handled/source-collisions":
          await this.collisions(await this.started(dir));
          break;
        case "handled/later-attempts":
          await this.laterAttempts(await this.started(dir));
          break;
        case "handled/over-20000-records":
          await this.manyRecords(await this.started(dir));
          break;
        case "handled/nats-restore":
          await this.natsRestore(await this.started(dir));
          break;
        case "handled/outage-line":
          await this.outageLine(await this.started(dir));
          break;
        case "handled/side-question":
          await this.sideQuestion(await this.started(dir));
          break;
        case "handled/codex-delayed-person":
          await delayedPerson(this, dir);
          break;
        case "handled/codex-first-row-only":
          await firstRowOnly(this, dir);
          break;
        case "handled/codex-queue-refused":
          await queueRefused(this, dir);
          break;
        case "handled/codex-go-back":
          await goBack(this, dir);
          break;
        case "upgrade/legacy-takeover":
          await legacyTakeover(this, dir);
          break;
        case "upgrade/return-and-back":
          await returned(this, dir);
          break;
        case "lost-record/marked-card-fork":
          await forkedCards(this, dir);
          break;
        case "lost-record/record-deleted":
          await recordDeleted(this, dir);
          break;
        case "lost-record/quoted-native-line":
          await quotedNative(this, dir);
          break;
        case "follows/restart-backlog":
          await follows(this, dir);
          break;
        case "follows/new-session":
          await newSession(this, dir);
          break;
        case "follows/role-message": {
          const host = await this.started(dir);
          await roleMessage(
            host,
            this.relay,
            this.rig.listener,
            () => host.resume(),
            async (of, words) => {
              const rows = await this.shown(of, words);
              await of.idle();
              return rows;
            }
          );
          break;
        }
        case "origin/session-dispatch-collision":
          await originCollision(this, dir);
          break;
        case "expiry/two-losses-quiet-control":
          await expiryLosses(this, dir);
          break;
        case "expiry/reconnect-losses":
          await reconnectLosses(this, dir);
          break;
        case "expiry/unread-losses":
          await unreadMail(this, dir);
          break;
        case "event-restore/database-restore":
          await databaseRestore(this, dir);
          break;
        case "handled/tester-chaos": {
          const host = await this.started(dir);
          const probe = this.probe(host);
          probe.topic = `notifications.team.host-records-chaos-${randomUUID()}`;
          await host.follow(probe.topic);
          await chaos(probe, 6, ["session", "topic", "steer", "session"]);
          break;
        }
        case "upgrade/tester-scale": {
          assert(this.install.base, "upgrade/tester-scale needs --base");
          const host = this.host(dir);
          await host.start(this.install.base);
          const words = marker("an-old-card");
          const sent = await this.send(host, words);
          await this.shown(host, words);
          await this.relay.done(sent.delivery);
          await host.idle();
          let build = "base";
          const path = (): string => host.rollouts().at(-1)!.path;
          await takeoverScale(
            {
              ...this.probe(host),
              startOn: async (next) => {
                if (next !== build) await host.installPlugin(this.install.head, "upgrade");
                build = next;
                await host.resume(false);
              },
              readTranscript: async () => readFileSync(path(), "utf8"),
              writeTranscript: async (raw) => writeFileSync(path(), raw),
            },
            { words, delivery: sent.delivery },
            cloneLines(words, sent.id, (line) => line.includes(words), false)
          );
          break;
        }
        case "handled/tester-cannot-open": {
          const host = await this.started(dir);
          await cannotOpen(
            {
              ...this.probe(host),
              startQuietly: () => host.resume(false),
              said: async () =>
                host
                  .rollouts()
                  .map(({ path }) => readFileSync(path, "utf8"))
                  .join(""),
              registry: async () =>
                (await fetch(`${this.rig.listener}/v1/registry/${host.id}`)).status,
            },
            () =>
              writeFileSync(
                host.recordsPath,
                readFileSync(host.recordsPath, "utf8").replace(/\n/, "\n#\n")
              ),
            () =>
              writeFileSync(
                host.recordsPath,
                readFileSync(host.recordsPath, "utf8").replace("\n#\n", "\n")
              )
          );
          break;
        }
        case "handled/tester-copies":
          await copies(this.probe(await this.started(dir)));
          break;
        case "handled/tester-damaged":
          await damaged(this.probe(await this.started(dir)));
          break;
        case "handled/tester-forged": {
          const host = await this.started(dir);
          await forgedCards(
            this.probe(host),
            async () => rmSync(host.recordsPath, { force: true }),
            async () => {
              const { words } = await this.handled(host, marker("a-card-to-copy"));
              const raw = host
                .rollouts()
                .flatMap(({ rows }) => rows.map(({ row }) => JSON.stringify(row)))
                .join("\n");
              return lastCard(`${raw}\n`, words);
            }
          );
          break;
        }
        default:
          throw new Refusal(`No Codex implementation for ${schedule.case}/${schedule.name}`);
      }
    } finally {
      for (const host of this.hosts.slice(from)) if (host.active) await host.capture("final");
    }
  }
  probe(host: CodexHost): Probe {
    return {
      relay: this.relay,
      dir: host.dir,
      id: host.id,
      kill: async () => {
        await host.kill();
        host.clearControl();
      },
      start: () => host.resume(),
      rows: async (words) => host.shown(words).length,
      records: host.recordsPath,
      settle: () => host.idle(),
    };
  }
  async close(): Promise<void> {
    for (const host of this.hosts.splice(0).reverse()) await host.dispose();
  }
  stop(): void {
    this.model.stop();
  }
}
