import { expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { mkdir, mkdtemp, readdir, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { writeDispatchPackets } from "../../../skills/owner-proxy/scripts/lib/dispatch-packets.ts";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { DISPATCH_QUESTION_SUBJECT } from "../../../skills/owner-proxy/scripts/lib/judge-packet.ts";
import { type JudgeJob, judgeFields } from "../../../skills/owner-proxy/scripts/lib/judge-work.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import {
  privateJudgeEnvironment,
  runInPrivateJudgeWorker,
} from "./fixtures/private-judge-environment.ts";

const lib = join(import.meta.dir, "../../../skills/owner-proxy/scripts/lib");

test("the judge tracks terminal and retryable reads from its qualification provider", async () => {
  const root = await mkdtemp(join(tmpdir(), "owner-proxy-qualifier-"));
  try {
    const state = join(root, "state");
    const env = privateJudgeEnvironment(root, { XDG_STATE_HOME: state });
    const arrived = "2026-02-01T12:00:00.000000Z";
    const configPath = join(root, "config.json");
    const ledger = join(root, "ledger.md");
    await Bun.write(
      configPath,
      JSON.stringify({
        owner: { email: "owner@example.test", github: "fixture" },
        model: "fixture/model",
        ledger,
        report_to: `file:${join(root, "report.jsonl")}`,
        kinds: {
          questions: "shadow",
          approvals: "off",
          code_owner_reviews: "off",
          deployments: "off",
        },
      })
    );
    const jobs: JudgeJob[] = [];
    for (const id of [randomUUID(), randomUUID()]) {
      const item = {
        id,
        kind: "questions" as const,
        item: `dispatch://FIXTURE-1/ask/${id}`,
        issue: "FIXTURE-1",
        project: "FIXTURE",
        revision: null,
        arrived,
        evidence_at: "2026-02-01T11:59:59.999999Z",
        documents: [],
      };
      const packetDir = await writeDispatchPackets(
        root,
        item,
        { subject: DISPATCH_QUESTION_SUBJECT, evidence: [] },
        {},
        []
      );
      const job: JudgeJob = {
        work: { ...item, entry_id: "fixture", free_at: null, mode: "shadow", packetDir },
        session: randomUUID(),
        configPath,
        ledger,
        checkout: root,
        started: new Date().toISOString(),
        standalone: false,
      };
      jobs.push(job);
      await mkdir(join(state, "legion", "owner-proxy", "judges", job.session), {
        recursive: true,
        mode: 0o700,
      });
      await openLedger(ledger).append(
        newEntry({
          ...judgeFields(job),
          type: "judging",
          state: "judging",
          at: job.started,
        })
      );
    }
    const path = "/fixture/decision-qualification";
    const outcomes = await runInPrivateJudgeWorker<unknown>(
      `
      import { readdir } from "node:fs/promises";
      import { join } from "node:path";
      import { loadConfig } from ${JSON.stringify(join(lib, "config.ts"))};
      import { prepareJudgeInputs } from ${JSON.stringify(join(lib, "judge-files.ts"))};
      import { judgeDirectory } from ${JSON.stringify(join(lib, "judge-process.ts"))};
      import { requireDispatchReadAnswer } from ${JSON.stringify(join(lib, "judge-read-failures.ts"))};
      import * as judge from ${JSON.stringify(join(lib, "judge-run.ts"))};
      const { jobs, path } = workerData;
      const first = jobs[0];
      const boundary = await prepareJudgeInputs(
        judgeDirectory(first.session), first, loadConfig(first.configPath), [],
        async () => requireDispatchReadAnswer(path, { status: 410, body: null })
      ).then(({ facts }) => ({ cannotRead: facts.cannotRead }), (error) => ({ thrown: error.message }));
      await prepareJudgeInputs(
        judgeDirectory(first.session), first, loadConfig(first.configPath), [],
        async () => requireDispatchReadAnswer(path, { status: 503, body: null })
      ).catch(error => {
        if (!error.message.includes("Dispatch answered 503")) throw error;
      });
      const historyPath = join(process.env.XDG_STATE_HOME, "legion", "owner-proxy", "judge-reads");
      const historyFiles = await readdir(historyPath).catch(error => {
        if (error.code !== "ENOENT") throw error;
        return [];
      });
      const tracked = historyFiles.some(file => file.endsWith(".json"));
      if (!boundary.cannotRead || !tracked) {
        parentPort.postMessage({ boundary, tracked });
      } else {
        const calls = [];
        const errors = [];
        for (const [i, job] of jobs.entries()) {
          await judge.runJudge(job, async (config, records, work) => {
            calls.push({ config: config.path, claim: records.find(row => row.item === work.item)?.judge_session, item: work.item });
            return requireDispatchReadAnswer(path, { status: [404, 503][i], body: null });
          }).catch(error => errors.push(error.message));
        }
        parentPort.postMessage({ boundary, tracked, calls, errors });
      }
    `,
      env,
      { jobs, path }
    );
    expect(outcomes).toEqual({
      boundary: { cannotRead: `Dispatch answered 410 for ${path}` },
      tracked: true,
      calls: jobs.map(({ session, work }) => ({
        config: configPath,
        claim: session,
        item: work.item,
      })),
      errors: [`Dispatch answered 503 for ${path}`],
    });
    const records = await openLedger(ledger).readDays();
    const [terminal, retryable] = jobs;
    expect(records.filter(({ item }) => item === terminal.work.item).at(-1)).toMatchObject({
      type: "verdict",
      verdict: "cannot_judge",
      cannot_judge_reason: `Dispatch answered 404 for ${path}`,
    });
    expect(
      records.filter(({ item }) => item === retryable.work.item).map(({ type }) => type)
    ).toEqual(["judging", "retry"]);
    const history = join(state, "legion", "owner-proxy", "judge-reads");
    const histories = (await readdir(history)).filter((file) => file.endsWith(".json"));
    expect(histories).toHaveLength(1);
    const saved = await Bun.file(join(history, histories[0])).json();
    expect(saved.read).toBe("qualification");
    expect(typeof saved.first_failure_at).toBe("string");
    expect(saved.last_failure_at).toBe(saved.first_failure_at);
  } finally {
    await rm(root, { recursive: true, force: true });
  }
});
