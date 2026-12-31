import { readFile } from "node:fs/promises";
import { join } from "node:path";
import { promptFor, revisePrompt, verdictFor } from "../kinds/github/judgement.ts";
import { GitHubAuthorityChanged, verdictAuthority } from "../kinds/github/register.ts";
import { effectiveMode } from "./config.ts";
import { newEntry } from "./entry.ts";
import { stringField } from "./json.ts";
import {
  prepareJudgeInputs,
  readLoggedJudgeArgument,
  requireSavedQuestionFacts,
} from "./judge-files.ts";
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
    let initialReads = stringField(first, "initial_reads");
    const inputs =
      timeout() > 0 && work.packetDir
        ? await prepareJudgeInputs(directory, job, config, records)
        : undefined;
    if (first && work.kind === "questions") {
      requireSavedQuestionFacts(initialReads, work, inputs?.item.arrived ?? undefined);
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
    const github = work.kind === "code_owner_reviews" || work.kind === "deployments";
    const prompt = github ? promptFor(work.kind) : FIRST_PROMPT;
    const result = await judgeInStages({
      initial: async () => {
        if (inputs?.facts.cannotRead) {
          initialReads = JSON.stringify({
            name: "owner_proxy_facts",
            value: {
              ...inputs.facts,
              as_of: inputs.item.evidence_at,
              revision_arrived: inputs.item.arrived,
            },
          });
          return github
            ? verdictFor(work.kind, inputs.facts, undefined, config.always_ask)
            : {
                verdict: "cannot_judge",
                cannot_judge_reason: inputs.facts.cannotRead,
                evidence: [],
              };
        }
        if (!activeModel || !inputs) throw new Error("Judgement exceeded its 20-minute time limit");
        const { verdict, reads } = await readFirstJudgement(
          logPath,
          () => activeModel.prompt(prompt),
          config.always_ask,
          undefined,
          github
            ? (output, reads) =>
                verdictFor(work.kind, inputs.facts, output, config.always_ask, reads)
            : undefined
        );
        initialReads = reads;
        return verdict;
      },
      initialReads: () => initialReads,
      resume: fixed,
      skipEmptyArgument: github,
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
        if (timeout() <= 0)
          throw new LateStageUnavailable(
            "The late argument packet could not be read before the judgement deadline"
          );
        if (github && inputs?.facts.cannotRead)
          throw new LateStageUnavailable(inputs.facts.cannotRead);
        return readLoggedJudgeArgument(job, logPath).catch(() => {
          throw new LateStageUnavailable("The late argument packet could not be read");
        });
      },
      final: async (argument, before) => {
        if (inputs?.facts.cannotRead) throw new LateStageUnavailable(inputs.facts.cannotRead);
        if (!activeModel || timeout() <= 0)
          throw new LateStageUnavailable("The late judgement response did not complete");
        if (judgedRevision && judgedRevision !== instructionsRevision) {
          if (github) return { verdict: before };
          throw new LateStageUnavailable("The instructions changed after the first judgement");
        }
        if (github && inputs) {
          try {
            const output = await activeModel.prompt(
              revisePrompt(
                work.kind,
                { before, argument, link: work.item },
                fixed ? prompt : undefined
              )
            );
            return {
              verdict: verdictFor(
                work.kind,
                inputs.facts,
                output,
                config.always_ask,
                await readFile(logPath, "utf8")
              ),
              new_fact: stringField(output, "new_fact"),
              new_fact_span: stringField(output, "new_fact_span"),
            };
          } catch {
            throw new LateStageUnavailable(
              "The late judgement response was unreadable or incomplete"
            );
          }
        }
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
    const {
      records: latestRecords,
      mode,
      validate,
    } = await verdictAuthority(job, current, [judgedRevision, instructionsRevision, inputs?.scope]);
    if (mode === "off") {
      await cancel();
      return;
    }
    const { verdict, ...prior } = result;
    const retryRead =
      github && verdict.verdict === "cannot_judge" && !!inputs?.facts.readErrors?.length;
    const attempts = retryRead
      ? 1 + records.filter((entry) => entry.type === "retry" && matchesWork(entry, work)).length
      : undefined;
    const sampleDraw = Math.random();
    readActiveConfig();
    latest = await appendVerdict(
      ledger,
      newEntry({
        ...fields,
        ...prior,
        ...verdict,
        type: retryRead ? "retry" : "verdict",
        state: retryRead ? "retry" : "final",
        attempts,
        mode,
        ...(judgedRevision ? { instructions_revision: judgedRevision } : {}),
        finished,
        due: judgeDue(work),
        sample_draw: sampleDraw,
        sample: sampleDraw < config.sample,
        model: config.model,
        cost: (activeModel?.cost() ?? 0) + verificationCost,
        reason:
          retryRead && verdict.verdict === "cannot_judge"
            ? verdict.cannot_judge_reason
            : verdict.verdict === "hold" &&
                result.verdict_before.verdict !== "hold" &&
                verdict.evidence.length === 0
              ? "No hold quotation could be confirmed in the late argument"
              : undefined,
        new_fact_link: result.new_fact ? work.item : undefined,
      }),
      latestRecords,
      validate
    );
    if (stopIsCurrent(await readRecords())) await cancel();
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
