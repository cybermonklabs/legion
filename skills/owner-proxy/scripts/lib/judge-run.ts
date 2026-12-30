import { join } from "node:path";
import { promptFor, verdictFor } from "../kinds/github/judgement.ts";
import { GitHubAuthorityChanged, githubVerdictValidator } from "../kinds/github/register.ts";
import { actForEntry } from "./act.ts";
import { effectiveMode } from "./config.ts";
import { newEntry } from "./entry.ts";
import { stringField } from "./json.ts";
import {
  prepareJudgeInputs,
  readJudgeLog,
  readLoggedJudgeArgument,
  verdictDecisionLimits,
} from "./judge-files.ts";
import { finalJudgeMode } from "./judge-instructions.ts";
import {
  type JudgeModelSession,
  judgeModel,
  readRevisionJudgement,
  verifyRevisionFact,
} from "./judge-model.ts";
import { judgeDirectory, loadActiveJudgeConfig, withJudgeLedger } from "./judge-runtime.ts";
import { judgeInStages, REVISION_PROMPT } from "./judge-stages.ts";
import { readFirstJudgement, savedFirstVerdict } from "./judge-verdict.ts";
import {
  JUDGE_TIMEOUT_MS,
  type JudgeJob,
  judgeDue,
  judgeFields,
  matchesWork,
  stopIsCurrent,
} from "./judge-work.ts";
import { LedgerConflictError, openLedger } from "./ledger.ts";
import { appendVerdict } from "./record.ts";

async function runJudge(job: JudgeJob) {
  const { session, work } = job;
  const readActiveConfig = () => loadActiveJudgeConfig(job);
  const config = readActiveConfig();
  const ledger = openLedger(job.ledger);
  async function readRecords() {
    readActiveConfig();
    return ledger.readDays();
  }
  const directory = judgeDirectory(session);
  const fields = judgeFields(job);
  const logPath = join(directory, "reads.jsonl");
  const logOffset = (await readJudgeLog(logPath)).length;
  const records = await readRecords();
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
    const next = await readRecords();
    if (next.findLast((entry) => matchesWork(entry, work))?.id !== latest.id) {
      throw new LedgerConflictError(`A newer entry replaced judge ${session}`);
    }
    return next;
  }
  const cancel = () => {
    readActiveConfig();
    return ledger.append(
      newEntry({
        ...fields,
        type: "cancelled",
        state: "final",
        finished: finished ?? new Date().toISOString(),
      }),
      { ifLatest: latest.id }
    );
  };
  try {
    if (stopIsCurrent(records)) {
      await cancel();
      return;
    }
    const first = latest.type === "verdict_before" ? latest : undefined;
    if (effectiveMode(config, records, work.kind, work.project) === "off") {
      await cancel();
      return;
    }
    const inputs =
      timeout() > 0 && work.packetDir
        ? await prepareJudgeInputs(directory, job, config, records)
        : undefined;
    const instructionsRevision = inputs?.instructionsRevision;
    const judgedRevision = first
      ? stringField(first, "instructions_revision")
      : instructionsRevision;
    let initialReads = stringField(first, "initial_reads");
    const remaining = timeout();
    const activeModel =
      inputs && remaining > 0
        ? judgeModel({ directory, session, model: config.model, timeoutMs: remaining })
        : undefined;
    model = activeModel;
    let verificationCost = 0;
    const prompt = promptFor(work.kind);
    const github = work.kind === "code_owner_reviews" || work.kind === "deployments";
    const parse =
      github && inputs
        ? (output: unknown) => verdictFor(work.kind, inputs.facts, output, config.always_ask)
        : undefined;
    const fixed = savedFirstVerdict(first);
    const result = await judgeInStages({
      initial: async () => {
        if (!activeModel) throw new Error("Judgement exceeded its 20-minute time limit");
        const { verdict, reads } = await readFirstJudgement(
          logPath,
          () => activeModel.prompt(prompt),
          config.always_ask,
          inputs?.facts.cannotRead,
          parse
        );
        initialReads = reads;
        return verdict;
      },
      initialReads: () => initialReads,
      resume: fixed,
      persistBefore: async (verdict, hash, at) => {
        if (stopIsCurrent(await current()))
          throw new LedgerConflictError("The proxy stopped before the first verdict");
        readActiveConfig();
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
        if (!activeModel || timeout() <= 0) return "";
        return readLoggedJudgeArgument(job, logPath).catch(() => "");
      },
      final: async (argument, before) => {
        if (
          !activeModel ||
          inputs?.facts.cannotRead ||
          before.verdict === "hold" ||
          (judgedRevision && judgedRevision !== instructionsRevision)
        )
          return { verdict: before };
        return readRevisionJudgement(
          () =>
            activeModel.prompt(
              `${fixed ? `${prompt}\nReread the tools before the revised judgement. ` : ""}${REVISION_PROMPT}\n${JSON.stringify({ before, argument, link: work.item })}`
            ),
          before,
          config.always_ask,
          parse
        );
      },
      verifyNewFact: async (proposal) => {
        const verification = await verifyRevisionFact(
          { directory, model: config.model, timeoutMs: timeout() },
          proposal
        );
        verificationCost = verification.cost;
        return verification.result;
      },
    });
    finished = activeModel ? await activeModel.close() : new Date().toISOString();
    model = undefined;
    const latestRecords = await current();
    const mode = stopIsCurrent(latestRecords)
      ? "off"
      : await finalJudgeMode(
          readActiveConfig(),
          work,
          latestRecords,
          inputs?.item.evidence_at,
          judgedRevision,
          instructionsRevision
        );
    if (mode === "off") {
      await cancel();
      return;
    }
    const { verdict, ...prior } = result;
    const sampleDraw = Math.random();
    readActiveConfig();
    latest = await appendVerdict(
      ledger,
      newEntry({
        ...fields,
        ...prior,
        ...verdict,
        ...(await verdictDecisionLimits(logPath, logOffset, initialReads)),
        type: "verdict",
        state: "final",
        mode,
        ...(judgedRevision ? { instructions_revision: judgedRevision } : {}),
        finished,
        due: judgeDue(work),
        sample_draw: sampleDraw,
        sample: sampleDraw < config.sample,
        model: config.model,
        cost: (activeModel?.cost() ?? 0) + verificationCost,
        new_fact_link: result.new_fact ? work.item : undefined,
      }),
      latestRecords,
      githubVerdictValidator({ ...work, mode }, job.configPath)
    );
    if (stopIsCurrent(await readRecords())) {
      await cancel();
      return;
    }
  } catch (error) {
    if (model) finished = await model.close();
    if (error instanceof GitHubAuthorityChanged) {
      await cancel();
      return;
    }
    if (error instanceof LedgerConflictError) return;
    if (stopIsCurrent(await readRecords())) {
      await cancel();
      return;
    }
    const reason = error instanceof Error ? error.message : String(error);
    const attempts =
      1 + records.filter((entry) => entry.type === "retry" && matchesWork(entry, work)).length;
    readActiveConfig();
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
