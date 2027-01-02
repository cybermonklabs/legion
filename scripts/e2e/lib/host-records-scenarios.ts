import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { appendFileSync, existsSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { type OpenSession, runAnswers } from "./host-records-answers";
import { cardsInATurn } from "./host-records-card-in-a-turn";
import { claudeSessions } from "./host-records-claude-answers";
import { cutOffTurns } from "./host-records-claude-cut-off";
import { claudeForkTopics } from "./host-records-claude-fork-topics";
import {
  follow,
  handed,
  handled,
  interests,
  laterAttempts,
  manyRecords,
  messageKinds,
  repeated,
  restart,
  sideQuestion,
  streamRestored,
  tag,
  twoRoutes,
} from "./host-records-claude-handled";
import { heldCard } from "./host-records-claude-held-card";
import { savedCards } from "./host-records-claude-saved-cards";
import {
  clearedSession,
  PLUGIN_DIR_DATA,
  savedBetweenReads,
  upgradedWithoutRecord,
} from "./host-records-claude-sessions";
import { claudeRoleAfterAClear, claudeRoleStaysBeside, claudeRoleTaken } from "./host-records-claude-roles";
import { stopUnechoed } from "./host-records-claude-stop";
import { claudeMainStop } from "./host-records-claude-main-stop";
import { storesNotesLate } from "./host-records-claude-version";
import { waitingAtTheUpgrade } from "./host-records-claude-waiting";
import { freeze, owned } from "./host-records-codex-process";
import { cutCommand } from "./host-records-cut-command";
import { Host, type Rig } from "./host-records-host";
import { ListenerGate } from "./host-records-listener-gate";
import { ClaimDaemon } from "./host-records-codex-review-cases";
import { legionRoleStays, roleMoves } from "./host-records-role-moves";
import { type CutSession, killedAtTheRow } from "./host-records-kill-at-the-row";
import { type LineSession, lineStopsNothing } from "./host-records-line-stops-nothing";
import type { Model } from "./host-records-model";
import { oldLauncherSaves } from "./host-records-old-launcher";
import { baseLegion, olderBridge } from "./host-records-older-bridge";
import type { Schedule, Selection } from "./host-records-options";
import { outageLine } from "./host-records-outage-line";
import { pastedCards } from "./host-records-pasted-cards";
import {
  measureReceipts,
  RECEIPT_LIMIT_MS,
  type ReceiptWorkload,
  readReceiptWorkload,
} from "./host-records-receipt-workload";
import { newWorkspace } from "./host-records-new-workspace";
import { claudeEarlyReturn, claudeEarlyReturnResumeOnly, claudeEarlyReturnMissingRecords } from "./host-records-early-return";
import type { Relay } from "./host-records-relay-wire";
import { releasedPluginStop } from "./host-records-released-plugin-stop";
import {
  claudeCorrectedWords,
  claudeKilledAfterTheNote,
  claudeKilledAtTheTake,
  claudeLateWhileDispatchIsAway,
  claudeOtherModeAfterTheUpgrade,
  claudeRetryWithItsOwnKey,
} from "./host-records-claude-later-copies";
import {
  claudeCardsBesideASideQuestion,
  claudeDroppedAfterAStop,
  claudeEndedBeforeAnyAnswer,
  claudeClearedInTheCompaction,
  claudeEndedInTheCompaction,
  claudeEndedInTheHook,
  claudeInALongCompaction,
  claudeServerComesBack,
  claudeEndedInALaterCompaction,
  claudeLeftByTheConversation,
  claudeRefusedBeforeAStop,
  claudeQuotedThenCompacted,
  claudeRefusedUntilTheTurnEnds,
  claudeRequestFails,
  claudeStoppedInItsSave,
  claudeStoppedInTheHandOver,
  claudeStoppedBeforeItsRequest,
  claudeStoppedInAPane,
  claudeTakenBackAfterACompaction,
  claudeTakenBackAfterAnOverflow,
  claudeTakenBackWithAPrompt,
  claudeThinksFirst,
  claudeTwoCardsInTheHook,
  claudeEscapedBeforeASwitch,
  claudeSideQuestionUnanswered,
  claudeStepsFail,
  claudeServerAwayAfterAClear,
  claudeAsleepAfterAClear,
  claudeKilledServerOnAnOlderBun,
  claudeSlowStartHook,
  claudePluginUpdated,
  claudePluginsReloaded,
  claudeTerminalsThatExchangeSessions,
  claudeAskedInTheOtherTerminal,
  claudeTwoTerminalsAfterALostServer,
  claudeUnsavedLine,
  claudeWhileTheLinkMoves,
  claudeWaitsBehindALine,
} from "./host-records-claude-early-end";
import { claudeCardBeforeTheStep } from "./host-records-claude-before-the-step";
import { claudeCardAtALostLink } from "./host-records-claude-lost-link";
import { claudeCarriedThenCompacted } from "./host-records-claude-carried-compacted";
import { claudeLateCards } from "./host-records-claude-late-cards";
import { claudeBesideABackgroundAgent } from "./host-records-claude-background-agent";
import { claudeLateQuote } from "./host-records-claude-late-quote";
import { claudeRetriedThenStopped, claudeStoppedOnItsLine } from "./host-records-claude-retry-stop";
import { claudeKilledAfterAcceptBeforeNote } from "./host-records-claude-accepted-before-note";
import { claudeKilledAfterAcceptedCommand } from "./host-records-claude-accepted-command";
import { claudeDelayedCommand } from "./host-records-command-delay-claude";
import type { CommandDelay } from "./host-records-command-delay";
import { claudeEnvoyOnlyStop } from "./host-records-envoy-only-stop";
import { type RetrySession, retriedInTheOtherMode } from "./host-records-retry-in-the-other-mode";
import { type ReturnAndBackOptions, returnAndBack } from "./host-records-return";
import { roleMessage } from "./host-records-role";
import {
  eligible,
  heldNotes,
  hostRecords,
  inputUuid,
  type Json,
  jsonl,
  matching,
  Refusal,
  record,
  rowText,
  saveFinal,
  until,
} from "./host-records-runtime";
import {
  originCollision,
  sourceCollisions,
  startBusyTurn,
  terminalRetained,
} from "./host-records-terminal";
import {
  databaseRestore,
  expiryLosses,
  legacyTakeover,
  lossesTold,
  quotedNative,
  reconnectLosses,
  requireKeyedGaps,
  rollback,
  stopRetry,
} from "./host-records-transitions";
import {
  damagedRecords,
  type RecordsHost,
  removedRecords,
  silentRecords,
} from "./host-records-unanswered-records";
import { claudePacedOnNative } from "./host-records-real-native-pace";
import { claudeClearsAfterASecondProgram, claudeGoesBackOnTheRelay, claudeFollowsWhileStopped, claudeKeepsCards, claudeGoesBackOnceAnswered, claudeStopsBesideAQuestion, claudeSavedOnTheRelay, claudeCommandsAroundAClear, claudeCommandsOnTheRelay, claudeCommandsUnderAnotherId, claudeLosesItsRecord, claudeDiesInTheClear, claudeGoesBackInANewProgram, claudeGoesBackInNewPrograms, claudeTellsHowManyWait, claudeGoesBackToTheLeft, claudeTriesAppends, claudeKeepsNotes, claudeWorksAtTheStoreLoss, claudeIsStoppedAtTheStoreLoss, claudeNeverSeesAProject, claudeEndsWithUnreadMail, claudeGapsOnNative, claudeOriginOnNative, claudeLosesAProject, claudeMovesThereAndBack, claudeQuietCards, claudeStopsOnNative } from "./host-records-claude-native-checks";
import { unreadLosses } from "./host-records-unread-losses";
import {
  unsubscribeRefusedAtTheKill,
  askedWhileAPersonEnds,
  topicsAskedByName,
  unsubscribedByAPerson,
  unsubscribedInTheOtherSpelling,
  unsubscribedWhileItFollows,
} from "./host-records-unsubscribe";
import { claudeTwoTerminals, claudeTwoTerminalsOpen } from "./host-records-claude-two-terminals";
import { type BaseMessage, firstHalf } from "./host-records-upgrade-boundary";

type CrashInput = "session" | "steer" | "aside" | { readonly topic: string };
const NOTES_WRITTEN_MS = 5_000;
const HANDED_OVER_MS = 3_000;
const PODS_AT_ONCE = 2;
const BY_BRIDGE = "-by-bridge";
const marker = (name: string) => `HOST-RECORDS-${name}-${randomUUID()}`;
const identityHas = (record: Json, delivery: Json) => {
  const envelope = JSON.parse(delivery.data);
  const identity = record.payload?.identity;
  return (
    identity?.source === envelope.source &&
    (identity.eventId === envelope.event_id ||
      (identity.person?.id && delivery.data.includes(identity.person.id)))
  );
};
const completions = (raw: string, delivery: Json) =>
  hostRecords(raw).filter((row) => row.kind === "completion" && identityHas(row, delivery));

export class Scenarios {
  readonly hosts: Host[] = [];
  constructor(
    readonly rig: Rig,
    readonly model: Model,
    readonly relay: Relay,
    readonly selection: Selection,
    readonly stackCommand: (operation: string) => Promise<void>
  ) {}
  host(dir: string, terminal = false, id?: string, run?: string, sharedRoot?: string): Host {
    const host = new Host(
      this.rig,
      this.model,
      dir,
      this.selection.placement,
      terminal,
      id,
      run,
      sharedRoot
    );
    this.hosts.push(host);
    this.relay.recordFiles.push({ session: () => host.id, path: () => host.recordsPath() });
    return host;
  }
  async shown(host: Host, words: string, expected = 1): Promise<Json[]> {
    return until(
      `${expected} complete eligible rows for ${words}`,
      async () => {
        const found = matching(await host.stored("transcript"), host.id, words);
        assert(
          found.length <= expected,
          `A durable effect repeated (${found.length}, expected ${expected})`
        );
        return found.length === expected ? found : undefined;
      },
      120_000
    );
  }
  /** All that the conversation holds, with the calls of the tools and their answers. */
  conversationOf(host: Host): Promise<string> {
    return host.stored("transcript");
  }
  async committed(host: Host, delivery: Json): Promise<Json> {
    return until(
      "the production completion record",
      async () => {
        const found = completions(await host.stored("records"), delivery);
        assert.equal(found.length <= 1, true, "A delivery has multiple completion records");
        return found[0];
      },
      120_000
    );
  }
  async boundary(host: Host, operation: string, from: number, eventId?: string): Promise<Json> {
    host.requireProofHook();
    return until(
      `the actual ${operation} production boundary`,
      async () =>
        jsonl(await host.file("events"))
          .slice(from)
          .find(
            (event) =>
              event.operation === operation &&
              (eventId === undefined || event.identity?.eventId === eventId)
          ),
      120_000
    );
  }
  async send(host: Host, words: string, person = false): Promise<Json> {
    if (person) await this.relay.person(host.id, words);
    else await this.relay.agent(host.id, words);
    return this.relay.delivery(host.id, words);
  }
  async observeHeld(
    host: Host,
    delivery: Json,
    words: string,
    milliseconds: number,
    exposed: boolean
  ): Promise<void> {
    const start = Date.now();
    while (Date.now() - start < milliseconds) {
      this.relay.assertHeld(delivery);
      if (!exposed)
        assert.equal(
          matching(await host.file("transcript"), host.id, words).length,
          0,
          "A pre-admission outage exposed a new row"
        );
      await Bun.sleep(250);
    }
    assert(
      this.relay.answers(delivery).some((answer) => answer.data === "progress"),
      "Held work sent no relay progress"
    );
  }
  async startup(host: Host): Promise<void> {
    const state = await host.state();
    assert.equal(
      typeof state.keeper,
      "string",
      "The real launcher did not provide its keeper socket"
    );
    const capability = await host.socket("keeper", {
      operation: "capability",
      sessionId: host.id,
      requestId: randomUUID(),
    });
    assert.equal(capability.kind, "ready");
    assert.equal(capability.sessionId, host.id);
    assert.equal(capability.generation, String(host.generation));
    const rejected = await host.socket("keeper", {
      operation: "capability",
      sessionId: randomUUID(),
      requestId: randomUUID(),
    });
    writeFileSync(join(host.dir, "startup-wrong-session.json"), JSON.stringify(rejected, null, 2), {
      mode: 0o600,
    });
    assert.equal(rejected.kind, "unavailable", "The real keeper accepted a different session");
    const words = marker("startup");
    const from = jsonl(await host.file("events")).length;
    await host.control("after-confirmRow");
    const delivery = await this.send(host, words);
    const eventId = JSON.parse(delivery.data).event_id;
    const rowBoundary = await this.boundary(host, "after-confirmRow", from, eventId);
    const rows = await this.shown(host, words);
    assert.equal(
      completions(await host.stored("records"), delivery).length,
      0,
      "The completion preceded the held row-confirmation boundary"
    );
    this.relay.assertHeld(delivery);
    await host.capture("startup-row-saved");
    await host.control("after-append", "hold", eventId);
    const completion = await this.committed(host, delivery);
    const recordBoundary = await until(
      "the saved completion's production boundary",
      async () =>
        jsonl(await host.file("events"))
          .slice(from)
          .find(
            (event) =>
              event.operation === "after-append" && event.recordIds?.includes(completion.id)
          ),
      120_000
    );
    assert.equal(completion.payload.confirmation, "confirmed");
    assert.equal(completion.payload.outcome.kind, "conversation");
    const effect = completion.payload.outcome.effect;
    assert.equal(
      effect.receipt.fence.kind,
      "keeper",
      "The row used local-file confirmation instead of the real keeper"
    );
    assert.equal(effect.receipt.fence.generation, capability.generation);
    assert.equal(effect.receipt.fence.owner, capability.owner);
    assert.deepEqual(effect.row, rowBoundary.row);
    this.relay.assertHeld(delivery);
    await host.capture("startup-record-saved");
    const durableBeforeDoneAt = Date.now();
    await host.clearControl();
    const done = await this.relay.done(delivery);
    assert(done.at >= durableBeforeDoneAt, "The relay answered before both SQL captures completed");
    assert.deepEqual(await this.shown(host, words), rows);
    assert.deepEqual(await this.committed(host, delivery), completion);
    writeFileSync(
      join(host.dir, "startup-proof.json"),
      JSON.stringify(
        {
          session: host.id,
          generation: host.generation,
          state,
          capability,
          delivery,
          row: rows[0],
          completion,
          rowBoundary,
          recordBoundary,
          durableBeforeDoneAt,
          done,
          wrongSession: rejected,
        },
        null,
        2
      ),
      { mode: 0o600 }
    );
  }
  async again(host: Host, delivery: Json, words: string): Promise<void> {
    await this.relay.replay(delivery, host.id);
    await this.shown(host, words);
  }
  async outage(host: Host, operation: string, exposed = false): Promise<void> {
    const words = marker(operation);
    const from = jsonl(await host.file("events")).length;
    await host.control(operation, "unavailable");
    const delivery = await this.send(host, words);
    await this.boundary(host, operation, from);
    const second = marker("later-mail");
    const queued = await this.send(host, second);
    await this.observeHeld(host, delivery, words, 65_000, exposed);
    await host.capture("outage-held");
    await host.clearControl();
    await this.shown(host, words);
    await this.shown(host, second);
    await this.committed(host, delivery);
    await this.relay.done(delivery);
    await this.relay.done(queued);
    await this.again(host, delivery, words);
    await this.again(host, queued, second);
    await host.capture("outage-recovered");
  }
  /** After the last kill and start, one new message of another agent and one of a person each show once, within two seconds. */
  async nextMail(host: Host): Promise<void> {
    const sent: string[] = [];
    for (const from of ["an-agent", "a-person"] as const) {
      const words = marker(`next-of-${from}`);
      const sentAt = Date.now();
      const delivery = await this.send(host, words, from === "a-person");
      const [row] = await this.shown(host, words);
      const shownAt = Date.parse(String(row?.timestamp ?? row?.entry?.timestamp));
      const afterMs = shownAt - sentAt;
      record(join(host.dir, "next-mail.jsonl"), { at: Date.now(), from, words, sentAt, shownAt, afterMs, pod: host.uid });
      sent.push(words);
      await this.relay.done(delivery);
      assert(afterMs <= 2_000, `After the kill and the start, the next message of ${from} showed after ${afterMs} ms`);
    }
    await Bun.sleep(10_000);
    for (const words of sent) await this.shown(host, words);
    await host.capture("next-mail");
  }
  async crash(
    host: Host,
    operation: string,
    input: CrashInput = "session",
    queueControl = false,
    evidence = ""
  ): Promise<void> {
    const words = marker(operation);
    const from = jsonl(await host.file("events")).length;
    const person = input === "steer" || input === "aside";
    const topic = typeof input === "object" ? input.topic : undefined;
    const sentId = randomUUID();
    const afterRow = operation === "after-append";
    const first = afterRow ? "after-confirmRow" : operation;
    await host.control(first, "hold", person ? undefined : sentId);
    if (person) await this.relay.person(host.id, words, input);
    else await this.relay.publish(host.id, words, { event_id: sentId }, topic);
    const delivery = await this.relay.delivery(host.id, words);
    if (topic !== undefined)
      assert.equal(
        [delivery.headers["Envoy-Subject"]].flat()[0],
        topic,
        "The message did not come by its topic"
      );
    const eventId = JSON.parse(delivery.data).event_id;
    let reached = await this.boundary(host, first, from, eventId);
    if (first !== operation) {
      assert.equal(
        completions(await host.stored("records"), delivery).length,
        0,
        "The message was recorded as handled before its line was confirmed"
      );
      await host.control(operation, "hold", eventId);
      const completion = await this.committed(host, delivery);
      reached = await until(
        `the completion's ${operation} boundary`,
        async () =>
          jsonl(await host.file("events"))
            .slice(from)
            .find(
              (event) => event.operation === operation && event.recordIds?.includes(completion.id)
            ),
        120_000
      );
    }
    let before = await host.stored("transcript");
    if (operation !== "findRow") {
      assert.equal(
        matching(before, host.id, words).length,
        1,
        "The crash was not after the exact durable effect"
      );
      if (operation === "after-confirmRow")
        assert.equal(
          completions(await host.stored("records"), delivery).length,
          0,
          "The completion committed before the kill boundary"
        );
      else assert.equal(completions(await host.stored("records"), delivery).length, 1);
    } else assert.equal(matching(before, host.id, words).length, 0);
    this.relay.assertHeld(delivery);
    await host.capture(`${evidence}before-kill`);
    const uid = host.uid;
    await host.kill();
    before = await host.stored("transcript");
    if (queueControl) {
      const removed = matching(before, host.id, words)[0]!;
      assert(
        typeof removed.parentUuid === "string" && removed.parentUuid.length === removed.uuid.length,
        "The queue control needs a same-width parent UUID"
      );
      const control = before
        .split("\n")
        .map((line) => {
          if (line.trim() === "") return line;
          line = line.replaceAll(
            `"parentUuid":"${removed.uuid}"`,
            `"parentUuid":"${removed.parentUuid}"`
          );
          const row = JSON.parse(line);
          if (!eligible(row, host.id) || !rowText(row).includes(words)) return line;
          const replacement = JSON.stringify({
            type: "queue-operation",
            operation: "enqueue",
            sessionId: host.id,
            content: rowText(row),
            uuid: row.uuid,
          });
          assert(
            Buffer.byteLength(replacement) <= Buffer.byteLength(line),
            "The queue control must retain the exact SQL byte frontier"
          );
          return replacement + " ".repeat(Buffer.byteLength(line) - Buffer.byteLength(replacement));
        })
        .join("\n");
      assert.equal(matching(control, host.id, words).length, 0);
      await host.replaceStored("transcript", control);
      record(join(host.dir, "negative-controls.jsonl"), {
        name: "queue-operation-only",
        expectedEligibleBefore: 0,
        preservedExactText: words,
        sourceRow: reached.row,
      });
    }
    if (host.placement === "local")
      rmSync(join(host.root, "proof", "control.json"), { force: true });
    const restarted = this.relay.deliveries.length;
    await host.start(true);
    if (host.placement === "pod")
      assert.notEqual(host.uid, uid, "A restart reused the old pod and disposable disk");
    const rows = await this.shown(host, words);
    if (queueControl)
      assert(
        jsonl(await host.stored("transcript")).some(
          (row) => row.type === "queue-operation" && row.content?.includes(words)
        ),
        "The negative fixture was not retained"
      );
    await this.committed(host, delivery);
    await this.relay.settled(host.id, words, restarted);
    for (const route of topic === undefined ? [undefined] : [undefined, topic]) {
      const floor = this.relay.deliveries.length;
      if (route === undefined) await this.relay.replay(delivery);
      else {
        const { ack } = await this.relay.publish(host.id, words, JSON.parse(delivery.data), route);
        await this.relay.done(await this.relay.copyAt(host.id, ack.seq, floor));
      }
      assert.equal(matching(await host.stored("transcript"), host.id, words).length, 1);
    }
    if (person) {
      const attributed = jsonl(await host.stored("records")).find(
        (row) => row.kind === "person-row" && identityHas(row, delivery)
      );
      assert(attributed, "The person's exact UUID attribution was not retained");
      assert.equal(
        inputUuid(rows[0]!),
        attributed.payload.attribution?.uuid ?? attributed.payload.row?.person?.uuid
      );
    }
    await host.capture(`${evidence}recovered-one-copy`);
  }
  async replacement(host: Host): Promise<void> {
    const words = marker("fence");
    const delivery = await this.send(host, words);
    await this.shown(host, words);
    await this.committed(host, delivery);
    await this.relay.done(delivery);
    const capability = await host.socket("keeper", {
      operation: "capability",
      sessionId: host.id,
      requestId: randomUUID(),
      rows: [],
    });
    assert.equal(capability.kind, "ready");
    const replacement = this.host(join(host.dir, "replacement"), false, host.id, host.run);
    replacement.generation = host.generation;
    await replacement.start(true);
    assert.notEqual(replacement.uid, host.uid);
    const verdict = await this.oldSavesRefused(host, replacement);
    record(join(host.dir, "fence-verdict.jsonl"), {
      capability,
      ...verdict,
      oldUID: host.uid,
      replacementUID: replacement.uid,
    });
    await replacement.capture("replacement-confirmed");
  }
  async oldSavesRefused(old: Host, replacement: Host): Promise<{ stale: Json; saved: Json }> {
    const held = await replacement.stored("transcript");
    const staleWords = marker("old-keeper-local-only");
    await old.prompt(staleWords);
    await until("a real stale local row", async () =>
      matching(await old.file("transcript"), old.id, staleWords).length === 1 ? true : undefined
    );
    const stale = await old.socket("keeper", {
      operation: "capability",
      sessionId: old.id,
      requestId: randomUUID(),
      rows: [],
    });
    assert.equal(
      stale.kind,
      "stale-owner",
      "The old real keeper remained a save authority after replacement"
    );
    const events = jsonl(await old.file("events"));
    const row = events.find((event) => event.operation === "after-confirmRow" && event.row)?.row;
    assert(row);
    const saved = await old.socket("keeper", {
      sessionId: old.id,
      requestId: randomUUID(),
      rows: [row],
    });
    assert.equal(saved.kind, "stale-owner");
    await Bun.sleep(2500);
    const authoritative = await replacement.stored("transcript");
    assert(authoritative.startsWith(held), "The old keeper replaced an authoritative prefix");
    assert(
      !authoritative.includes(staleWords),
      "An old save changed the replacement's authoritative bytes"
    );
    return { stale, saved };
  }
  async loss(host: Host, name: string): Promise<void> {
    const words = marker(name);
    const delivery = await this.send(host, words);
    await this.shown(host, words);
    await this.committed(host, delivery);
    await this.relay.done(delivery);
    await host.capture("before-record-loss");
    const inherited = matching(await host.stored("transcript"), host.id, words);
    assert.equal(inherited.length, 1);
    await host.kill();
    await host.replaceStored("records");
    let target = host;
    if (name === "marked-card-fork") {
      assert.equal(
        host.placement,
        "local",
        "The marked-card fork needs an actual local Claude fork; pod disk replacement uses record-deleted"
      );
      target = this.host(join(host.dir, "fork"), true, undefined, undefined, host.root);
      target.forkFrom = host.id;
      await target.start();
    } else await host.start(true);
    await this.again(target, delivery, words);
    await target.capture("rebuilt-records");
    const own = marker("after-record-loss");
    const mail = await this.send(target, own);
    await this.shown(target, own);
    await this.committed(target, mail);
    await this.relay.done(mail);
  }
  async burst(host: Host, atTerminal = false): Promise<void> {
    const busy = await startBusyTurn(this, host);
    const messages = Array.from({ length: 16 }, (_, index) =>
      marker(`burst-${String(index).padStart(2, "0")}`)
    );
    const deliveries: Json[] = [];
    for (const words of messages) deliveries.push(await this.send(host, words));
    if (atTerminal && storesNotesLate(this.rig.claudeVersion)) await Bun.sleep(NOTES_WRITTEN_MS);
    else if (atTerminal) for (const words of messages) await this.shown(host, words);
    else for (const delivery of deliveries) this.relay.assertHeld(delivery);
    const before = this.model.requests.length;
    this.model.release(busy);
    for (const [index, words] of messages.entries()) {
      await this.shown(host, words);
      await this.relay.done(deliveries[index]!);
    }
    if (atTerminal)
      await until("the whole burst, in order, in the first step that follows the reply", () => {
        const next = this.model.requests
          .slice(before)
          .map((row) => JSON.stringify(row.input.messages))
          .find((sent) => messages.some((words) => sent.includes(words)));
        if (next === undefined) return undefined;
        const places = messages.map((words) => next.indexOf(words));
        assert(
          places.every((place, index) => place >= 0 && (index === 0 || place > places[index - 1]!)),
          `The step after the reply did not hold the whole burst in order: ${JSON.stringify(places)}`
        );
        return true;
      });
    const raw = await host.stored("transcript");
    const positions = messages.map((words) => raw.indexOf(words));
    assert(
      positions.every((position, index) => index === 0 || position > positions[index - 1]!),
      "The admitted burst reordered messages"
    );
    await host.capture("burst-16");
  }
  async echo(host: Host): Promise<void> {
    const inputUuid = randomUUID();
    const first = marker("repeat-origin");
    let answered: Json | undefined;
    await until(
      "Claude Code to take the first message",
      async () => {
        answered = await host.socket("inbox", {
          id: randomUUID(),
          inputUuid,
          message: randomUUID(),
          content: first,
        });
        return answered.ok === true ||
          matching(await host.file("transcript"), host.id, first).length === 1
          ? true
          : undefined;
      },
      60_000,
      () => answered
    );
    await this.shown(host, first);
    await host.kill();
    await host.start(true);
    const next = marker("distinct-N");
    const repeatedId = randomUUID(),
      nextId = randomUUID();
    const answer = await host.request("/inbox-sequence", {
      inputs: [
        { id: randomUUID(), kind: "capabilities" },
        { id: repeatedId, inputUuid, message: randomUUID(), content: first },
        { id: nextId, inputUuid: randomUUID(), message: randomUUID(), content: next },
      ],
      waitMs: 35_000,
    });
    assert(answer.ok);
    const seen = (await answer.json()) as Json;
    writeFileSync(join(host.dir, "repeat-echo-answers.json"), JSON.stringify(seen, null, 2));
    assert(
      seen.answers.some((row: Json) => row.answer.id === nextId && row.answer.ok === true),
      "Distinct N did not complete before restart after a repeat-only echo"
    );
    assert(
      !seen.answers.some((row: Json) => row.answer.id === repeatedId && row.answer.ok === true),
      "A repeat-only echo was called taken"
    );
    assert.equal(matching(await host.file("transcript"), host.id, first).length, 1);
    await this.shown(host, next);
    await host.capture("distinct-N-before-restart");
  }
  async follows(host: Host, fresh: boolean): Promise<void> {
    const topic = `notifications.team.host-records-${randomUUID()}`;
    await host.prompt(`HOST-RECORDS-FOLLOW:${topic}`);
    await until("the production subscription", async () => {
      const response = await fetch(`${this.rig.listener}/v1/interests/${host.id}`);
      assert(response.ok);
      return ((await response.json()) as Json).topics?.includes(topic) ? true : undefined;
    });
    const first = marker("follow-before");
    await this.relay.publish(host.id, first, {}, topic);
    await this.shown(host, first);
    await host.capture("follows-before");
    await host.kill();
    const backlog = marker("follow-backlog");
    await this.relay.publish(host.id, backlog, {}, topic);
    const next = fresh ? this.host(join(host.dir, "fresh")) : host;
    await next.start(!fresh);
    if (fresh) {
      const response = await fetch(`${this.rig.listener}/v1/interests/${next.id}`);
      assert(response.ok);
      assert(
        !((await response.json()) as Json).topics?.includes(topic),
        "A new session inherited predecessor follows"
      );
      assert.equal(matching(await next.file("transcript"), next.id, backlog).length, 0);
      await host.start(true);
      await this.shown(host, backlog);
    } else {
      await this.shown(host, backlog);
      const later = marker("follow-later");
      await this.relay.publish(host.id, later, {}, topic);
      await this.shown(host, later);
    }
    await next.capture("follows-after");
  }
  async take(host: Host, words: string, person = false): Promise<Json> {
    const delivery = await this.send(host, words, person);
    await this.shown(host, words);
    await this.relay.done(delivery);
    return delivery;
  }
  async changeBuild(
    host: Host,
    build: "base" | "head",
    between?: () => Promise<unknown>
  ): Promise<void> {
    if (host.active) {
      await host.capture(`before-${build}-${host.generation}`);
      await host.kill();
    }
    await between?.();
    host.image = build === "base" ? this.selection.baseImage : undefined;
    await host.start(true, build === "base" ? this.rig.basePlugin : this.rig.plugin);
  }
  private async commandCut(host: Host): Promise<void> {
    const sent: BaseMessage[] = [];
    await cutCommand({
      relay: this.relay,
      model: this.model,
      session: host.id,
      dir: host.dir,
      command: (mark) => {
        host.files["config/commands/hr-cut.md"] =
          `---\ndescription: The long command of the return proof.\nallowed-tools: Bash\n---\n!\`${this.model.command(mark)}\`\n`;
        return `/hr-cut ${mark}`;
      },
      handle: async (label) => {
        const words = marker(label);
        sent.push({ words, delivery: await this.take(host, words) });
      },
      changeBuild: (build, between) => this.changeBuild(host, build, between),
      rows: async (words) => matching(await host.stored("transcript"), host.id, words).length,
      baseTells: false,
      mayShow: host.placement === "pod",
      boundary: host.placement === "pod" ? undefined : () => firstHalf(this, host, sent),
    });
  }
  /** The return of a session whose launcher keeps it in the session database, each time on an empty disk. */
  private async returnedOnTheDatabase(dir: string): Promise<void> {
    const host = this.host(dir, false);
    const legion = await baseLegion(this.rig);
    host.localKeeper = true;
    host.legion = legion;
    await host.start(false, this.rig.basePlugin);
    await this.returned(
      host,
      (build, between) =>
        this.changeBuild(host, build, async () => {
          await between?.();
          host.emptyRoot();
          host.legion = build === "base" ? legion : undefined;
        }),
      true
    );
  }
  private async returned(
    host: Host,
    changeBuild: ReturnAndBackOptions["changeBuild"] = (build, between) =>
      this.changeBuild(host, build, between),
    losesFiles = false
  ): Promise<void> {
    await returnAndBack({
      losesFiles,
      boundary: losesFiles ? undefined : (sent) => firstHalf(this, host, sent),
      relay: this.relay,
      dir: host.dir,
      session: () => host.id,
      handle: async (label, from) => {
        const words = marker(label);
        return { words, delivery: await this.take(host, words, from === "person") };
      },
      changeBuild,
      follow: (topic) => follow(this, host, topic),
      unfollow: (topic) => follow(this, host, topic, true),
      interests: () => interests(this, host),
      shown: (words, expected) => this.shown(host, words, expected),
      rows: async (words) => matching(await host.stored("transcript"), host.id, words).length,
      again: async (sent, expected) => {
        await repeated(this, host, sent, expected);
        await handed(this, host, sent.delivery.data, sent.words, expected);
      },
    });
    if (host.active) await host.capture("returned-and-back");
  }
  private async outageLine(host: Host): Promise<void> {
    await outageLine({
      stack: this.stackCommand,
      handle: async (label) => (await handled(this, host, label)).words,
      restart: async () => {
        await host.kill();
        await host.start(true);
      },
      lines: () => host.stored("transcript"),
      shown: (words) => this.shown(host, words),
      records: async () => hostRecords(await host.stored("records")),
      requests: () => this.model.requests,
    });
    await host.capture("outage-line");
  }
  private recordsOf(host: Host): RecordsHost {
    const control = join(host.root, "proof", "control.json");
    return {
      relay: this.relay,
      id: host.id,
      dir: host.dir,
      recordsFile: host.recordsFile(),
      tag,
      handle: (label) => handled(this, host, label),
      rows: async () => matching(await host.stored("transcript"), host.id, "").map(rowText),
      queued: async () => heldNotes(await host.stored("transcript")).join("\n"),
      agentReads: async () => {
        if (storesNotesLate(this.rig.claudeVersion)) await host.prompt(tag("the-agent-reads"));
      },
      asked: async (asked) =>
        jsonl(await host.file("events")).filter(({ operation }) => operation === asked).length,
      silence: (operation) => {
        host.requireProofHook();
        if (operation === undefined) rmSync(control);
        else writeFileSync(control, JSON.stringify({ operation, action: "unavailable" }));
      },
      askToFollow: (topic) => host.promptStarted(`HOST-RECORDS-FOLLOW:${topic}`),
      follows: async (topic) => (await interests(this, host)).includes(topic),
      stop: () => host.kill(),
      start: () => host.start(true, this.rig.plugin, false),
      capture: (label) => host.capture(label),
    };
  }
  private retryOf(host: Host): RetrySession {
    return {
      relay: this.relay,
      id: host.id,
      dir: host.dir,
      tag,
      works: async () => {
        const busy = await startBusyTurn(this, host);
        return () => this.model.release(busy);
      },
      rows: async (words) => matching(await host.stored("transcript"), host.id, words).map(rowText),
      restart: () => restart(host),
      capture: (label) => host.capture(label),
    };
  }
  /** The held turn follows a topic that the session follows already, since a new follow would wait for the records. */
  private async lineOf(host: Host, isTerminal: boolean): Promise<LineSession> {
    const topic = `notifications.team.host-records-line-${randomUUID()}`;
    await follow(this, host, topic);
    return {
      relay: this.relay,
      id: host.id,
      dir: host.dir,
      tag,
      prompt: (words) => host.prompt(words),
      heldTurn: async (words) => {
        this.model.hold(words);
        await host.prompt(`${words} HOST-RECORDS-FOLLOW:${topic}`);
        await until("the turn with a tool call to reach the model", () =>
          this.model.requests.some(({ input }) => JSON.stringify(input.messages).includes(words))
            ? true
            : undefined
        );
        return () => this.model.release(words);
      },
      requests: async () =>
        this.model.requests
          .filter(({ input }) => (input.tools ?? []).length > 0)
          .map(({ input }) => JSON.stringify(input.messages)),
      rows: async () =>
        matching(await host.stored("transcript"), host.id, "").map((row) => ({
          at: Date.parse(row.timestamp),
          text: rowText(row),
        })),
      kept: async () => heldNotes(await host.stored("transcript")).join("\n"),
      silence: (isSilent) => (isSilent ? host.control("read") : host.clearControl()),
      asked: async () =>
        jsonl(await host.file("events"))
          .filter(({ operation }) => operation === "read")
          .map(({ at }) => at),
      cutOff: async () =>
        jsonl(await host.stored("transcript")).filter((row) =>
          rowText(row).startsWith("[Request interrupted")
        ).length,
      capture: (label) => host.capture(label),
      ...(isTerminal ? {} : { isCard: true }),
      ...(!isTerminal || storesNotesLate(this.rig.claudeVersion) ? { storesLate: true } : {}),
    };
  }
  /** How a session behind the bridge is stopped at a row: its plugin is a process of its own, and stops before a busy Claude Code writes the row. */
  private cutSession(host: Host): CutSession {
    return {
      relay: this.relay,
      id: host.id,
      dir: host.dir,
      tries: 1,
      stopAtTheRow: async (words, sort) => {
        const busy = await startBusyTurn(this, host);
        const delivery = await this.send(host, words, sort === "person");
        await Bun.sleep(HANDED_OVER_MS);
        const plugins = owned((environment) =>
          environment.includes(`HOST_RECORDS_RUN=${host.run}`)
        ).filter(({ argv }) => argv[1]?.endsWith("envoy-channel.js"));
        assert.equal(plugins.length, 1, "The session has not one plugin process");
        await freeze(plugins[0]!.pid);
        this.model.release(busy);
        await this.shown(host, words);
        return delivery;
      },
      rows: async (words) => matching(await host.stored("transcript"), host.id, words).length,
      isRecorded: async (delivery) =>
        completions(await host.stored("records"), delivery).length > 0,
      kill: () => host.kill(),
      start: () => host.start(true),
      capture: (label) => host.capture(label),
    };
  }
  async receipt(host: Host, name: string, workload: ReceiptWorkload): Promise<void> {
    const control = name === "periodic-save-control";
    host.requireProofHook();
    const p99 = await measureReceipts(this, host, workload, { quietOnly: control }, (topic) =>
      follow(this, host, topic)
    );
    assert(
      JSON.parse(readFileSync(join(host.dir, "receipt-summary.json"), "utf8")).repeatTimes,
      "The packed plugin logged no hand-over, so nothing says how long a crash can repeat a message"
    );
    if (!control) {
      assert(
        p99 <= RECEIPT_LIMIT_MS,
        `Storage-to-durable-receipt p99 ${p99}ms is over ${RECEIPT_LIMIT_MS}ms`
      );
      return;
    }
    const events = jsonl(await host.file("keeperEvents"));
    writeFileSync(
      join(host.dir, "keeper-events.jsonl"),
      events.map((event) => JSON.stringify(event)).join("\n") + "\n"
    );
    assert(
      events.some((event) => event.operation === "periodic-only" && event.sessionId === host.id),
      "The launcher of this build saves when it is asked, so it is not the build that the control needs"
    );
    assert(
      p99 > RECEIPT_LIMIT_MS,
      `A launcher that saves only every two seconds met the ${RECEIPT_LIMIT_MS}ms bound (${p99}ms)`
    );
  }
  /** How this host's sessions are opened for the answers that Dispatch does not take. */
  answering(isByBridge = false): OpenSession {
    return claudeSessions(this, isByBridge);
  }
  private async inOwnSessions(work: () => Promise<void>): Promise<void> {
    const from = this.hosts.length;
    let hasFailed = false;
    try {
      await work();
    } catch (error) {
      hasFailed = true;
      throw error;
    } finally {
      await saveFinal(this.hosts.slice(from), hasFailed);
    }
  }
  async run(schedule: Schedule, dir: string): Promise<void> {
    if (schedule.name.startsWith("answer-")) {
      await this.inOwnSessions(() =>
        runAnswers(
          schedule.name.replace(BY_BRIDGE, ""),
          this.answering(schedule.name.endsWith(BY_BRIDGE)),
          ["question", "command"],
          dir,
          this.selection.placement === "pod" ? PODS_AT_ONCE : undefined
        )
      );
      return;
    }
    const delayed = /^command-delay-(restart|store|turn)$/.exec(schedule.name.replace(BY_BRIDGE, ""));
    if (delayed !== null) {
      await this.inOwnSessions(() => claudeDelayedCommand(this, dir, !schedule.name.endsWith(BY_BRIDGE), delayed[1] as CommandDelay));
      return;
    }
    if (schedule.case === "stop" &&
        (schedule.name === "main-early" || schedule.name === "main-late")) {
      const cut = schedule.name;
      await this.inOwnSessions(() => claudeMainStop(this, dir, cut));
      return;
    }
    if (schedule.case === "stop" &&
        ["still-in-envoy", "still-in-envoy-by-bridge"].includes(schedule.name)) {
      await this.inOwnSessions(() =>
        claudeEnvoyOnlyStop(this, dir, !schedule.name.endsWith(BY_BRIDGE))
      );
      return;
    }
    if (schedule.name === "early-return") {
      await this.inOwnSessions(() => claudeEarlyReturn(this, dir));
      return;
    }
    if (schedule.name === "early-return-synthetic-resume-only") {
      await this.inOwnSessions(() => claudeEarlyReturnResumeOnly(this, dir));
      return;
    }
    if (schedule.name === "early-return-missing-records") {
      await this.inOwnSessions(() => claudeEarlyReturnMissingRecords(this, dir));
      return;
    }
    const later = {
      "corrected-words": claudeCorrectedWords,
      "killed-after-the-note": claudeKilledAfterTheNote,
      "killed-after-accept-before-note": claudeKilledAfterAcceptBeforeNote,
      "killed-after-accept-before-note-command": claudeKilledAfterAcceptedCommand,
      "killed-at-the-take": claudeKilledAtTheTake,
      "retry-with-its-own-key": claudeRetryWithItsOwnKey,
      "late-while-dispatch-is-away": claudeLateWhileDispatchIsAway,
      "other-mode-after-the-upgrade": claudeOtherModeAfterTheUpgrade,
      "ended-before-its-request": claudeEndedInTheHook,
      "ended-in-a-compaction": claudeEndedInTheCompaction,
      "cleared-in-a-compaction": claudeClearedInTheCompaction,
      "long-compaction": claudeInALongCompaction,
      "server-comes-back": claudeServerComesBack,
      "ended-in-a-later-compaction": claudeEndedInALaterCompaction,
      "model-thinks-first": claudeThinksFirst,
      "stopped-before-its-request": claudeStoppedBeforeItsRequest,
      "ended-before-any-answer": claudeEndedBeforeAnyAnswer,
      "taken-back-with-a-prompt": claudeTakenBackWithAPrompt,
      "taken-back-after-a-compaction": claudeTakenBackAfterACompaction,
      "taken-back-after-an-overflow": claudeTakenBackAfterAnOverflow,
      "request-fails": claudeRequestFails,
      "stopped-in-a-pane": claudeStoppedInAPane,
      "two-cards-in-the-hook": claudeTwoCardsInTheHook,
      "left-by-the-conversation": claudeLeftByTheConversation,
      "cards-beside-a-side-question": claudeCardsBesideASideQuestion,
      "retried-then-stopped": claudeRetriedThenStopped,
      "stopped-on-its-line": claudeStoppedOnItsLine,
      "dropped-after-a-stop": claudeDroppedAfterAStop,
      "refused-before-a-stop": claudeRefusedBeforeAStop,
      "stopped-in-the-hand-over": claudeStoppedInTheHandOver,
      "stopped-in-its-save": claudeStoppedInItsSave,
      "waits-behind-a-line": claudeWaitsBehindALine,
      "quoted-then-compacted": claudeQuotedThenCompacted,
      "refused-until-the-turn-ends": claudeRefusedUntilTheTurnEnds,
      "escaped-before-a-switch": claudeEscapedBeforeASwitch,
      "steps-fail": claudeStepsFail,
      "late-cards": claudeLateCards,
      "late-quote": claudeLateQuote,
      "unsaved-line": claudeUnsavedLine,
      "card-at-a-lost-link": claudeCardAtALostLink,
      "server-away-after-a-clear": claudeServerAwayAfterAClear,
      "while-the-link-moves": claudeWhileTheLinkMoves,
      "two-terminals-after-a-lost-server": claudeTwoTerminalsAfterALostServer,
      "asked-in-the-other-terminal": claudeAskedInTheOtherTerminal,
      "slow-start-hook": claudeSlowStartHook,
      "plugin-updated": claudePluginUpdated,
      "plugins-reloaded": claudePluginsReloaded,
      "terminals-that-exchange-sessions": claudeTerminalsThatExchangeSessions,
      "killed-server-on-an-older-bun": claudeKilledServerOnAnOlderBun,
      "asleep-after-a-clear": claudeAsleepAfterAClear,
      "role-taken": claudeRoleTaken,
      "role-after-a-clear": claudeRoleAfterAClear,
      "role-stays-beside": claudeRoleStaysBeside,
      "beside-a-background-agent": claudeBesideABackgroundAgent,
      "carried-then-compacted": claudeCarriedThenCompacted,
      "card-before-the-step": claudeCardBeforeTheStep,
      "two-terminals-one-command": claudeTwoTerminals,
      "two-terminals-open": claudeTwoTerminalsOpen,
      "side-question-unanswered": claudeSideQuestionUnanswered,
    }[schedule.name.replace(BY_BRIDGE, "")];
    if (later !== undefined) {
      await this.inOwnSessions(() => later(this, dir, !schedule.name.endsWith(BY_BRIDGE)));
      return;
    }
    if (schedule.name === "new-workspace") {
      await this.inOwnSessions(() => newWorkspace(this, dir));
      return;
    }
    const forkTopics = claudeForkTopics[schedule.name];
    if (forkTopics !== undefined) {
      await this.inOwnSessions(() => forkTopics(this, dir));
      return;
    }
    if (schedule.name === "cut-off-turn") {
      await this.inOwnSessions(() => cutOffTurns(this, dir));
      return;
    }
    if (schedule.name.startsWith("saved-cards-")) {
      await this.inOwnSessions(() => savedCards(this, schedule.name, dir));
      return;
    }
    if (schedule.name === "held-card") {
      await this.inOwnSessions(() => heldCard(this, dir));
      return;
    }
    if (schedule.case === "expiry") requireKeyedGaps(this.rig);
    const local = this.selection.placement === "local";
    if (schedule.base && !(local ? this.rig.basePlugin : this.selection.baseImage)) {
      throw new Refusal(
        local
          ? `${schedule.case}/${schedule.name} requires --base <40-hex commit> packed by host-records-stack.sh`
          : `${schedule.case}/${schedule.name} requires --base-image <image@sha256:digest>`
      );
    }
    if (schedule.name === "older-bridge") {
      await this.inOwnSessions(() => olderBridge(this, dir));
      return;
    }
    if (schedule.name === "native-paced") {
      await this.inOwnSessions(() => claudePacedOnNative(this, dir));
      return;
    }
    const onNative = { "native-stop-beside-a-question": claudeStopsBesideAQuestion("steer"), "native-stop-beside-a-question-after-a-card": claudeStopsBesideAQuestion("aside"), "native-stop-beside-a-question-first": claudeStopsBesideAQuestion("steer", true), "native-saved-stop-on-the-relay": claudeSavedOnTheRelay("stop"), "native-saved-goes-on-on-the-relay": claudeSavedOnTheRelay("goes-on"), "native-tries-appends": claudeTriesAppends, "native-keeps-notes": claudeKeepsNotes, "native-store-loss-at-work": claudeWorksAtTheStoreLoss, "native-store-loss-while-stopped": claudeIsStoppedAtTheStoreLoss, "native-never-sees-a-project": claudeNeverSeesAProject, "native-commands-around-a-clear": claudeCommandsAroundAClear, "native-commands-under-another-id": claudeCommandsUnderAnotherId, "native-lost-record": claudeLosesItsRecord, "native-gaps": claudeGapsOnNative, "native-ends-unread": claudeEndsWithUnreadMail, "native-origin": claudeOriginOnNative, "native-there-and-back": claudeMovesThereAndBack, "native-loses-a-project": claudeLosesAProject, "native-stop-after-the-way-back": claudeStopsOnNative(true, false), "native-stop-after-a-second-send": claudeStopsOnNative(false, true), "native-stop-after-both": claudeStopsOnNative(true, true), "native-stop-after-a-second-send-on-the-relay": claudeStopsOnNative(false, true, true), "native-stop-after-a-second-send-aside-first": claudeStopsOnNative(false, true, false, true), "native-stop-after-a-second-send-on-the-relay-aside-first": claudeStopsOnNative(false, true, true, true), "native-commands-on-the-relay": claudeCommandsOnTheRelay, "native-quiet-cards": claudeQuietCards("goes-on"), "native-quiet-cards-after-a-kill": claudeQuietCards("dies"), "native-quiet-cards-at-a-clear": claudeQuietCards("clears"), "native-server-dies-in-the-clear": claudeDiesInTheClear("server"), "native-dies-in-the-clear": claudeDiesInTheClear("all"), "native-goes-back-to-the-left": claudeGoesBackToTheLeft, "native-goes-back-on-the-relay": claudeGoesBackOnTheRelay, "native-goes-back-in-new-programs": claudeGoesBackInNewPrograms, "native-goes-back-in-a-new-program": claudeGoesBackInANewProgram, "native-kept-card-at-a-stop": claudeKeepsCards("stop"), "native-kept-card-at-a-kill": claudeKeepsCards("kill"), "native-follows-while-stopped": claudeFollowsWhileStopped, "native-clears-after-a-second-program": claudeClearsAfterASecondProgram, "native-goes-back-once-answered": claudeGoesBackOnceAnswered("in one program"), "native-goes-back-once-answered-in-a-new-program": claudeGoesBackOnceAnswered("in a new program for the newer one"), "native-goes-back-once-answered-in-new-programs": claudeGoesBackOnceAnswered("in a new program for each"), "native-how-many-wait": claudeTellsHowManyWait }[schedule.name as string];
    if (onNative !== undefined) {
      await this.inOwnSessions(() => onNative(this, dir));
      return;
    }
    if (schedule.name === "return-on-the-database") {
      await this.inOwnSessions(() => this.returnedOnTheDatabase(dir));
      return;
    }
    const workload = schedule.case === "receipt-time" ? readReceiptWorkload() : undefined;
    const cleared = local && schedule.name === "new-session";
    const terminal =
      cleared ||
      (local &&
        (schedule.base ||
          [
            "terminal-retained-handle",
            "side-question",
            "terminal-save",
            "outage-line",
            "line-stops-nothing",
            "retry-in-the-other-mode",
            "records-silent",
            "records-damaged",
            "records-removed",
          ].includes(schedule.name)));
    const from = this.hosts.length;
    const host = this.host(dir, terminal);
    host.localKeeper =
      local && ["keeper-message", "database-save", "periodic-save-control"].includes(schedule.name);
    if (cleared) host.pluginData = PLUGIN_DIR_DATA;
    if (schedule.base && !local) host.image = this.selection.baseImage;
    await host.start(false, schedule.base ? this.rig.basePlugin : this.rig.plugin);
    const inputs =
      schedule.case === "handled" && this.selection.host === "claude"
        ? (["session", "steer"] as const)
        : (["session"] as const);
    const crashes = async (operation: string): Promise<void> => {
      for (const input of inputs)
        await this.crash(host, operation, input, false, input === "steer" ? "person-" : "");
    };
    let hasFailed = false;
    try {
      switch (schedule.name) {
        case "keeper-message":
          await this.startup(host);
          break;
        case "store-unavailable":
        case "before-admission":
          await this.outage(host, "read");
          break;
        case "read-failure":
          await this.outage(host, "findRow");
          break;
        case "after-exposure":
          await this.outage(
            host,
            this.selection.host === "pi" ? "after-confirmRow" : "confirmRow",
            true
          );
          break;
        case "records-silent":
          await silentRecords(this.recordsOf(host));
          break;
        case "records-damaged":
          await damagedRecords(this.recordsOf(host));
          break;
        case "records-removed":
          await removedRecords(this.recordsOf(host));
          break;
        case "line-stops-nothing":
        case `line-stops-nothing${BY_BRIDGE}`:
          await lineStopsNothing(await this.lineOf(host, terminal));
          break;
        case "effect-before-record":
          await crashes("after-confirmRow");
          break;
        case "record-before-answer":
          await crashes("after-append");
          await this.nextMail(host);
          break;
        case "before-effect":
          await crashes("findRow");
          break;
        case "message-kinds":
          await messageKinds(this, host);
          break;
        case "side-question":
          await sideQuestion(this, host);
          break;
        case "two-routes":
          await twoRoutes(this, host);
          break;
        case "over-20000-records":
          await manyRecords(this, host);
          break;
        case "later-attempts":
          await laterAttempts(this, host);
          break;
        case "retry-in-the-other-mode":
        case `retry-in-the-other-mode${BY_BRIDGE}`:
          await retriedInTheOtherMode(this.retryOf(host));
          break;
        case "nats-restore":
          await streamRestored(this, host);
          break;
        case "outage-line":
          await this.outageLine(host);
          break;
        case "queue-operation-only":
          await this.crash(host, "after-confirmRow", "session", true);
          break;
        case "replacement-fence":
          await this.replacement(host);
          break;
        case "record-deleted":
        case "marked-card-fork":
          await this.loss(host, schedule.name);
          break;
        case "kill-at-the-row":
          await killedAtTheRow(this.cutSession(host));
          break;
        case "burst-admission": {
          await this.burst(host);
          const terminalHost = this.host(join(host.dir, "terminal"), true);
          await terminalHost.start();
          await this.burst(terminalHost, true);
          break;
        }
        case "bridge-repeat-echo":
          await this.echo(host);
          break;
        case "restart-backlog":
          await this.follows(host, false);
          break;
        case "new-session":
          if (host.placement === "pod") await this.follows(host, true);
          else await clearedSession(this, host);
          break;
        case "old-launcher-saves":
          await oldLauncherSaves(this, host);
          break;
        case "old-pod-saves":
          await savedBetweenReads(this, host);
          break;
        case "unseen-post":
          await upgradedWithoutRecord(this, host);
          break;
        case "role-message":
          await roleMessage(
            host,
            this.relay,
            this.rig.listener,
            () => host.start(true),
            (of, words) => this.shown(of, words)
          );
          break;
        case "legion-role-stays": {
          const daemon = new ClaimDaemon(join(host.dir, "daemon-requests.jsonl"));
          const gate = await ListenerGate.open(this.rig.listener, host.dir);
          try {
            await host.kill();
            host.listener = gate.url;
            host.environment = {
              ...host.environment,
              LEGION_BOOT_TOKEN: daemon.bootToken,
              LEGION_DAEMON_URL: daemon.url,
              LEGION_GENERATION: "1",
              LEGION_STALL_REMINDER_MS: "3600000",
              LEGION_STALL_RESUME_MS: "3600000",
            };
            daemon.generation = 1;
            await host.start(true);
            await legionRoleStays(
              {
                relay: this.relay,
                gate,
                session: host.id,
                dir: host.dir,
                takes: async (role) => (await host.promptStarted(`HOST-RECORDS-ROLE:${role}`))(),
                shown: (words) => this.shown(host, words),
                rows: async (words) => matching(await host.stored("transcript"), host.id, words).length,
                requests: () => this.model.requests,
                leave: () => host.kill(),
                comeBack: () => host.start(true),
              },
              daemon.claimToken
            );
          } finally {
            daemon.stop();
            gate.close();
          }
          break;
        }
        case "role-moves": {
          const gate = await ListenerGate.open(this.rig.listener, host.dir);
          try {
            await host.kill();
            host.listener = gate.url;
            await host.start(true);
            await roleMoves({
              relay: this.relay,
              gate,
              session: host.id,
              dir: host.dir,
              takes: async (role) => (await host.promptStarted(`HOST-RECORDS-ROLE:${role}`))(),
              asksFor: (role) => host.promptStarted(`HOST-RECORDS-ROLE:${role}`),
              shown: (words) => this.shown(host, words),
              rows: async (words) => matching(await host.stored("transcript"), host.id, words).length,
              requests: () => this.model.requests,
              leave: () => host.kill(),
              comeBack: () => host.start(true),
            });
          } finally {
            gate.close();
          }
          break;
        }
        case "topics-asked-by-name":
        case "asked-while-a-person-ends":
        case "unsubscribe-refused-at-the-kill":
        case "unsubscribed-by-a-person":
        case "unsubscribed-in-the-other-spelling":
        case "unsubscribed-while-it-follows": {
          const session = {
            relay: this.relay,
            session: host.id,
            dir: host.dir,
            follow: (topic: string) => follow(this, host, topic),
            interests: () => interests(this, host),
            shown: (words: string) => this.shown(host, words),
            rows: async (words: string) =>
              matching(await host.stored("transcript"), host.id, words).length,
            leave: async () => {
              await host.kill();
              rmSync(join(host.root, "proof", "control.json"), { force: true });
            },
            comeBack: () => host.start(true),
          };
          if (schedule.name === "topics-asked-by-name") {
            await topicsAskedByName({
              ...session,
              unfollow: (topic: string) => follow(this, host, topic, true),
              conversation: () => this.conversationOf(host),
            });
            break;
          }
          if (schedule.name === "asked-while-a-person-ends") {
            const answers = async (): Promise<number> => (await this.conversationOf(host)).split("removed").length;
            const gate = await ListenerGate.open(this.rig.listener, host.dir);
            try {
              await session.leave();
              host.listener = gate.url;
              await session.comeBack();
              await askedWhileAPersonEnds({
                ...session,
                gate,
                unfollow: (topic: string) => follow(this, host, topic, true),
                conversation: () => this.conversationOf(host),
                records: () => host.stored("records"),
                asks: (topic: string) => host.promptStarted(`HOST-RECORDS-FOLLOW:${topic}`),
                says: async (words: string) => {
                  const before = await answers();
                  await (await host.promptStarted(words))();
                  await until("the answer of the agent's own unsubscribe", async () => ((await answers()) > before ? true : undefined), 120_000);
                },
              });
            } finally {
              gate.close();
            }
            break;
          }
          if (schedule.name === "unsubscribed-by-a-person") {
            await unsubscribedByAPerson(session);
            break;
          }
          if (schedule.name === "unsubscribed-in-the-other-spelling") {
            await unsubscribedInTheOtherSpelling(session);
            break;
          }
          host.requireProofHook();
          const heldSession = {
            ...session,
            asks: (topic: string) => host.promptStarted(`HOST-RECORDS-FOLLOW:${topic}`),
            hold: (operation: string) => host.control(operation, "hold"),
            points: async () => {
              const file = join(host.root, "proof", "events.jsonl");
              return existsSync(file) ? jsonl(readFileSync(file, "utf8")) : [];
            },
            records: async () => hostRecords(await host.stored("records")),
          };
          if (schedule.name === "unsubscribed-while-it-follows") {
            await unsubscribedWhileItFollows(heldSession);
            break;
          }
          const gate = await ListenerGate.open(this.rig.listener, host.dir);
          try {
            await session.leave();
            host.listener = gate.url;
            await session.comeBack();
            await unsubscribeRefusedAtTheKill({ ...heldSession, gate });
          } finally {
            gate.close();
          }
          break;
        }
        case "keeper-blank-line": {
          const words = marker("blank-line");
          const delivery = await this.send(host, words);
          await this.shown(host, words);
          await this.relay.done(delivery);
          await host.kill();
          if (host.placement === "local") {
            appendFileSync(host.localTranscript(), "\n");
            appendFileSync(host.recordsFile(), "\n");
          }
          await host.start(true);
          const again = marker("after-blank");
          const next = await this.send(host, again);
          await this.shown(host, again);
          await this.relay.done(next);
          if (host.placement === "pod")
            assert(
              (await host.stored("records")).includes("\n\n"),
              "No keeper opening blank-line padding was present"
            );
          await host.capture("blank-line-resume");
          break;
        }
        case "after-answer": {
          const words = marker("after-answer");
          const delivery = await this.send(host, words);
          await this.shown(host, words);
          await this.committed(host, delivery);
          await this.relay.done(delivery);
          const pWords = marker("after-answer-person");
          await this.relay.person(host.id, pWords, "steer");
          const pDelivery = await this.relay.delivery(host.id, pWords);
          await this.shown(host, pWords);
          await this.committed(host, pDelivery);
          await this.relay.done(pDelivery);
          await host.capture("after-answer");
          const uid = host.uid;
          await host.kill();
          await host.start(true);
          if (host.placement === "pod")
            assert.notEqual(host.uid, uid, "A restart reused the old pod and disposable disk");
          for (const [sent, text] of [
            [delivery, words],
            [pDelivery, pWords],
          ] as const) {
            await this.relay.replay(sent);
            assert.equal(
              matching(await host.stored("transcript"), host.id, text).length,
              1,
              "A message showed again after its answer and a restart"
            );
          }
          await this.relay.done(
            await this.relay.deliverDirectly(host.id, this.relay.laterAttempt(pDelivery.data, 2))
          );
          assert.equal(
            matching(await host.stored("transcript"), host.id, pWords).length,
            1,
            "Retry within 72h handed directly to host was not suppressed"
          );
          break;
        }
        case "requested-save":
        case "terminal-save":
        case "database-save":
        case "periodic-save-control":
          await this.receipt(host, schedule.name, workload!);
          break;
        case "two-losses-quiet-control":
          await expiryLosses(this, host);
          if (this.selection.host === "claude") await lossesTold(host, 2);
          break;
        case "reconnect-losses":
          await reconnectLosses(this, host);
          break;
        case "unread-losses":
          await unreadLosses({
            relay: this.relay,
            listener: this.rig.listener,
            session: host.id,
            stackCommand: this.stackCommand,
            leave: () => host.kill(),
            comeBack: () => host.start(true),
            handle: async (label) => {
              await handled(this, host, label);
            },
            rows: async (words) =>
              matching(await host.stored("transcript"), host.id, words).map(rowText),
          });
          if (this.selection.host === "claude") await lossesTold(host, 5);
          break;
        case "terminal-retained-handle":
          await terminalRetained(this, host);
          break;
        case "legacy-takeover":
          await legacyTakeover(this, host);
          break;
        case "return-and-back":
          await this.returned(host);
          break;
        case "cut-command":
          await this.commandCut(host);
          break;
        case "pasted-card":
          await pastedCards(this, host);
          break;
        case "card-in-a-turn":
          await cardsInATurn(this, host);
          break;
        case "waiting-message":
          await waitingAtTheUpgrade(this, host);
          break;
        case "source-collisions":
          await sourceCollisions(this, host);
          break;
        case "session-dispatch-collision":
          await originCollision(this, host);
          break;
        case "quoted-native-line":
          await quotedNative(this, host);
          break;
        case "stop-not-known-retry":
          await stopRetry(this, host);
          break;
        case "released-plugin-stop":
          await releasedPluginStop(this, host);
          break;
        case "stop-unechoed":
          await stopUnechoed(this, host);
          break;
        case "database-restore":
          await databaseRestore(this, host);
          break;
        case "new-old-new":
          await rollback(this, host);
          break;
        default:
          throw new Refusal(`No Claude implementation for ${schedule.case}/${schedule.name}`);
      }
    } catch (error) {
      hasFailed = true;
      throw error;
    } finally {
      await saveFinal(this.hosts.slice(from), hasFailed);
    }
  }
  async close(): Promise<void> {
    const hosts = [...this.hosts].reverse();
    const failures: unknown[] = [];
    for (const host of hosts)
      if (host.active) await host.kill().catch((error) => failures.push(error));
    for (const host of hosts) host.removeRoot();
    if (failures.length > 0)
      throw new AggregateError(
        failures,
        `Stopping the hosts failed: ${failures.map(String).join("; ")}`
      );
  }
}
