import { appendFile, rm } from "node:fs/promises";
import { join } from "node:path";
import { effectiveMode } from "./config.ts";
import { newEntry } from "./entry.ts";
import { field, isStrings, stringField } from "./json.ts";
import { DECISION_READ_FAILURE_FILE } from "./judge-context.ts";
import {
  prepareJudgeInputs,
  readJudgeArgument,
  readJudgeFacts,
  requireSavedQuestionFacts,
} from "./judge-files.ts";
import {
  FIRST_PROMPT,
  type JudgeModelSession,
  judgeModel,
  readRevisionJudgement,
  verifyRevisionFact,
} from "./judge-model.ts";
import { judgeDirectory, loadActiveJudgeConfig, loadJudgeJob } from "./judge-runtime.ts";
import {
  type JudgeVerdict,
  judgeInStages,
  LateStageUnavailable,
  REVISION_PROMPT,
} from "./judge-stages.ts";
import { readFirstJudgement, withAttribution } from "./judge-verdict.ts";
import {
  JUDGE_TIMEOUT_MS,
  judgeDue,
  judgeFields,
  matchesWork,
  stopIsCurrent,
} from "./judge-work.ts";
import { LedgerConflictError, openLedger } from "./ledger.ts";
import { appendJudgeRetry, appendVerdict } from "./record.ts";

async function runJudge(session: string) {
  const job = await loadJudgeJob(session);
  const { work } = job;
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
  const requireTime = () => {
    const remaining = timeout();
    if (!(remaining > 0)) throw new Error("Judgement exceeded its 20-minute time limit");
    return remaining;
  };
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
    requireTime();
    let initialReads = stringField(first, "initial_reads");
    if (
      first &&
      work.kind === "questions" &&
      stringField(first.verdict_before, "verdict") !== "cannot_judge"
    ) {
      requireSavedQuestionFacts(initialReads, work.revision_arrived ?? work.arrived);
    }
    const mayPrompt = !first || stringField(first.verdict_before, "verdict") === "act";
    const inputs = work.packetDir
      ? await (mayPrompt
          ? prepareJudgeInputs(directory, job, config, records)
          : readJudgeFacts(job))
      : undefined;
    const savedMissing = first?.missing_approved_specs;
    const savedArchitecture = first?.missing_architecture;
    const guidanceReceipt = (inputs && "guidanceReceipt" in inputs ? inputs.guidanceReceipt : undefined) ?? {
      ...(isStrings(savedMissing) ? { missing_approved_specs: savedMissing } : {}),
      ...(typeof savedArchitecture === "string" ? { missing_architecture: savedArchitecture } : {}),
    };
    const useModel = mayPrompt && inputs && !inputs.facts.cannotRead;
    const decisionFailurePath = join(directory, DECISION_READ_FAILURE_FILE);
    if (useModel) await rm(decisionFailurePath, { force: true });
    const remaining = requireTime();
    const activeModel = useModel
      ? judgeModel({ directory, session, model: config.model, timeoutMs: remaining })
      : undefined;
    model = activeModel;
    const checkDecisionRead = async () => {
      if (!activeModel) return;
      const file = Bun.file(decisionFailurePath);
      if (!(await file.exists())) return;
      const failure: unknown = await file.json();
      const reason = stringField(failure, "reason") || "The required decision-support read failed";
      if (field(failure, "unreadable") === true) throw new LateStageUnavailable(reason);
      throw new Error(reason);
    };
    let optionLabels: readonly string[] | undefined;
    let multiple = false;
    let verificationCost = 0;
    const fixed = first
      ? {
          verdict: first.verdict_before as JudgeVerdict,
          at: stringField(first, "verdict_before_at"),
          hash: stringField(first, "verdict_before_hash"),
        }
      : undefined;
    const result = await judgeInStages({
      initial: async () => {
        const prompt = () => {
          if (!activeModel) throw new Error("The judgement has no readable facts packet");
          return activeModel.prompt(FIRST_PROMPT);
        };
        const read = (unreadableFact?: string) =>
          readFirstJudgement(logPath, prompt, config.always_ask, {
            kind: work.kind,
            unreadableFact,
          });
        const { verdict, reads } = await read(inputs?.facts.cannotRead)
          .finally(checkDecisionRead)
          .catch((error: unknown) => {
            if (!(error instanceof LateStageUnavailable)) throw error;
            return read(error.message);
          });
        initialReads = reads;
        return verdict;
      },
      initialReads: () => initialReads,
      resume: fixed,
      unreadableFact: inputs?.facts.cannotRead,
      persistBefore: async (verdict, hash, at) => {
        if (stopIsCurrent(await current()))
          throw new LedgerConflictError("The proxy stopped before the first verdict");
        readActiveConfig();
        latest = await ledger.append(
          newEntry({
            ...fields,
            ...guidanceReceipt,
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
        requireTime();
        const late = await readJudgeArgument(job).catch(() => {
          throw new LateStageUnavailable("The late argument packet could not be read");
        });
        optionLabels = late.option_labels;
        multiple = late.multiple === true;
        await appendFile(
          logPath,
          `${JSON.stringify({ name: "owner_proxy_argument", at: new Date().toISOString(), value: late })}\n`,
          { mode: 0o600 }
        );
        return late.argument;
      },
      final: async (argument, before) => {
        requireTime();
        if (!activeModel) throw new Error("The late judgement response did not complete");
        return readRevisionJudgement(
          () =>
            activeModel.prompt(
              `${fixed ? `${FIRST_PROMPT}\nReread the tools before the revised judgement. ` : ""}${REVISION_PROMPT}\n${JSON.stringify({ before, argument, link: work.item })}`
            ),
          config.always_ask,
          { argument, item: work.item, kind: work.kind, option_labels: optionLabels, multiple }
        ).finally(checkDecisionRead);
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
    const mode = effectiveMode(readActiveConfig(), latestRecords, work.kind, work.project);
    if (stopIsCurrent(latestRecords) || mode === "off") {
      await cancel();
      return;
    }
    const { verdict, ...prior } = result;
    const finalVerdict =
      verdict.verdict === "act"
        ? { ...verdict, act_text: withAttribution(verdict.act_text) }
        : verdict;
    const sampleDraw = Math.random();
    requireTime();
    latest = await appendVerdict(
      ledger,
      newEntry({
        ...fields,
        ...prior,
        ...guidanceReceipt,
        ...finalVerdict,
        type: "verdict",
        state: "final",
        mode: work.mode === "shadow" ? "shadow" : mode,
        finished,
        due: judgeDue(work),
        sample_draw: sampleDraw,
        sample: sampleDraw < config.sample,
        model: config.model,
        cost: (activeModel?.cost() ?? 0) + verificationCost,
        reason:
          verdict.verdict === "hold" &&
          result.verdict_before.verdict !== "hold" &&
          verdict.evidence.length === 0
            ? "No hold quotation could be confirmed in the late argument"
            : undefined,
        new_fact_link: result.new_fact ? work.item : undefined,
      }),
      latestRecords
    );
    if (stopIsCurrent(await readRecords())) await cancel();
  } catch (error) {
    if (model) finished = await model.close();
    if (error instanceof LedgerConflictError) return;
    if (stopIsCurrent(await readRecords())) {
      await cancel();
      return;
    }
    readActiveConfig();
    await appendJudgeRetry(ledger, job, latest, records, error, finished);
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
