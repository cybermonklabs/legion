import { appendFile, readFile } from "node:fs/promises";
import { join } from "node:path";
import { effectiveMode, loadConfig } from "./config.ts";
import { newEntry } from "./entry.ts";
import { field, stringField } from "./json.ts";
import { prepareJudgeInputs, readJudgeArgument } from "./judge-files.ts";
import { FIRST_PROMPT, type JudgeModelSession, judgeModel, parseVerdict } from "./judge-model.ts";
import { judgeDirectory, loadJudgeJob } from "./judge-runtime.ts";
import { type JudgeVerdict, judgeInStages } from "./judge-stages.ts";
import {
  JUDGE_TIMEOUT_MS,
  judgeDue,
  judgeFields,
  matchesWork,
  stopIsCurrent,
} from "./judge-work.ts";
import { LedgerConflictError, openLedger } from "./ledger.ts";
import { appendVerdict } from "./record.ts";

async function runJudge(session: string) {
  const job = await loadJudgeJob(session);
  const { work } = job;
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
    const { item, facts } = await prepareJudgeInputs(directory, job, config, records);
    const first = records.find(
      (entry) => entry.type === "verdict_before" && matchesWork(entry, work)
    );
    let initialReads = stringField(first, "initial_reads");
    if (timeout() <= 0) throw new Error("Judgement exceeded its 20-minute time limit");
    model = judgeModel({ directory, session, model: config.model, timeoutMs: timeout() });
    const activeModel = model;
    const fixed = first
      ? {
          verdict: first.verdict_before as JudgeVerdict,
          at: stringField(first, "verdict_before_at"),
          hash: stringField(first, "verdict_before_hash"),
        }
      : undefined;
    const result = await judgeInStages({
      initial: async () => {
        const previous = (await Bun.file(logPath).exists())
          ? (await readFile(logPath, "utf8")).length
          : 0;
        const output = await activeModel.prompt(FIRST_PROMPT);
        initialReads = (await readFile(logPath, "utf8")).slice(previous);
        const reads = initialReads
          .trimEnd()
          .split("\n")
          .map((line) => field(JSON.parse(line), "name"));
        if (
          !["owner_proxy_facts", "dispatch_decision_support", "owner_proxy_instructions"].every(
            (name) => reads.includes(name)
          )
        ) {
          throw new Error("The judge omitted a required first read");
        }
        if (facts.cannotRead)
          return { verdict: "cannot_judge", cannot_judge_reason: facts.cannotRead, evidence: [] };
        return parseVerdict(output, config.always_ask);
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
        const late = await readJudgeArgument(job);
        await appendFile(
          logPath,
          `${JSON.stringify({ name: "owner_proxy_argument", at: new Date().toISOString(), value: late })}\n`,
          { mode: 0o600 }
        );
        return late.argument;
      },
      final: async (argument, before) => {
        if (facts.cannotRead || before.verdict === "hold") return { verdict: before };
        const output = await activeModel.prompt(
          `${fixed ? `${FIRST_PROMPT}\nReread the tools before the revised judgement. ` : ""}The first verdict is fixed. Use the same JSON fields. Change it only if the argument gives a fact absent from your first reads. Quote that fact in new_fact.\n${JSON.stringify({ before, argument, link: item.item })}`
        );
        return {
          verdict: parseVerdict(output, config.always_ask),
          new_fact: stringField(output, "new_fact"),
        };
      },
    });
    finished = await activeModel.close();
    model = undefined;
    const latestRecords = await current();
    const mode = effectiveMode(loadConfig(job.configPath), latestRecords, work.kind, work.project);
    if (stopIsCurrent(latestRecords) || mode === "off") {
      await cancel();
      return;
    }
    const { verdict, ...prior } = result;
    const sampleDraw = Math.random();
    latest = await appendVerdict(
      ledger,
      newEntry({
        ...fields,
        ...prior,
        ...verdict,
        type: "verdict",
        state: "final",
        mode: work.mode === "shadow" ? "shadow" : mode,
        finished,
        due: judgeDue(work),
        sample_draw: sampleDraw,
        sample: sampleDraw < config.sample,
        model: config.model,
        cost: activeModel.cost(),
        new_fact_link: result.new_fact ? item.item : undefined,
      }),
      latestRecords
    );
    if (stopIsCurrent(await ledger.readDays())) await cancel();
  } catch (error) {
    if (model) finished = await model.close();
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
}

if (import.meta.main) {
  try {
    const session = Bun.argv[2];
    if (!session) throw new Error("The judgement process needs its session id");
    await runJudge(session);
  } catch (error) {
    console.error(error instanceof Error ? error.message : String(error));
    process.exitCode = 1;
  }
}
