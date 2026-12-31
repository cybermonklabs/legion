import { expect, test } from "bun:test";
import { createHash, randomUUID } from "node:crypto";
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { loadConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { readJudgeInstructions } from "../../../skills/owner-proxy/scripts/lib/judge-instructions.ts";
import { DISPATCH_QUESTION_SUBJECT } from "../../../skills/owner-proxy/scripts/lib/judge-packet.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import {
  readLedgerLocation,
  writeLedgerLocation,
} from "../../../skills/owner-proxy/scripts/lib/lifecycle-location.ts";
import { readCauseHistory } from "../../../skills/owner-proxy/scripts/lib/report-cause-history.ts";
import { approvedSpecFixture } from "./fixtures/approved-spec.ts";
import { attestDispatchFixture } from "./fixtures/dispatch-attestation.ts";

const cli = new URL("../../../skills/owner-proxy/scripts/owner-proxy.ts", import.meta.url).pathname;
const session = "00000000-0000-0000-0000-000000000001";
const owner = { email: "owner@example.com", github: "example-owner" };
const reportTo = "dispatch://EXAMPLE-1";
const origin = "http://127.0.0.1:1";

async function fixture(mode: "shadow" | "decide" = "shadow", approvedSpec = false) {
  const dir = mkdtempSync(join(tmpdir(), "owner-proxy-ledger-switch-"));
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
  try {
    config();
    writeLedgerLocation(path, from);
    const start = await source.append(
      newEntry({ type: "start", kind: "proxy", session, actor: session })
    );
    await source.append(
      newEntry({ type: "cursor", kind: "proxy", session, actor: session, cursor: 42 })
    );
    for (const type of ["judging", "intent", "sending", "owner_wait"] as const) {
      const item = `dispatch://EXAMPLE-1/ask/${type}`;
      await source.append(
        newEntry({
          type,
          kind: "questions",
          item,
          project: "EXAMPLE",
          revision: 2,
          mode: "shadow",
          session,
          actor: session,
        })
      );
    }
    async function invoke(command: string, attest = false) {
      const child = Bun.spawn([process.execPath, cli, command, "--config", path], {
        env: {
          ...process.env,
          OMP_SESSION_ID: session,
          DISPATCH_URL: origin,
          OWNER_PROXY_ISOLATED_DISPATCH_ORIGIN: undefined,
          ...(attest && attestDispatchFixture(dir, origin)),
          XDG_STATE_HOME: dir,
        },
        stdout: "pipe",
        stderr: "pipe",
      });
      const [code, out, err] = await Promise.all([
        child.exited,
        new Response(child.stdout).text(),
        new Response(child.stderr).text(),
      ]);
      return { code, answer: JSON.parse(out), err };
    }
    return { dir, path, from, to, start, source, target, invoke, config };
  } catch (error) {
    rmSync(dir, { recursive: true, force: true });
    throw error;
  }
}

test("moves the complete history before activating the destination and keeps a single cutover receipt", async () => {
  const rig = await fixture();
  try {
    const expected = await rig.source.readDays();
    rig.config(true);
    expect(await rig.invoke("start", true)).toMatchObject({
      code: 1,
      answer: { error: expect.stringContaining("switch-ledger") },
    });
    expect(await rig.invoke("wake", true)).toMatchObject({
      code: 1,
      answer: { error: expect.stringContaining("switch-ledger") },
    });
    await rig.target.append(rig.start);
    expect(await rig.invoke("switch-ledger", true)).toMatchObject({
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
  } finally {
    rmSync(rig.dir, { recursive: true, force: true });
  }
}, 30_000);

test("snapshots the current learning cursor and preserves the Spec proposal and edit rows", async () => {
  const rig = await fixture();
  try {
    let sequence = 0;
    const append = (fields: Record<string, unknown>) =>
      rig.source.append(
        newEntry({
          kind: "proxy",
          session,
          actor: session,
          at: new Date(Date.UTC(2026, 11, 30, 13, 0, ++sequence)).toISOString(),
          ...fields,
        })
      );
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
    const legacy = await append({
      ...plan,
      day: "2026-12-29",
      revision: "2026-12-29",
      arrived: "2026-12-29T12:00:00.000Z",
      source_cursor: 9999,
    });
    const current = await append({
      ...plan,
      source_cursor: 42,
      source_cursor_at: "2026-12-30T11:50:00.000Z",
    });
    await append({ ...plan, edits: [] });
    const foreign = await append({
      ...plan,
      learning_owner: "another@example.com",
      source_cursor: 123,
      source_cursor_at: "2026-12-30T12:50:00.000Z",
      arrived: "2026-12-30T13:00:00.000Z",
    });
    const proposal = await append({
      type: "learning_proposal",
      state: "sending",
      proposal_key: `owner-proxy:${"3".repeat(64)}`,
    });
    const batch = await append({
      type: "learning_batch",
      state: "answer",
      batch_key: batchKey,
      answer: { selected: ["Require two reviews"], answer_event_id: 45 },
    });
    const edit = await append({
      type: "learning_edit",
      state: "stale",
      batch_key: batchKey,
      edit_key: `owner-proxy:${"4".repeat(64)}`,
    });
    const followup = await append({
      type: "learning_spec_followup",
      state: "sending",
      followup_key: `owner-proxy:${"5".repeat(64)}`,
      message: "Approval requested again.",
      after_seq: 0,
    });
    const original = await rig.source.readDays();

    const result = await rig.invoke("switch-ledger");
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
  } finally {
    rmSync(rig.dir, { recursive: true, force: true });
  }
}, 30_000);

function jsonLines(rows: object[]) {
  return rows.map((row) => `${JSON.stringify(row)}\n`).join("");
}

test("switch transfers open R13 causes and exact pending reports across a route change", async () => {
  const rig = await fixture();
  try {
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
    writeFileSync(
      causeJournal,
      jsonLines([...causeRows, { ...causeRows[0], scope: scope(rig.to) }])
    );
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

    const result = await rig.invoke("switch-ledger");
    expect(result).toMatchObject({ code: 0 });
    expect(readLedgerLocation(rig.path)).toBe(rig.to);
    const {
      open: transferred,
      seen,
      notices,
    } = await readCauseHistory(causeJournal, scope(rig.to));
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
        jsonLines([
          checkpoint,
          unrelated,
          { ...checkpoint, delivery_scope: scope(rig.to, reportTo) },
        ])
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
    expect(await rig.invoke("switch-ledger")).toMatchObject({
      code: 0,
      answer: { cutover: receipt?.id },
    });
    expectJournals();
    expect(await rig.target.readDays()).toEqual(copied);
  } finally {
    rmSync(rig.dir, { recursive: true, force: true });
  }
}, 30_000);

test("refuses a stale staged R13 snapshot and keeps the active ledger", async () => {
  const rig = await fixture();
  try {
    expect(await rig.invoke("switch-ledger")).toMatchObject({ code: 0 });
    const staged = await rig.target.readDays();
    writeLedgerLocation(rig.path, rig.from);
    mkdirSync(join(rig.dir, "legion", "owner-proxy"), { recursive: true, mode: 0o700 });
    const causeJournal = join(
      rig.dir,
      "legion",
      "owner-proxy",
      "reports.jsonl.failure-causes.jsonl"
    );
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
    expect(await rig.invoke("switch-ledger")).toMatchObject({
      code: 1,
      answer: { error: expect.stringContaining("different record") },
    });
    expect(readLedgerLocation(rig.path)).toBe(rig.from);
    expect(await rig.target.readDays()).toEqual(staged);
    expect(readFileSync(causeJournal, "utf8")).toBe(jsonLines([row]));
  } finally {
    rmSync(rig.dir, { recursive: true, force: true });
  }
}, 30_000);

test("resumes an interrupted cutover whose saved route includes the retired project field", async () => {
  const rig = await fixture();
  try {
    rig.config(true);
    for (const row of await rig.source.readDays()) await rig.target.append(row);
    const staged = await rig.target.append(
      newEntry({
        type: "ledger_switch",
        kind: "proxy",
        session,
        actor: session,
        from: rig.from,
        to: rig.to,
        start_id: rig.start.id,
        graph_records: "dispatch://GRAPH",
        report_route: { owner, report_to: reportTo, report_project: "EXAMPLE" },
      })
    );
    const before = await rig.target.readDays();
    expect(await rig.invoke("switch-ledger", true)).toMatchObject({
      code: 0,
      answer: { ledger: rig.to, cutover: staged.id },
    });
    expect(readLedgerLocation(rig.path)).toBe(rig.to);
    expect(await rig.target.readDays()).toEqual(before);
  } finally {
    rmSync(rig.dir, { recursive: true, force: true });
  }
}, 30_000);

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
      "printf 'locked\\n' && exec cat",
    ],
    {
      stdin: "pipe",
      stdout: "pipe",
      stderr: "pipe",
    }
  );
  const reader = held.stdout.getReader();
  try {
    expect(new TextDecoder().decode((await reader.read()).value)).toBe("locked\n");
    expect(await rig.invoke("switch-ledger")).toMatchObject({
      code: 1,
      answer: { error: expect.stringContaining("writer") },
    });
    expect(readLedgerLocation(rig.path)).toBe(rig.from);
    expect(await rig.target.readDays()).toEqual([]);
  } finally {
    held.stdin.end();
    reader.releaseLock();
    await held.exited;
    rmSync(rig.dir, { recursive: true, force: true });
  }
}, 30_000);

test("refuses an unchecked report destination and preserves a conflicting target", async () => {
  const rig = await fixture();
  try {
    rig.config(true);
    expect(await rig.invoke("switch-ledger")).toMatchObject({
      code: 1,
      answer: { error: expect.stringContaining(reportTo) },
    });
    rig.config();
    const unrelated = await rig.target.append(
      newEntry({ type: "cursor", kind: "proxy", session, actor: session, cursor: 95 })
    );
    expect(await rig.invoke("switch-ledger")).toMatchObject({
      code: 1,
      answer: { error: expect.stringContaining(unrelated.id) },
    });
    expect(readLedgerLocation(rig.path)).toBe(rig.from);
    expect(await rig.target.readDays()).toEqual([unrelated]);
  } finally {
    rmSync(rig.dir, { recursive: true, force: true });
  }
}, 30_000);

test.each(["current", "newly approved", "changed fallback"] as const)(
  "a saved judge resumes after cutover (%s)",
  async (principles) => {
    const rig = await fixture("decide", principles !== "changed fallback");
    try {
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
          : approvedSpecFixture(rig.dir, work.project, owner.email, at);
      const fixtureEnv = {
        ...process.env,
        PATH: `${rig.dir}:${process.env.PATH}`,
        XDG_STATE_HOME: rig.dir,
      };
      let instructionsRevision: string;
      if (spec) {
        const lib = new URL("../../../skills/owner-proxy/scripts/lib/", import.meta.url).href;
        const primer = Bun.spawn(
          [
            process.execPath,
            "-e",
            `
            import { loadConfig } from ${JSON.stringify(`${lib}config.ts`)};
            import { readJudgeInstructions } from ${JSON.stringify(`${lib}judge-instructions.ts`)};
            const { revision } = await readJudgeInstructions(loadConfig(${JSON.stringify(rig.path)}), "${work.project}", []);
            console.log(revision);
          `,
          ],
          { env: fixtureEnv, stdout: "pipe", stderr: "pipe" }
        );
        const [exit, revision, stderr] = await Promise.all([
          primer.exited,
          new Response(primer.stdout).text(),
          new Response(primer.stderr).text(),
        ]);
        expect(exit, stderr).toBe(0);
        instructionsRevision = revision.trim();
      } else {
        instructionsRevision = (
          await readJudgeInstructions(
            loadConfig(rig.path),
            work.project,
            await rig.source.readDays()
          )
        ).revision;
      }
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
      expect(await rig.invoke("switch-ledger")).toMatchObject({ code: 0 });
      if (principles === "newly approved") spec?.activate(2);
      if (principles === "changed fallback")
        writeFileSync(fallback, "Check the checksum and isolate the restore.");
      const { changed_at } = loadConfig(rig.path);
      const configuredAt = Date.parse(changed_at);
      await rig.target.append(
        newEntry({
          type: "round",
          kind: "questions",
          measurement: "historical",
          session,
          actor: session,
          state: "met",
          at: new Date(configuredAt - 3000).toISOString(),
        })
      );
      const round = await rig.target.append(
        newEntry({
          type: "round",
          kind: "questions",
          measurement: "shadow",
          report: "dispatch://EXAMPLE-1/artifact/question-measurement",
          session,
          actor: session,
          state: "met",
          owner_answers: 20,
          at: new Date(configuredAt - 2000).toISOString(),
        })
      );
      const answeredAt = new Date(configuredAt - 1000).toISOString();
      await rig.target.append(
        newEntry({
          type: "shadow_report",
          kind: "questions",
          session,
          actor: session,
          round_id: round.id,
          report: "dispatch://EXAMPLE-1/artifact/question-measurement",
          answered_at: answeredAt,
          at: answeredAt,
        })
      );
      await rig.target.append(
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
        })
      );
      const module = new URL(
        "../../../skills/owner-proxy/scripts/lib/judge-runtime.ts",
        import.meta.url
      );
      const child = Bun.spawn(
        [
          process.execPath,
          "-e",
          `import { resumeJudge } from ${JSON.stringify(module.href)};
       const result = await (await resumeJudge(${JSON.stringify(judge)})).completion;
       process.exitCode = result.exitCode;`,
        ],
        {
          env: { ...fixtureEnv, OWNER_PROXY_OMP: model },
          stderr: "pipe",
          stdout: "ignore",
        }
      );
      const [exit, stderr] = await Promise.all([child.exited, new Response(child.stderr).text()]);
      expect(exit, stderr).toBe(0);
      if (principles === "newly approved" && spec) {
        const paths = await Bun.file(spec.reads).text();
        expect(paths).toContain(`/artifacts/${spec.artifact}/versions/1?`);
        expect(paths).toContain(`/artifacts/${spec.artifact}/versions/2?`);
      }
      expect(
        (await rig.source.readDays()).filter(({ judge_session }) => judge_session === judge)
      ).toEqual([claim]);
      expect(
        (await rig.target.readDays()).filter(({ judge_session }) => judge_session === judge)
      ).toMatchObject([
        { id: claim.id, type: "verdict_before" },
        {
          type: "verdict",
          ...(principles === "current"
            ? {
                ...revised,
                act_text: `${revised.act_text}\n\nWritten by the owner's proxy, an agent that acts for the owner.`,
                new_fact_link: work.item,
              }
            : {
                verdict: "cannot_judge",
                cannot_judge_reason: "The instructions changed after the first judgement",
                evidence: [],
              }),
          mode: principles === "current" ? "decide" : "shadow",
          verdict_before: first,
          verdict_before_hash: hash,
          instructions_revision: instructionsRevision,
        },
      ]);
      expect(await Bun.file(join(directory, "omp.jsonl")).exists()).toBe(principles === "current");
      expect(await Bun.file(join(directory, "fact-verification", "omp.jsonl")).exists()).toBe(
        principles === "current"
      );
    } finally {
      rmSync(rig.dir, { recursive: true, force: true });
    }
  },
  90_000
);
