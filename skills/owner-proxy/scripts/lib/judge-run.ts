import { join } from "node:path";
import { promptFor, verdictFor } from "../kinds/github/judgement.ts";
import { GitHubAuthorityChanged, githubVerdictValidator } from "../kinds/github/register.ts";
import { actForEntry } from "./act.ts";
import { effectiveMode, loadConfig } from "./config.ts";
import { newEntry } from "./entry.ts";
import { stringField } from "./json.ts";
import {
  prepareJudgeInputs,
  readInitialJudgeReads,
  readJudgeLog,
  readLoggedJudgeArgument,
  verdictDecisionLimits,
} from "./judge-files.ts";
import { finalJudgeMode } from "./judge-instructions.ts";
import { type JudgeModelSession, judgeModel } from "./judge-model.ts";
import { judgeDirectory, withJudgeLedger } from "./judge-runtime.ts";
import { type JudgeVerdict, judgeInStages, REVISION_PROMPT } from "./judge-stages.ts";
import {
  JUDGE_TIMEOUT_MS,
  type JudgeJob,
  judgeDue,
  judgeFields,
  matchesWork,
  stopIsCurrent,
} from "./judge-work.ts";
import { LedgerConflictError, openLedger } from "./ledger.ts";
import { appendVerdict, firstVerdict } from "./record.ts";

async function runJudge(job: JudgeJob) {
  const { session, work } = job;
  const ledger = openLedger(job.ledger);
  const directory = judgeDirectory(session);
  const fields = judgeFields(job);
  const logPath = join(directory, "reads.jsonl");
  const records = await ledger.readDays();
  const claim = records.findLast((entry) => matchesWork(entry, work));
  if (
    !claim ||
    claim.judge_session !== session ||
    !["judging", "verdict_before"].includes(claim.type)
  )
    return;
  let latest = claim;
  let model: JudgeModelSession | undefined;
  let finished: string | undefined;
  const timeout = () => Date.parse(job.started) + JUDGE_TIMEOUT_MS - Date.now();
  async function current() {
    const next = await ledger.readDays();
    if (next.findLast((entry) => matchesWork(entry, work))?.id !== latest.id) {
      throw new LedgerConflictError(`A newer entry replaced judge ${session}`);
    }
    return next;
  }
  const cancel = () =>
    ledger.append(
      newEntry({
        ...fields,
        type: "cancelled",
        state: "final",
        finished: finished ?? new Date().toISOString(),
      }),
      { ifLatest: latest.id }
    );
  try {
    if (stopIsCurrent(records)) {
      await cancel();
      return;
    }
    if (timeout() <= 0) throw new Error("Judgement exceeded its 20-minute time limit");
    const config = loadConfig(job.configPath);
    if (effectiveMode(config, records, work.kind, work.project) === "off") {
      await cancel();
      return;
    }
    const { item, facts, instructionsRevision } = await prepareJudgeInputs(
      directory,
      job,
      config,
      records
    );
    const prompt = promptFor(work.kind);
    const first = firstVerdict(
      records.filter((entry) => matchesWork(entry, work)),
      work.project
    );
    const judgedRevision = first
      ? stringField(first, "instructions_revision")
      : instructionsRevision;
    const instructionsChanged = judgedRevision !== instructionsRevision;
    let initialReads = stringField(first, "initial_reads");
    if (timeout() <= 0) throw new Error("Judgement exceeded its 20-minute time limit");
    model = judgeModel({ directory, session, model: config.model, timeoutMs: timeout() });
    const activeModel = model;
    const logStart = (await readJudgeLog(logPath)).length;
    const fixed = first
      ? {
          verdict: first.verdict_before as JudgeVerdict,
          at: stringField(first, "verdict_before_at"),
          hash: stringField(first, "verdict_before_hash"),
        }
      : undefined;
    const result = await judgeInStages({
      initial: async () => {
        const output = await activeModel.prompt(prompt);
        initialReads = await readInitialJudgeReads(logPath, logStart);
        return verdictFor(work.kind, facts, output, config.always_ask);
      },
      initialReads: () => initialReads,
      resume: fixed,
      persistBefore: async (verdict, hash, at) => {
        if (stopIsCurrent(await current()))
          throw new LedgerConflictError("The proxy stopped before the first verdict");
        latest = await ledger.append(
          newEntry({
            ...fields,
            type: "verdict_before",
            state: "judging",
            verdict_before: verdict,
            verdict_before_hash: hash,
            verdict_before_at: at,
            instructions_revision: instructionsRevision,
            evidence: verdict.evidence,
            initial_reads: initialReads,
          }),
          { ifLatest: latest.id, ifRunning: true }
        );
      },
      readArgument: async () => {
        if (stopIsCurrent(await current()))
          throw new LedgerConflictError("The proxy stopped before reading the argument");
        if (timeout() <= 0) throw new Error("Judgement exceeded its 20-minute time limit");
        return readLoggedJudgeArgument(job, logPath);
      },
      final: async (argument, before) => {
        if (
          facts.cannotRead ||
          before.verdict === "hold" ||
          (judgedRevision && instructionsChanged)
        )
          return { verdict: before };
        const output = await activeModel.prompt(
          `${fixed ? `${prompt}\nReread the tools before the revised judgement. ` : ""}${REVISION_PROMPT}\n${JSON.stringify({ before, argument, link: item.item })}`
        );
        return {
          verdict: verdictFor(work.kind, facts, output, config.always_ask),
          new_fact: stringField(output, "new_fact"),
          new_fact_span: stringField(output, "new_fact_span"),
        };
      },
    });
    finished = await activeModel.close();
    model = undefined;
    const latestRecords = await current();
    const mode = stopIsCurrent(latestRecords)
      ? "off"
      : await finalJudgeMode(
          job,
          latestRecords,
          item.evidence_at,
          judgedRevision,
          instructionsRevision
        );
    if (mode === "off") {
      await cancel();
      return;
    }
    const validate = githubVerdictValidator({ ...work, mode }, job.configPath);
    const { verdict, ...prior } = result;
    const sampleDraw = Math.random();
    latest = await appendVerdict(
      ledger,
      newEntry({
        ...fields,
        ...prior,
        ...verdict,
        ...(await verdictDecisionLimits(logPath, logStart, initialReads)),
        type: "verdict",
        state: "final",
        mode,
        ...(judgedRevision ? { instructions_revision: judgedRevision } : {}),
        finished,
        due: judgeDue(work),
        sample_draw: sampleDraw,
        sample: sampleDraw < config.sample,
        model: config.model,
        cost: activeModel.cost(),
        new_fact_link: result.new_fact ? item.item : undefined,
      }),
      latestRecords,
      validate
    );
  } catch (error) {
    if (model) finished = await model.close();
    if (error instanceof GitHubAuthorityChanged) {
      await cancel();
      return;
    }
    if (stopIsCurrent(await ledger.readDays())) {
      await cancel();
      return;
    }
    if (error instanceof LedgerConflictError) return;
    const reason = error instanceof Error ? error.message : String(error);
    const attempts =
      1 + records.filter((entry) => entry.type === "retry" && matchesWork(entry, work)).length;
    await ledger.append(
      newEntry({
        ...fields,
        type: "retry",
        state: "retry",
        reason,
        finished: finished ?? new Date().toISOString(),
        attempts,
        verdict_before: latest.verdict_before,
        verdict_before_at: latest.verdict_before_at,
        verdict_before_hash: latest.verdict_before_hash,
      }),
      { ifLatest: latest.id }
    );
    throw error;
  }
  await actForEntry(latest.id, job.configPath, session);
}

if (import.meta.main) {
  try {
    const session = Bun.argv[2];
    if (!session) throw new Error("The judgement process needs its session id");
    await withJudgeLedger(session, runJudge);
  } catch (error) {
    console.error(error instanceof Error ? error.message : String(error));
    process.exitCode = 1;
  }
}
