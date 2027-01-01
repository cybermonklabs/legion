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
export type CutProperty =
  | "conversation-effect-repeated"
  | "conversation-effect-lost"
  | "completion-missing"
  | "answer-before-record"
  | "side-question-asked-again";
export type ControlManifest = {
  schema: 1; control: "before-line-record-first" | "side-question-answer-reasked"; product: string;
  requires_held_product: true; generator_sha256: string; patch: { file: string; sha256: string; bytes: number };
  sources: { path: string; beforeBlob: string; beforeSHA256: string; afterSHA256: string }[];
  cases: { boundary: CutBoundary; kind: CutKind }[];
  property: "conversation-effect-lost" | "side-question-asked-again"; expectedFailure: string;
  source_guards: { path: string; git_blob: string; sha256: string; bytes: number }[];
};
export const CUT_FAILURE: Record<CutProperty, string> = {
  "conversation-effect-repeated": "Duplicate or missing conversation effect after replacement",
  "conversation-effect-lost": "Duplicate or missing conversation effect after replacement",
  "completion-missing": "Volume lacked required completion record at deletion",
  "answer-before-record": "The relay was answered before the completion was in the file",
  "side-question-asked-again": "Replacement re-asked side question model",
};
type Input = { source: string; target: string };
type Container = { arm: string; path: string; config: string; process?: Process; removed: boolean };
type Mail = { kind: CutKind; words: string; messageId: string; eventId: string; sideId?: string; delivery: Json };
type Live = { id: string; thread: string; market: string; recordsPath: string; topic: string; eventsOffset: number; pluginProcesses: Json[]; enginePid: number };
export type CutOptions = {
  boundary: CutBoundary; kinds: CutKind[]; mutation: CutMutation; expectedFailure?: string; controlManifest?: ControlManifest;
  root: string; bun: string; helper: string; evidence: string; inputs: string;
  image: string; uid: number; gid: number; cpus: number; memory: string; claim: string; binding: string;
  rig: Rig; scopedRig: Json; install: CodexInstall; readonlyInputs: Input[];
  relay: Relay; transportEnv: NodeJS.ProcessEnv;
  transport: (args: string[], ms?: number) => Promise<string>;
};

/** The one kind of failure that can satisfy a control. Every other error, a timeout included, is a fault of the run. */
class CutFailure extends assert.AssertionError {
  constructor(readonly property: CutProperty, actual: number, expected: number, readonly witness: Json, operator = "strictEqual") {
    super({ message: CUT_FAILURE[property], actual, expected, operator });
  }
}

export function selectCutControl(o: Pick<CutOptions, "boundary" | "kinds" | "mutation" | "expectedFailure" | "controlManifest">): { property: CutProperty } | undefined {
  const { boundary, kinds, mutation, expectedFailure, controlManifest } = o;
  if (expectedFailure === undefined) {
    assert(controlManifest === undefined && mutation !== "hide-card-drop-record", "A negative control needs its exact expected failure");
    return undefined;
  }
  assert.equal(kinds.length, 1, "A negative control needs exactly one kind");
  const kind = kinds[0]!;
  if (controlManifest !== undefined) {
    assert.equal(mutation, "none", "A product control cannot also mutate the copied volume");
    assert.equal(expectedFailure, controlManifest.expectedFailure, "Expected failure differs from the control manifest");
    assert.equal(expectedFailure, CUT_FAILURE[controlManifest.property], "Manifest property differs from its assertion");
    assert(controlManifest.cases.some((each) => each.boundary === boundary && each.kind === kind), "Manifest does not cover this boundary and kind");
    return { property: controlManifest.property };
  }
  if (expectedFailure === CUT_FAILURE["conversation-effect-repeated"] && (
    (boundary === "line-before-record" && mutation === "none" && kind !== "side-question") ||
    (boundary === "record-before-answer" && mutation === "hide-card-drop-record" && (kind === "direct" || kind === "topic"))
  )) return { property: "conversation-effect-repeated" };
  if (boundary === "after-answer" && mutation === "none") {
    if (expectedFailure === CUT_FAILURE["completion-missing"]) return { property: "completion-missing" };
    if (expectedFailure === CUT_FAILURE["answer-before-record"]) return { property: "answer-before-record" };
  }
  assert.fail("Expected failure does not match this boundary, kind and declared control");
}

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
  const selectedControl = selectCutControl(o);
  const recordFirst = selectedControl?.property === "conversation-effect-lost";
  const reasked = selectedControl?.property === "side-question-asked-again";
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
  const recordedFirst = (delivery: Json, id: string, path: string): void => {
    const answer = o.relay.answers(delivery).find(({ data }) => data === "done");
    const recordBytes = answer?.recordBytes;
    assert(Number.isSafeInteger(recordBytes) && recordBytes >= 0, "The driver did not sample numeric completion-file bytes when done arrived");
    const saved = readFileSync(path);
    const position = saved.indexOf(id);
    assert(position >= 0, "The answered completion is not in the record file");
    const newline = saved.indexOf(10, position);
    assert(newline >= 0, "The answered completion is not a whole record line");
    const end = newline + 1;
    if (end > recordBytes)
      throw new CutFailure("answer-before-record", recordBytes, end, { completionId: id, completionEnd: end, recordBytes, answer }, ">=");
    o.relay.assertRecordedFirst(delivery, id);
  };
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
          row.cmdline[0] === o.install.binary), "Pinned Codex was not alive at container deletion");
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
    const prior: Array<{ mail: Mail; completionId: string; expectedRows: number; expectedReplies: string[]; expectedAnswerAttempts: number }> = [];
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
      let prematureCompletion: Json | undefined;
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
        assert.equal(atCut.dispatchReplies.length, sideId && o.boundary !== "before-line" ? 1 : 0, "Wrong Dispatch effect state at cut");
        assert.equal(atCut.owed.length, sideId && o.boundary !== "before-line" ? 1 : 0, "Wrong owed-answer state at cut");
        if (sideId) assert.equal(atCut.modelRequests.length, o.boundary === "before-line" ? 0 : 1, "Wrong side-question model count at cut");
        if (recordFirst) {
          assert.equal(atCut.completions.length, 1, "Record-first control did not save exactly one completion before its row lookup");
          assert.deepEqual(atCut.completions[0].payload.outcome,
            { kind: "passed-over", shown: false, reason: "message recorded before its conversation effect" });
          assert.equal(atCut.completions[0].payload.confirmation, "confirmed");
          const recordedEvents = events(old, oldLive.id).slice(eventOffset);
          const appendAt = recordedEvents.findIndex((event) => event.operation === "append" && event.recordIds?.includes(atCut.completions[0].id));
          const committedAt = recordedEvents.findIndex((event) => event.operation === "after-append" && event.recordIds?.includes(atCut.completions[0].id));
          const lookupAt = recordedEvents.findIndex((event) => event.operation === "findRow" && names(event.identity, delivery));
          assert(appendAt >= 0 && committedAt > appendAt && lookupAt > committedAt, "Record-first control was not held at its first row lookup after the durable completion");
        } else {
          assert.equal(atCut.completions.length, o.boundary === "record-before-answer" ? 1 : 0, "Wrong exact record state at cut");
        }
        o.relay.assertHeld(delivery);
        prematureCompletion = recordFirst ? atCut.completions[0] : undefined;
        await remove(old, true);
      }
      phase = `post-deletion-${index}-${kind}`;
      const removed = load(join(old.path, "removed.json"));
      const deletedState = await state(old, oldLive, mail);
      let savedAnswer: Json | undefined;
      const observation: Json = { index, boundary: o.boundary, kind, mail, eventOffset, boundaryEvent,
        deletion: removed, stateAfterDeletion: deletedState,
        ...(doneObservedAt === undefined ? {} : { doneObservedAt, doneToRemovalStartMs: removed.rmStartedAt - doneObservedAt,
          doneToRemovalFinishedMs: removed.rmFinishedAt - doneObservedAt }) };
      observations.push(observation);
      save(join(o.evidence, `cut-${index}-manifest.json`), observation);
      assert.equal(deletedState.shown.length, sideId || o.boundary === "before-line" ? 0 : 1, "Wrong effect count on volume after deletion");
      if (recordFirst) {
        assert.deepEqual(deletedState.completions, [prematureCompletion], "Record-first control did not retain its exact premature completion");
        assert.equal(deletedState.owed.length, 0, "Record-first control saved an owed answer");
        o.relay.assertHeld(delivery);
      } else {
        const expectedCompletions = o.boundary === "record-before-answer" || o.boundary === "after-answer" ? 1 : 0;
        if (o.boundary === "after-answer" && deletedState.completions.length === 0)
          throw new CutFailure("completion-missing", 0, expectedCompletions, { eventId: mail.eventId });
        assert.equal(deletedState.completions.length, expectedCompletions, "Wrong exact completion count on the deleted volume");
      }
      if (sideId) {
        assert.equal(deletedState.modelRequests.length, o.boundary === "before-line" ? 0 : 1, "Wrong model effect count on deleted volume");
        assert.equal(deletedState.dispatchReplies.length, o.boundary === "before-line" ? 0 : 1, "Wrong Dispatch answer count at deletion");
        if (o.boundary !== "before-line") {
          assert(String(deletedState.dispatchReplies[0]).includes(`HOST-RECORDS-SIDE-ANSWER-${sideId}`),
            "Dispatch answer did not come from the actual side-question model call");
          assert.equal(deletedState.owed.length, 1, "Wrong owed-answer count on the deleted volume");
          savedAnswer = deletedState.owed[0].payload.debt;
          assert(savedAnswer?.kind === "answer" && typeof savedAnswer.key === "string" && savedAnswer.key.trim() !== "",
            "The deleted volume has no keyed answer debt");
          assert.equal(typeof savedAnswer.reply?.body, "string", "The deleted volume has no saved answer body");
          const originalAttempts = gate.triesOf(mail.messageId);
          assert(originalAttempts.length > 0 && originalAttempts.every((each) =>
            each.at <= removed.rmFinishedAt && each.key === savedAnswer!.key && each.sent.body === savedAnswer!.reply.body),
            "The old container did not send its exact saved side-question answer");
        }
      }
      if (o.boundary === "after-answer") recordedFirst(delivery, deletedState.completions[0].id, issue(old, oldLive.recordsPath));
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
      if (reasked) {
        phase = `recovery-${index}-${kind}`;
        await until(`the replacement's model to get the side question again ${words}`, () =>
          modelRequests(next, mail).some((row) => row.at > removed.rmFinishedAt) ? true : undefined, 180_000);
        const askedAgain = await state(next, live, mail);
        observation.replacementControl = { ...askedAgain, oldModelRequests: deletedState.modelRequests,
          controlErasedBeforeResume: true, nativeThreadUnchanged: true };
        save(join(o.evidence, `cut-${index}-manifest.json`), observation);
        assert(askedAgain.modelRequests.every((row: Json) => row.at > removed.rmFinishedAt), "The replacement's model log holds a request from before the deletion");
        assert.equal(askedAgain.modelRequests.length, 1, "The re-ask control did not make exactly one new model request");
        assert.equal(askedAgain.shown.length, 0, "The replacement model request came from a shown card, not a side question");
        throw new CutFailure("side-question-asked-again", askedAgain.modelRequests.length, 0,
          { oldModelRequests: deletedState.modelRequests, newModelRequests: askedAgain.modelRequests, rmFinishedAt: removed.rmFinishedAt });
      }
      if (held) {
        const recovered = await o.relay.settled(live.id, words, resumeFloor, 180_000);
        const committed = await until(`recovery completion ${words}`, () => completions(next, live!, mail)[0], 120_000);
        recordedFirst(recovered, committed.id, issue(next, live.recordsPath));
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
      if (recordFirst)
        assert.deepEqual(afterRecovery.completions, [prematureCompletion], "Replacement did not keep the exact premature completion alone");
      const rows: number = afterRecovery.shown.length;
      if (sideId) assert.equal(rows, 0, "Side question entered the conversation");
      else if (rows !== 1) throw new CutFailure(rows === 0 ? "conversation-effect-lost" : "conversation-effect-repeated", rows, 1,
        { shown: afterRecovery.shown, completionIds: afterRecovery.completions.map((row: Json) => row.id) });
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
          const replacementSends = attempts.filter((each) => each.at > removed.rmFinishedAt);
          observation.answerAttempts = attempts;
          observation.replacementAnswerSends = replacementSends.length;
          save(join(o.evidence, `cut-${index}-manifest.json`), observation);
          assert(attempts.length > 0 && attempts.every((each) => each.key === savedAnswer!.key),
            "Side question changed or omitted its saved idempotency key");
          assert(attempts.every((each) => each.sent.body === savedAnswer!.reply.body) &&
            attempts.every((each) => JSON.stringify(each.sent) === JSON.stringify(attempts[0]!.sent)), "Side question changed its saved answer body");
          if (o.boundary === "line-before-record")
            assert(replacementSends.length > 0, "Replacement never resent the saved side-question answer after deletion");
          else assert.equal(replacementSends.length, 0, "A completed side question was sent again after deletion");
        }
      }
      prior.push({ mail, completionId: afterRecovery.completions[0].id, expectedRows: sideId ? 0 : 1,
        expectedReplies: afterRecovery.dispatchReplies, expectedAnswerAttempts: sideId ? gate.triesOf(mail.messageId).length : 0 });
      for (const earlier of prior) {
        assert.equal(shown(next, earlier.mail).length, earlier.expectedRows, "Earlier cut message changed conversation count");
        assert.equal(completions(next, live, earlier.mail)[0]?.id, earlier.completionId, "Earlier cut message lost its completion id");
        if (earlier.mail.sideId) {
          assert.deepEqual(await o.relay.repliesTo(earlier.mail.messageId), earlier.expectedReplies);
          assert.equal(gate.triesOf(earlier.mail.messageId).length, earlier.expectedAnswerAttempts, "A completed side question was sent again in a later replacement");
        }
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
      if (earlier.mail.sideId) {
        assert.deepEqual(observed.dispatchReplies, earlier.expectedReplies);
        assert.equal(modelRequests(current, earlier.mail).length, 0, "Final native prompt re-asked an earlier side question");
        assert.equal(gate.triesOf(earlier.mail.messageId).length, earlier.expectedAnswerAttempts, "A completed side question was sent again by the final barrier");
      }
    }
    save(join(o.evidence, "after-final-model-barrier.json"), afterBarrier);
    await remove(current, false);
    outcome = { complete: true, status: "observed-pass", boundary: o.boundary, kinds: o.kinds, mutation: o.mutation,
      observations, final, sessionId: live.id };
  } catch (error) {
    failure = error;
    const text = error instanceof Error ? error.stack ?? error.message : String(error);
    // CutFailure is thrown only after the old container's checked deletion, and its three replacement properties only after the replacement is live.
    const seen = error instanceof CutFailure ? error : undefined;
    const controlObserved = selectedControl !== undefined && seen?.property === selectedControl.property && seen.message === o.expectedFailure;
    outcome = { complete: controlObserved, status: controlObserved ? "negative-control-observed" : "failed",
      boundary: o.boundary, kinds: o.kinds, mutation: o.mutation, phase, error: text,
      expectedFailure: o.expectedFailure ?? null, observations,
      failedProperty: seen === undefined ? null : { property: seen.property, message: seen.message, code: seen.code,
        operator: seen.operator, actual: seen.actual, expected: seen.expected, witness: seen.witness } };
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
  outcome.control = selectedControl === undefined ? null : { ...selectedControl,
    sourceBinding: o.controlManifest === undefined ? "product SHA only" : { control: o.controlManifest.control,
      heldProduct: o.controlManifest.product, patchSHA256: o.controlManifest.patch.sha256 } };
  outcome.cleanupErrors = cleanupErrors;
  outcome.containers = containers.map(({ arm, path, removed }) => ({ arm, path, removed }));
  if (cleanupErrors.length > 0 || !containers.every((c) => c.removed)) {
    outcome.complete = false;
    outcome.status = "failed";
  }
  if (o.expectedFailure && outcome.status === "observed-pass") {
    outcome.complete = false;
    outcome.status = "control-not-observed";
    outcome.error = "Mutation did not produce its required failure signature; no negative-control pass is claimed";
  }
  save(join(o.evidence, "cut-results.json"), outcome);
  if (!outcome.complete && failure) console.error(outcome.error);
  return outcome;
}
