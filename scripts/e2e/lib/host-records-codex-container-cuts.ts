import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { existsSync, mkdirSync, readFileSync, renameSync, rmSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { renderInbound } from "../../../packages/envoy-client/src/delivery";
import { frameIdentity } from "../../../packages/envoy-client/src/host/frame-identity";
import type { CodexInstall } from "./host-records-codex-host";
import { readRollouts, shownRows } from "./host-records-codex-rollout";
import { DispatchGate } from "./host-records-dispatch-gate";
import type { Rig } from "./host-records-host";
import type { Relay } from "./host-records-relay-wire";
import { bounded, command, hostRecords, jsonl, type Json, present, Process, until, withoutMarks } from "./host-records-runtime";

export type CutBoundary = "before-line" | "line-before-record" | "record-before-answer" | "after-answer";
export type CutKind = "direct" | "topic" | "person" | "side-question";
export type CutMutation = "none" | "hide-card-keep-record" | "hide-card-drop-record";
type Input = { source: string; target: string };
type Container = { arm: string; path: string; config: string; process?: Process; removed: boolean };
type Mail = { kind: CutKind; words: string; messageId: string; eventId: string; sideId?: string; delivery: Json };
type Live = { id: string; thread: string; market: string; recordsPath: string; topic: string; eventsOffset: number; pluginProcesses: Json[]; enginePid: number };
export type CutOptions = {
  boundary: CutBoundary; kinds: CutKind[]; mutation: CutMutation; expectedFailure?: string;
  root: string; bun: string; helper: string; evidence: string; inputs: string;
  image: string; uid: number; gid: number; cpus: number; memory: string; claim: string; binding: string;
  rig: Rig; scopedRig: Json; install: CodexInstall; readonlyInputs: Input[];
  relay: Relay; transportEnv: NodeJS.ProcessEnv;
  transport: (args: string[], ms?: number) => Promise<string>;
};

function save(path: string, value: unknown): void {
  mkdirSync(dirname(path), { recursive: true, mode: 0o700 });
  const temporary = `${path}.${process.pid}.tmp`;
  writeFileSync(temporary, `${JSON.stringify(value, null, 2)}\n`, { mode: 0o600 });
  // The hold reader and stage controller never see partial command JSON.
  renameSync(temporary, path);
}
function load(path: string): Json { return JSON.parse(readFileSync(path, "utf8")); }
function names(identity: Json | undefined, delivery: Json): boolean {
  if (!identity) return false;
  const envelope = JSON.parse(delivery.data);
  if (identity.source !== envelope.source || identity.sessionId !== delivery.session) return false;
  if (identity.person) return delivery.data.includes(identity.person.id);
  if (identity.eventId !== envelope.event_id) return false;
  return identity.source !== "agent" || (
    (identity.sender === undefined || identity.sender === envelope.source_session) &&
    identity.wordsDigest === frameIdentity(identity.sessionId, renderInbound(delivery.data, identity.sessionId, envelope.topic)).wordsDigest
  );
}

/** Parent owns the cut; native Codex, plugin, model, tmux and QueueWatch stay inside each container. */
export async function runContainerCuts(o: CutOptions): Promise<Json> {
  const held = o.boundary !== "after-answer";
  assert.equal(o.install.head.namesProofVariable, held,
    `${o.boundary} requires ${held ? "held product" : "plain product without proof hooks"}`);
  assert(o.kinds.length > 0 && new Set(o.kinds).size === o.kinds.length, "Choose distinct cut message kinds");
  if (o.mutation !== "none") {
    assert.equal(o.boundary, "record-before-answer", "Card/record mutation is qualified only at record-before-answer");
    assert.equal(o.kinds.length, 1, "A copied-volume control uses one independent cut");
    assert(["direct", "topic"].includes(o.kinds[0]!), "Card-hiding controls need a card-marked direct/topic row");
  }
  const containers: Container[] = [];
  const observations: Json[] = [];
  const cleanupErrors: string[] = [];
  const stopWatching: Array<() => void> = [];
  const manifest = "/legion/container-proof/cut-manifest.json";
  const proof = "/legion/scratch/proof";
  const stageScript = join(o.root, "scripts/e2e/lib/host-records-codex-container-stage.ts");
  const issue = (c: Container, path: string): string => {
    assert(path.startsWith("/legion/"));
    return join(c.path, "issue", path.slice(8));
  };
  const evidencePath = (c: Container, name: string): string => issue(c, `/legion/container-proof/evidence/${c.arm}/${name}`);
  const events = (c: Container, session: string): Json[] =>
    jsonl(present(issue(c, `${proof}/events.jsonl`))).filter((row) => row.binding?.sessionId === session);
  const records = (c: Container, live: Live): Json[] => hostRecords(present(issue(c, live.recordsPath)));
  const completions = (c: Container, live: Live, mail: Mail): Json[] =>
    records(c, live).filter((row) => row.kind === "completion" && names(row.payload?.identity, mail.delivery));
  const owed = (c: Container, live: Live, mail: Mail): Json[] =>
    records(c, live).filter((row) => row.kind === "owed" && names(row.payload?.identity, mail.delivery));
  const shown = (c: Container, mail: Mail) => shownRows(readRollouts(issue(c, o.binding)), mail.words);
  const control = (c: Container, operation: string): void => save(issue(c, `${proof}/control.json`), { operation, action: "hold" });
  const modelRequests = (c: Container, mail: Mail): Json[] => mail.sideId === undefined ? [] :
    jsonl(present(evidencePath(c, "model.jsonl"))).filter((row) =>
      String(row.latest ?? "").includes(`HOST-RECORDS-SIDE:${mail.sideId}`) &&
      !String(row.latest ?? "").includes(`HOST-RECORDS-SIDE-ANSWER-${mail.sideId}`));
  const state = async (c: Container, live: Live, mail: Mail): Promise<Json> => ({
    at: Date.now(), kind: mail.kind, words: mail.words, messageId: mail.messageId, eventId: mail.eventId,
    shown: shown(c, mail).map(({ rollout, start, end }) => ({ thread: rollout.thread, path: rollout.path, start, end })),
    completions: completions(c, live, mail), owed: owed(c, live, mail),
    dispatchReplies: mail.kind === "side-question" ? await o.relay.repliesTo(mail.messageId) : [],
    modelRequests: modelRequests(c, mail), relayAnswers: o.relay.answers(mail.delivery),
  });
  const waitLive = async (c: Container): Promise<Live> => until(`container ${c.arm} live native Codex`, () => {
    const failure = present(evidencePath(c, "failure.json"));
    if (failure) throw new Error(`Native stage failed: ${failure}`);
    if (c.process!.child.exitCode !== null || c.process!.child.signalCode !== null)
      throw new Error(`Native stage exited before live marker: ${JSON.stringify(c.process!.observed())}`);
    const raw = present(evidencePath(c, "live.json"));
    return raw ? JSON.parse(raw) as Live : undefined;
  }, 600_000, () => c.process!.observed());
  const remove = async (c: Container, abrupt: boolean): Promise<void> => {
    if (c.removed || !existsSync(join(c.path, "container.json"))) return;
    await o.transport(["remove", c.path, ...(abrupt && o.boundary === "after-answer" ? ["--immediate"] : [])]);
    c.removed = true;
    const removed = load(join(c.path, "removed.json"));
    if (abrupt) {
      assert.equal(removed.wasRunningBeforeRemoval, true, "Old container was not running at cut");
      assert(removed.beforeRemovalPid > 0, "Old container had no live host PID at cut");
      if (o.boundary !== "after-answer") {
        const processes = load(join(c.path, "before-removal-processes.json")).processes as Record<string, Json>;
        assert(Object.values(processes).some((row) => row.state !== "Z" &&
          row.cmdline.some((part: string) => part.endsWith("envoy-channel.js"))), "Plugin was not alive at container deletion");
        assert(Object.values(processes).some((row) => row.state !== "Z" &&
          row.cmdline.includes(o.install.binary)), "Pinned Codex was not alive at container deletion");
      }
      const exit = await bounded("abruptly removed container controller exit", c.process!.exited, 60_000, () => c.process!.observed());
      save(join(c.path, "abrupt-controller-exit.json"), { exit, signal: c.process!.child.signalCode, at: Date.now() });
      assert.notEqual(exit, 0, "Cut controller exited normally before its container was removed");
      assert(!existsSync(evidencePath(c, "result.json")), "Old cut stage completed normally instead of being deleted live");
      assert(!existsSync(evidencePath(c, "failure.json")), "Old stage failed before container deletion");
    }
  };
  const gate = await DispatchGate.open({ target: o.rig.dispatch, dir: join(o.evidence, "cut-dispatch-gate"),
    address: "127.0.0.2", port: Number(new URL(o.rig.dispatch).port) });
  const configure = (number: number, restore: boolean, offset: number, topic?: string): Container => {
    const arm = `cut-${number}`;
    const c: Container = { arm, path: join(o.evidence, arm), config: join(o.evidence, "configuration", `${arm}.container.json`), removed: false };
    containers.push(c);
    const dir = join(o.inputs, arm);
    mkdirSync(dir, { recursive: true, mode: 0o700 });
    save(join(dir, "layout.json"), { root: "/run/legion/fixture", home: "/home/legion", codexHome: o.binding,
      cwd: "/legion/workspaces/proof", tmp: "/legion/scratch/tmp", proofDir: proof, restore });
    save(join(dir, "stage.json"), { rigFile: `/fixture-inputs/${arm}/rig.json`, installFile: `/fixture-inputs/${arm}/install.json`,
      layoutFile: `/fixture-inputs/${arm}/layout.json`, manifestFile: manifest, evidenceDir: `/legion/container-proof/evidence/${arm}`,
      finishFile: `/legion/container-proof/finish-${arm}.json`, live: { restore, eventsOffset: offset, ...(topic ? { topic } : {}) } });
    save(join(dir, "rig.json"), { ...o.scopedRig, dispatch: gate.url });
    save(join(dir, "install.json"), o.install);
    const env = join(dir, "environment");
    writeFileSync(env, `HOST_RECORDS_CONTAINER_STAGE=${arm}\nLANG=C.UTF-8\nPATH=${dirname(o.bun)}:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin\n`, { mode: 0o600 });
    save(c.config, { image: o.image, name: `hr-codex-${o.claim}-${arm}`, network: "host", uid: o.uid, gid: o.gid,
      cpus: o.cpus, memory: o.memory, slot: "implementer", claim: o.claim, homeGeneration: 1,
      environmentFile: env, readonlyInputs: o.readonlyInputs });
    return c;
  };
  const launch = (c: Container): void => {
    c.process = new Process(["bash", o.helper, "exec", c.path, o.bun, stageScript, "live", `/fixture-inputs/${c.arm}/stage.json`],
      join(o.evidence, "processes", c.arm), o.transportEnv, o.root);
    c.process.exited.catch(() => {});
    c.process.child.stdin.end();
  };
  let current: Container | undefined;
  let live: Live | undefined;
  let outcome: Json | undefined;
  let failure: unknown;
  let phase = "setup";
  try {
    current = configure(0, false, 0);
    await o.transport(["create", current.config, current.path]);
    launch(current);
    live = await waitLive(current);
    assert.equal(live.id, live.thread);
    let recordContainer = current;
    o.relay.recordFiles.push({ session: () => live!.id, path: () => issue(recordContainer, live!.recordsPath) });
    const prior: Array<{ mail: Mail; completionId: string; expectedRows: number; expectedReplies: string[] }> = [];
    for (const [index, kind] of o.kinds.entries()) {
      phase = `cut-${index}-${kind}`;
      const old: Container = current;
      const oldLive: Live = live;
      assert(oldLive.pluginProcesses.length > 0 && oldLive.enginePid > 0, "Old native Codex/plugin was not live");
      const floor = o.relay.deliveries.length;
      const eventOffset = events(old, live.id).length;
      const sideId = kind === "side-question" ? randomUUID() : undefined;
      const words = sideId ? `HOST-RECORDS-SIDE:${sideId}` : `HOST-RECORDS-container-${o.boundary}-${kind}-${randomUUID()}`;
      const cutAtDone = Promise.withResolvers<void>();
      let doneObservedAt: number | undefined;
      if (!held) {
        void cutAtDone.promise.catch(() => {});
        let cutting = false;
        const watched = ["notifications.envoy.relayreply.>", "_INBOX.*.*.>"].map((subject) =>
          o.relay.connection.subscribe(subject, { callback(error, answer) {
            if (error) { cutAtDone.reject(error); return; }
            if (cutting || answer.string() !== "done") return;
            const frame = o.relay.deliveries.findLast((row) =>
              row.session === oldLive.id && row.reply === answer.subject && row.data.includes(words));
            if (!frame) return;
            cutting = true;
            doneObservedAt = Date.now();
            // No host prompt, idle or finish command precedes this deletion.
            void remove(old, true).then(cutAtDone.resolve, cutAtDone.reject);
          } }));
        let stopped = false;
        const stop = () => {
          if (stopped) return;
          stopped = true;
          for (const subscription of watched) subscription.unsubscribe();
        };
        stopWatching.push(stop);
        void cutAtDone.promise.then(stop, stop);
        await o.relay.connection.flush();
      }
      if (held) control(old, o.boundary === "before-line" ? "findRow" : "after-confirmRow");
      if (sideId && o.boundary !== "before-line" && held) {
        // An owed record must commit before the completion append is selected; otherwise after-append catches the wrong record.
        rmSync(issue(old, `${proof}/control.json`), { force: true });
        gate.become("holds");
      }
      const sent = kind === "person" || kind === "side-question"
        ? await o.relay.person(live.id, words, sideId ? "btw" : "steer")
        : await o.relay.publish(live.id, words, {}, kind === "topic" ? live.topic : undefined);
      const delivery = await o.relay.delivery(live.id, words, floor);
      const envelope = JSON.parse(delivery.data);
      const mail: Mail = { kind, words, messageId: sideId || kind === "person" ? sent.id : envelope.event_id,
        eventId: envelope.event_id, ...(sideId ? { sideId } : {}), delivery };
      let boundaryEvent: Json | undefined;
      const findEvent = (operation: string, from = eventOffset, id?: string): Promise<Json> => until(
        `${operation} for ${words}`, () => events(old, oldLive.id).slice(from).find((event) =>
          event.operation === operation && names(event.identity, delivery) &&
          (id === undefined || event.recordIds?.includes(id))), 120_000);
      if (!held) {
        await bounded("parent first-done callback and immediate container deletion",
          cutAtDone.promise, 180_000, () => ({ old: old.arm, doneObservedAt, controller: old.process!.observed() }));
        await o.relay.done(delivery);
      } else {
        if (sideId && o.boundary !== "before-line") {
          await until(`owed side-question reply ${words}`, () => gate.triesOf(mail.messageId)[0], 120_000);
          await until(`durable owed record ${words}`, () => owed(old, oldLive, mail).length === 1 ? true : undefined, 30_000);
          await findEvent("after-append");
          const afterOwed = events(old, oldLive.id).length;
          control(old, o.boundary === "line-before-record" ? "append" : "after-append");
          gate.become("open");
          await until(`Dispatch effect durable ${words}`, async () =>
            (await o.relay.repliesTo(mail.messageId)).length === 1 ? true : undefined, 60_000);
          if (o.boundary === "line-before-record") boundaryEvent = await findEvent("append", afterOwed);
          else {
            const committed = await until(`side-question completion ${words}`, () => completions(old, oldLive, mail)[0], 120_000);
            boundaryEvent = await findEvent("after-append", afterOwed, committed.id);
          }
        } else {
          boundaryEvent = await findEvent(o.boundary === "before-line" ? "findRow" : "after-confirmRow");
          if (o.boundary === "record-before-answer") {
            control(old, "after-append");
            const committed = await until(`completion ${words}`, () => completions(old, oldLive, mail)[0], 120_000);
            boundaryEvent = await findEvent("after-append", eventOffset, committed.id);
          }
        }
        const atCut = await state(old, oldLive, mail);
        save(join(o.evidence, `cut-${index}-at-hold.json`), { boundary: o.boundary, eventOffset, boundaryEvent, ...atCut,
          control: load(issue(old, `${proof}/control.json`)) });
        assert.equal(atCut.shown.length, sideId || o.boundary === "before-line" ? 0 : 1, "Wrong exact effect state at cut");
        assert.equal(atCut.completions.length, o.boundary === "record-before-answer" ? 1 : 0, "Wrong exact record state at cut");
        assert.equal(atCut.dispatchReplies.length, sideId && o.boundary !== "before-line" ? 1 : 0, "Wrong Dispatch effect state at cut");
        assert.equal(atCut.owed.length, sideId && o.boundary !== "before-line" ? 1 : 0, "Wrong owed-answer state at cut");
        if (sideId) assert.equal(atCut.modelRequests.length, o.boundary === "before-line" ? 0 : 1, "Wrong side-question model count at cut");
        o.relay.assertHeld(delivery);
        await remove(old, true);
      }
      phase = `post-deletion-${index}-${kind}`;
      const removed = load(join(old.path, "removed.json"));
      const deletedState = await state(old, oldLive, mail);
      const observation: Json = { index, boundary: o.boundary, kind, mail, eventOffset, boundaryEvent,
        deletion: removed, stateAfterDeletion: deletedState,
        ...(doneObservedAt === undefined ? {} : { doneObservedAt, doneToRemovalStartMs: removed.rmStartedAt - doneObservedAt,
          doneToRemovalFinishedMs: removed.rmFinishedAt - doneObservedAt }) };
      observations.push(observation);
      save(join(o.evidence, `cut-${index}-manifest.json`), observation);
      assert.equal(deletedState.shown.length, sideId || o.boundary === "before-line" ? 0 : 1, "Wrong effect count on volume after deletion");
      assert.equal(deletedState.completions.length,
        o.boundary === "record-before-answer" || o.boundary === "after-answer" ? 1 : 0,
        "Volume lacked required completion record at deletion");
      if (sideId) {
        assert.equal(deletedState.modelRequests.length, o.boundary === "before-line" ? 0 : 1, "Wrong model effect count on deleted volume");
        assert.equal(deletedState.dispatchReplies.length, o.boundary === "before-line" ? 0 : 1, "Wrong Dispatch answer count at deletion");
        if (o.boundary !== "before-line") assert(
          String(deletedState.dispatchReplies[0]).includes(`HOST-RECORDS-SIDE-ANSWER-${sideId}`),
          "Dispatch answer did not come from the actual side-question model call");
      }
      if (o.boundary === "after-answer") o.relay.assertRecordedFirst(delivery, deletedState.completions[0].id);
      const copiedEventsOffset: number = events(old, live.id).length;
      const next = configure(index + 1, true, copiedEventsOffset, live.topic);
      await o.transport(["replace", old.path, next.config, next.path, "kept"]);
      const nextRecord = load(join(next.path, "container.json"));
      assert.notEqual(nextRecord.id, load(join(old.path, "container.json")).id, "Replacement reused old container id");
      const isolation = load(join(next.path, "replacement-isolation.json"));
      assert.equal(isolation.oldContainerAbsent, true);
      assert.deepEqual(isolation.freshBeforeMkdir.ephemeralContents,
        { "/home/legion": [], "/tmp": [], "/run/legion": [] }, "Replacement inherited ephemeral state");
      const inheritedControlPath = issue(next, `${proof}/control.json`);
      const inheritedControl = existsSync(inheritedControlPath) ? load(inheritedControlPath) : null;
      if (held) assert(inheritedControl, "Copied volume lost the cut control before it could be erased");
      if (o.mutation !== "none") {
        const digest = (text: string): string => new Bun.CryptoHasher("sha256").update(`${text}\n`).digest("hex");
        const recordPath = issue(next, live.recordsPath);
        let raw = present(recordPath);
        let hidden = 0;
        for (const rollout of readRollouts(issue(next, o.binding))) {
          const before = readFileSync(rollout.path, "utf8");
          const after = before.split("\n").map((line) => {
            if (!line.includes(mail.eventId)) return line;
            hidden += 1;
            const plain = withoutMarks(line.replaceAll(mail.eventId, randomUUID()));
            raw = raw.replaceAll(digest(line), digest(plain));
            return plain;
          }).join("\n");
          assert.equal(Buffer.byteLength(after), Buffer.byteLength(before), "Card hiding changed rollout byte offsets");
          if (after !== before) writeFileSync(rollout.path, after);
        }
        assert(hidden > 0, "No copied card mark to hide");
        let dropped = 0;
        if (o.mutation === "hide-card-drop-record") {
          raw = jsonl(raw).filter((row) => {
            if (names(row.payload?.identity, delivery)) { dropped += 1; return false; }
            return true;
          }).map((row) => `${JSON.stringify(row)}\n`).join("");
          assert(dropped > 0, "Copied-volume record control removed no records");
        }
        writeFileSync(recordPath, raw);
        save(join(o.evidence, `cut-${index}-volume-control.json`), { mutation: o.mutation, hidden, dropped, preservedWords: words });
      }
      // Erasure happens inside the replacement stage before host.resume; save the actual copied control first.
      save(join(o.evidence, `cut-${index}-copied-before-resume.json`), { eventsOffset: copiedEventsOffset, inheritedControl, isolation });
      current = next;
      recordContainer = next;
      const resumeFloor = o.relay.deliveries.length;
      launch(next);
      live = await waitLive(next);
      assert.equal(live.thread, oldLive.thread, "Replacement made a new native conversation");
      const beforeResume = load(evidencePath(next, "before-resume.json"));
      assert.equal(beforeResume.controlErased, true);
      assert.equal(beforeResume.eventsOffset, copiedEventsOffset);
      assert.deepEqual(beforeResume.inheritedControl, inheritedControl, "Stage did not record the copied hold it erased");
      assert(!existsSync(inheritedControlPath), "Replacement did not erase inherited one-shot control");
      if (held) {
        const recovered = await o.relay.settled(live.id, words, resumeFloor, 180_000);
        const committed = await until(`recovery completion ${words}`, () => completions(next, live!, mail)[0], 120_000);
        o.relay.assertRecordedFirst(recovered, committed.id);
      }
      phase = `recovery-${index}-${kind}`;
      await o.relay.replay(delivery, live.id);
      await o.relay.done(await o.relay.redeliver(delivery));
      const afterRecovery = await state(next, live, mail);
      observation.recovery = { ...afterRecovery, eventsReadFrom: copiedEventsOffset,
        events: events(next, live.id).slice(copiedEventsOffset),
        controlErasedBeforeResume: true, nativeThreadUnchanged: live.thread === oldLive.thread,
        replayedAtNewSequence: true, redeliveredAtOriginalSequence: true };
      save(join(o.evidence, `cut-${index}-manifest.json`), observation);
      assert.equal(afterRecovery.shown.length, sideId ? 0 : 1, "Duplicate or missing conversation effect after replacement");
      assert.equal(afterRecovery.completions.length, 1, "Replacement did not keep exactly one completion");
      if ((o.boundary === "record-before-answer" || o.boundary === "after-answer") && o.mutation !== "hide-card-drop-record")
        assert.equal(afterRecovery.completions[0].id, deletedState.completions[0].id, "Replacement changed retained completion id");
      if (sideId) {
        assert.equal(afterRecovery.modelRequests.length, 0, "Replacement re-asked side question model");
        if (o.boundary === "before-line") {
          assert.equal(afterRecovery.completions[0].payload.outcome.kind, "passed-over", "Expected D late side-question passed-over outcome");
          assert.equal(afterRecovery.dispatchReplies.length, 0, "Late unanswered side question posted a Dispatch answer");
          observation.lateCardR10 = "deferred-until-c-repeat; no late-card claim";
        } else {
          assert.deepEqual(afterRecovery.dispatchReplies, deletedState.dispatchReplies, "Side question posted another/different Dispatch answer");
          assert.equal(afterRecovery.dispatchReplies.length, 1, "Side question has no durable Dispatch answer");
          assert.equal(afterRecovery.completions[0].payload.outcome.kind, "answered-side-question");
          const attempts = gate.triesOf(mail.messageId);
          assert(attempts.length >= 1 && attempts.every((each) => each.key && each.key === attempts[0]!.key),
            "Side question changed or omitted its saved idempotency key");
          assert(attempts.every((each) => JSON.stringify(each.sent) === JSON.stringify(attempts[0]!.sent)), "Side question changed its saved answer body");
        }
      }
      prior.push({ mail, completionId: afterRecovery.completions[0].id, expectedRows: sideId ? 0 : 1, expectedReplies: afterRecovery.dispatchReplies });
      for (const earlier of prior) {
        assert.equal(shown(next, earlier.mail).length, earlier.expectedRows, "Earlier cut message changed conversation count");
        assert.equal(completions(next, live, earlier.mail)[0]?.id, earlier.completionId, "Earlier cut message lost its completion id");
        if (earlier.mail.sideId) assert.deepEqual(await o.relay.repliesTo(earlier.mail.messageId), earlier.expectedReplies);
      }
      save(join(o.evidence, `cut-${index}-manifest.json`), observation);
    }
    phase = "final-barrier";
    assert(current && live);
    save(issue(current, `/legion/container-proof/finish-${current.arm}.json`), { operation: "finish" });
    const exit = await bounded("final replacement stage exit", current.process!.exited, 600_000, () => current!.process!.observed());
    assert.equal(exit, 0, `Final replacement stage failed: ${JSON.stringify(current.process!.observed())}`);
    const final = load(evidencePath(current, "result.json"));
    assert.equal(final.status, "observed-pass");
    const afterBarrier: Json[] = [];
    for (const earlier of prior) {
      const observed = await state(current, live, earlier.mail);
      afterBarrier.push(observed);
      assert.equal(observed.shown.length, earlier.expectedRows, "Final live model barrier changed a message's durable effect count");
      assert.equal(observed.completions.length, 1, "Final live model barrier lost a completion");
      assert.equal(observed.completions[0].id, earlier.completionId);
      if (earlier.mail.sideId) assert.deepEqual(observed.dispatchReplies, earlier.expectedReplies);
      if (earlier.mail.sideId) assert.equal(modelRequests(current, earlier.mail).length, 0, "Final native prompt re-asked an earlier side question");
    }
    save(join(o.evidence, "after-final-model-barrier.json"), afterBarrier);
    await remove(current, false);
    outcome = { complete: true, status: "observed-pass", boundary: o.boundary, kinds: o.kinds, mutation: o.mutation,
      observations, final, sessionId: live.id };
  } catch (error) {
    failure = error;
    const text = error instanceof Error ? error.stack ?? error.message : String(error);
    // An expected failure is a control observation only after an actual old-container deletion and replacement launch.
    const replacementRan = containers.length >= 2 && containers[0]!.removed && containers[1]!.process !== undefined;
    const afterAnswerCut = o.boundary === "after-answer" && observations.length > 0 && containers[0]!.removed;
    const controlObserved = Boolean(o.expectedFailure && text.includes(o.expectedFailure) &&
      (replacementRan || afterAnswerCut) && (phase.startsWith("recovery-") || phase.startsWith("post-deletion-")));
    outcome = { complete: controlObserved, status: controlObserved ? "negative-control-observed" : "failed",
      boundary: o.boundary, kinds: o.kinds, mutation: o.mutation, phase, error: text,
      expectedFailure: o.expectedFailure ?? null, observations };
  } finally {
    for (const stop of stopWatching) stop();
    for (const c of containers) {
      await remove(c, false).catch(async (error) => {
        cleanupErrors.push(String(error));
        if (!existsSync(join(c.path, "container.json")) || c.removed) return;
        await command(["docker", "rm", "-f", "-v", load(join(c.path, "container.json")).id],
          o.root, o.transportEnv, 60_000).then(() => {
            c.removed = true;
            save(join(c.path, "emergency-removal.json"), { at: Date.now(), removed: true });
          }, (failure: unknown) => cleanupErrors.push(String(failure)));
      });
      if (c.process && c.process.child.exitCode === null && c.process.child.signalCode === null)
        await c.process.kill().catch((error) => cleanupErrors.push(String(error)));
    }
    gate.close();
  }
  assert(outcome);
  outcome.cleanupErrors = cleanupErrors;
  outcome.containers = containers.map(({ arm, path, removed }) => ({ arm, path, removed }));
  if (cleanupErrors.length > 0 || !containers.every((c) => c.removed)) outcome.complete = false;
  if (o.expectedFailure && outcome.status === "observed-pass") {
    outcome.complete = false;
    outcome.status = "control-not-observed";
    outcome.error = "Mutation did not produce its required failure signature; no negative-control pass is claimed";
  }
  save(join(o.evidence, "cut-results.json"), outcome);
  if (!outcome.complete && failure) console.error(outcome.error);
  return outcome;
}
