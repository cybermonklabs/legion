import { join } from "node:path";
import { effectiveMode } from "./config.ts";
import { stringField } from "./json.ts";
import {
  readLoggedJudgeArgument,
  requireSavedQuestionFacts,
  savedDispatchRequestMatches,
} from "./judge-files.ts";
import { cancelledJudgeEntry, finalJudgeEntry, firstJudgeEntry, recordJudgeRetry } from "./judge-records.ts";
import { prepareJudgeInputs } from "./judge-inputs.ts";
import { finalJudgeMode } from "./judge-instructions.ts";
import {
  FIRST_PROMPT,
  type JudgeModelSession,
  judgeModel,
  readRevisionJudgement,
  verifyRevisionFact,
} from "./judge-model.ts";
import { judgeDirectory, loadActiveJudgeConfig, withJudgeLedger } from "./judge-runtime.ts";
import { judgeInStages, LateStageUnavailable, REVISION_PROMPT } from "./judge-stages.ts";
import { readFirstJudgement, savedFirstVerdict } from "./judge-verdict.ts";
import {
  JUDGE_TIMEOUT_MS,
  type JudgeJob,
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
  async function current() {
    const next = await readRecords();
    if (next.findLast((entry) => matchesWork(entry, work))?.id !== latest.id) {
      throw new LedgerConflictError(`A newer entry replaced judge ${session}`);
    }
    return next;
  }
  const cancel = () => {
    readActiveConfig();
    return ledger.append(cancelledJudgeEntry(job, finished), { ifLatest: latest.id });
  };
  try {
    if (stopIsCurrent(records)) {
      await cancel();
      return;
    }
    if (effectiveMode(config, records, work.kind, work.project) === "off") {
      await cancel();
      return;
    }
    const inputs =
      timeout() > 0 && work.packetDir
        ? await prepareJudgeInputs(directory, job, config, records)
        : undefined;
    const dispatch = inputs?.item.kind === "questions" || inputs?.item.kind === "approvals"
      ? inputs.item
      : undefined;
    const first =
      latest.type === "verdict_before" && (!dispatch || savedDispatchRequestMatches(latest, dispatch))
        ? latest
        : undefined;
    if (dispatch) {
      work.revision_arrived = dispatch.arrived;
      work.request_seq = dispatch.request_seq;
    }
    let initialReads = stringField(first, "initial_reads");
    if (first && work.kind === "questions") {
      const arrival = dispatch?.arrived ?? work.revision_arrived;
      requireSavedQuestionFacts(initialReads, work, arrival);
    }
    const instructionsRevision = inputs?.instructionsRevision;
    const judgedRevision = first
      ? stringField(first, "instructions_revision")
      : instructionsRevision;
    const remaining = timeout();
    const activeModel =
      inputs && !inputs.facts.cannotRead && remaining > 0
        ? judgeModel({ directory, session, model: config.model, timeoutMs: remaining })
        : undefined;
    model = activeModel;
    let verificationCost = 0;
    const fixed = savedFirstVerdict(first);
    const result = await judgeInStages({
      initial: async () => {
        if (inputs?.facts.cannotRead) {
          initialReads = JSON.stringify({
            name: "owner_proxy_facts",
            value: {
              ...inputs.facts,
              as_of: inputs.item.evidence_at,
              revision_arrived: inputs.item.arrived,
              request_seq: work.request_seq,
            },
          });
          return {
            verdict: "cannot_judge",
            cannot_judge_reason: inputs.facts.cannotRead,
            evidence: [],
          };
        }
        if (!activeModel) throw new Error("Judgement exceeded its 20-minute time limit");
        const { verdict, reads } = await readFirstJudgement(
          logPath,
          () => activeModel.prompt(FIRST_PROMPT),
          config.always_ask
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
          firstJudgeEntry(job, { verdict, hash, at }, instructionsRevision, initialReads),
          { ifLatest: latest.id, ifRunning: true }
        );
      },
      readArgument: async () => {
        if (stopIsCurrent(await current()))
          throw new LedgerConflictError("The proxy stopped before reading the argument");
        if (timeout() <= 0)
          throw new LateStageUnavailable(
            "The late argument packet could not be read before the judgement deadline"
          );
        return readLoggedJudgeArgument(job, logPath).catch(() => {
          throw new LateStageUnavailable("The late argument packet could not be read");
        });
      },
      final: async (argument, before) => {
        if (inputs?.facts.cannotRead) throw new LateStageUnavailable(inputs.facts.cannotRead);
        if (!activeModel || timeout() <= 0)
          throw new LateStageUnavailable("The late judgement response did not complete");
        if (judgedRevision && judgedRevision !== instructionsRevision)
          throw new LateStageUnavailable("The instructions changed after the first judgement");
        return readRevisionJudgement(
          () =>
            activeModel.prompt(
              `${fixed ? `${FIRST_PROMPT}\nReread the tools before the revised judgement. ` : ""}${REVISION_PROMPT}\n${JSON.stringify({ before, argument, link: work.item })}`
            ),
          config.always_ask,
          { argument, item: work.item }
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
          judgedRevision,
          instructionsRevision,
          inputs?.scope
        );
    if (mode === "off") {
      await cancel();
      return;
    }
    readActiveConfig();
    latest = await appendVerdict(
      ledger,
      finalJudgeEntry({
        job,
        config,
        result,
        mode,
        judgedRevision,
        finished,
        cost: (activeModel?.cost() ?? 0) + verificationCost,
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
    await recordJudgeRetry(ledger, job, latest, records, error, finished);
    throw error;
  }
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
