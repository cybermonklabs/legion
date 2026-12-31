import assert from "node:assert/strict";
import { createHash, randomUUID } from "node:crypto";
import { readFileSync, renameSync, rmSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { PiHttpGate } from "./host-records-pi-doors";
import { PiHost, type SaveHold } from "./host-records-pi-host";
import { untilHeld, whileHeld } from "./host-records-pi-kill-in-save";
import { piRecords, piTag, saysItMayBeARepeat } from "./host-records-pi-rows";
import type { PiScenarios } from "./host-records-pi-scenarios";
import { DeadlineError, type Json, jsonl, present, Refusal, record, rowText, text, until } from "./host-records-runtime";

const AT_ONCE_MS = 5_000;
const STAYS_AWAY_MS = 3_000;
const QUIET_MS = 15_000;
const PIXEL =
  "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==";

interface Sent {
  readonly words: string;
  readonly delivery: Json;
}

interface Killed extends Sent {
  readonly mark: string;
  readonly later: readonly Sent[];
}

interface FileWriter {
  appendSync(line: string): void;
  close(): Promise<void>;
}
interface FileManager {
  getSessionId(): string;
  getSessionFile(): string | undefined;
  getStorage(): {
    readonly defersSyncPublish?: boolean;
    openWriter(path: string): FileWriter;
  };
}
interface FileExtension {
  on(event: "session_start", handler: (event: unknown, context: { sessionManager: FileManager }) => Promise<void>): void;
}
interface GateFiles {
  readFileSync(path: string, encoding: "utf8"): string;
  writeFileSync(path: string, content: string): void;
  appendFileSync(path: string, content: string): void;
}
interface FileTarget {
  readonly id: string;
  readonly session: string;
  readonly pid: number;
  readonly path: string;
  readonly words: string;
  readonly note: string;
  readonly mode: "line" | "note";
}

/** Runs in the pinned Pi process. Keeps the native synchronous writer and calls it unchanged on release. */
function beforeFileAppend(pi: FileExtension, fs: GateFiles): void {
  const evidence = process.env.LEGION_HOST_RECORDS_PROOF_DIR;
  if (evidence === undefined) throw new Error("No proof directory for the native file append gate");
  const targetPath = `${evidence}/repeat-file-hold`;
  const note = (step: string, extra: Record<string, unknown>): void =>
    fs.appendFileSync(`${evidence}/repeat-file-gate.jsonl`, `${JSON.stringify({ at: Date.now(), pid: process.pid, step, ...extra })}\n`);
  const target = (): FileTarget | undefined => {
    try {
      return JSON.parse(fs.readFileSync(targetPath, "utf8")) as FileTarget;
    } catch (error) {
      if ((error as NodeJS.ErrnoException).code === "ENOENT") return undefined;
      throw error;
    }
  };
  pi.on("session_start", async (_event, { sessionManager: manager }) => {
    const session = manager.getSessionId();
    try {
      if (process.env.OMP_SESSION_STORAGE !== "file") throw new Error("The append gate requires native file storage");
      const storage = manager.getStorage();
      if (storage.defersSyncPublish) throw new Error("The file store defers synchronous publication");
      const path = manager.getSessionFile();
      if (path === undefined) throw new Error("The file manager has no journal path");
      // A probe reaches the same prototype as an already-open native writer, including after --resume.
      const probe = storage.openWriter(`${evidence}/repeat-file-writer-probe`);
      let holder: object | null = probe;
      while (holder !== null && !Object.hasOwn(holder, "appendSync")) holder = Object.getPrototypeOf(holder);
      const descriptor = holder === null ? undefined : Object.getOwnPropertyDescriptor(holder, "appendSync");
      await probe.close();
      if (holder === null || typeof descriptor?.value !== "function") throw new Error("The native file writer has no appendSync function");
      const real = descriptor.value as FileWriter["appendSync"];
      const pause = new Int32Array(new SharedArrayBuffer(4));
      const replacement = function (this: FileWriter, line: string): void {
        const held = target();
        if (held === undefined || held.session !== session || held.pid !== process.pid || held.path !== path)
          return real.call(this, line);
        const entries = line.split("\n").filter(Boolean).map((row) => JSON.parse(row) as Record<string, any>);
        const matching = entries.filter((entry) => held.mode === "line"
          ? ((entry.type === "custom_message" && entry.customType === "envoy-message" && JSON.stringify(entry.content).includes(held.words)) ||
             (entry.type === "message" && entry.message?.role === "user" && JSON.stringify(entry.message.content).includes(held.words)))
          : entry.type === "custom" && entry.customType === "envoy-host-record" &&
            entry.data?.records?.some((row: Record<string, any>) => row.kind === held.note));
        if (matching.length === 0) return real.call(this, line);
        const before = fs.readFileSync(path, "utf8");
        const snapshot = `${evidence}/repeat-file-${held.id}-before.journal.jsonl`;
        fs.writeFileSync(snapshot, before);
        note("held-before-append", { id: held.id, session, path, snapshot, line, matching,
          bytesBefore: Buffer.byteLength(before), appendCalled: false, storage: process.env.OMP_SESSION_STORAGE,
          defersSyncPublish: storage.defersSyncPublish === true, appendSync: true });
        const deadline = Date.now() + 600_000;
        while (target()?.id === held.id && Date.now() < deadline) Atomics.wait(pause, 0, 0, 20);
        note(target()?.id === held.id ? "hold-expired" : "append-called", { id: held.id, session, path });
        real.call(this, line);
        note("appended", { id: held.id, session, path });
      };
      Object.defineProperty(holder, "appendSync", { ...descriptor, value: replacement });
      note("installed", { session, path, storage: process.env.OMP_SESSION_STORAGE,
        appendSync: typeof Reflect.get(holder, "appendSync") === "function",
        defersSyncPublish: Boolean(storage.defersSyncPublish) });
    } catch (error) {
      note("setup-refused", { session, error: String(error) });
    }
  });
}

/** The model checks the real counter before acting on a warned file replay. It never changes product input or storage. */
class FileRepeatModel {
  readonly url: string;
  readonly marks = new Set<string>();
  constructor(readonly scenarios: PiScenarios, readonly dir: string) {
    const server = Bun.serve({
      hostname: "127.0.0.1", port: 0, idleTimeout: 0,
      fetch: async (request) => {
        if (request.method !== "POST") return new Response("Not a Messages request", { status: 404 });
        const url = new URL(request.url);
        const body = await request.text();
        let forwarded = body;
        if (request.method === "POST" && url.pathname.endsWith("/messages")) {
          const input = JSON.parse(body) as Json;
          const messages: Json[] = input.messages ?? [];
          const unread = messages.slice(messages.findLastIndex(({ role }) => role === "assistant") + 1);
          const pending = unread.map((message) => text(message.content)).find((words) => {
            const mark = /HOST-RECORDS-COUNT:([0-9a-f-]{36})/.exec(words)?.[1];
            return mark !== undefined && this.marks.has(mark) && saysItMayBeARepeat(words) && scenarios.door.ran(mark) === 0;
          });
          const mark = pending === undefined ? undefined : /HOST-RECORDS-COUNT:([0-9a-f-]{36})/.exec(pending)?.[1];
          const offered = (input.tools ?? []).some(({ name }: Json) => name === "bash");
          record(join(dir, "file-repeat-model.jsonl"), { at: Date.now(), messages, mark, offered,
            ran: mark === undefined ? undefined : scenarios.door.ran(mark), checkedBeforeActing: mark !== undefined });
          if (mark !== undefined && offered) {
            const directive = `HOST-RECORDS-TOOL:bash:${JSON.stringify({ command: scenarios.model.command(mark) })}`;
            forwarded = JSON.stringify({ ...input, messages: [...messages, { role: "user", content: directive }] });
          }
        }
        return fetch(`${scenarios.door.url}${url.pathname}${url.search}`, {
          method: request.method, headers: { "content-type": "application/json" },
          body: forwarded, signal: request.signal,
        });
      },
    });
    server.unref();
    this.url = `http://127.0.0.1:${server.port}`;
  }
}

export class FileAppendGate {
  constructor(readonly host: PiHost) {
    const extension = "proof/repeat-file-gate.ts";
    host.files[extension] = `import { readFileSync, writeFileSync, appendFileSync } from "node:fs";\nconst install = ${beforeFileAppend.toString()};\nexport default (pi) => install(pi, { readFileSync, writeFileSync, appendFileSync });\n`;
    host.extensionsBefore = [...host.extensionsBefore, join(host.root, extension)];
  }
  events(): Json[] {
    return jsonl(present(join(this.host.root, "proof", "repeat-file-gate.jsonl")));
  }
  async hold(words: string, note: string, isNoted: boolean): Promise<SaveHold & { witness(): Json }> {
    const { host } = this;
    const { pid } = await host.state();
    const installed = await until("the native file append gate installation", () => {
      const events = this.events().filter((row) => row.pid === pid && row.session === host.id);
      const refused = events.findLast((row) => row.step === "setup-refused");
      if (refused !== undefined) throw new Refusal(`Native file append gate setup: ${JSON.stringify(refused)}`);
      return events.findLast((row) => row.step === "installed");
    }, 30_000).catch((error: unknown) => {
      if (!(error instanceof DeadlineError)) throw error;
      throw new Refusal(`Native file append gate not installed; no repeat verdict: ${error}`);
    });
    if (installed.storage !== "file" || !installed.appendSync || installed.defersSyncPublish)
      throw new Refusal(`Native file append capability differs from the qualified source: ${JSON.stringify(installed)}`);
    const path = host.journalFile();
    if (path === undefined || path !== installed.path) throw new Refusal("The gate and PiHost name different file journals");
    const id = randomUUID();
    const target = join(host.root, "proof", "repeat-file-hold");
    writeFileSync(`${target}.tmp`, JSON.stringify({ id, session: host.id, pid, path, words, note, mode: isNoted ? "line" : "note" }));
    renameSync(`${target}.tmp`, target);
    const witness = (): Json => {
      const row = this.events().find((each) => each.id === id && each.step === "held-before-append");
      if (row === undefined) throw new Refusal("No external witness of the native append hold");
      if (this.events().some((each) => each.id === id && ["append-called", "appended", "hold-expired"].includes(each.step)))
        throw new Refusal("The native append ran or its hold expired; the requested cut did not qualify");
      assert.equal(row.pid, pid);
      assert.equal(row.path, path);
      assert.equal(row.appendCalled, false);
      assert.equal(row.storage, "file");
      assert.equal(row.defersSyncPublish, false);
      assert.equal(row.appendSync, true);
      return row;
    };
    return {
      isHeld: async () => this.events().some((each) => each.id === id && each.step === "held-before-append"),
      release: async () => { rmSync(target, { force: true }); },
      witness,
    };
  }
}

const eventOf = ({ data }: Json): string => (JSON.parse(data) as Json).event_id;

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
    for (const row of await scenarios.rows(host, each.words))
      assert.doesNotMatch(
        rowText(row),
        /\bcheck (first|what)\b|\bignore\b|\bdo not act\b/i,
        "The message tells the agent what to do about a repeat"
      );
  }
}

async function killedWith(
  scenarios: PiScenarios,
  host: PiHost,
  from: "session" | "person",
  isNoted: boolean,
  fileGate?: FileAppendGate,
  fileModel?: FileRepeatModel
): Promise<Killed> {
  const { relay, door } = scenarios;
  const mark = randomUUID();
  if (isNoted) fileModel?.marks.add(mark);
  const words = piTag(`${isNoted ? "after" : "before"}-the-note-${from}`);
  const body = `${words} ${door.counted(mark)}`;
  const note = from === "person" ? "acceptance-attempt" : "hand-over";
  const nativeHold = fileGate === undefined ? undefined : await fileGate.hold(words, note, isNoted);
  const hold = nativeHold ?? await host.holdSave(isNoted ? [words] : ["envoy-host-record", `"kind":"${note}"`]);
  return whileHeld(hold, async () => {
    let delivery: Json;
    try {
      if (from === "person") await relay.person(host.id, body);
      else await relay.agent(host.id, body);
      delivery = await relay.delivery(host.id, words);
    } catch (error) {
      if (nativeHold === undefined) throw error;
      throw new Refusal(`Native file repeat setup could not send or observe the ${from} mail; no repeat verdict: ${error}`);
    }
    if (nativeHold === undefined) await untilHeld(hold);
    else {
      try {
        await until("the native file writer to stop before the matching bytes", async () => await hold.isHeld() ? true : undefined);
      } catch (error) {
        if (!(error instanceof DeadlineError)) throw error;
        throw new Refusal(`The native append cut was not reached; no repeat verdict: ${error}`);
      }
    }
    if (isNoted && nativeHold === undefined)
      await until("the agent to make the tool call", () => (door.ran(mark) > 0 ? true : undefined));
    const later: Sent[] = [];
    for (const isPerson of [false, true]) {
      const behind = piTag(`behind-it-${isPerson ? "person" : "session"}`);
      let delivery: Json;
      try {
        delivery = await scenarios.send(host, behind, isPerson);
      } catch (error) {
        if (nativeHold === undefined) throw error;
        throw new Refusal(`Native file repeat setup could not send or observe later ${isPerson ? "person" : "session"} mail; no repeat verdict: ${error}`);
      }
      later.push({ words: behind, delivery });
    }
    await Bun.sleep(STAYS_AWAY_MS);
    assert.equal(
      door.ran(mark),
      isNoted && nativeHold === undefined ? 1 : 0,
      nativeHold === undefined
        ? "The agent did not get the message exactly when the program had noted it"
        : "The agent made an effect while its native file append was synchronously blocked"
    );
    let savedBeforeKill: string | undefined;
    let witness: Json | undefined;
    if (nativeHold !== undefined) {
      witness = nativeHold.witness();
      if (!witness.line.includes(isNoted ? words : eventOf(delivery)))
        throw new Refusal("The append gate stopped another message; this run has no repeat verdict");
      savedBeforeKill = await host.journal();
      assert.equal(savedBeforeKill, readFileSync(witness.snapshot, "utf8"), "The file changed while its append was blocked");
      assert.equal(Buffer.byteLength(savedBeforeKill), witness.bytesBefore);
      assert.equal((await scenarios.rows(host, words)).length, 0, "The held message line reached the native file before the kill");
      const noted = piRecords(savedBeforeKill).filter((row) => row.kind === note && row.payload?.identity?.eventId === eventOf(delivery));
      assert.equal(noted.length, isNoted ? 1 : 0,
        isNoted ? "The native file handed the message over before its note was durable" : "The native file saved the note that was held before append");
      writeFileSync(join(host.dir, `${from}-before-kill-journal.jsonl`), savedBeforeKill, { mode: 0o600 });
      record(join(host.dir, "native-file-cut.jsonl"), { stage: "before-kill", storage: host.storage,
        words, from, isNoted, mark, ran: door.ran(mark), handOverRecords: noted, witness,
        journalSha256: createHash("sha256").update(savedBeforeKill).digest("hex") });
    }
    for (const each of [{ delivery }, ...later]) relay.assertHeld(each.delivery);
    await host.kill();
    if (nativeHold !== undefined) {
      nativeHold.witness();
      const afterKill = await host.journal();
      assert.equal(afterKill, savedBeforeKill, "The journal changed across the whole-program kill");
      const killedPids = jsonl(present(join(host.dir, "killed-executables.jsonl"))).at(-1)?.pids;
      assert(killedPids?.includes(witness!.pid), "The whole-program kill did not include the gated Pi process");
      writeFileSync(join(host.dir, `${from}-after-kill-journal.jsonl`), afterKill, { mode: 0o600 });
      record(join(host.dir, "native-file-cut.jsonl"), { stage: "after-kill", storage: host.storage,
        words, from, isNoted, mark, ran: door.ran(mark), witness, killedPids,
        journalSha256: createHash("sha256").update(afterKill).digest("hex"), journalUnchanged: true });
    }
    return { words, delivery, mark, later };
  });
}

async function followsAtOnce(
  scenarios: PiScenarios,
  host: PiHost,
  { words, later }: Killed
): Promise<readonly number[]> {
  const { relay } = scenarios;
  const floor = relay.deliveries.length;
  await host.start(true);
  const [first, ...behind] = await Promise.all(
    [words, ...later.map((each) => each.words)].map(async (each) => {
      await scenarios.shown(host, each);
      return Date.now();
    })
  );
  for (const each of [words, ...later.map((each) => each.words)])
    await relay.settled(host.id, each, floor);
  return later.map((each, index) => {
    const taken = relay.deliveries
      .slice(floor)
      .find(
        (row) =>
          row.session === host.id && row.data.includes(each.words) && relay.answers(row).length > 0
      );
    assert(taken, "No copy of the later mail has an answer from the started program");
    return behind[index]! - Math.max(first!, taken.at);
  });
}

async function killedAroundTheNote(
  scenarios: PiScenarios,
  dir: string,
  isNoted: boolean
): Promise<void> {
  const { door } = scenarios;
  const choice = process.env.HOST_RECORDS_PI_STORAGE;
  if (choice !== undefined && choice !== "file" && choice !== "sql")
    throw new Refusal(`Pi repeat needs HOST_RECORDS_PI_STORAGE=file or sql, not ${JSON.stringify(choice)}`);
  const storage = choice ?? "sql";
  if (storage === "file" && scenarios.selection.placement !== "local")
    throw new Refusal("The native file repeat cut requires a local Pi process");
  const fileModel = storage === "file" ? new FileRepeatModel(scenarios, dir) : undefined;
  let host: PiHost;
  if (fileModel === undefined) host = scenarios.pi(dir, { storage: "sql", tools: ["bash"] });
  else {
    host = new PiHost(scenarios.rig, scenarios.model, fileModel.url, dir, scenarios.selection.placement,
      { storage: "file", tools: ["bash"] });
    scenarios.hosts.push(host);
    scenarios.relay.recordFiles.push({ session: () => host.id, path: () => host.recordsPath() });
  }
  const fileGate = storage === "file" ? new FileAppendGate(host) : undefined;
  assert.equal(host.storage, storage, "PiHost selected another repeat store");
  record(join(dir, "repeat-storage.jsonl"), { storage: host.storage, ompPin: scenarios.rig.ompPin,
    placement: host.placement, isNoted, expectedOrder: !isNoted ? "before-note-no-effect" : storage === "file"
      ? "durable-note-before-native-line-append-no-effect" : "durable-note-effect-started-before-line-save" });
  await host.start();
  for (const from of ["session", "person"] as const) {
    const killed = await killedWith(scenarios, host, from, isNoted, fileGate, fileModel);
    const { words, mark, later } = killed;
    assert.equal(
      (await scenarios.rows(host, words)).length,
      0,
      `${host.storage === "sql" ? "PostgreSQL" : "The native file"} kept the message's line, so nothing was lost`
    );
    const journal = await host.journal();
    for (const each of isNoted ? later : [killed, ...later])
      assert(
        !journal.includes(eventOf(each.delivery)),
        `${host.storage === "sql" ? "PostgreSQL" : "The native file"} kept a note of a message that the agent never had`
      );
    const ranAtKill = door.ran(mark);
    const laterMs = await followsAtOnce(scenarios, host, killed);
    await Bun.sleep(QUIET_MS);
    record(join(dir, "around-the-note.jsonl"), {
      words,
      from,
      storage: host.storage,
      isNoted,
      ranAtKill,
      order: !isNoted ? "before-note-no-effect" : ranAtKill === 0
        ? "durable-note-before-native-line-append-no-effect" : "durable-note-effect-started-before-line-save",
      ran: door.ran(mark),
      laterMs,
    });
    const sent = [killed, ...later];
    await shownOnce(scenarios, host, sent, isNoted ? [killed] : []);
    assert(
      laterMs.every((ms) => ms <= AT_ONCE_MS),
      `The later mail showed ${laterMs.join(" and ")} ms after the message, not at once`
    );
    assert.equal(door.ran(mark), 1, "The agent did not do what the message asks for exactly once");
    for (const each of sent) await scenarios.again(host, each.delivery, each.words);
    if (fileGate !== undefined) {
      await shownOnce(scenarios, host, sent, isNoted ? [killed] : []);
      assert.equal(door.ran(mark), 1, "Redelivery made another counted effect");
      record(join(dir, "around-the-note.jsonl"), { stage: "after-redelivery", storage: host.storage,
        words, from, isNoted, ran: door.ran(mark), rows: await Promise.all(sent.map(async (each) => ({
          words: each.words, count: (await scenarios.rows(host, each.words)).length,
        }))) });
    }
    await host.capture(`${from}-restarted`);
  }
}

/** The noted message has no saved line: SQL has begun its effect; native files stop synchronously before the effect. */
export async function killedAfterTheNote(scenarios: PiScenarios, dir: string): Promise<void> {
  await killedAroundTheNote(scenarios, dir, true);
}

/** The program is killed while it still saves its note, so the agent has not got the message. */
export async function killedBeforeTheNote(scenarios: PiScenarios, dir: string): Promise<void> {
  await killedAroundTheNote(scenarios, dir, false);
}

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
  let killed: Sent;
  try {
    const { id, delivery } = await scenarios.personMail(
      host,
      `${words}\n\n${picture}`,
      "steer",
      words
    );
    await until("the program to ask for the picture", () =>
      gate.calls.some(({ held }) => held === true) ? true : undefined
    );
    await Bun.sleep(STAYS_AWAY_MS);
    assert.equal(door.requests(words).length, 0, "The agent got the message before its picture");
    assert.equal((await scenarios.rows(host, words)).length, 0, "The message showed too early");
    const notes = await scenarios.records(host, "acceptance-attempt");
    assert(
      notes.some((note) => JSON.stringify(note).includes(id)),
      "The program loads the picture of a message that it has not noted"
    );
    relay.assertHeld(delivery);
    await host.kill();
    killed = { words, delivery };
  } finally {
    gate.release();
  }
  await host.capture("killed");
  const floor = relay.deliveries.length;
  await host.start(true);
  await scenarios.shown(host, words);
  await relay.settled(host.id, words, floor);
  await until("the agent to read the message", () =>
    door.requests(words).length > 0 ? true : undefined
  );
  await shownOnce(scenarios, host, [killed], [killed]);
  await scenarios.again(host, killed.delivery, words);
  await host.capture("restarted");
}
