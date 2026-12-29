import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { existsSync, mkdirSync, readFileSync, readdirSync, renameSync, writeFileSync } from "node:fs";
import { dirname, join, resolve } from "node:path";
import { claudeInstall } from "./host-records-claude-version";
import { newRegistration, registeredProcess, type Rig } from "./host-records-host";
import { piEntries, piRecords, piRow, piRows, saysItMayBeARepeat } from "./host-records-pi-rows";
import { Relay } from "./host-records-relay-wire";
import { bounded, cleanEnvironment, command, hostRecords, type Json, jsonl, present, Process, until, rowText } from "./host-records-runtime";

const UNSAVED_LINE_ENTERED_SQL = "An unsaved line of the old container entered SQL after its replacement took the session";
const REPLACEMENT_SETTLED_MS = 180_000;
const QUIET_MS = 15_000;

interface Container {
  stage: "old" | "new";
  name: string;
  id?: string;
  process?: Process;
  ready?: Json;
  paused: boolean;
}
function save(path: string, value: unknown): void {
  mkdirSync(dirname(path), { recursive: true, mode: 0o700 });
  const temporary = `${path}.${process.pid}.tmp`;
  writeFileSync(temporary, `${JSON.stringify(value, null, 2)}\n`, { mode: 0o600 });
  renameSync(temporary, path);
}
function problem(error: unknown): string {
  return error instanceof Error ? error.stack ?? error.message : String(error);
}
function gate(directory: string): { rows: Json[]; entries: Json[]; first: Json | undefined } {
  const rows = jsonl(present(join(directory, "held-line.jsonl")));
  return {
    rows,
    entries: rows.filter((row) => row.event === "held").flatMap((row) => piEntries(row.line)),
    first: rows.find((row) => row.number === 0 && (row.event === "saved" || row.event === "refused")),
  };
}
function entered(journal: string, held: Json[]): Json[] {
  const ids = new Set(held.map((entry) => entry.id));
  return piEntries(journal).filter((entry) => ids.has(entry.id));
}
function published(directory: string): Json[] {
  return jsonl(present(join(directory, "nats-published.jsonl")));
}

function repliesBySubject(rows: Json[]): { subject: string; received: number; nak: number; done: number }[] {
  const subjects = new Map<string, { subject: string; received: number; nak: number; done: number }>();
  for (const row of rows) {
    if (row.data !== "received" && row.data !== "nak" && row.data !== "done") continue;
    const subject = String(row.subject);
    const counts = subjects.get(subject) ?? { subject, received: 0, nak: 0, done: 0 };
    if (row.data === "received") counts.received++;
    else if (row.data === "nak") counts.nak++;
    else counts.done++;
    subjects.set(subject, counts);
  }
  return [...subjects.values()].sort((left, right) => left.subject.localeCompare(right.subject));
}

async function main(): Promise<void> {
  const [evidenceArg, pg, selector, image, ...extra] = process.argv.slice(2);
  assert(evidenceArg && pg && image && ["candidate", "reclaims-control"].includes(selector ?? "") && extra.length === 0,
    "Usage: bun host-records-pi-old-pod-controller.ts EVIDENCE_DIR FIXTURE_PG_CONTAINER candidate|reclaims-control IMAGE_ID");
  assert.match(image, /^sha256:[0-9a-f]{64}$/);
  const reclaims = process.env.HOST_RECORDS_OLD_HOST_RECLAIMS === "1";
  assert.equal(reclaims, selector === "reclaims-control", "The selected negative control and its environment disagree");
  assert(process.env.LEGION_TEST_PG_DSN && process.env.HOST_RECORDS_PREBUILT_DIR, "The dedicated GitHub fixture must provide PostgreSQL and prebuilt programs");
  assert.equal(process.env.OMP_SESSION_SQL_DSN_FILE, undefined, "Do not inherit the real session store");
  assert.equal(process.env.OMP_SESSION_SQL_DSN, undefined, "Do not inherit the real session store");
  const root = resolve(import.meta.dir, "../../..");
  const evidence = resolve(evidenceArg);
  assert(!existsSync(evidence) || readdirSync(evidence).length === 0, "Evidence must be new");
  mkdirSync(evidence, { recursive: true, mode: 0o700 });
  const run = randomUUID();
  const session = randomUUID();
  const words = `HOST-RECORDS-PI-old-pod-held-${randomUUID()}`;
  const network = `hr-pi-${run}`;
  const containers: Container[] = (["old", "new"] as const).map((stage) => ({ stage, name: `hr-pi-${run}-${stage}`, paused: false }));
  const errors: Json[] = [];
  const observations: Json = { selector, reclaims, session };
  let stack: Process | undefined;
  let relay: Relay | undefined;
  let pgAttached = false;
  let networkCreated = false;
  let complete = false;
  let stackExit: number | null | undefined;
  let sqlEnvironment: NodeJS.ProcessEnv | undefined;
  const env = cleanEnvironment({ TMPDIR: process.env.TMPDIR });
  const docker = (...args: string[]): Promise<string> => command(["docker", ...args], root, env, 180_000);
  const sql = async (query: string): Promise<Json[]> => {
    assert(sqlEnvironment);
    return jsonl(await command(["psql", "-XAtq", "-v", "ON_ERROR_STOP=1", "-c", query], root, sqlEnvironment, 30_000));
  };
  const lease = async (): Promise<Json> => {
    const found = await sql(`select row_to_json(t) from (select *, acquired_at as "acquiredAt", (extract(epoch from clock_timestamp()) * 1000)::bigint - heartbeat_at as "ageMs" from public.omp_session_leases where session_id='${session}') t`);
    assert.equal(found.length, 1, "The session has no unique actual SQL lease");
    return found[0]!;
  };
  const journal = async (): Promise<{ path: string; raw: string }> => {
    const paths = await sql(`select row_to_json(t) from (select path from public.omp_session_files where right(path,43)='_${session}.jsonl') t`);
    assert.equal(paths.length, 1, "The session does not have one SQL journal");
    const path = String(paths[0]!.path);
    const quoted = path.replaceAll("'", "''");
    const parts = await sql(`select row_to_json(t) from (select kind,start_offset,byte_len,content from (select 0 kind,0::bigint start_offset,byte_len,content from public.omp_session_files where path='${quoted}' union all select 1,start_offset,null,content from public.omp_session_files_parts where path='${quoted}') p order by kind,start_offset) t`);
    let offset = 0;
    for (const part of parts) {
      assert.equal(Number(part.start_offset), offset, "The SQL journal has a missing or overlapping part");
      offset += Buffer.byteLength(part.content);
    }
    assert.equal(Number(parts[0]!.byte_len), offset, "The SQL journal's byte_len differs from its actual bytes");
    const raw = parts.map((part) => part.content).join("");
    assert(raw.endsWith("\n"), "The SQL journal ends inside an entry");
    return { path, raw };
  };
  const copyEvidence = async (container: Container, label: string): Promise<string> => {
    assert(container.id);
    const output = join(evidence, "containers", container.stage, label);
    mkdirSync(output, { recursive: true, mode: 0o700 });
    await docker("cp", `${container.id}:/evidence/.`, output);
    return output;
  };
  const inspect = async (container: Container, label: string): Promise<Json> => {
    assert(container.id);
    const result = (JSON.parse(await docker("inspect", container.id)) as Json[])[0]!;
    save(join(evidence, "containers", container.stage, `${label}-inspect.json`), result);
    assert.equal(result.Mounts.length, 0, "A host container has a mount or inherited VOLUME; each must have only its own writable layer");
    assert.equal(result.HostConfig.PidMode, "", "A host container shares its PID namespace");
    assert(!String(result.HostConfig.IpcMode).startsWith("container:") && result.HostConfig.IpcMode !== "host");
    assert.equal(result.HostConfig.NetworkMode, network);
    assert.equal(result.Config.Hostname, container.name);
    assert(result.HostConfig.Memory > 0 && result.HostConfig.NanoCpus > 0, "A host has no resource bound");
    return result;
  };
  const touch = async (container: Container, path: string): Promise<void> => { assert(container.id); await docker("exec", container.id, "/usr/bin/touch", path); };
  const ready = async (container: Container): Promise<Json> => until(`actual ${container.stage} container ready`, async () => {
    const dir = await copyEvidence(container, "live");
    const failure = present(join(dir, "failure.json"));
    assert(!failure, `Stage failed: ${failure}`);
    if (container.process!.child.exitCode !== null) throw new Error(`Stage ended before ready: ${JSON.stringify(container.process!.observed())}`);
    const raw = present(join(dir, "ready.json"));
    if (!raw) return undefined;
    container.ready = JSON.parse(raw) as Json;
    assert.equal(container.ready.exclusive, "1", "The actual Pi host is not exclusive");
    assert.equal(container.ready.storage, "sql");
    assert.equal(container.ready.dsnSource, "fresh-container-config.yml");
    assert.equal(container.ready.hostname, container.name);
    assert.equal(container.ready.state.sessionId, session);
    assert(container.ready.actualSessionEnvironment.includes("OMP_SESSION_EXCLUSIVE=1"));
    assert(container.ready.actualSessionEnvironment.includes("OMP_SESSION_STORAGE=sql"));
    assert.equal(container.ready.sessionConfig, "session:\n  storage: sql\n  sql:\n    dsnFile: /run/pi/sql-dsn\n");
    return container.ready;
  }, 180_000);
  const old = containers[0]!, replacement = containers[1]!;
  try {
    save(join(evidence, "binding.json"), { session, selector, product: process.env.PRODUCT_SHA, driver: process.env.DRIVER_SHA,
      fixture: (await command(["git", "rev-parse", "HEAD"], root, env)).trim(), workflow: process.env.GITHUB_SHA, at: Date.now() });
    await docker("network", "create", "--internal", network); networkCreated = true;
    const networkInfo = (JSON.parse(await docker("network", "inspect", network)) as Json[])[0]!;
    save(join(evidence, "network.json"), networkInfo);
    const gateway = String(networkInfo.IPAM.Config[0].Gateway);
    assert.match(gateway, /^(?:10\.[0-9]+\.[0-9]+\.[0-9]+|172\.(?:1[6-9]|2[0-9]|3[01])\.[0-9]+\.[0-9]+|192\.168\.[0-9]+\.[0-9]+)$/);
    const claude = claudeInstall();
    await docker("network", "connect", "--alias", "test-pg", network, pg); pgAttached = true;
    stack = new Process(["bash", join(root, "scripts/e2e/lib/host-records-stack.sh"), join(evidence, "stack")],
      join(evidence, "stack-process"), cleanEnvironment({ LEGION_TEST_PG_DSN: process.env.LEGION_TEST_PG_DSN,
        HOST_RECORDS_PREBUILT_DIR: process.env.HOST_RECORDS_PREBUILT_DIR, HOST_RECORDS_HOSTS: "pi", HOST_RECORDS_PLACEMENT: "local",
        HOST_RECORDS_BIND_HOST: gateway, HOST_RECORDS_ADVERTISE_HOST: gateway,
        HOST_RECORDS_CLAUDE_VERSION: claude.version, HOST_RECORDS_CLAUDE_PACKAGE: claude.packageFiles,
        TMPDIR: process.env.TMPDIR }), root);
    stack.exited.catch(() => {});
    const rig = await until("actual NATS/listener/Dispatch fixture", () => {
      if (stack!.child.exitCode !== null) throw new Error(`Stack exited: ${JSON.stringify(stack!.observed())}`);
      const raw = present(join(evidence, "stack/rig.json")); return raw ? JSON.parse(raw) as Rig : undefined;
    }, 300_000);
    const url = new URL(readFileSync(rig.databaseFile, "utf8").trim());
    assert.equal(url.hostname, "127.0.0.1");
    assert.match(url.pathname, /^\/host_records_[a-zA-Z0-9_]+_sessions$/);
    sqlEnvironment = cleanEnvironment({ PGHOST: url.hostname, PGPORT: url.port || "5432", PGUSER: decodeURIComponent(url.username),
      PGPASSWORD: decodeURIComponent(url.password), PGDATABASE: url.pathname.slice(1) });
    url.hostname = "test-pg"; url.port = "5432";
    relay = await Relay.open(rig, join(evidence, "relay.jsonl"));
    assert(process.env.HOST_RECORDS_PI_INSTALL_DIR, "Prepare the pinned harness and packed plugin before building the host image");
    const installDir = resolve(process.env.HOST_RECORDS_PI_INSTALL_DIR);
    const install = JSON.parse(readFileSync(join(installDir, "pi-rig.json"), "utf8")) as Json;
    save(join(evidence, "packed-pins.json"), { ...install, pluginSHA256: new Bun.CryptoHasher("sha256").update(readFileSync(install.plugin)).digest("hex"),
      archiveReceipt: present(join(installDir, "head/plugin.sha256")), ompPin: readFileSync(join(root, ".omp-pin"), "utf8").trim() });
    const imageConfig = (JSON.parse(await docker("image", "inspect", image)) as Json[])[0]!;
    assert(!imageConfig.Config.Volumes || Object.keys(imageConfig.Config.Volumes).length === 0, "Host image must not inherit a database VOLUME");
    save(join(evidence, "image-inspect.json"), imageConfig);
    const launch = async (container: Container): Promise<void> => {
      const ended = await registeredProcess(rig.listener, session);
      container.id = (await docker("run", "--detach", "--pull=never", "--name", container.name, "--hostname", container.name,
        "--network", network, "--cpus", "1", "--memory", "2g", "--pids-limit", "256", "--cap-drop", "ALL", "--security-opt", "no-new-privileges", image)).trim();
      await inspect(container, "created");
      const config = join(evidence, `${container.stage}-config.json`);
      save(config, { stage: container.stage, session, dsn: url.toString(), listener: rig.listener, dispatch: rig.dispatch, nats: rig.nats,
        agentToken: rig.agentToken, ompPin: install.ompPin, ...(container.stage === "old" ? { words } : {}) });
      await command(["docker", "exec", "-i", container.id, "bun", "-e",
        'await Bun.write("/run/pi/config.json", await Bun.stdin.text());'], root, env, 30_000, readFileSync(config, "utf8"));
      container.process = new Process(["docker", "exec", "-i", container.id, "bun", "/opt/proof/stage.js", "/run/pi/config.json"],
        join(evidence, "processes", container.stage), env, root);
      container.process.exited.catch(() => {}); container.process.child.stdin.end();
      await ready(container);
      await newRegistration(rig.listener, session, ended, `the packed plugin registration of the ${container.stage} container`, 120_000);
    };
    await launch(old);
    const warm = `HOST-RECORDS-PI-old-pod-warm-${randomUUID()}`;
    await relay.publish(session, warm);
    const warmed = await relay.settled(session, warm);
    assert(published(await copyEvidence(old, "warm")).some((row) => row.subject === warmed.reply && row.data === "done"),
      "The old container's NATS capture lacks its own done for the warm message, so it could not show a later one");
    await until("the baseline SQL card", async () => piRows((await journal()).raw, session).some((row) => rowText(row).includes(warm)) ? true : undefined);
    const oldLease = await lease();
    await touch(old, "/run/pi/hold-line");
    await until("the old host's beforeAppend extension", async () => jsonl(present(join(await copyEvidence(old, "live"), "held-line.jsonl"))).find((row) => row.event === "armed"));
    const publication = await relay.publish(session, words);
    const delivery = await relay.delivery(session, words);
    const held = await until("the old agent answer behind the unsaved card", async () => {
      const dir = await copyEvidence(old, "live");
      const { rows, entries } = gate(dir);
      assert(!rows.some((row) => row.event === "failed"), "beforeAppend extension failed");
      const asked = jsonl(present(join(dir, "model.jsonl"))).some((row) => JSON.stringify(row.input.messages).includes(words));
      return asked && entries.some((entry) => entry.type === "message" && entry.message?.role === "assistant") ? { rows, entries } : undefined;
    }, 180_000);
    const firstHeld = held.rows.find((row) => row.event === "held");
    assert(firstHeld);
    assert.equal(firstHeld.path, old.ready!.state.sessionFile, "The extension held another session's journal");
    assert(piRows(firstHeld.line, session).some((row) => row.card === true && rowText(row).includes(words)), "The first held save contains no real message card");
    const beforePause = await journal();
    assert.equal(piRows(beforePause.raw, session).filter((row) => rowText(row).includes(words)).length, 0);
    const handover = hostRecords(`${piRecords(beforePause.raw).map((row) => JSON.stringify(row)).join("\n")}\n`)
      .filter((row) => row.kind === "hand-over" && row.payload.identity.eventId === publication.envelope.event_id);
    assert.equal(handover.length, 1, "The old host did not durably note the hand-over");
    relay.assertHeld(delivery);
    writeFileSync(join(evidence, "before-pause-journal.jsonl"), beforePause.raw);
    await docker("pause", old.id!); old.paused = true;
    const paused = await inspect(old, "paused"); assert.equal(paused.State.Paused, true);
    observations.old = { lease: oldLease, ready: old.ready, held, handover, pausedAt: Date.now(), path: beforePause.path };
    await copyEvidence(old, "paused");
    await until("the frozen whole-container lease to expire", async () => {
      const current = await lease(); assert.equal(current.holder, oldLease.holder);
      return current.ageMs > 30_000 ? current : undefined;
    }, 90_000);
    const floor = relay.deliveries.length;
    await launch(replacement);
    const occupiedNetwork = (JSON.parse(await docker("network", "inspect", network)) as Json[])[0]!;
    const databaseContainer = (JSON.parse(await docker("inspect", pg)) as Json[])[0]!;
    save(join(evidence, "occupied-network.json"), occupiedNetwork);
    assert.equal(occupiedNetwork.Internal, true);
    assert.deepEqual(Object.keys(occupiedNetwork.Containers).sort(), [old.id!, replacement.id!, String(databaseContainer.Id)].sort(),
      "The hosts share their private network with something other than the isolated test database");
    assert.notEqual(old.ready!.hostname, replacement.ready!.hostname);
    assert.notEqual(old.ready!.pidNamespace, replacement.ready!.pidNamespace);
    assert.notEqual(old.ready!.mountNamespace, replacement.ready!.mountNamespace);
    const replacementLease = await lease(); assert.notEqual(replacementLease.holder, oldLease.holder);
    assert.equal(replacementLease.host, replacement.name, "The lease is not the replacement container's");
    assert(replacementLease.acquiredAt > oldLease.acquiredAt);
    assert.equal(replacement.ready!.state.sessionFile, beforePause.path);
    const settled = await relay.settled(session, words, floor, REPLACEMENT_SETTLED_MS);
    assert.notEqual(settled.reply, delivery.reply, "Both containers got the message on one reply subject, so the relay cannot tell their answers apart");
    let quiet = { raw: "", since: 0 };
    await until("the replacement's answer to the message, and its journal to stay unchanged", async () => {
      const { raw } = await journal();
      if (raw !== quiet.raw) quiet = { raw, since: Date.now() };
      const entries = piEntries(raw);
      const card = entries.findIndex((entry) => rowText(piRow(entry, session) ?? {}).includes(words));
      const answered = card >= 0 && entries.slice(card).some((entry) => entry.type === "message" && entry.message?.role === "assistant");
      if (answered && Date.now() - quiet.since >= QUIET_MS) return true;
      await Bun.sleep(1_000);
      return undefined;
    }, REPLACEMENT_SETTLED_MS);
    const checkOnce = async (label: string, heldEntries: Json[], failure: string): Promise<string> => {
      const stored = await journal();
      const cards = piRows(stored.raw, session).filter((row) => rowText(row).includes(words));
      const leaked = entered(stored.raw, heldEntries);
      save(join(evidence, `${label}-observation.json`), { path: stored.path, cards, leaked, held: heldEntries.map((entry) => entry.id) });
      writeFileSync(join(evidence, `${label}-journal.jsonl`), stored.raw);
      if (leaked.length > 0) throw new Error(failure);
      assert.equal(stored.path, beforePause.path, "The proof switched to another SQL journal");
      assert.equal(cards.length, 1, "The conversation must hold the message exactly once");
      assert(saysItMayBeARepeat(rowText(cards[0]!)), "The replacement must show the message with R10's line");
      const completion = hostRecords(`${piRecords(stored.raw).map((row) => JSON.stringify(row)).join("\n")}\n`)
        .filter((row) => row.kind === "completion" && row.payload.identity.eventId === publication.envelope.event_id);
      assert.equal(completion.length, 1);
      const outcome = completion[0]!.payload.outcome;
      assert.equal((outcome.effect?.row ?? outcome.row)?.location.entryId, cards[0]!.uuid);
      return stored.raw;
    };
    const settledJournal = await checkOnce("replacement-settled", held.entries,
      "An unsaved line of the old container was in SQL before the thaw");
    observations.replacement = { ready: replacement.ready, lease: replacementLease, settledAt: Date.now() };
    const repliesBefore = repliesBySubject(published(await copyEvidence(old, "before-unpause")));
    if (reclaims) {
      await docker("pause", replacement.id!); replacement.paused = true;
      const holder = String(oldLease.holder).replaceAll("'", "''");
      const replacing = String(replacementLease.holder).replaceAll("'", "''");
      await sql(`update public.omp_session_leases set holder='${holder}', pid=${Number(oldLease.pid)}, acquired_at=${Number(oldLease.acquiredAt)}, heartbeat_at=(extract(epoch from clock_timestamp()) * 1000)::bigint where session_id='${session}' and holder='${replacing}'`);
      assert.equal((await lease()).holder, oldLease.holder);
      save(join(evidence, "negative-control-lease-returned.json"), { at: Date.now(), lease: await lease(), noFixtureReset: true });
    }
    const signal = join(evidence, "open-line"); writeFileSync(signal, "", { mode: 0o600 });
    await docker("cp", signal, `${old.id}:/run/pi/open-line`);
    const beforeUnpause = (await journal()).raw;
    writeFileSync(join(evidence, "before-unpause-journal.jsonl"), beforeUnpause);
    assert(beforeUnpause === settledJournal, "The replacement's conversation changed after it settled");
    await docker("unpause", old.id!); old.paused = false;
    const thawed = await until("the old Oh My Pi to exit, or an unsaved line of it to enter SQL", async () => {
      const dir = await copyEvidence(old, "live");
      const failure = present(join(dir, "failure.json"));
      assert(!failure, `The old stage failed after the thaw: ${failure}`);
      if (present(join(dir, "exit.json"))) return "exited";
      const { entries, first } = gate(dir);
      return first && entered((await journal()).raw, entries).length > 0 ? "entered" : undefined;
    }, 120_000);
    const oldLogs = await copyEvidence(old, "thawed");
    const { rows, entries, first } = gate(oldLogs);
    observations.thawed = thawed;
    observations.saves = rows;
    save(join(evidence, "actual-no-old-save.json"), { thawed, first, saved: rows.filter((row) => row.event === "saved"), held: entries.map((entry) => entry.id) });
    const oldStderr = present(join(oldLogs, "host-stderr.log"));
    assert(!oldStderr.includes("[Unhandled Rejection]"), "An unhandled rejection shut the old Oh My Pi down, so its exit and its answers prove nothing");
    const thawedJournal = await checkOnce("old-thawed", entries, UNSAVED_LINE_ENTERED_SQL);

    assert.deepEqual({ event: first?.event, name: first?.name }, { event: "refused", name: "SessionLeaseLostError" }, "The real session lease did not refuse the save");
    assert(String(first?.message).includes(session) && String(first?.message).includes(beforePause.path), "The refused save names another session or journal");
    assert.deepEqual(rows.filter((row) => row.event === "saved" || row.event === "failed"), [], "The old container's gate saw a save, or failed, after the thaw");
    const exit = JSON.parse(present(join(oldLogs, "exit.json"))) as Json;
    assert.deepEqual({ exited: exit.exited, signal: exit.signal }, { exited: 1, signal: null });
    assert.equal(await bounded("old stage process exit", old.process!.exited, 30_000), 0);
    const stops = oldStderr.split("\n").filter((line) => line.includes(`${session} stops (open-elsewhere): another omp process`));
    assert.equal(stops.length, 1, "The old Oh My Pi did not say once that it stops");
    assert(stops[0]!.includes(`(host ${replacement.name}, pid `), "The old Oh My Pi did not stop for the replacement container");
    save(join(evidence, "journal-unchanged.json"), { unchanged: thawedJournal === beforeUnpause,
      beforeUnpauseBytes: Buffer.byteLength(beforeUnpause), oldExitedBytes: Buffer.byteLength(thawedJournal) });
    assert(thawedJournal === beforeUnpause, "The conversation changed while the old container went on and exited");

    const repliesAfter = repliesBySubject(published(oldLogs));
    save(join(evidence, "old-replies.json"), { before: repliesBefore, after: repliesAfter });
    const confirmed = (replies: typeof repliesAfter): Json[] => replies.filter(({ done }) => done > 0).map(({ subject, done }) => ({ subject, done }));
    assert.deepEqual(confirmed(repliesAfter), confirmed(repliesBefore), "The old container confirmed a message after its replacement took the session");
    await relay.connection.flush();
    const oldCopies: { reply: string; answers: Json[] }[] = [];
    for (const copy of relay.deliveries.slice(0, floor))
      if (copy.session === session && copy.data.includes(words)) oldCopies.push({ reply: copy.reply, answers: relay.answers(copy) });
    save(join(evidence, "held-delivery-answers.json"), oldCopies);
    assert(oldCopies.some(({ reply }) => reply === delivery.reply), "The relay lost the old container's delivery");
    assert(oldCopies.every(({ answers }) => answers.every((answer) => answer.data !== "done")), "The relay got a done from the old container for the message it had not saved");

    const kept = await lease();
    assert.equal(kept.holder, replacementLease.holder);
    assert(kept.ageMs < 30_000, "The replacement let its lease run out");
    const stillRunning = await inspect(replacement, "after-old-exit"); assert.equal(stillRunning.State.Running, true);
    const replacementLogs = await copyEvidence(replacement, "still-running");
    assert.equal(present(join(replacementLogs, "exit.json")), "", "The replacement Oh My Pi ended");
    assert.equal(replacement.process!.child.exitCode, null);
    const replayFloor = relay.deliveries.length;
    await relay.replay(delivery, session); await relay.settled(session, words, replayFloor);
    const replayed = await checkOnce("repeat-after-old-exit", entries, UNSAVED_LINE_ENTERED_SQL);
    assert(replayed.startsWith(beforeUnpause), "The conversation from before the thaw did not stay as it was");
    complete = true;
  } catch (error) { errors.push({ phase: "proof", message: error instanceof Error ? error.message : String(error), error: problem(error) }); }
  finally {
    for (const container of containers) if (container.id) {
      try { await inspect(container, "before-cleanup"); await copyEvidence(container, "final"); }
      catch (error) { errors.push({ phase: `${container.stage}-failure-capture`, error: problem(error) }); }
    }
    if (sqlEnvironment) try { const final = await journal(); writeFileSync(join(evidence, "final-journal.jsonl"), final.raw); }
    catch (error) { errors.push({ phase: "final-journal", error: problem(error) }); }
    save(join(evidence, "main.json"), { verdict: complete && errors.length === 0 ? "pass" : "fail", complete, observations, errors, beforeCleanup: true, at: Date.now() });
    for (const container of containers) if (container.id) {
      try {
        if (container.paused) await docker("unpause", container.id);
        await docker("rm", "-f", "-v", container.id);
        if (container.process) await bounded(`${container.stage} docker exec to close`, container.process.exited, 30_000);
      } catch (error) { errors.push({ phase: `${container.stage}-cleanup`, error: problem(error) }); }
    }
    await relay?.close().catch((error) => errors.push({ phase: "relay-cleanup", error: problem(error) }));
    if (stack) {
      if (stack.child.exitCode === null && stack.child.signalCode === null) stack.child.stdin.end("stop\n");
      try { stackExit = await bounded("fixture cleanup", stack.exited, 180_000, () => stack!.observed()); }
      catch (error) { errors.push({ phase: "stack-cleanup", error: problem(error) }); await stack.kill().catch(() => {}); }
      if (stackExit !== 0) errors.push({ phase: "stack-exit", exit: stackExit });
    }
    try { if (pgAttached) await docker("network", "disconnect", network, pg); if (networkCreated) await docker("network", "rm", network); }
    catch (error) { errors.push({ phase: "network-cleanup", error: problem(error) }); }
    const verdict = complete && errors.length === 0 ? "pass" : "fail";
    save(join(evidence, "main.json"), { verdict, complete, observations, errors, stackExit, beforeCleanup: false, at: Date.now() });
    console.log(JSON.stringify({ verdict, evidence, selector })); process.exitCode = verdict === "pass" ? 0 : 1;
  }
}

await main().catch((error: unknown) => { console.error(problem(error)); process.exitCode = 1; });
