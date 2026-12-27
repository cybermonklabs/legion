import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { appendFileSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { laterAttempts, manyRecords, messageKinds, sideQuestion, streamRestored, twoRoutes } from "./host-records-claude-handled";
import { Host, type Rig } from "./host-records-host";
import { Model } from "./host-records-model";
import { Refusal, type Schedule, type Selection } from "./host-records-options";
import { Relay } from "./host-records-relay-wire";
import { eligible, jsonl, matching, record, rowText, until, type Json } from "./host-records-runtime";
import { originCollision, sourceCollisions, terminalRetained } from "./host-records-terminal";
import { databaseRestore, expiryLosses, legacyTakeover, lossesTold, quotedNative, reconnectLosses, requireKeyedGaps, rollback, stopRetry } from "./host-records-transitions";
/** How a crash schedule's message comes: from a session, from a person, or by a topic that the session follows. */
type CrashInput = "session" | "steer" | "aside" | { readonly topic: string };
const RECEIPT_LIMIT_MS = 2_000;
const marker = (name: string) => `HOST-RECORDS-${name}-${randomUUID()}`;
const identityHas = (record: Json, delivery: Json) => {
  const envelope = JSON.parse(delivery.data);
  const identity = record.payload?.identity;
  return identity && (identity.eventId === envelope.event_id || identity.person?.id && delivery.data.includes(identity.person.id));
};
const completions = (raw: string, delivery: Json) => jsonl(raw).filter((row) => row.kind === "completion" && identityHas(row, delivery));

export class Scenarios {
  readonly hosts: Host[] = [];
  constructor(readonly rig: Rig, readonly model: Model, readonly relay: Relay, readonly selection: Selection, readonly stackCommand: (operation: string) => Promise<void>) {}
  host(dir: string, terminal = false, id?: string, run?: string, sharedRoot?: string): Host {
    const host = new Host(this.rig, this.model, dir, this.selection.placement, terminal, id, run, sharedRoot);
    this.hosts.push(host); return host;
  }
  async shown(host: Host, words: string, expected = 1): Promise<Json[]> {
    return until(`${expected} complete eligible rows for ${words}`, async () => {
      const found = matching(await host.stored("transcript"), host.id, words);
      assert(found.length <= expected, `A durable effect repeated (${found.length}, expected ${expected})`);
      return found.length === expected ? found : undefined;
    }, 120_000);
  }
  async committed(host: Host, delivery: Json): Promise<Json> {
    return until("the production completion record", async () => {
      const found = completions(await host.stored("records"), delivery);
      assert.equal(found.length <= 1, true, "A delivery has multiple completion records");
      return found[0];
    }, 120_000);
  }
  async boundary(host: Host, operation: string, from: number, eventId?: string): Promise<Json> {
    return until(`the actual ${operation} production boundary`, async () => jsonl(await host.file("events")).slice(from).find((event) => event.operation === operation && (eventId === undefined || event.identity?.eventId === eventId)), 120_000);
  }
  async send(host: Host, words: string, person = false): Promise<Json> {
    if (person) await this.relay.person(host.id, words); else await this.relay.agent(host.id, words);
    return this.relay.delivery(host.id, words);
  }
  async observeHeld(host: Host, delivery: Json, words: string, milliseconds: number, exposed: boolean): Promise<void> {
    const start = Date.now();
    while (Date.now() - start < milliseconds) {
      this.relay.assertHeld(delivery);
      if (!exposed) assert.equal(matching(await host.file("transcript"), host.id, words).length, 0, "A pre-admission outage exposed a new row");
      await Bun.sleep(250);
    }
    assert(this.relay.answers(delivery).some((answer) => answer.data === "progress"), "Held work sent no relay progress");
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
    await this.shown(host, words); await this.shown(host, second);
    await this.committed(host, delivery); await this.relay.done(delivery); await this.relay.done(queued);
    await host.capture("outage-recovered");
  }
  async crash(host: Host, operation: string, input: CrashInput = "session", queueControl = false, evidence = ""): Promise<void> {
    const words = marker(operation);
    const from = jsonl(await host.file("events")).length;
    const person = input === "steer" || input === "aside";
    const topic = typeof input === "object" ? input.topic : undefined;
    const sentId = randomUUID();
    // A person's accepted attempt is recorded before the row, so a hold at the first append would come too early.
    const first = person && operation === "after-append" ? "after-confirmRow" : operation;
    await host.control(first, "hold", person ? undefined : sentId);
    if (person) await this.relay.person(host.id, words, input); else await this.relay.publish(host.id, words, { event_id: sentId }, topic);
    const delivery = await this.relay.delivery(host.id, words);
    if (topic !== undefined) assert.equal([delivery.headers["Envoy-Subject"]].flat()[0], topic, "The message did not come by its topic");
    const eventId = JSON.parse(delivery.data).event_id;
    let reached = await this.boundary(host, first, from, eventId);
    if (first !== operation) {
      await host.control(operation, "hold", eventId);
      const completion = await this.committed(host, delivery);
      reached = await until(`the completion's ${operation} boundary`, async () => jsonl(await host.file("events")).slice(from).find((event) => event.operation === operation && event.recordIds?.includes(completion.id)), 120_000);
    }
    let before = await host.stored("transcript");
    if (operation !== "findRow") {
      assert.equal(matching(before, host.id, words).length, 1, "The crash was not after the exact durable effect");
      if (operation === "after-confirmRow") assert.equal(completions(await host.stored("records"), delivery).length, 0, "The completion committed before the kill boundary");
      else assert.equal(completions(await host.stored("records"), delivery).length, 1);
    } else assert.equal(matching(before, host.id, words).length, 0);
    this.relay.assertHeld(delivery);
    await host.capture(`${evidence}before-kill`);
    const uid = host.uid;
    await host.kill();
    before = await host.stored("transcript");
    if (queueControl) {
      const removed = matching(before, host.id, words)[0]!;
      assert(typeof removed.parentUuid === "string" && removed.parentUuid.length === removed.uuid.length, "The queue control needs a same-width parent UUID");
      const control = before.split("\n").map((line) => {
        if (line.trim() === "") return line;
        line = line.replaceAll(`"parentUuid":"${removed.uuid}"`, `"parentUuid":"${removed.parentUuid}"`);
        const row = JSON.parse(line);
        if (!eligible(row, host.id) || !rowText(row).includes(words)) return line;
        const replacement = JSON.stringify({ type: "queue-operation", operation: "enqueue", sessionId: host.id, content: rowText(row), uuid: row.uuid });
        assert(Buffer.byteLength(replacement) <= Buffer.byteLength(line), "The queue control must retain the exact SQL byte frontier");
        return replacement + " ".repeat(Buffer.byteLength(line) - Buffer.byteLength(replacement));
      }).join("\n");
      assert.equal(matching(control, host.id, words).length, 0);
      await host.replaceStored("transcript", control);
      record(join(host.dir, "negative-controls.jsonl"), { name: "queue-operation-only", expectedEligibleBefore: 0, preservedExactText: words, sourceRow: reached.row });
    }
    if (host.placement === "local") rmSync(join(host.root, "proof", "control.json"), { force: true });
    await host.start(true);
    if (host.placement === "pod") assert.notEqual(host.uid, uid, "A restart reused the old pod and disposable disk");
    const rows = await this.shown(host, words);
    if (queueControl) assert(jsonl(await host.stored("transcript")).some((row) => row.type === "queue-operation" && row.content?.includes(words)), "The negative fixture was not retained");
    await this.committed(host, delivery);
    for (const route of topic === undefined ? [undefined] : [undefined, topic]) {
      const floor = this.relay.deliveries.length;
      if (route === undefined) await this.relay.replay(delivery); else await this.relay.publish(host.id, words, JSON.parse(delivery.data), route);
      await this.relay.done(await this.relay.delivery(host.id, words, floor));
      assert.equal(matching(await host.stored("transcript"), host.id, words).length, 1);
    }
    if (person) {
      const attributed = jsonl(await host.stored("records")).find((row) => row.kind === "person-row" && identityHas(row, delivery));
      assert(attributed, "The person's exact UUID attribution was not retained");
      const uuid = rows[0]!.type === "attachment" ? rows[0]!.attachment.source_uuid : rows[0]!.uuid;
      assert.equal(uuid, attributed.payload.attribution?.uuid ?? attributed.payload.row?.person?.uuid);
    }
    await host.capture(`${evidence}recovered-one-copy`);
  }
  async replacement(host: Host): Promise<void> {
    const words = marker("fence");
    const delivery = await this.send(host, words);
    await this.shown(host, words); await this.committed(host, delivery); await this.relay.done(delivery);
    const capability = await host.socket("keeper", { operation: "capability", sessionId: host.id, requestId: randomUUID(), rows: [] });
    assert.equal(capability.kind, "ready");
    const replacement = this.host(join(host.dir, "replacement"), false, host.id, host.run);
    replacement.generation = host.generation;
    await replacement.start(true);
    assert.notEqual(replacement.uid, host.uid);
    const held = await replacement.stored("transcript");
    const staleWords = marker("old-keeper-local-only");
    await host.prompt(staleWords);
    await until("a real stale local row", async () => matching(await host.file("transcript"), host.id, staleWords).length === 1 ? true : undefined);
    const stale = await host.socket("keeper", { operation: "capability", sessionId: host.id, requestId: randomUUID(), rows: [] });
    assert.equal(stale.kind, "stale-owner", "The old real keeper remained a save authority after replacement");
    const events = jsonl(await host.file("events"));
    const row = events.find((event) => event.operation === "after-confirmRow" && event.row)?.row;
    assert(row);
    const saved = await host.socket("keeper", { sessionId: host.id, requestId: randomUUID(), rows: [row] });
    assert.equal(saved.kind, "stale-owner");
    await Bun.sleep(2500);
    const authoritative = await replacement.stored("transcript");
    assert(authoritative.startsWith(held), "The old keeper replaced an authoritative prefix");
    assert(!authoritative.includes(staleWords), "An old save changed the replacement's authoritative bytes");
    record(join(host.dir, "fence-verdict.jsonl"), { capability, stale, saved, oldUID: host.uid, replacementUID: replacement.uid });
    await replacement.capture("replacement-confirmed");
  }
  async loss(host: Host, name: string): Promise<void> {
    const words = marker(name);
    const delivery = await this.send(host, words);
    await this.shown(host, words); await this.committed(host, delivery); await this.relay.done(delivery);
    await host.capture("before-record-loss");
    const inherited = matching(await host.stored("transcript"), host.id, words);
    assert.equal(inherited.length, 1);
    await host.kill();
    await host.replaceStored("records");
    let target = host;
    if (name === "marked-card-fork") {
      assert.equal(host.placement, "local", "The marked-card fork needs an actual local Claude fork; pod disk replacement uses record-deleted");
      target = this.host(join(host.dir, "fork"), false, undefined, undefined, host.root);
      target.forkFrom = host.id;
      await target.start();
    } else await host.start(true);
    const floor = this.relay.deliveries.length;
    await this.relay.replay(delivery, target.id);
    const replay = await this.relay.delivery(target.id, words, floor);
    await this.relay.done(replay);
    assert.equal(matching(await target.stored("transcript"), target.id, words).length, 1, "A marked complete card was not rebuilt after record loss");
    await target.capture("rebuilt-records");
  }
  async burst(host: Host): Promise<void> {
    const busy = marker("busy"); this.model.hold(busy);
    await host.prompt(busy);
    await until("the real model request held busy", () => this.model.requests.some((row) => JSON.stringify(row.input.messages).includes(busy)) ? true : undefined);
    const messages = Array.from({ length: 16 }, (_, index) => marker(`burst-${String(index).padStart(2, "0")}`));
    const deliveries: Json[] = [];
    for (const words of messages) deliveries.push(await this.send(host, words));
    for (const delivery of deliveries) this.relay.assertHeld(delivery);
    this.model.release(busy);
    for (let index = 0; index < messages.length; index++) { await this.shown(host, messages[index]!); await this.relay.done(deliveries[index]!); }
    const raw = await host.stored("transcript");
    const positions = messages.map((words) => raw.indexOf(words));
    assert(positions.every((position, index) => index === 0 || position > positions[index - 1]!), "The admitted burst reordered messages");
    await host.capture("burst-16");
  }
  async echo(host: Host): Promise<void> {
    const inputUuid = randomUUID();
    const first = marker("repeat-origin");
    const accepted = await host.socket("inbox", { id: randomUUID(), inputUuid, message: randomUUID(), content: first });
    assert.equal(accepted.ok, true);
    await this.shown(host, first);
    await host.kill();
    await host.start(true);
    const next = marker("distinct-N");
    const repeatedId = randomUUID(), nextId = randomUUID();
    const answer = await host.request("/inbox-sequence", { inputs: [{ id: randomUUID(), kind: "capabilities" }, { id: repeatedId, inputUuid, message: randomUUID(), content: first }, { id: nextId, inputUuid: randomUUID(), message: randomUUID(), content: next }], waitMs: 35_000 });
    assert(answer.ok);
    const seen = await answer.json() as Json;
    writeFileSync(join(host.dir, "repeat-echo-answers.json"), JSON.stringify(seen, null, 2));
    assert(seen.answers.some((row: Json) => row.answer.id === nextId && row.answer.ok === true), "Distinct N did not complete before restart after a repeat-only echo");
    assert(!seen.answers.some((row: Json) => row.answer.id === repeatedId && row.answer.ok === true), "A repeat-only echo was called taken");
    assert.equal(matching(await host.file("transcript"), host.id, first).length, 1);
    await this.shown(host, next);
    await host.capture("distinct-N-before-restart");
  }
  async follows(host: Host, fresh: boolean): Promise<void> {
    const topic = `notifications.team.host-records-${randomUUID()}`;
    await host.prompt(`HOST-RECORDS-FOLLOW:${topic}`);
    await until("the production subscription", async () => {
      const response = await fetch(`${this.rig.listener}/v1/interests/${host.id}`);
      assert(response.ok); return ((await response.json()) as Json).topics?.includes(topic) ? true : undefined;
    });
    const first = marker("follow-before");
    await this.relay.publish(host.id, first, {}, topic); await this.shown(host, first);
    await host.capture("follows-before");
    await host.kill();
    const backlog = marker("follow-backlog");
    await this.relay.publish(host.id, backlog, {}, topic);
    const next = fresh ? this.host(join(host.dir, "fresh")) : host;
    await next.start(!fresh);
    if (fresh) {
      const response = await fetch(`${this.rig.listener}/v1/interests/${next.id}`); assert(response.ok);
      assert(!((await response.json()) as Json).topics?.includes(topic), "A new session inherited predecessor follows");
      assert.equal(matching(await next.file("transcript"), next.id, backlog).length, 0);
      await host.start(true); await this.shown(host, backlog);
    } else await this.shown(host, backlog);
    await next.capture("follows-after");
  }
  async receipt(host: Host, name: string): Promise<void> {
    const file = process.env.HOST_RECORDS_WORKLOAD_FILE;
    if (!file) throw new Refusal("HOST_RECORDS_WORKLOAD_FILE must name the measured retained-minute workload or the merged profile, with source query/window/count and events[{offsetMs}]");
    const workload = JSON.parse(readFileSync(file, "utf8"));
    assert(workload.source && typeof workload.source.query === "string" && workload.source.window && Number.isSafeInteger(workload.source.count));
    assert(Array.isArray(workload.events) && workload.events.length > 0 && workload.events.every((event: Json) => Number.isFinite(event.offsetMs) && event.offsetMs >= 0 && event.offsetMs < 60_000));
    const control = name === "periodic-save-control";
    if (control) await host.periodicOnly();
    const rate = name.endsWith("10x") ? 10 : 1;
    const starts = Array.from({ length: 10 }, (_, minute) => workload.events.flatMap((event: Json) => Array.from({ length: rate }, () => minute * 60_000 + event.offsetMs))).flat();
    for (let offset = 0; offset < 600_000; offset += 30_000) for (let count = 0; count < 16; count++) starts.push(offset);
    starts.sort((a, b) => a - b);
    const stopWatch = this.relay.watchTurns(host.id);
    const started = Date.now();
    const sent: { delivery: Json; answerAt: number; words: string }[] = [];
    try {
      await Promise.all(starts.map(async (offset) => {
        await Bun.sleep(Math.max(0, started + offset - Date.now()));
        const words = marker("receipt");
        const floor = this.relay.deliveries.length;
        await this.relay.agent(host.id, words);
        const delivery = await until("the receipt workload's frame", () => this.relay.deliveries.slice(floor).find((row) => row.session === host.id && row.data.includes(words)), 600_000);
        const answer = await until("the receipt workload's settlement", () => {
          const answers = this.relay.answers(delivery);
          assert(!answers.some((row) => row.data === "nak"), "The host gave a message back during the workload");
          return answers.find((row) => row.data === "done");
        }, 600_000);
        sent.push({ delivery, answerAt: answer.at, words });
      }));
    } finally { stopWatch(); }
    await Bun.sleep(Math.max(0, started + 600_000 - Date.now()));
    // Both files are read once, after the workload, so the measurement does not load the store that it measures.
    const saved = new Map<string, Json[]>();
    for (const row of jsonl(await host.stored("records"))) {
      if (row.kind !== "completion") continue;
      const id: string = row.payload.identity.eventId;
      saved.set(id, [...saved.get(id) ?? [], row]);
    }
    const receipts = new Map<string, number>();
    for (const event of jsonl(await host.file("events"))) if (event.operation === "after-append") for (const id of event.recordIds ?? []) receipts.set(id, event.at);
    const turns = this.relay.turns.filter((row) => row.session === host.id && row.frame.kind === "turn");
    const samples = sent.map(({ delivery, answerAt, words }) => {
      const completed = saved.get(JSON.parse(delivery.data).event_id) ?? [];
      assert.equal(completed.length, 1, "A workload message does not have exactly one completion record");
      const receiptAt = receipts.get(completed[0]!.id);
      assert(receiptAt !== undefined, "The exact durable receipt boundary was not captured");
      const storedAt = Date.parse([delivery.headers["Envoy-Stored-At"]].flat()[0]);
      assert(Number.isFinite(storedAt));
      return { sequence: Number([delivery.headers["Envoy-Stream-Seq"]].flat()[0]), storedAt, hostAt: delivery.at as number, receiptAt, answerAt,
        busy: turns.findLast((row) => row.at <= storedAt)?.frame.running === true, waited: false, marker: words };
    }).sort((left, right) => left.sequence - right.sequence);
    let earlier = 0;
    for (const sample of samples) { sample.waited = earlier > sample.storedAt; earlier = Math.max(earlier, sample.receiptAt); }
    writeFileSync(join(host.dir, "receipt-samples.jsonl"), samples.map((sample) => `${JSON.stringify(sample)}\n`).join(""));
    const included = samples.filter((sample) => !sample.busy && !sample.waited).map((sample) => sample.receiptAt - sample.storedAt).sort((a, b) => a - b);
    assert(included.length > 0, "Every message was stored while the agent was busy or an earlier one waited");
    const p99 = included[Math.ceil(included.length * .99) - 1]!;
    const meetsBound = p99 <= RECEIPT_LIMIT_MS;
    writeFileSync(join(host.dir, "receipt-summary.json"), JSON.stringify({ source: workload.source, rate, durationMs: Date.now() - started, total: samples.length, counted: included.length, busyExcluded: samples.filter((sample) => sample.busy).length, waitedExcluded: samples.filter((sample) => !sample.busy && sample.waited).length, p99StorageToReceiptMs: p99, limitMs: RECEIPT_LIMIT_MS, meetsBound, control, storageToHostMs: samples.map((sample) => sample.hostAt - sample.storedAt), hostToReceiptMs: samples.map((sample) => sample.receiptAt - sample.hostAt) }, null, 2));
    if (control) {
      const events = jsonl(await host.file("keeperEvents"));
      writeFileSync(join(host.dir, "keeper-events.jsonl"), events.map((event) => JSON.stringify(event)).join("\n") + "\n");
      assert(events.some((event) => event.operation === "periodic-only" && event.sessionId === host.id), "The real keeper did not disable requested acceleration");
      assert(!meetsBound, `The periodic-only negative control unexpectedly met the ${RECEIPT_LIMIT_MS}ms bound (${p99}ms)`);
    } else assert(meetsBound, `Storage-to-durable-receipt p99 ${p99}ms is over ${RECEIPT_LIMIT_MS}ms`);
  }
  async run(schedule: Schedule, dir: string): Promise<void> {
    if (schedule.case === "expiry") requireKeyedGaps(this.rig);
    if (schedule.name === "legacy-takeover" && !this.rig.basePlugin) {
      throw new Refusal("upgrade/legacy-takeover requires --base <40-hex commit> packed by host-records-stack.sh");
    }
    const terminal = ["terminal-retained-handle", "legacy-takeover", "side-question"].includes(schedule.name);
    const host = this.host(dir, terminal);
    await host.start(false, schedule.name === "legacy-takeover" ? this.rig.basePlugin : this.rig.plugin);
    // The other hosts that run these schedules have person schedules of their own.
    const inputs = schedule.case === "handled" && this.selection.host === "claude" ? ["session", "steer"] as const : ["session"] as const;
    const crashes = async (operation: string): Promise<void> => {
      for (const input of inputs) await this.crash(host, operation, input, false, input === "steer" ? "person-" : "");
    };
    try {
      switch (schedule.name) {
        case "store-unavailable": case "before-admission": await this.outage(host, "read"); break;
        case "read-failure": await this.outage(host, "findRow"); break;
        case "after-exposure": await this.outage(host, "confirmRow", true); break;
        case "effect-before-record": await crashes("after-confirmRow"); break;
        case "record-before-answer": await crashes("after-append"); break;
        case "before-effect": await crashes("findRow"); break;
        case "message-kinds": await messageKinds(this, host); break;
        case "side-question": await sideQuestion(this, host); break;
        case "two-routes": await twoRoutes(this, host); break;
        case "over-20000-records": await manyRecords(this, host); break;
        case "later-attempts": await laterAttempts(this, host); break;
        case "nats-restore": await streamRestored(this, host); break;
        case "queue-operation-only": await this.crash(host, "after-confirmRow", "session", true); break;
        case "replacement-fence": await this.replacement(host); break;
        case "record-deleted": case "marked-card-fork": await this.loss(host, schedule.name); break;
        case "burst-admission": await this.burst(host); break;
        case "bridge-repeat-echo": await this.echo(host); break;
        case "restart-backlog": await this.follows(host, false); break;
        case "new-session": await this.follows(host, true); break;
        case "keeper-blank-line": {
          const words = marker("blank-line"); const delivery = await this.send(host, words); await this.shown(host, words); await this.relay.done(delivery);
          await host.kill();
          if (host.placement === "local") {
            appendFileSync(host.localTranscript(), "\n");
            appendFileSync(join(host.root, "config", `envoy-host-records-${host.id}.jsonl`), "\n");
          }
          await host.start(true); const again = marker("after-blank"); const next = await this.send(host, again); await this.shown(host, again); await this.relay.done(next);
          if (host.placement === "pod") assert((await host.stored("records")).includes("\n\n"), "No keeper opening blank-line padding was present");
          await host.capture("blank-line-resume"); break;
        }
        case "after-answer": {
          const words = marker("after-answer"); const delivery = await this.send(host, words); await this.shown(host, words); await this.committed(host, delivery); await this.relay.done(delivery);
          const pWords = marker("after-answer-person"); const pSent = await this.relay.person(host.id, pWords, "steer"); const pDelivery = await this.relay.delivery(host.id, pWords); await this.shown(host, pWords); await this.committed(host, pDelivery); await this.relay.done(pDelivery);
          await host.capture("after-answer"); const uid = host.uid; await host.kill(); await host.start(true);
          if (host.placement === "pod") assert.notEqual(host.uid, uid, "A restart reused the old pod and disposable disk");
          for (const [sent, text] of [[delivery, words], [pDelivery, pWords]] as const) {
            const floor = this.relay.deliveries.length; await this.relay.replay(sent); await this.relay.done(await this.relay.delivery(host.id, text, floor));
            assert.equal(matching(await host.stored("transcript"), host.id, text).length, 1, "A message showed again after its answer and a restart");
          }
          const retry72 = JSON.parse(pDelivery.data); retry72.event_id = randomUUID(); retry72.dedupe_key = `agent.${host.id}.${pSent.id}:steer:2`;
          if (typeof retry72.payload === "string") { const body = JSON.parse(retry72.payload); if (body?.delivery) body.delivery.attempt = 2; retry72.payload = JSON.stringify(body); }
          await this.relay.done(await this.relay.deliverDirectly(host.id, JSON.stringify(retry72)));
          assert.equal(matching(await host.stored("transcript"), host.id, pWords).length, 1, "Retry within 72h handed directly to host was not suppressed");
          break;
        }
        case "requested-save-1x": case "requested-save-10x": case "periodic-save-control": await this.receipt(host, schedule.name); break;
        case "two-losses-quiet-control":
          await expiryLosses(this, host);
          if (this.selection.host === "claude") await lossesTold(host, 2);
          break;
        case "reconnect-losses": await reconnectLosses(this, host); break;
        case "terminal-retained-handle": await terminalRetained(this, host); break;
        case "legacy-takeover": await legacyTakeover(this, host); break;
        case "source-collisions": await sourceCollisions(this, host); break;
        case "session-dispatch-collision": await originCollision(this, host); break;
        case "quoted-native-line": await quotedNative(this, host); break;
        case "stop-not-known-retry": await stopRetry(this, host); break;
        case "database-restore": await databaseRestore(this, host); break;
        case "new-old-new": await rollback(this, host); break;
        default: throw new Refusal(`No Claude implementation for ${schedule.case}/${schedule.name}`);
      }
    } finally { if (host.active) await host.capture("final"); }
  }
  async close(): Promise<void> { for (const host of [...this.hosts].reverse()) if (host.active) await host.kill(); }
}
