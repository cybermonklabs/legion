import { expect, test } from "bun:test";
import { createHash, randomUUID } from "node:crypto";
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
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
import { attestDispatchFixture } from "./fixtures/dispatch-attestation.ts";

const cli = new URL("../../../skills/owner-proxy/scripts/owner-proxy.ts", import.meta.url).pathname;
const session = "00000000-0000-0000-0000-000000000001";
const owner = { email: "owner@example.com", github: "example-owner" };
const reportTo = "dispatch://EXAMPLE-1";

async function fixture(mode: "shadow" | "decide" = "shadow") {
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
          DISPATCH_URL: "http://127.0.0.1:1",
          OWNER_PROXY_ISOLATED_DISPATCH_ORIGIN: undefined,
          ...(attest && attestDispatchFixture(dir, "http://127.0.0.1:1")),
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
      { from: rig.from, to: rig.to, start_id: rig.start.id, graph_records: "dispatch://GRAPH" },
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

test.each(["current", "retired", "historical"] as const)(
  "a saved judge resumes after cutover (%s)",
  async (principles) => {
    const rig = await fixture("decide");
    try {
      const judge = randomUUID();
      const directory = join(rig.dir, "legion", "owner-proxy", "judges", judge);
      const packetDir = join(directory, "packet");
      mkdirSync(packetDir, { recursive: true });
      const at = new Date().toISOString();
      const beforeRequestMs = principles === "historical" ? 60_000 : 1;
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
      const line = await rig.source.append(
        newEntry({
          type: "principle_line",
          kind: "proxy",
          at,
          project: work.project,
          session,
          actor: session,
          line: "Check the restore checksum.",
        })
      );
      const instructionsRevision = (
        await readJudgeInstructions(loadConfig(rig.path), work.project, await rig.source.readDays())
      ).revision;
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
      writeFileSync(join(packetDir, "argument.json"), JSON.stringify({ argument, entries: [] }));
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
import { createInterface } from "node:readline";
for await (const line of createInterface({ input: process.stdin })) {
  const { id } = JSON.parse(line);
  const text = process.argv.includes("--no-tools")
    ? ${JSON.stringify(JSON.stringify({ span: argument, supported: true, novel: true, explains_revision: true }))}
    : ${JSON.stringify(JSON.stringify(revised))};
  console.log(JSON.stringify({ type: "message_end", message: { role: "assistant", content: [{ type: "text", text }] } }));
  console.log(JSON.stringify({ type: "prompt_result", id, status: "completed" }));
}`,
        { mode: 0o700 }
      );
      expect(await rig.invoke("switch-ledger")).toMatchObject({ code: 0 });
      if (principles !== "current")
        await rig.target.append(
          newEntry({
            type: "principle_retired",
            kind: "proxy",
            project: work.project,
            session,
            actor: session,
            principle_id: line.id,
            reason: "owner_rejected",
          })
        );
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
          env: { ...process.env, XDG_STATE_HOME: rig.dir, OWNER_PROXY_OMP: model },
          stderr: "pipe",
          stdout: "ignore",
        }
      );
      const [exit, stderr] = await Promise.all([child.exited, new Response(child.stderr).text()]);
      expect(exit, stderr).toBe(0);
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
                act_text: `${revised.act_text}\n\nThe owner's proxy wrote this.`,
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
