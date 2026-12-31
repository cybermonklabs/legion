import { expect, test } from "bun:test";
import { mkdir, mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { newEntry, renderEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";

const skill = new URL("../../../skills/owner-proxy/scripts/", import.meta.url);
const session = "22b9f10c-ec88-4aa1-b4e7-d0311fbfb477";
const at = "2026-03-02T22:00:00.000Z";
const item = "dispatch://EXAMPLE-42/ask/f84dafab-9bbf-4085-92ee-dd7ad2897e49";
const id = "01ARZ3NDEKTSV4RRFFQ69G5FAV";

async function withLedger(run: (directory: string, ledger: string) => Promise<void>) {
  const directory = await mkdtemp(join(tmpdir(), "follow-direct-ledger-"));
  try {
    const ledger = join(directory, "ledger.md");
    const entry = renderEntry({
      type: "decision_observed",
      kind: "questions",
      id,
      at,
      session,
      actor: `agent:${session}`,
      item,
      project: "EXAMPLE",
      revision: null,
      mode: "shadow",
      decision: {
        kind: "questions",
        item,
        project: "EXAMPLE",
        revision: null,
        at,
        outcome: "answered",
        receipt: "/api/v2/events/42",
      },
    });
    const pending = renderEntry({
      type: "deployment_pending",
      kind: "deployments",
      id: "01ARZ3NDEKTSV4RRFFQ69G5FAW",
      at,
      session,
      actor: `agent:${session}`,
      mode: "shadow",
      project: "EXAMPLE",
      item: "https://github.com/example/service/actions/runs/23#environment-8",
      revision: { run_id: 23, run_attempt: 2, environment_id: 8 },
      pending: { at, receipt: "/runs/23/pending_deployments", reviews: [] },
    });
    await writeFile(
      ledger,
      `# ${at.slice(0, 10)}\n\n## questions\n${entry}\n\n## deployments\n${pending}\n`
    );
    await run(directory, ledger);
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
}

async function invoke(args: string[], directory: string, env: NodeJS.ProcessEnv = {}) {
  const child = Bun.spawn([process.execPath, ...args], {
    env: { ...process.env, XDG_STATE_HOME: directory, XDG_CONFIG_HOME: directory, ...env },
    stdout: "pipe",
    stderr: "pipe",
  });
  const [stdout, stderr, code] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  return { code, stdout, stderr };
}

test("a standalone ledger reader recognizes an observed decision without the proxy command table", async () => {
  await withLedger(async (directory, ledger) => {
    const source = new URL("lib/ledger.ts", skill).pathname;
    const result = await invoke(
      [
        "-e",
        `import { openLedger } from ${JSON.stringify(source)};
      console.log(JSON.stringify(await openLedger(${JSON.stringify(ledger)}).readDays()));`,
      ],
      directory
    );
    expect(result.code, result.stderr).toBe(0);
    expect(JSON.parse(result.stdout)).toMatchObject([
      { id, decision: { receipt: "/api/v2/events/42" } },
      { type: "deployment_pending", pending: { receipt: "/runs/23/pending_deployments" } },
    ]);
  });
});

test("a resumed judge reads a ledger with a follow-through decision before testing its own claim", async () => {
  await withLedger(async (directory, ledger) => {
    const job = join(directory, "legion", "owner-proxy", "judges", session);
    await mkdir(job, { recursive: true });
    const configPath = join(directory, "owner-proxy.yaml");
    await writeFile(
      configPath,
      JSON.stringify({
        owner: { email: "owner@example.org", github: "example-owner" },
        model: "fixture/model",
        ledger,
        kinds: {
          approvals: "off",
          questions: "shadow",
          code_owner_reviews: "off",
          deployments: "off",
        },
      })
    );
    await writeFile(
      join(job, "job.json"),
      JSON.stringify({
        session,
        configPath,
        ledger,
        started: at,
        work: {
          kind: "questions",
          item: item.replace("EXAMPLE-42", "EXAMPLE-43"),
          revision: null,
          project: "EXAMPLE",
          mode: "shadow",
          reason: "resume",
          entry_id: null,
          arrived: at,
          free_at: null,
        },
      })
    );
    const result = await invoke(
      [new URL("lib/judge-run.ts", skill).pathname, session, "resume"],
      directory
    );
    expect(result.code, result.stderr).toBe(0);
  });
});

test("follow records a thrown Dispatch source read using its file ledger and reports", async () => {
  await withLedger(async (directory, location) => {
    const ledger = openLedger(location);
    const first = (await ledger.readDays()).find((entry) => entry.id === id);
    if (!first) throw new Error("Missing fixture decision");
    const { item, project, revision, decision } = first;
    await ledger.append(newEntry({ type: "start", kind: "proxy", session, actor: session, at }));
    const due = newEntry({
      type: "next_due",
      kind: "questions",
      session,
      actor: session,
      at,
      item,
      project,
      revision,
      mode: "shadow",
      due: at,
      follow: { decision, step: "asker_action", since: at, due: at, stalls: 0 },
    });
    await ledger.append(due);
    const configPath = join(directory, "proxy.yaml");
    await writeFile(
      configPath,
      JSON.stringify({
        owner: { email: "owner@example.org", github: "example-owner" },
        model: "fixture/model",
        ledger: location,
        credentials: { dispatch: { read: "FIXTURE_DISPATCH" } },
        kinds: {
          approvals: "off",
          questions: "shadow",
          code_owner_reviews: "off",
          deployments: "off",
        },
      })
    );
    const trace = join(directory, "source-attempts");
    for (const executable of ["agent-secrets", "dispatch"]) {
      await writeFile(
        join(directory, executable),
        `#!/bin/sh\nprintf '%s\\n' '${executable}' >> "$TRACE"\nprintf 'Dispatch fixture is unreachable\\n' >&2\nexit 1\n`,
        { mode: 0o700 }
      );
    }
    const result = await invoke(
      [
        new URL("owner-proxy.ts", skill).pathname,
        "follow",
        "--entry",
        due.id,
        "--config",
        configPath,
      ],
      directory,
      {
        OMP_SESSION_ID: session,
        DISPATCH_URL: "http://127.0.0.1:1",
        PATH: `${directory}:${process.env.PATH}`,
        TRACE: trace,
      }
    );
    expect(await readFile(trace, "utf8")).toBe("agent-secrets\nagent-secrets\n");
    expect(result.code, result.stdout).toBe(0);
    expect(JSON.parse(result.stdout)).toMatchObject({ state: "stalled" });
    const records = await ledger.readDays();
    expect(records.filter(({ type }) => type === "report")).toMatchObject([
      { failure_type: "source_unreadable", failure_item: item, delivery_route: "local" },
    ]);
    expect(records).toContainEqual(expect.objectContaining({ type: "followed", state: "stalled" }));
  });
});

test.each(["terminal row", "ledger report", "private journal", "deferred owner notice"])(
  "a restarted wake repairs a committed follow report after the %s",
  async (cut) => {
    await withLedger(async (directory, location) => {
      const args = [
        "-e",
        `import { registerFollowCommand } from ${JSON.stringify(new URL("kinds/follow/command.ts", skill).pathname)};
         import { newEntry } from ${JSON.stringify(new URL("lib/entry.ts", skill).pathname)};
         import { openLedger } from ${JSON.stringify(new URL("lib/ledger.ts", skill).pathname)};
         import { appendActRunReport, runReportPath } from ${JSON.stringify(new URL("lib/run-report-file.ts", skill).pathname)};
         import { registeredOverdueWork } from ${JSON.stringify(new URL("lib/wake-hooks.ts", skill).pathname)};
         import { retryWakeReports } from ${JSON.stringify(new URL("lib/wake-reports.ts", skill).pathname)};
         import { WakeState } from ${JSON.stringify(new URL("lib/wake-state.ts", skill).pathname)};
         const session = ${JSON.stringify(session)};
         process.env.OMP_SESSION_ID = session;
         const ledger = openLedger(${JSON.stringify(location)});
         const config = {
           ledger: ${JSON.stringify(location)}, path: ${JSON.stringify(join(directory, "proxy.yaml"))},
           due: { answer: 3600000 },
         };
         const observation = (await ledger.readDays()).find((row) => row.type === "decision_observed");
         const decision = observation.decision;
         const actionKey = "owner-proxy:" + "a".repeat(64);
         const failureKey = "follow-through:" + actionKey;
         const report = {
           type: "report", kind: "proxy", state: "committed_unattributed",
           failure_type: "dispatch_committed_unattributed", failure_key: failureKey,
           failure_item: decision.item, write_operation: "follow_comment", session, actor: session,
         };
         await ledger.append(newEntry({
           kind: decision.kind, item: decision.item, project: decision.project, revision: null,
           type: "followed", state: "committed_unattributed", session, actor: session, mode: "shadow",
           follow: { decision, step: "asker_action", since: decision.at, due: decision.at, stalls: 0 },
           action_key: actionKey, action_item: decision.item, action_operation: "follow_comment",
         }));
         if (${cut !== "terminal row"}) {
           const saved = await ledger.append(newEntry(report));
           if (${cut === "private journal"}) {
             await appendActRunReport(failureKey, { ...saved, type: report.failure_type });
           }
         }
         const before = (await ledger.readDays()).find((row) => row.type === "report");
         const notices = [];
         registerFollowCommand();
         for (let pass = 0; pass < 3; pass++) {
           const state = new WakeState({
             now: new Date(decision.at), records: await ledger.readDays(), sources: [],
             alwaysAsk: [],
             append: (fields, ifLatest) => ledger.append(newEntry({ ...fields, session, actor: session }), { ifLatest }),
             report: async (failure, previous) => {
               if (${cut === "deferred owner notice"} && !previous) {
                 return { ownerDelivered: false, pending: ["owner"], errors: [] };
               }
               notices.push(failure);
               return { ownerDelivered: true, pending: [], errors: [] };
             },
           });
           await retryWakeReports(state);
           await registeredOverdueWork(config)(state);
         }
         const reports = (await ledger.readDays()).filter((row) => row.type === "report");
         const journal = (await Bun.file(runReportPath()).text()).trim().split("\\n").map(JSON.parse);
         console.log(JSON.stringify({ reports, journal, before, notices }));`,
      ];
      const result = await invoke(args, directory);
      expect(result.code, result.stderr).toBe(0);
      const { reports, journal, before, notices } = JSON.parse(result.stdout);
      expect(notices).toEqual([
        expect.objectContaining({
          type: "unknown_write",
          item,
          key: `unknown_write:follow-through:owner-proxy:${"a".repeat(64)}`,
        }),
      ]);
      expect(reports).toHaveLength(cut === "deferred owner notice" ? 3 : 2);
      expect(
        reports.findLast((row: { failure_type: string }) => row.failure_type === "unknown_write")
      ).toMatchObject({ owner_delivered: true, delivery_pending: [] });
      expect(journal).toHaveLength(1);
      const report = reports.find(
        (row: { failure_type: string }) => row.failure_type === "dispatch_committed_unattributed"
      );
      expect(report).toMatchObject({
        type: "report",
        kind: "proxy",
        state: "committed_unattributed",
        failure_type: "dispatch_committed_unattributed",
        failure_item: item,
        write_operation: "follow_comment",
      });
      expect(report).not.toHaveProperty("delivery_pending");
      expect(report).not.toHaveProperty("item");
      expect(report).not.toHaveProperty("action_receipt");
      expect(journal[0]).toEqual({
        ...report,
        type: "dispatch_committed_unattributed",
        key: report.failure_key,
      });
      if (cut !== "terminal row") expect(report.at).toBe(before.at);
    });
  }
);

test("journal repair keeps a second record type with the same key", async () => {
  await withLedger(async (directory) => {
    const source = new URL("lib/run-report-file.ts", skill).pathname;
    const result = await invoke(
      [
        "-e",
        `import { appendActRunReport, runReportPath } from ${JSON.stringify(source)};
         await appendActRunReport("same", { type: "first" });
         await appendActRunReport("same", { type: "second" });
         await appendActRunReport("same", { type: "second" });
         console.log(JSON.stringify((await Bun.file(runReportPath()).text()).trim().split("\\n").map(JSON.parse)));`,
      ],
      directory
    );
    expect(result.code, result.stderr).toBe(0);
    expect(JSON.parse(result.stdout)).toEqual([
      { key: "same", type: "first" },
      { key: "same", type: "second" },
    ]);
  });
});

test("a damaged committed-write journal does not stop the follow wake", async () => {
  await withLedger(async (directory, location) => {
    const result = await invoke(
      [
        "-e",
        `import { mkdir } from "node:fs/promises";
         import { dirname } from "node:path";
         import { registerFollowCommand } from ${JSON.stringify(new URL("kinds/follow/command.ts", skill).pathname)};
         import { openLedger } from ${JSON.stringify(new URL("lib/ledger.ts", skill).pathname)};
         import { runReportPath } from ${JSON.stringify(new URL("lib/run-report-file.ts", skill).pathname)};
         import { registeredOverdueWork } from ${JSON.stringify(new URL("lib/wake-hooks.ts", skill).pathname)};
         import { WakeState } from ${JSON.stringify(new URL("lib/wake-state.ts", skill).pathname)};
         process.env.OMP_SESSION_ID = ${JSON.stringify(session)};
         const ledger = openLedger(${JSON.stringify(location)});
         const records = await ledger.readDays();
         const { decision } = records.find((row) => row.type === "decision_observed");
         const other = { ...decision, receipt: "/api/v2/events/43", item: decision.item.replace("EXAMPLE-42", "EXAMPLE-43") };
         records.push(
           { ...decision, id: "committed", type: "followed", state: "committed_unattributed",
             follow: { decision, step: "asker_action", since: decision.at, due: decision.at, stalls: 0 },
             action_key: "owner-proxy:" + "a".repeat(64), action_item: decision.item, action_operation: "follow_comment" },
           { ...other, id: "unrelated", type: "decision_observed", decision: other }
         );
         await mkdir(dirname(runReportPath()), { recursive: true });
         await Bun.write(runReportPath(), "malformed committed report journal\\n");
         let id = 0;
         const config = { ledger: ${JSON.stringify(location)}, path: ${JSON.stringify(join(directory, "proxy.yaml"))}, due: { answer: 3600000 } };
         const state = new WakeState({
           now: new Date(decision.at), records,
           sources: [{ kind: "questions", mode: () => "shadow" }],
           append: async (fields) => ({ ...fields, id: "next-" + ++id, at: decision.at }),
           report: async () => ({ ownerDelivered: false, locallyRecorded: true, pending: [], errors: [] }),
           alwaysAsk: [],
         });
         registerFollowCommand();
         await registeredOverdueWork(config)(state);
         console.log(JSON.stringify({ reports: state.reports, due: state.records.filter((row) => row.type === "next_due") }));`,
      ],
      directory
    );
    expect(result.code, result.stderr).toBe(0);
    const { reports, due } = JSON.parse(result.stdout);
    expect(reports).toMatchObject([
      { type: "follow_report_recovery_failed" },
      { type: "unknown_write", item },
    ]);
    expect(due).toHaveLength(1);
    expect(due[0]).toMatchObject({ item: item.replace("EXAMPLE-42", "EXAMPLE-43") });
  });
});
