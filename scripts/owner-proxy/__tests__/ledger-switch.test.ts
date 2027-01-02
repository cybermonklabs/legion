import { beforeAll, beforeEach, expect, test } from "bun:test";
import { createHash, randomUUID } from "node:crypto";
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";
import { markRow } from "@legion/test-fixtures/deadline";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { groupLeader, killGroupOf, type Owned } from "@legion/test-fixtures/process-end";
import {
  temporaryDirectories,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories";
import { settled } from "@legion/test-fixtures/wait";
import { loadConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import type * as JudgeInstructions from "../../../skills/owner-proxy/scripts/lib/judge-instructions.ts";
import { DISPATCH_QUESTION_SUBJECT } from "../../../skills/owner-proxy/scripts/lib/judge-packet.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import { switchLedgerCommand } from "../../../skills/owner-proxy/scripts/lib/ledger-switch.ts";
import {
  readLedgerLocation,
  withLedgerLocationLock,
  writeLedgerLocation,
} from "../../../skills/owner-proxy/scripts/lib/lifecycle-location.ts";
import { readCauseHistory } from "../../../skills/owner-proxy/scripts/lib/report-cause-history.ts";
import { runWake } from "../../../skills/owner-proxy/scripts/lib/wake-engine.ts";
import { attestDispatchFixture } from "./fixtures/dispatch-attestation.ts";
import { ledgerSwitchSpec } from "./fixtures/ledger-switch-spec.ts";

const sources = fileURLToPath(new URL("../../../skills/owner-proxy/scripts/", import.meta.url));
const session = "00000000-0000-0000-0000-000000000001";
const owner = { email: "owner@example.com", github: "example-owner" };
const reportTo = "dispatch://EXAMPLE-1";
const origin = "http://127.0.0.1:1";
const root = memoryRoot();
const scratch = temporaryDirectories("owner-proxy-ledger-switch", { root });
const programs = temporaryDirectory("owner-proxy-ledger-switch-programs", { root });
const specFixturePath = fileURLToPath(new URL("./fixtures/ledger-switch-spec.ts", import.meta.url));
const specFixtureEnv = "OWNER_PROXY_LEDGER_SWITCH_SPEC";

beforeAll(async () => {
  const built = await Bun.build({
    entrypoints: [
      join(sources, "owner-proxy.ts"),
      join(sources, "lib/judge-instructions.ts"),
      join(sources, "lib/judge-runtime.ts"),
      join(sources, "lib/judge-run.ts"),
    ],
    target: "bun",
    outdir: programs,
    naming: "[name].ts",
    plugins: [
      {
        name: "owner-proxy-relative-paths",
        setup(build) {
          build.onLoad(
            {
              filter:
                /\/lib\/(?:command-process|dispatch-visible-write|judge-instructions|judge-model|judge-process|judge-reader-tools)\.ts$/,
            },
            async ({ path }) => {
              const directory = path.endsWith("/judge-process.ts") ? programs : dirname(path);
              const contents = (await Bun.file(path).text())
                .replaceAll("import.meta.dir", JSON.stringify(directory))
                .replaceAll("import.meta.url", JSON.stringify(pathToFileURL(path).href));
              if (path.endsWith("/command-process.ts")) {
                const declaration = "export async function collectProcess(";
                if (!contents.includes(declaration)) {
                  throw new Error("The ledger switch fixture could not find the command collector");
                }
                return {
                  contents: `
import { readLedgerSwitchSpec } from ${JSON.stringify(specFixturePath)};
${contents.replace(declaration, "async function collectRealProcess(")}
export function collectProcess(cmd: string[], options: ProcessOptions): Promise<CommandResult> {
  const fixture = process.env[${JSON.stringify(specFixtureEnv)}];
  if (fixture !== undefined && cmd[0] === "dispatch") {
    checkWakeDeadline();
    return readLedgerSwitchSpec(fixture, cmd);
  }
  return collectRealProcess(cmd, options);
}
`,
                  loader: "ts",
                };
              }
              return { contents, loader: "ts" };
            }
          );
        },
      },
    ],
  });
  if (!built.success) throw new Error(built.logs.join("\n"));
});

beforeEach(markRow);

async function withEnvironment<T>(changes: NodeJS.ProcessEnv, run: () => Promise<T>): Promise<T> {
  const restore = captureEnvironment(Object.keys(changes));
  try {
    for (const [name, value] of Object.entries(changes)) {
      if (value === undefined) delete process.env[name];
      else process.env[name] = value;
    }
    return await run();
  } finally {
    restore();
  }
}

async function runBun(what: string, args: string[], env: NodeJS.ProcessEnv) {
  const child = Bun.spawn(["setsid", process.execPath, ...args], {
    env: { ...env, BUN_RUNTIME_TRANSPILER_CACHE_PATH: "0" },
    stdout: "pipe",
    stderr: "pipe",
  });
  let leader: Owned | undefined;
  try {
    leader = groupLeader(child.pid);
    return await settled(
      what,
      Promise.all([
        child.exited,
        new Response(child.stdout).text(),
        new Response(child.stderr).text(),
      ])
    );
  } finally {
    if (leader) killGroupOf(leader);
    if (child.exitCode === null) child.kill("SIGKILL");
    await child.exited;
  }
}

interface SwitchAnswer {
  ledger?: string;
  copied?: number;
  cutover?: string;
  error?: string;
}

async function fixture({
  mode = "shadow",
  approvedSpec = false,
  seedHistory = true,
}: {
  mode?: "shadow" | "decide";
  approvedSpec?: boolean;
  seedHistory?: boolean;
} = {}) {
  const dir = scratch();
  const path = join(dir, "owner-proxy.yaml");
  const from = join(dir, "old.md");
  const to = join(dir, "new.md");
  const config = (report = false) =>
    writeFileSync(
      path,
      JSON.stringify({
        owner,
        model: "fixture",
        ledger: to,
        records: "dispatch://GRAPH",
        report_to: report ? reportTo : `file:${join(dir, "reports.jsonl")}`,
        kinds: {
          approvals: "off",
          questions: mode,
          code_owner_reviews: "off",
          deployments: "off",
        },
        credentials: { dispatch: "TEST_READER" },
        ...(approvedSpec && { specs: { EXAMPLE: ["dispatch://EXAMPLE/artifact/spec-md"] } }),
      })
    );
  const source = openLedger(from);
  const target = openLedger(to);
  config();
  writeLedgerLocation(path, from);
  const start = newEntry({ type: "start", kind: "proxy", session, actor: session });
  if (seedHistory) {
    await source.appendBatch([
      start,
      newEntry({ type: "cursor", kind: "proxy", session, actor: session, cursor: 42 }),
      ...(["judging", "intent", "sending", "owner_wait"] as const).map((type) =>
        newEntry({
          type,
          kind: "questions",
          item: `dispatch://EXAMPLE-1/ask/${type}`,
          project: "EXAMPLE",
          revision: 2,
          mode: "shadow",
          session,
          actor: session,
        })
      ),
    ]);
  } else {
    await source.append(start);
  }
  const commandEnv = {
    OMP_SESSION_ID: session,
    DISPATCH_URL: origin,
    OWNER_PROXY_ISOLATED_DISPATCH_ORIGIN: undefined,
    OWNER_PROXY_ISOLATED_DISPATCH_ATTESTATION: undefined,
    [specFixtureEnv]: undefined,
    XDG_STATE_HOME: dir,
  };
  let attestation: string | undefined;
  function envForCommand(attest: boolean) {
    if (attest) {
      attestation ??= attestDispatchFixture(dir, origin).OWNER_PROXY_ISOLATED_DISPATCH_ATTESTATION;
    }
    return {
      ...commandEnv,
      OWNER_PROXY_ISOLATED_DISPATCH_ATTESTATION: attest ? attestation : undefined,
    };
  }
  async function switchLedger(attest = false): Promise<{ code: number; answer: SwitchAnswer }> {
    return withEnvironment(envForCommand(attest), async () => {
      const command = withLedgerLocationLock(path, true, () => switchLedgerCommand([], path)).then(
        (answer) => ({ code: 0, answer }),
        (error: unknown) => ({
          code: 1,
          answer: { error: error instanceof Error ? error.message : String(error) },
        })
      );
      try {
        return await settled("owner-proxy switch-ledger to return", command);
      } finally {
        await command;
      }
    });
  }
  async function invoke(command: string, attest = false) {
    const [code, out, err] = await runBun(
      `owner-proxy ${command} to exit`,
      [join(programs, "owner-proxy.ts"), command, "--config", path],
      {
        ...process.env,
        ...envForCommand(attest),
      }
    );
    if (!out.trim()) throw new Error(`owner-proxy ${command} exited ${code}: ${err.trim()}`);
    return { code, answer: JSON.parse(out), err };
  }
  return { dir, path, from, to, start, source, target, invoke, switchLedger, config };
}

test("moves the complete history before activating the destination and keeps a single cutover receipt", async () => {
  const rig = await fixture();
  const expected = await rig.source.readDays();
  rig.config(true);
  const [start, wake] = await Promise.allSettled([
    rig.invoke("start", true),
    rig.invoke("wake", true),
  ]);
  if (start.status === "rejected") throw start.reason;
  if (wake.status === "rejected") throw wake.reason;
  expect(start.value).toMatchObject({
    code: 1,
    answer: { error: expect.stringContaining("switch-ledger") },
  });
  expect(wake.value).toMatchObject({
    code: 1,
    answer: { error: expect.stringContaining("switch-ledger") },
  });
  await rig.target.append(rig.start);
  expect(await rig.switchLedger(true)).toMatchObject({
    code: 0,
    answer: { ledger: rig.to, copied: 6 },
  });
  expect(readLedgerLocation(rig.path)).toBe(rig.to);
  expect(await rig.source.readDays()).toEqual(expected);
  const after = await rig.target.readDays();
  expect(after.filter(({ type }) => type !== "ledger_switch")).toEqual(expected);
  expect(after.filter(({ type }) => type === "ledger_switch")).toMatchObject([
    {
      from: rig.from,
      to: rig.to,
      start_id: rig.start.id,
      graph_records: "dispatch://GRAPH",
      snapshot: { learning_cursor: null, spec_proposals: [], spec_edits: [], open_causes: [] },
    },
  ]);
  writeLedgerLocation(rig.path, rig.from);
  expect(await rig.invoke("switch-ledger", true)).toMatchObject({
    code: 0,
    answer: { ledger: rig.to },
  });
  expect(await rig.target.readDays()).toEqual(after);
});

test("snapshots the current learning cursor and preserves the Spec proposal and edit rows", async () => {
  const rig = await fixture();
  let sequence = 0;
  const learningEntry = (fields: Record<string, unknown>) =>
    newEntry({
      kind: "proxy",
      session,
      actor: session,
      at: new Date(Date.UTC(2026, 11, 30, 13, 0, ++sequence)).toISOString(),
      ...fields,
    });
  const artifact = "d4176b19-2a0a-46d8-94cc-000000000000";
  const batchKey = `owner-proxy:${"1".repeat(64)}`;
  const plan = {
    type: "learning_day",
    state: "final",
    day: "2026-12-30",
    revision: "2026-12-30",
    learning_owner: owner.email,
    arrived: "2026-12-30T12:00:00.000Z",
    edits: [
      {
        artifact,
        project: "EXAMPLE",
        document: "spec-guidance.md",
        baseVersion: 7,
        block: "d4176b19-2a0a-46d8-94cc-000000000001",
        old: "Approve after a review.",
        text: "Approve after two reviews.",
        source: "dispatch://EXAMPLE-1",
        words: `owner-proxy:${"2".repeat(64)}`,
      },
    ],
  };
  const legacy = learningEntry({
    ...plan,
    day: "2026-12-29",
    revision: "2026-12-29",
    arrived: "2026-12-29T12:00:00.000Z",
    source_cursor: 9999,
  });
  const current = learningEntry({
    ...plan,
    source_cursor: 42,
    source_cursor_at: "2026-12-30T11:50:00.000Z",
  });
  const noEdits = learningEntry({ ...plan, edits: [] });
  const foreign = learningEntry({
    ...plan,
    learning_owner: "another@example.com",
    source_cursor: 123,
    source_cursor_at: "2026-12-30T12:50:00.000Z",
    arrived: "2026-12-30T13:00:00.000Z",
  });
  const proposal = learningEntry({
    type: "learning_proposal",
    state: "sending",
    proposal_key: `owner-proxy:${"3".repeat(64)}`,
  });
  const batch = learningEntry({
    type: "learning_batch",
    state: "answer",
    batch_key: batchKey,
    answer: { selected: ["Require two reviews"], answer_event_id: 45 },
  });
  const edit = learningEntry({
    type: "learning_edit",
    state: "stale",
    batch_key: batchKey,
    edit_key: `owner-proxy:${"4".repeat(64)}`,
  });
  const followup = learningEntry({
    type: "learning_spec_followup",
    state: "sending",
    followup_key: `owner-proxy:${"5".repeat(64)}`,
    message: "Approval requested again.",
    after_seq: 0,
  });
  await rig.source.appendBatch([
    legacy,
    current,
    noEdits,
    foreign,
    proposal,
    batch,
    edit,
    followup,
  ]);
  const original = await rig.source.readDays();

  const result = await rig.switchLedger();
  expect(result).toMatchObject({ code: 0 });
  const target = await rig.target.readDays();
  expect(target.filter(({ type }) => type !== "ledger_switch")).toEqual(original);
  expect(target.find(({ id }) => id === result.answer.cutover)?.snapshot).toEqual({
    learning_cursor: {
      entry_id: current.id,
      source_cursor: 42,
      source_cursor_at: "2026-12-30T11:50:00.000Z",
    },
    spec_proposals: [legacy.id, current.id, foreign.id, proposal.id, batch.id],
    spec_edits: [edit.id, followup.id],
    open_causes: [],
  });
});

function jsonLines(rows: object[]) {
  return rows.map((row) => `${JSON.stringify(row)}\n`).join("");
}

test("switch transfers open R13 causes and exact pending reports across a route change", async () => {
  const rig = await fixture();
  const report = join(rig.dir, "legion", "owner-proxy", "reports.jsonl");
  mkdirSync(join(rig.dir, "legion", "owner-proxy"), { recursive: true, mode: 0o700 });
  const causeJournal = `${report}.failure-causes.jsonl`;
  const unknownJournal = `${report}.unknown-creates.jsonl`;
  const attemptJournal = `${report}.dispatch-creates.jsonl`;
  const scope = (ledger: string, destination = "") =>
    JSON.stringify([owner.email, owner.github, ledger, origin, destination]);
  const first = "2026-12-30T12:00:00.000Z";
  const next = "2026-12-30T12:05:00.000Z";
  const oldCause = '["source_unreadable","original credential error"]';
  const failure = {
    type: "source_unreadable",
    kind: "questions",
    sourceFailure: "dispatch_inbox",
    at: first,
    message: "Cannot read the queue.",
  };
  const open = {
    id: "outage-first",
    cause: oldCause,
    source: "questions",
    notice: "outage-notice-key",
    at: first,
    failure,
  };
  const alreadyClosed = { ...open, id: "outage-closed", cause: "closed-cause" };
  const recovered = {
    ...open,
    id: "recovered-item",
    at: next,
    failure: {
      ...failure,
      type: "missed_event",
      recoveredFrom: "source_unreadable" as const,
      item: "dispatch://EXAMPLE-2/ask/recovered",
      at: next,
    },
  };
  const part = { key: "part-key", name: "part.md", slug: "part-md", content: "Part content.\n" };
  const notice = {
    key: open.notice,
    destination: reportTo,
    body: "Original report.\r\n\r\nFull list: dispatch://EXAMPLE-1/artifact/list-md@v1  ",
    failure,
    fullList: {
      key: "list-key",
      name: "list.md",
      slug: "list-md",
      content: "Full list.\n",
      parts: [part],
    },
  };
  const replaced = { ...notice, key: "replaced-notice-key" };
  const causeRows = [
    {
      scope: scope(rig.from),
      at: first,
      observations: [open, alreadyClosed],
      notices: [notice, replaced],
      cleared: [],
    },
    {
      scope: scope(rig.from),
      at: next,
      observations: [recovered],
      notices: [],
      cleared: [alreadyClosed.cause],
      replaced: [replaced.key],
    },
  ];
  writeFileSync(causeJournal, jsonLines([...causeRows, { ...causeRows[0], scope: scope(rig.to) }]));
  const checkpoint = {
    type: "report",
    owner: owner.github,
    destination: reportTo,
    failure,
    delivery_key: "queued-report-key",
    delivery_body: "Saved queued body.\r\n  ",
    delivery_queued_at: first,
    delivery_scope: scope(rig.from, reportTo),
  };
  const unrelated = {
    ...checkpoint,
    delivery_scope: scope(join(rig.dir, "unrelated.md"), reportTo),
  };
  writeFileSync(report, jsonLines([checkpoint, unrelated]));
  const unknown = {
    type: "unknown_dispatch_create",
    state: "unknown",
    scope: scope(rig.from, reportTo),
    key: `owner-proxy:${createHash("sha256")
      .update(JSON.stringify(["unknown-dispatch-create", reportTo, notice.key]))
      .digest("hex")}`,
    body: "Original uncertainty.\r\n  ",
    original: { key: notice.key, target: reportTo },
  };
  const deferred = {
    scope: unknown.scope,
    key: unknown.key,
    body: unknown.body,
    type: "unknown_create_notice_deferred",
  };
  writeFileSync(unknownJournal, jsonLines([unknown, deferred]));
  const attempts = jsonLines([
    {
      type: "dispatch_create_attempt",
      origin,
      path: "/api/v1/issues/EXAMPLE-1/comments",
      key: notice.key,
      session,
      body: { body: notice.body },
    },
    {
      type: "dispatch_create_started",
      origin,
      path: "/api/v1/issues/EXAMPLE-1/comments",
      key: notice.key,
      at: Date.parse(first),
    },
    {
      type: "dispatch_create_attempt",
      origin,
      path: "/api/v1/issues/EXAMPLE-1/artifacts",
      key: part.key,
      session,
      body: { name: part.name, content: part.content },
    },
    {
      type: "dispatch_create_started",
      origin,
      path: "/api/v1/issues/EXAMPLE-1/artifacts",
      key: part.key,
      at: Date.parse(first),
    },
  ]);
  writeFileSync(attemptJournal, attempts);
  const original = await rig.source.readDays();

  const result = await rig.switchLedger();
  expect(result).toMatchObject({ code: 0 });
  expect(readLedgerLocation(rig.path)).toBe(rig.to);
  const { open: transferred, seen, notices } = await readCauseHistory(causeJournal, scope(rig.to));
  expect([...transferred]).toEqual([[oldCause, recovered]]);
  expect([...seen.keys()]).toEqual([open.id, alreadyClosed.id, recovered.id]);
  expect(notices.get(notice.key)).toMatchObject(notice);
  expect(notices.has(replaced.key)).toBe(false);
  const copied = await rig.target.readDays();
  const receipt = copied.find(({ id }) => id === result.answer.cutover);
  expect(receipt?.report_route).toEqual({
    owner,
    report_to: `file:${join(rig.dir, "reports.jsonl")}`,
  });
  expect(receipt?.snapshot).toEqual({
    learning_cursor: null,
    spec_proposals: [],
    spec_edits: [],
    open_causes: [recovered],
  });
  expect(copied.filter(({ type }) => type !== "ledger_switch")).toEqual(original);
  expect(await rig.source.readDays()).toEqual(original);

  const expectJournals = () => {
    expect(readFileSync(causeJournal, "utf8")).toBe(
      jsonLines([...causeRows, ...causeRows.map((row) => ({ ...row, scope: scope(rig.to) }))])
    );
    expect(readFileSync(report, "utf8")).toBe(
      jsonLines([checkpoint, unrelated, { ...checkpoint, delivery_scope: scope(rig.to, reportTo) }])
    );
    expect(readFileSync(unknownJournal, "utf8")).toBe(
      jsonLines([
        unknown,
        deferred,
        ...[unknown, deferred].map((row) => ({ ...row, scope: scope(rig.to, reportTo) })),
      ])
    );
    expect(readFileSync(attemptJournal, "utf8")).toBe(attempts);
  };
  expectJournals();
  writeLedgerLocation(rig.path, rig.from);
  expect(await rig.switchLedger()).toMatchObject({
    code: 0,
    answer: { cutover: receipt?.id },
  });
  expectJournals();
  expect(await rig.target.readDays()).toEqual(copied);
});

test("refuses a stale staged R13 snapshot and keeps the active ledger", async () => {
  const rig = await fixture();
  expect(await rig.switchLedger()).toMatchObject({ code: 0 });
  const staged = await rig.target.readDays();
  writeLedgerLocation(rig.path, rig.from);
  mkdirSync(join(rig.dir, "legion", "owner-proxy"), { recursive: true, mode: 0o700 });
  const causeJournal = join(rig.dir, "legion", "owner-proxy", "reports.jsonl.failure-causes.jsonl");
  const at = "2026-12-30T12:00:00.000Z";
  const row = {
    scope: JSON.stringify([owner.email, owner.github, rig.from, origin, ""]),
    at,
    observations: [
      {
        id: "new-observation",
        cause: "new-outage",
        source: "questions",
        notice: "new-notice",
        at,
        failure: { type: "source_unreadable", message: "The queue failed.", at },
      },
    ],
    notices: [],
    cleared: [],
  };
  writeFileSync(causeJournal, jsonLines([row]));
  expect(await rig.switchLedger()).toMatchObject({
    code: 1,
    answer: { error: expect.stringContaining("different record") },
  });
  expect(readLedgerLocation(rig.path)).toBe(rig.from);
  expect(await rig.target.readDays()).toEqual(staged);
  expect(readFileSync(causeJournal, "utf8")).toBe(jsonLines([row]));
});

test("resumes an interrupted cutover whose saved route includes the retired project field", async () => {
  const rig = await fixture();
  rig.config(true);
  const staged = newEntry({
    type: "ledger_switch",
    kind: "proxy",
    session,
    actor: session,
    from: rig.from,
    to: rig.to,
    start_id: rig.start.id,
    graph_records: "dispatch://GRAPH",
    report_route: { owner, report_to: reportTo, report_project: "EXAMPLE" },
  });
  await rig.target.appendBatch([...(await rig.source.readDays()), staged]);
  const before = await rig.target.readDays();
  expect(await rig.switchLedger(true)).toMatchObject({
    code: 0,
    answer: { ledger: rig.to, cutover: staged.id },
  });
  expect(readLedgerLocation(rig.path)).toBe(rig.to);
  expect(await rig.target.readDays()).toEqual(before);
});

test("refuses cutover while a writer holds the selection lock and keeps the active location", async () => {
  const rig = await fixture();
  const held = Bun.spawn(
    [
      "flock",
      "--shared",
      "--no-fork",
      `${rig.path}.ledger-location.lock`,
      "sh",
      "-c",
      "printf 'locked\\n' && read -r line",
    ],
    {
      stdin: "pipe",
      stdout: "pipe",
      stderr: "pipe",
    }
  );
  const reader = held.stdout.getReader();
  try {
    const marker = await settled("the writer to acquire the ledger selection lock", reader.read());
    expect(new TextDecoder().decode(marker.value)).toBe("locked\n");
    expect(await rig.invoke("switch-ledger")).toMatchObject({
      code: 1,
      answer: { error: expect.stringContaining("writer") },
    });
    expect(readLedgerLocation(rig.path)).toBe(rig.from);
    expect(await rig.target.readDays()).toEqual([]);
  } finally {
    if (held.exitCode === null) held.kill("SIGKILL");
    reader.releaseLock();
    await held.exited;
  }
});

test("refuses an unchecked report destination and preserves a conflicting target", async () => {
  const rig = await fixture();
  rig.config(true);
  expect(await rig.switchLedger()).toMatchObject({
    code: 1,
    answer: { error: expect.stringContaining(reportTo) },
  });
  rig.config();
  const unrelated = await rig.target.append(
    newEntry({ type: "cursor", kind: "proxy", session, actor: session, cursor: 95 })
  );
  expect(await rig.switchLedger()).toMatchObject({
    code: 1,
    answer: { error: expect.stringContaining(unrelated.id) },
  });
  expect(readLedgerLocation(rig.path)).toBe(rig.from);
  expect(await rig.target.readDays()).toEqual([unrelated]);
});

test.each(["current", "newly approved", "changed fallback"] as const)(
  "a saved judge resumes after cutover (%s)",
  async (principles) => {
    const rig = await fixture({
      mode: "decide",
      approvedSpec: principles !== "changed fallback",
      seedHistory: false,
    });
    const judge = randomUUID();
    const directory = join(rig.dir, "legion", "owner-proxy", "judges", judge);
    const packetDir = join(directory, "packet");
    mkdirSync(packetDir, { recursive: true });
    const at = new Date().toISOString();
    const beforeRequestMs = principles === "changed fallback" ? 60_000 : 1;
    const cutoff = new Date(Date.parse(at) - beforeRequestMs).toISOString();
    const work = {
      kind: "questions",
      item: "dispatch://EXAMPLE-1/ask/a7d0960f-f18b-4124-b16d-be7b886dd402",
      project: "EXAMPLE",
      revision: 9,
      mode: "decide",
      arrived: new Date(Date.parse(cutoff) + 1).toISOString(),
      free_at: null,
      entry_id: null,
    };
    const facts = {
      subject: DISPATCH_QUESTION_SUBJECT,
      evidence: [
        { link: work.item, text: "The restore is scoped to the test queue." },
        { link: "dispatch://EXAMPLE-1", text: '{"resolved_repo":null}' },
      ],
    };
    const first = {
      verdict: "act",
      action: "answer",
      act_text: "The restore is scoped to the test queue.",
      evidence: [{ link: work.item, quote: "The restore is scoped to the test queue." }],
    };
    const hash = createHash("sha256").update(JSON.stringify(first)).digest("hex");
    const fallback = join(rig.dir, "principles.md");
    if (principles === "changed fallback") {
      const config = JSON.parse(readFileSync(rig.path, "utf8"));
      writeFileSync(fallback, "Check the restore checksum.");
      writeFileSync(rig.path, JSON.stringify({ ...config, principles: { path: fallback } }));
    }
    const spec =
      principles === "changed fallback"
        ? undefined
        : ledgerSwitchSpec(rig.dir, work.project, owner.email, at);
    // The bundle is built into a temporary directory by beforeAll.
    const { readJudgeInstructions }: typeof JudgeInstructions = await import(
      join(programs, "judge-instructions.ts")
    );
    const specEnv = { [specFixtureEnv]: spec?.path ?? "" };
    const { revision: instructionsRevision } = await withEnvironment(specEnv, async () =>
      readJudgeInstructions(loadConfig(rig.path), work.project, await rig.source.readDays())
    );
    const claim = await rig.source.append(
      newEntry({
        ...work,
        type: "verdict_before",
        state: "judging",
        session: judge,
        actor: judge,
        judge_session: judge,
        at,
        started: at,
        verdict_before: first,
        verdict_before_at: at,
        verdict_before_hash: hash,
        instructions_revision: instructionsRevision,
        initial_reads: JSON.stringify({
          name: "owner_proxy_facts",
          value: { ...facts, as_of: cutoff, withheld: [] },
        }),
      })
    );
    writeFileSync(
      join(directory, "job.json"),
      JSON.stringify({
        work: { ...work, packetDir },
        session: judge,
        configPath: rig.path,
        ledger: rig.from,
        started: at,
        checkout: process.cwd(),
        standalone: false,
      })
    );
    writeFileSync(
      join(packetDir, "facts.json"),
      JSON.stringify({
        item: { ...work, issue: "EXAMPLE-1", evidence_at: cutoff },
        facts,
        withheld: [],
      })
    );
    const argument = "The restore also touches the production queue.";
    writeFileSync(
      join(packetDir, "argument.json"),
      JSON.stringify({
        binding: {
          kind: work.kind,
          item: work.item,
          project: work.project,
          revision: work.revision,
          arrived: work.arrived,
        },
        argument,
        entries: [],
      })
    );
    const model = join(rig.dir, "model");
    const revised = {
      verdict: "act",
      action: "answer",
      act_text: "Include the production queue in the restore.",
      evidence: [{ link: work.item, quote: argument }],
      new_fact: argument,
      new_fact_span: argument,
    };
    writeFileSync(
      model,
      `#!${process.execPath}
import { appendFileSync } from "node:fs";
import { createInterface } from "node:readline";
for await (const line of createInterface({ input: process.stdin })) {
  const { id } = JSON.parse(line);
  const verifying = process.argv.includes("--no-tools");
  if (!verifying) {
    const { as_of } = await Bun.file("decision-request.json").json();
    appendFileSync("reads.jsonl", JSON.stringify({
      name: "dispatch_decision_support",
      value: { records: [], as_of, session: crypto.randomUUID() }
    }) + "\\n");
  }
  const text = verifying
    ? ${JSON.stringify(JSON.stringify({ span: argument, supported: true, novel: true, explains_revision: true }))}
    : ${JSON.stringify(JSON.stringify(revised))};
  console.log(JSON.stringify({ type: "message_end", message: { role: "assistant", content: [{ type: "text", text }] } }));
  console.log(JSON.stringify({ type: "prompt_result", id, status: "completed" }));
}`,
      { mode: 0o700 }
    );
    expect(await rig.switchLedger()).toMatchObject({ code: 0 });
    if (principles === "newly approved") spec?.activate(2);
    if (principles === "changed fallback")
      writeFileSync(fallback, "Check the checksum and isolate the restore.");
    const { changed_at } = loadConfig(rig.path);
    const configuredAt = Date.parse(changed_at);
    const historical = newEntry({
      type: "round",
      kind: "questions",
      measurement: "historical",
      session,
      actor: session,
      state: "met",
      at: new Date(configuredAt - 3000).toISOString(),
    });
    const round = newEntry({
      type: "round",
      kind: "questions",
      measurement: "shadow",
      report: "dispatch://EXAMPLE-1/artifact/question-measurement",
      session,
      actor: session,
      state: "met",
      owner_answers: 20,
      at: new Date(configuredAt - 2000).toISOString(),
    });
    const answeredAt = new Date(configuredAt - 1000).toISOString();
    await rig.target.appendBatch([
      historical,
      round,
      newEntry({
        type: "shadow_report",
        kind: "questions",
        session,
        actor: session,
        round_id: round.id,
        report: "dispatch://EXAMPLE-1/artifact/question-measurement",
        answered_at: answeredAt,
        at: answeredAt,
      }),
      newEntry({
        type: "grant_status",
        kind: "proxy",
        session,
        actor: session,
        start_id: rig.start.id,
        config_at: changed_at,
        write_holds: {},
        write_grants: { TEST_READER: "fixture-writer" },
        write_grant_expiries: { TEST_READER: null },
      }),
    ]);
    const [exit, , stderr] = await runBun(
      "the saved judge to finish",
      [
        "-e",
        `import { resumeJudge } from ${JSON.stringify(join(programs, "judge-runtime.ts"))};
       const result = await (await resumeJudge(${JSON.stringify(judge)})).completion;
       process.exitCode = result.exitCode;`,
      ],
      { ...process.env, ...specEnv, XDG_STATE_HOME: rig.dir, OWNER_PROXY_OMP: model }
    );
    expect(exit, stderr).toBe(0);
    if (principles === "newly approved" && spec) {
      const paths = await Bun.file(spec.reads).text();
      expect(paths).toContain(`/artifacts/${spec.artifact}/versions/1?`);
      expect(paths).toContain(`/artifacts/${spec.artifact}/versions/2?`);
    }
    expect(
      (await rig.source.readDays()).filter(({ judge_session }) => judge_session === judge)
    ).toEqual([claim]);
    const records = await rig.target.readDays();
    const saved = records.filter(({ judge_session }) => judge_session === judge);
    if (principles === "current") {
      expect(saved).toMatchObject([
        { id: claim.id, type: "verdict_before" },
        {
          type: "verdict",
          ...revised,
          act_text: `${revised.act_text}\n\nWritten by the owner's proxy, an agent that acts for the owner.`,
          new_fact_link: work.item,
          mode: "decide",
          verdict_before: first,
          verdict_before_hash: hash,
          instructions_revision: instructionsRevision,
        },
      ]);
    } else {
      expect(saved).toMatchObject([
        { id: claim.id, type: "verdict_before" },
        {
          type: "retry",
          state: "retry",
          reason: "The instructions changed after the first judgement",
          verdict_before: first,
          verdict_before_hash: hash,
        },
      ]);

      const noWaitingItems = async () => ({
        ok: true as const,
        count: 0,
        items: [],
        emptyConfirmed: true as const,
      });
      const next = await runWake({
        now: new Date(),
        records,
        alwaysAsk: [],
        sources: [
          {
            kind: "questions",
            mode: () => "decide",
            waiting: noWaitingItems,
            full: noWaitingItems,
          },
        ],
        append: (fields) => rig.target.append(newEntry({ ...fields, session, actor: session })),
        report: async () => ({ ownerDelivered: false, pending: [], errors: [] }),
      });
      expect(next.work).toMatchObject([
        { item: work.item, entry_id: saved[1]?.id, revision: work.revision, reason: "resume" },
      ]);
      expect(next.reports).toEqual([]);
    }
    expect(await Bun.file(join(directory, "omp.jsonl")).exists()).toBe(principles === "current");
    expect(await Bun.file(join(directory, "fact-verification", "omp.jsonl")).exists()).toBe(
      principles === "current"
    );
  }
);
