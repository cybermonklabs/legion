import assert from "node:assert/strict";
import { codexEndsWithUnreadMail, codexGapsOnNative, codexLosesAProject, codexLosesItsRecord, codexResumesUnknownToEnvoy, codexMovesThereAndBack, codexMovesThreeTimes, codexWritesToARole, codexOriginOnNative, codexQuietCards, codexStopsOnNative } from "./host-records-codex-native-checks";
import { randomUUID } from "node:crypto";
import { appendFileSync, mkdirSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { renderInbound } from "../../../packages/envoy-client/src/delivery";
import { frameIdentity } from "../../../packages/envoy-client/src/host/frame-identity";
import { runAnswers } from "./host-records-answers";
import { codexSessions } from "./host-records-codex-answers";
import { delayedPerson, firstRowOnly, goBack, queueRefused } from "./host-records-codex-captures";
import {
  CodexHost,
  type CodexInstall,
  type CodexMode,
  marker,
  prepareCodex,
} from "./host-records-codex-host";
import {
  codexCorrectedWords,
  codexKilledAfterTheHook,
  codexKilledAtTheTake,
  codexLateWhileDispatchIsAway,
  codexOtherModeAfterTheUpgrade,
  codexRetryWithItsOwnKey,
} from "./host-records-codex-later-copies";
import { codexEarlyReturn, codexEarlyReturnResumeOnly, codexEarlyReturnMissingRecords } from "./host-records-early-return";
import { codexDroppedHook } from "./host-records-codex-dropped-hook";
import { codexKilledOnceTheHookHandedOver } from "./host-records-codex-killed-after-hook";
import { codexReplayInodeFollows, codexNatsPersonAndTopic } from "./host-records-codex-follow-restore";
import { codexQueuedOrder, codexRetryAfter72h } from "./host-records-codex-review-orders";
import { isAnsweredRow, isAskedRow, requireNoScriptFault } from "./host-records-codex-code-mode";
import { codexCodeMode } from "./host-records-codex-code-mode-cases";
import { codexCutOffTurn } from "./host-records-codex-cut-off";
import { codexLeftInAnOutage } from "./host-records-codex-left-outage";
import { codexLostControllerLane } from "./host-records-codex-lost-lane";
import {
  codexForkTopics,
  codexForkTopicsSaveBeforeRegister,
  codexForkTopicsNewProcess,
  codexLoadedForkResume,
  codexLoadedNewResume,
} from "./host-records-codex-fork-topics";
import { codexTornSentUpgrade, codexTornSentReturnAndBack } from "./host-records-codex-torn-sent-upgrade";
import { codexNewThreadRoleHeld, codexNewThreadRoleAbsent } from "./host-records-codex-role-new";
import {
  codexNewThreadRoleMovedKill,
  codexNewThreadRolePerson,
  codexNewThreadRoleWaiting,
} from "./host-records-codex-moved-mail";
import {
  codexPodQueueOfAThreadThatWent,
  codexQueueHistoryUnreadableOnce,
  codexResumeHookCut,
  codexResumeSharedTopic,
  codexToolsAfterNew,
  codexSourceEventUnderAnotherEnvelope,
  codexWorkerKilledBeforeTheAdd,
  codexLegionRoleStays,
  codexWorkerPluginRestart,
} from "./host-records-codex-review-cases";
import { codexLoadedRoleResume, codexRoleResumeWithALateServer, codexRoleResumeWithAnEarlyServer } from "./host-records-codex-role-resume";
import { codexOlderSessionRunsOnElsewhere } from "./host-records-codex-two-terminals";
import { CodexModel } from "./host-records-codex-model";
import { backUpStream, restoreStream } from "./host-records-codex-nats";
import { runClosed } from "./host-records-codex-closed";
import { podRun } from "./host-records-codex-pod";
import { freeze, signal } from "./host-records-codex-process";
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
  upgradedWithoutRecord,
} from "./host-records-codex-transitions";
import type { Rig } from "./host-records-host";
import { type CutSession, killedAtTheRow } from "./host-records-kill-at-the-row";
import { type LineSession, lineStopsNothing } from "./host-records-line-stops-nothing";
import type { Schedule, Selection } from "./host-records-options";
import { noticeWithoutATool } from "./host-records-codex-notice-turn";
import { outageLine } from "./host-records-outage-line";
import type { Relay } from "./host-records-relay-wire";
import { type RetrySession, retriedInTheOtherMode } from "./host-records-retry-in-the-other-mode";
import { roleMessage } from "./host-records-role";
import {
  agedRecords,
  agedRows,
  type Json,
  Refusal,
  record,
  saveFinal,
  until,
} from "./host-records-runtime";
import {
  damagedRecords,
  type RecordsHost,
  removedRecords,
  silentRecords,
} from "./host-records-unanswered-records";
import { ListenerGate } from "./host-records-listener-gate";
import { roleMoves } from "./host-records-role-moves";
import { type OpenSession as OpenRoleSession, roleTaken } from "./host-records-role-taken";
import { askedWhileAPersonEnds, type FollowingSession, topicsAskedByName, unsubscribedByAPerson, unsubscribedInTheOtherSpelling } from "./host-records-unsubscribe";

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

function names(identity: Json | undefined, delivery: Json): boolean {
  if (identity === undefined) return false;
  const envelope = JSON.parse(delivery.data);
  if (identity.source !== envelope.source) return false;
  if (identity.person) return delivery.data.includes(identity.person.id);
  if (identity.eventId !== envelope.event_id) return false;
  return (
    identity.source !== "agent" ||
    ((identity.sender === undefined || identity.sender === envelope.source_session) &&
      identity.wordsDigest ===
        frameIdentity(
          identity.sessionId,
          renderInbound(delivery.data, identity.sessionId, envelope.topic)
        ).wordsDigest)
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
    natsUrl?: string,
    podSession?: string
  ): CodexHost {
    const host = new CodexHost(
      this.relay,
      this.install,
      this.model,
      dir,
      mode,
      parent,
      natsUrl,
      podSession
    );
    this.hosts.push(host);
    this.relay.recordFiles.push({ session: () => host.id, path: () => host.recordsPath });
    return host;
  }
  /** How a session is stopped at a row: Codex stands still until the message is in its queue and the plugin's own process is stopped. */
  private cutSession(host: CodexHost): CutSession {
    return {
      relay: this.relay,
      id: host.id,
      dir: host.dir,
      tries: 1,
      stopAtTheRow: async (words, sort) => {
        const codex = await host.freezeEngine();
        const { delivery } = await this.send(host, words, sort);
        await host.queues.ended(await host.queues.next(words));
        for (const { pid } of host.pluginProcesses()) await freeze(pid);
        signal(codex, "SIGCONT");
        await this.shown(host, words);
        return delivery;
      },
      rows: async (words) => host.shown(words).length,
      isRecorded: async (delivery) => this.completions(host, delivery).length > 0,
      kill: () => host.kill(),
      start: () => host.resume(),
      capture: (label) => host.capture(label),
    };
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
  async send(
    host: CodexHost,
    words: string,
    sort: Sort = "card",
    additions: Json = {},
    text = "",
    topic?: string
  ): Promise<Sent> {
    const since = this.relay.deliveries.length;
    const body = `${words}${text}`;
    const id =
      sort === "person"
        ? (await this.relay.person(host.id, body)).id
        : (await this.relay.publish(host.id, body, additions, topic)).envelope.event_id;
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
    const completion = await this.committed(host, sent.delivery);
    this.relay.assertRecordedFirst(await this.relay.settled(host.id, words), completion.id);
    await host.idle();
    return sent;
  }
  async repeated(
    host: CodexHost,
    sent: Pick<Sent, "words" | "delivery">,
    expected = 1
  ): Promise<void> {
    await this.relay.replay(sent.delivery, host.id);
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
    await this.relay.settled(host.id, words, since);
    await host.idle();
    await this.shown(host, words, expected);
  }
  async boundary(host: CodexHost, operation: string, from: number, delivery: Json): Promise<Json> {
    host.requireProofHook();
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
          rows.some(({ row }) => isAskedRow(row, id))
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
    text = "",
    topic?: string
  ): Promise<Sent> {
    const words = marker(`${operation}-${sort}-${route}`);
    const from = host.events().length;
    const firstHold = operation === "findRow" ? "findRow" : "after-confirmRow";
    if (route === "hook") await this.busyWithTool(host, 8);
    host.control(firstHold);
    const sent = await this.send(host, words, sort, {}, text, topic);
    if (topic !== undefined)
      assert.equal(
        [sent.delivery.headers["Envoy-Subject"]].flat()[0],
        topic,
        "The message did not come by its topic"
      );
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
    const restarted = this.relay.deliveries.length;
    await host.resume();
    await this.shown(host, words);
    await this.committed(host, sent.delivery);
    await this.relay.settled(host.id, words, restarted);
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
          rows.some(({ row }) => isAnsweredRow(row, tool))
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
  private age(host: CodexHost, { id, words }: Sent, hours: number): void {
    const ms = hours * HOUR_MS;
    const all = new Map<string, string>();
    for (const { path } of host.rollouts()) {
      const { conversation, digests } = agedRows(readFileSync(path, "utf8"), words, ms);
      if (digests.size === 0) continue;
      writeFileSync(path, conversation);
      for (const [old, now] of digests) all.set(old, now);
    }
    const records = readFileSync(host.recordsPath, "utf8");
    const older = agedRecords(records, id, all, ms);
    assert(all.size > 0 && older !== records, "The person's message has no row or no record");
    writeFileSync(host.recordsPath, older);
    record(join(host.dir, "aged-records.jsonl"), { at: Date.now(), messageId: id, hours });
  }
  private async laterAttempts(host: CodexHost): Promise<void> {
    const early = await this.handled(host, marker("retry-at-71h"), "person");
    const late = await this.handled(host, marker("retry-at-73h"), "person");
    const own = await this.handled(host, marker("retry-under-its-own-key"), "person");
    await host.kill();
    this.age(host, early, 71);
    this.age(host, late, 73);
    await host.resume();
    const frames: { frame: string; words: string; expected: number }[] = [];
    for (const [{ id, words, delivery }, expected] of [
      [early, 1],
      [late, 2],
      [own, 2],
    ] as const) {
      const { attempt } = await this.relay.retryPerson(id);
      const later = this.relay.laterAttempt(delivery.data, attempt);
      const frame =
        id === own.id
          ? JSON.stringify({
              ...JSON.parse(later),
              dedupe_key: `host-records-retry-${randomUUID()}`,
            })
          : later;
      frames.push({ frame, words, expected });
    }
    for (const { frame, words, expected } of [...frames, ...frames])
      await this.handed(host, frame, words, expected);
    await host.kill();
    await host.resume();
    for (const { frame, words, expected } of frames)
      await this.handed(host, frame, words, expected);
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
  recordsOf(host: CodexHost): RecordsHost {
    return {
      relay: this.relay,
      id: host.id,
      dir: host.dir,
      recordsFile: host.recordsPath,
      tag: marker,
      handle: (label) => this.handled(host, marker(label)),
      rows: async () => host.shown("").map(({ text }) => text),
      queued: () => host.waitingItems(),
      noticesWait: true,
      agentReads: async () => {
        await this.busyWithTool(host, 1);
        await host.idle();
      },
      asked: async (asked) => host.events().filter(({ operation }) => operation === asked).length,
      silence: (operation) =>
        operation === undefined ? host.clearControl() : host.control(operation, "unavailable"),
      askToFollow: (topic) => host.prompt(`HOST-RECORDS-FOLLOW:${topic}`, false),
      follows: async (topic) => (await host.interests()).includes(topic),
      stop: () => host.kill(),
      start: () => host.resume(false),
      capture: (label) => host.capture(label),
    };
  }
  retryOf(host: CodexHost): RetrySession {
    return {
      relay: this.relay,
      id: host.id,
      dir: host.dir,
      tag: marker,
      works: async () => {
        const busy = marker("works");
        this.model.hold(busy);
        await host.type(busy);
        await until("the held turn to reach the model", () =>
          this.model.requests.some(({ latest }) => latest.includes(busy)) ? true : undefined
        );
        return () => this.model.release(busy);
      },
      rows: async (words) => {
        await host.idle();
        return host.shown(words).map(({ text }) => text);
      },
      restart: async () => {
        await host.kill();
        await host.resume();
      },
      capture: (label) => host.capture(label),
    };
  }
  private lineOf(host: CodexHost): LineSession {
    const withATool = (words: string): string => `${words} HOST-RECORDS-TOOL:${randomUUID()}:1`;
    return {
      relay: this.relay,
      id: host.id,
      dir: host.dir,
      tag: marker,
      prompt: (words) => host.type(withATool(words)),
      heldTurn: async (words) => {
        this.model.hold(words);
        await host.type(withATool(words));
        await until("the turn with a tool call to reach the model", () =>
          this.model.requests.some(({ latest }) => latest.includes(words)) ? true : undefined
        );
        return () => this.model.release(words);
      },
      requests: async () => this.model.requests.map(({ whole }) => whole),
      rows: async () =>
        host.shown("").map(({ row, text }) => ({ at: Date.parse(row.timestamp), text })),
      kept: async () => host.waitingItems(),
      silence: async (isSilent) => (isSilent ? host.control("read") : host.clearControl()),
      asked: async () =>
        host
          .events()
          .filter(({ operation }) => operation === "read")
          .map(({ at }) => at),
      cutOff: async () =>
        host
          .rollouts()
          .reduce(
            (sum, { rows }) =>
              sum + rows.filter(({ row }) => row.payload?.type === "turn_aborted").length,
            0
          ),
      capture: (label) => host.capture(label),
      readsAtToolCalls: true,
    };
  }
  private async sideQuestion(host: CodexHost): Promise<void> {
    const asked = (id: string) =>
      this.model.requests.filter(
        ({ latest }) => latest.includes(`HOST-RECORDS-SIDE:${id}`) && !latest.includes("envoy:")
      ).length;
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
    await this.relay.settled(host.id, late, since);
    await until("the side question that the kill cut to show", () =>
      host.shown(late).length > 0 ? true : undefined
    );
    await host.idle();
    const cards = host.shown(late).map(({ text }) => text);
    record(join(host.dir, "side-question-ends.jsonl"), { cards });
    assert(
      cards.length === 1 &&
        cards[0]!
          .trimEnd()
          .endsWith(
            "This may be a repeat: you or another session may have handled this message already."
          ),
      `A side question that a kill cut does not show once, with the line that it may be a repeat: ${JSON.stringify(cards)}`
    );
    assert.equal(asked(cut), 1, "A late side question was asked again after the kill");
    assert.equal(
      await answers(cutMessage.id, cut),
      0,
      "A side question that the kill cut was answered"
    );

    const away = `HOST-RECORDS-SIDE:${randomUUID()}`;
    await host.kill();
    const awayMessage = await this.relay.person(host.id, away, "btw");
    const before = this.relay.deliveries.length;
    await host.resume();
    await this.relay.settled(host.id, away, before);
    await host.idle();
    const plain = host.shown(away).map(({ text }) => text);
    record(join(host.dir, "side-question-ends.jsonl"), { cards: plain });
    assert(
      plain.length === 1 && !plain[0]!.includes("This may be a repeat"),
      `A question that came while the session was away does not show once, as a plain card: ${JSON.stringify(plain)}`
    );
    const awayId = away.slice(away.indexOf(":") + 1);
    assert.deepEqual(
      [asked(awayId), await answers(awayMessage.id, awayId)],
      [0, 0],
      "A question that came while the session was away was asked"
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
    let hasFailed = false;
    try {
      switch (`${schedule.case}/${schedule.name}`) {
        case "handled/early-role-resume":
          await codexRoleResumeWithAnEarlyServer(this, dir);
          break;
        case "handled/late-role-resume":
          await codexRoleResumeWithALateServer(this, dir);
          break;
        case "handled/older-session-runs-on-elsewhere":
          await codexOlderSessionRunsOnElsewhere(this, dir);
          break;
        case "handled/loaded-role-resume":
          await codexLoadedRoleResume(this, dir);
          break;
        case "handled/new-thread-role-held":
          await codexNewThreadRoleHeld(this, dir);
          break;
        case "handled/new-thread-role-absent":
          await codexNewThreadRoleAbsent(this, dir);
          break;
        case "handled/new-thread-role-person":
          await codexNewThreadRolePerson(this, dir);
          break;
        case "handled/new-thread-role-moved-kill":
          await codexNewThreadRoleMovedKill(this, dir);
          break;
        case "handled/new-thread-role-waiting":
          await codexNewThreadRoleWaiting(this, dir);
          break;
        case "handled/worker-plugin-restart":
          await codexWorkerPluginRestart(this, dir);
          break;
        case "handled/worker-killed-before-the-add":
          await codexWorkerKilledBeforeTheAdd(this, dir);
          break;
        case "handled/pod-thread-archived-queued":
          await codexPodQueueOfAThreadThatWent(this, dir, "archive");
          break;
        case "handled/pod-thread-deleted-queued":
          await codexPodQueueOfAThreadThatWent(this, dir, "delete");
          break;
        case "upgrade/source-event-under-another-envelope":
          await codexSourceEventUnderAnotherEnvelope(this, dir);
          break;
        case "upgrade/queue-history-unreadable-once":
          await codexQueueHistoryUnreadableOnce(this, dir);
          break;
        case "follows/resume-hook-cut":
          await codexResumeHookCut(this, dir);
          break;
        case "follows/tools-after-new":
          await codexToolsAfterNew(this, dir);
          break;
        case "follows/resume-shared-topic":
          await codexResumeSharedTopic(this, dir, false);
          break;
        case "follows/resume-shared-topic-role":
          await codexResumeSharedTopic(this, dir, true);
          break;
        case "upgrade/torn-sent-upgrade":
          await codexTornSentUpgrade(this, dir);
          break;
        case "upgrade/torn-sent-return-and-back":
          await codexTornSentReturnAndBack(this, dir);
          break;
        case "follows/fork-topics":
          await codexForkTopics(this, dir);
          break;
        case "follows/fork-topics-save-before-register":
          await codexForkTopicsSaveBeforeRegister(this, dir);
          break;
        case "follows/fork-topics-new-process":
          await codexForkTopicsNewProcess(this, dir);
          break;
        case "follows/loaded-fork-resume":
          await codexLoadedForkResume(this, dir);
          break;
        case "follows/loaded-new-resume":
          await codexLoadedNewResume(this, dir);
          break;
        case "handled/cut-off-turn":
          await codexCutOffTurn(this, dir);
          break;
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
        case "outage/records-silent":
          await silentRecords(this.recordsOf(await this.started(dir)));
          break;
        case "outage/records-damaged":
          await damagedRecords(this.recordsOf(await this.started(dir)));
          break;
        case "outage/records-removed":
          await removedRecords(this.recordsOf(await this.started(dir)));
          break;
        case "outage/notice-without-a-tool":
          await noticeWithoutATool(this, await this.started(dir));
          break;
        case "outage/left-in-an-outage":
          await codexLeftInAnOutage(this, dir);
          break;
        case "outage/line-stops-nothing":
          await lineStopsNothing(this.lineOf(await this.started(dir)));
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
        case "handled/topic-message": {
          const host = await this.started(dir);
          const topic = `notifications.team.host-records-kinds-${randomUUID()}`;
          await host.follow(topic);
          for (const operation of ["findRow", "after-confirmRow", "after-append"] as const)
            await this.crash(host, operation, "card", "queue", "", topic);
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
        case "handled/code-mode-first-output":
        case "handled/code-mode-turn-end":
        case "handled/code-mode-escape":
          await codexCodeMode(this, schedule.name, dir);
          break;
        case "handled/killed-after-the-hook":
          await codexKilledOnceTheHookHandedOver(this, dir);
          break;
        case "handled/dropped-hook":
          await codexDroppedHook(this, dir);
          break;
        case "handled/nats-restore-person-and-topic":
          await codexNatsPersonAndTopic(this, dir);
          break;
        case "handled/queued-before-next":
          await codexQueuedOrder(this, dir);
          break;
        case "handled/after-answer":
          await this.afterAnswer(await this.started(dir));
          break;
        case "handled/shared-server":
          await this.inMode(dir, "shared");
          break;
        case "handled/custom-endpoint":
          await this.inMode(dir, "custom");
          break;
        case "handled/kill-at-the-row":
          await killedAtTheRow(this.cutSession(await this.started(dir)));
          break;
        case "handled/burst-admission":
          await this.burst(await this.started(dir));
          break;
        case "handled/source-collisions":
          await this.collisions(await this.started(dir));
          break;
        case "handled/answer-not-taken":
        case "handled/answer-waits":
          await runAnswers(schedule.name, codexSessions(this), ["question"], dir);
          break;
        case "handled/retry-in-the-other-mode":
          await retriedInTheOtherMode(this.retryOf(await this.started(dir)));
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
        case "handled/closed-in-a-side-question":
        case "handled/closed-in-a-side-question-shared":
        case "handled/closed-while-dispatch-is-silent":
        case "handled/closed-while-dispatch-is-silent-shared":
          await runClosed(this, schedule.name, dir);
          break;
        case "handled/side-question":
          await this.sideQuestion(await this.started(dir));
          break;
        case "handled/new-thread-interrupted":
        case "handled/new-thread-unloaded":
        case "handled/new-thread-unloaded-shared":
        case "handled/new-thread-unloaded-queued":
        case "handled/turn-interrupted":
        case "handled/pod-restart-and-kills":
        case "handled/pod-new-thread":
        case "handled/pod-new-thread-interrupted":
        case "handled/pod-new-thread-queued":
        case "handled/pod-thread-unloaded":
        case "handled/pod-thread-unloaded-own-process":
        case "handled/pod-thread-unloaded-queued":
        case "handled/pod-thread-unloaded-queued-shared":
        case "handled/pod-thread-deleted":
        case "handled/pod-thread-archived":
        case "handled/pod-turn-interrupted":
        case "handled/pod-thread-unreadable":
          await podRun(this, schedule.name, dir);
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
        case "upgrade/killed-after-the-hook":
          await codexKilledAfterTheHook(this, dir);
          break;
        case "upgrade/killed-at-the-take":
          await codexKilledAtTheTake(this, dir);
          break;
        case "upgrade/other-mode-after-the-upgrade":
          await codexOtherModeAfterTheUpgrade(this, dir);
          break;
        case "handled/retry-with-its-own-key":
          await codexRetryWithItsOwnKey(this, dir);
          break;
        case "handled/corrected-words":
          await codexCorrectedWords(this, dir);
          break;
        case "handled/late-while-dispatch-is-away":
          await codexLateWhileDispatchIsAway(this, dir);
          break;
        case "upgrade/early-return":
          await codexEarlyReturn(this, dir);
          break;
        case "upgrade/early-return-synthetic-resume-only":
          await codexEarlyReturnResumeOnly(this, dir);
          break;
        case "upgrade/early-return-missing-records":
          await codexEarlyReturnMissingRecords(this, dir);
          break;
        case "upgrade/replay-inode-follows":
          await codexReplayInodeFollows(this, dir);
          break;
        case "upgrade/attempt-two-after-72h":
          await codexRetryAfter72h(this, dir);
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
        case "lost-record/unseen-post":
          await upgradedWithoutRecord(this, dir);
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
        case "follows/legion-role-stays":
          await codexLegionRoleStays(this, dir);
          break;
        case "follows/role-taken": {
          const first = await this.started(join(dir, "first"));
          const second = await this.started(join(dir, "second"));
          const gate = await ListenerGate.open(this.rig.listener, dir, {
            host: "127.0.0.31",
            port: Number(new URL(this.rig.listener).port),
          });
          const open = (host: CodexHost): OpenRoleSession => ({
            session: host.id,
            takes: (role) => host.prompt(`HOST-RECORDS-ROLE:${role}`),
            shown: async (words) => {
              await this.shown(host, words);
              await host.idle();
            },
            rows: async (words) => host.shown(words).length,
            leave: () => host.kill(),
            comeBack: () => host.resume(),
          });
          try {
            await first.kill();
            first.reachListenerBy(gate.url);
            await first.resume();
            await roleTaken({
              relay: this.relay,
              gate,
              dir,
              first: open(first),
              second: open(second),
              requestsWith: (mark) =>
                this.model.requests.filter(({ whole }) => whole.includes(mark)).map(({ whole }) => JSON.parse(whole)),
            });
          } finally {
            gate.close();
          }
          break;
        }
        case "follows/role-moves": {
          const host = await this.started(dir);
          const gate = await ListenerGate.open(this.rig.listener, host.dir, {
            host: "127.0.0.31",
            port: Number(new URL(this.rig.listener).port),
          });
          try {
            await host.kill();
            host.reachListenerBy(gate.url);
            await host.resume();
            await roleMoves({
              relay: this.relay,
              gate,
              session: host.id,
              dir: host.dir,
              takes: (role) => host.prompt(`HOST-RECORDS-ROLE:${role}`),
              asksFor: (role) => host.prompt(`HOST-RECORDS-ROLE:${role}`, false),
              shown: async (words) => {
                await this.shown(host, words);
                await host.idle();
              },
              rows: async (words) => host.shown(words).length,
              requests: () => this.model.requests.map(({ whole }) => JSON.parse(whole)),
              leave: () => host.kill(),
              comeBack: () => host.resume(),
            });
          } finally {
            gate.close();
          }
          break;
        }
        case "follows/asked-while-a-person-ends": {
          const host = await this.started(dir);
          const gate = await ListenerGate.open(this.rig.listener, host.dir, {
            host: "127.0.0.31",
            port: Number(new URL(this.rig.listener).port),
          });
          try {
            await host.kill();
            host.reachListenerBy(gate.url);
            await host.resume();
            await askedWhileAPersonEnds({
              relay: this.relay,
              gate,
              session: host.id,
              dir: host.dir,
              follow: async (topic) => {
                await host.follow(topic);
                await host.idle();
              },
              unfollow: (topic) => host.follow(topic, true),
              asks: (topic) => host.prompt(`HOST-RECORDS-FOLLOW:${topic}`, false),
              says: (words) => host.prompt(words),
              interests: () => host.interests(),
              shown: (words) => this.shown(host, words),
              rows: async (words) => host.shown(words).length,
              leave: () => host.kill(),
              comeBack: () => host.resume(),
              records: async () => readFileSync(host.recordsPath, "utf8"),
              conversation: async () => host.rollouts().map(({ path }) => readFileSync(path, "utf8")).join("\n"),
            });
          } finally {
            gate.close();
          }
          break;
        }
        case "follows/native-gaps":
          await codexGapsOnNative(this, dir);
          break;
        case "follows/native-ends-unread":
          await codexEndsWithUnreadMail(this, dir);
          break;
        case "follows/native-origin":
          await codexOriginOnNative(this, dir);
          break;
        case "follows/native-lost-record":
          await codexLosesItsRecord(this, dir);
          break;
        case "follows/native-resumed-unknown":
          await codexResumesUnknownToEnvoy(this, dir);
          break;
        case "follows/native-there-and-back":
          await codexMovesThereAndBack(this, dir);
          break;
        case "follows/native-over-back-over":
          await codexMovesThreeTimes(this, dir);
          break;
        case "follows/native-writes-to-a-role":
          await codexWritesToARole(this, dir);
          break;
        case "follows/native-quiet-cards":
        case "follows/native-quiet-cards-after-a-kill":
        case "follows/native-quiet-cards-at-a-clear":
          await codexQuietCards(this, dir, schedule.name.endsWith("-after-a-kill") ? "dies" : schedule.name.endsWith("-at-a-clear") ? "clears" : "goes-on");
          break;
        case "follows/native-stop-after-a-second-send":
        case "follows/native-stop-after-a-second-send-aside-first":
          await codexStopsOnNative(this, dir, schedule.name.endsWith("-aside-first"));
          break;
        case "follows/native-loses-a-project":
          await codexLosesAProject(this, dir);
          break;
        case "follows/topics-asked-by-name":
        case "follows/unsubscribed-by-a-person":
        case "follows/unsubscribed-in-the-other-spelling": {
          const host = await this.started(dir);
          const session: FollowingSession = {
            relay: this.relay,
            session: host.id,
            dir: host.dir,
            follow: async (topic) => {
              await host.follow(topic);
              await host.idle();
            },
            interests: () => host.interests(),
            shown: async (words) => {
              await this.shown(host, words);
              await host.idle();
            },
            rows: async (words) => host.shown(words).length,
            leave: () => host.kill(),
            comeBack: () => host.resume(),
          };
          if (schedule.name === "topics-asked-by-name")
            await topicsAskedByName({
              ...session,
              unfollow: async (topic) => {
                await host.follow(topic, true);
                await host.idle();
              },
              conversation: async () => host.rollouts().map(({ path }) => readFileSync(path, "utf8")).join("\n"),
            });
          else if (schedule.name === "unsubscribed-by-a-person") await unsubscribedByAPerson(session);
          else await unsubscribedInTheOtherSpelling(session);
          break;
        }
        case "follows/lost-controller-lane":
          await codexLostControllerLane(this, dir);
          break;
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
        default:
          throw new Refusal(`No Codex implementation for ${schedule.case}/${schedule.name}`);
      }
      requireNoScriptFault();
    } catch (error) {
      hasFailed = true;
      requireNoScriptFault(error);
      throw error;
    } finally {
      await saveFinal(this.hosts.slice(from), hasFailed);
    }
  }
  async close(): Promise<void> {
    const failures: unknown[] = [];
    for (const host of this.hosts.splice(0).reverse())
      await host.dispose().catch((error) => failures.push(error));
    if (failures.length > 0)
      throw new AggregateError(
        failures,
        `Stopping the hosts failed: ${failures.map(String).join("; ")}`
      );
  }
  stop(): void {
    this.model.stop();
  }
}
