import { appendFile, readFile, rm, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { actForEntry } from "./act.ts";
import { effectiveMode, type ProxyConfig } from "./config.ts";
import { dispatchGet } from "./dispatch-ask.ts";
import { newEntry, type ProxyEntry } from "./entry.ts";
import {
  type InstructionSeal,
  instructionSealMatches,
  sealInstructions,
} from "./instruction-seal.ts";
import { field, isStrings, stringField } from "./json.ts";
import {
  type DecisionMainRevision,
  instructionDecisionRead,
  latestDecisionRead,
  resolveVerdictCitations,
  sealDecisionMainRevision,
  setDecisionReadTime,
} from "./judge-citation-reads.ts";
import { DECISION_READ_FAILURE_FILE } from "./judge-context.ts";
import {
  type JudgeQualifier,
  prepareJudgeInputs,
  readJudgeArgument,
  readJudgeFacts,
  requireSavedQuestionFacts,
} from "./judge-files.ts";
import { rereadInstructionDecisions } from "./judge-instruction-decisions.ts";
import { finalJudgeMode, JudgeInstructionsChanged } from "./judge-instructions.ts";
import {
  judgeKindPolicy,
  type RevisionJudgeContext,
  type UnreadableVerdict,
} from "./judge-kind-policy.ts";
import {
  FIRST_PROMPT,
  type JudgeModelSession,
  judgeModel,
  readRevisionJudgement,
  verifyRevisionFact,
} from "./judge-model.ts";
import { decisionEvidenceCut } from "./judge-packet.ts";
import { preloadJudgePolicies } from "./judge-policy-preload.ts";
import {
  PersistentJudgeReadFailure,
  UnreadableJudgeFact,
  withJudgeRead,
} from "./judge-read-failures.ts";
import { recordedJudgeSample, recordJudgeRetry } from "./judge-records.ts";
import { judgeDirectory, loadActiveJudgeConfig, withJudgeLedger } from "./judge-runtime.ts";
import {
  type JudgeVerdict,
  judgeInStages,
  LateStageUnavailable,
  REVISION_PROMPT,
} from "./judge-stages.ts";
import {
  InvalidJudgement,
  JUDGE_FAILURE_FILE,
  type JudgeFailureReceipt,
  readFirstJudgement,
  withAttribution,
} from "./judge-verdict.ts";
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

class FinalAppendCancelled extends Error {}

function unreadableJudgement(error: unknown): UnreadableVerdict {
  if (!(error instanceof UnreadableJudgeFact || error instanceof PersistentJudgeReadFailure))
    throw error;
  return { verdict: "cannot_judge", cannot_judge_reason: error.message, evidence: [] };
}

export async function runJudge(job: JudgeJob, qualify?: JudgeQualifier) {
  const { session, work } = job;
  const policy = judgeKindPolicy(work.kind);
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
  const failurePath = join(directory, JUDGE_FAILURE_FILE);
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
  const cancel = (reason?: string) => {
    readActiveConfig();
    return ledger.append(
      newEntry({
        ...fields,
        type: "cancelled",
        state: "final",
        reason,
        finished: finished ?? new Date().toISOString(),
      }),
      { ifLatest: latest.id }
    );
  };
  try {
    await rm(failurePath, { force: true });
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
    const firstVerdict = stringField(first?.verdict_before, "verdict");
    if (first && work.kind === "questions" && firstVerdict !== "cannot_judge") {
      const arrived = work.revision_arrived ?? work.arrived;
      if (!arrived) throw new Error("The saved question has no readable arrival");
      requireSavedQuestionFacts(initialReads, arrived);
    }
    const mayPrompt = !first || firstVerdict === "act";
    const refreshReplay = first && policy.refreshReplayGuidance?.({ job, config, saved: first });
    const needsInstructions =
      mayPrompt ||
      (first?.instructions_revision !== undefined && firstVerdict === "hold") ||
      refreshReplay;
    const inputs = work.packetDir
      ? await (needsInstructions
          ? prepareJudgeInputs(directory, job, config, records, qualify ?? policy.qualify)
          : readJudgeFacts(job))
      : undefined;
    const savedMissing = first?.missing_approved_specs;
    const savedArchitecture = first?.missing_architecture;
    const { guidanceRevision, ...readReceipt } =
      (inputs && "guidanceReceipt" in inputs ? inputs.guidanceReceipt : undefined) ?? {};
    const guidanceReceipt = {
      ...readReceipt,
      ...(first?.no_configured_specs === true ? { no_configured_specs: true } : {}),
      ...(isStrings(savedMissing) ? { missing_approved_specs: savedMissing } : {}),
      ...(typeof savedArchitecture === "string" ? { missing_architecture: savedArchitecture } : {}),
    };
    let firstSeal: InstructionSeal = first
      ? {
          instructions_revision: first.instructions_revision,
          guidance_revision:
            typeof first.guidance_revision === "string" ? first.guidance_revision : undefined,
          cited_decisions: Array.isArray(first.cited_decisions) ? first.cited_decisions : undefined,
        }
      : sealInstructions(guidanceRevision, []);
    const replayCut =
      job.replayGuidance !== undefined && inputs ? decisionEvidenceCut(inputs.item) : undefined;
    const readCurrent = (
      sources: readonly string[],
      finalRead = false,
      active = readActiveConfig()
    ) => {
      const reader = instructionDecisionRead(active, work, replayCut);
      return rereadInstructionDecisions(
        sources,
        finalRead
          ? {
              ...reader,
              readDispatch: (path, cut) =>
                withJudgeRead(active, work, `Final cited decision ${path}`, () =>
                  dispatchGet(path, cut)
                ),
            }
          : reader
      );
    };
    let firstDecision = latestDecisionRead(initialReads);
    let revisedDecision: ReturnType<typeof latestDecisionRead>;
    let revisedVerdict: JudgeVerdict | undefined;
    let unreadableFact = inputs?.facts.cannotRead;
    let mainRevision: DecisionMainRevision | undefined;
    if (
      mayPrompt &&
      inputs &&
      !unreadableFact &&
      (work.kind === "approvals" || work.kind === "questions")
    ) {
      try {
        mainRevision = await sealDecisionMainRevision(
          directory,
          job.checkout,
          replayCut ?? job.started,
          !first,
          config,
          work,
          "scope" in inputs ? inputs.scope?.repository : undefined
        );
      } catch (error) {
        unreadableFact = unreadableJudgement(error).cannot_judge_reason;
      }
    }
    const useModel = mayPrompt && inputs && !unreadableFact;
    const decisionFailurePath = join(directory, DECISION_READ_FAILURE_FILE);
    if (useModel) await rm(decisionFailurePath, { force: true });
    requireTime();
    const startModel = () =>
      (model ??= judgeModel({ directory, session, model: config.model, timeoutMs: requireTime() }));
    const checkDecisionRead = async () => {
      if (!model) return;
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
    const firstContext = inputs && { job, config, facts: inputs.facts };
    let firstPrompt: string | undefined;
    const effectiveFirstPrompt = () =>
      (firstPrompt ??= (firstContext && policy.firstPrompt?.(firstContext)) ?? FIRST_PROMPT);
    const {
      decodeFirst,
      decodeRevision,
      unreadableFirstVerdict,
      unreadableLateVerdict,
      validateFinalAppend,
    } = policy;
    let finishAfterFirst =
      unreadableFirstVerdict !== undefined && firstVerdict === "act" && initialReads === "";
    const result = await judgeInStages({
      initial: async () => {
        const prompt = () => {
          if (!useModel) throw new Error("The judgement has no readable facts packet");
          const message = effectiveFirstPrompt();
          return startModel().prompt(message);
        };
        const read = (unreadableFact?: string) =>
          readFirstJudgement(logPath, prompt, config.always_ask, {
            kind: work.kind,
            unreadableFact,
            decode:
              firstContext &&
              decodeFirst &&
              ((output: unknown) => decodeFirst(output, firstContext)),
          });
        if (useModel) await setDecisionReadTime(directory, replayCut, mainRevision);
        const { verdict: decoded, reads } = await read(unreadableFact)
          .finally(checkDecisionRead)
          .catch((error: unknown) => {
            if (!(error instanceof LateStageUnavailable)) throw error;
            return read(error.message);
          });
        initialReads = reads;
        firstDecision = latestDecisionRead(reads);
        let verdict = decoded;
        if (
          firstContext &&
          unreadableFirstVerdict &&
          !reads &&
          decoded.verdict === "cannot_judge"
        ) {
          verdict = unreadableFirstVerdict(decoded, firstContext);
          finishAfterFirst = true;
        }
        try {
          firstSeal = sealInstructions(
            guidanceRevision,
            await resolveVerdictCitations(verdict.evidence, firstDecision, config, work)
          );
        } catch (error) {
          return unreadableJudgement(error);
        }
        return verdict;
      },
      initialReads: () => initialReads,
      resume: fixed,
      unreadableFact,
      unreadableLateVerdict:
        firstContext &&
        unreadableLateVerdict &&
        ((fallback, before) => unreadableLateVerdict(fallback, before, firstContext)),
      finishAfterFirst: () => finishAfterFirst,
      skipEmptyLateArgument: policy.skipEmptyLateArgument,
      persistBefore: async (verdict, hash, at) => {
        if (stopIsCurrent(await current()))
          throw new LedgerConflictError("The proxy stopped before the first verdict");
        readActiveConfig();
        latest = await ledger.append(
          newEntry({
            ...fields,
            ...guidanceReceipt,
            ...firstSeal,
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
        if (!useModel || !firstContext)
          throw new Error("The late judgement response did not complete");
        if (firstSeal.instructions_revision && guidanceRevision) {
          const current = await instructionSealMatches(
            firstSeal,
            guidanceRevision,
            readCurrent
          ).catch((error: unknown) => {
            throw new LateStageUnavailable(unreadableJudgement(error).cannot_judge_reason);
          });
          if (!current)
            throw new JudgeInstructionsChanged(
              "The instructions changed after the first judgement"
            );
        }
        if (
          firstDecision?.records.some(
            ({ kind, link }) =>
              kind !== "principle" && before.evidence.some((point) => point.link === link)
          ) &&
          !firstSeal.cited_decisions?.length
        ) {
          throw new JudgeInstructionsChanged("The saved verdict did not seal its cited decision");
        }
        const file = Bun.file(logPath);
        const previous = (await file.exists()) ? (await file.text()).length : 0;
        await setDecisionReadTime(directory, replayCut, mainRevision);
        const context: RevisionJudgeContext = {
          ...firstContext,
          before,
          argument,
          link: work.item,
          replaying: fixed !== undefined,
          firstPrompt: effectiveFirstPrompt(),
          optionLabels,
          multiple,
        };
        const revised = await readRevisionJudgement(
          () =>
            startModel().prompt(
              policy.revisionPrompt?.(context) ??
                `${fixed ? `${context.firstPrompt}\nReread the tools before the revised judgement. ` : "Call dispatch_decision_support again for this verdict. "}${REVISION_PROMPT}\n${JSON.stringify({ before, argument, link: work.item })}`
            ),
          config.always_ask,
          { argument, item: work.item, kind: work.kind, option_labels: optionLabels, multiple },
          decodeRevision && ((output: unknown) => decodeRevision(output, context))
        ).finally(checkDecisionRead);
        revisedDecision = latestDecisionRead((await readFile(logPath, "utf8")).slice(previous));
        if (
          firstDecision?.asOf &&
          (!revisedDecision?.asOf ||
            !revisedDecision.session ||
            revisedDecision.session === firstDecision.session)
        ) {
          throw new Error("The late verdict omitted a fresh decision support read");
        }
        revisedVerdict = revised.verdict;
        return revised;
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
    const completedModel = model;
    finished = completedModel ? await completedModel.close() : new Date().toISOString();
    model = undefined;
    const latestRecords = await current();
    const activeConfig = readActiveConfig();
    if (
      stopIsCurrent(latestRecords) ||
      effectiveMode(activeConfig, latestRecords, work.kind, work.project) === "off"
    ) {
      await cancel();
      return;
    }
    const { verdict: proposed, ...prior } = result;
    let verdict = proposed;
    let seal = firstSeal;
    if (revisedVerdict && (verdict === revisedVerdict || result.new_fact)) {
      try {
        const revisions = await resolveVerdictCitations(
          verdict.evidence,
          revisedDecision,
          config,
          work
        );
        seal = sealInstructions(firstSeal.guidance_revision ?? firstSeal.instructions_revision, [
          ...(firstSeal.cited_decisions ?? []),
          ...revisions,
        ]);
      } catch (error) {
        verdict = unreadableJudgement(error);
      }
    }
    const modeFor = (
      config: ProxyConfig,
      records: readonly ProxyEntry[],
      readCited = (sources: readonly string[]) => readCurrent(sources, true)
    ) =>
      finalJudgeMode(
        config,
        work,
        records,
        seal.instructions_revision,
        guidanceRevision,
        inputs && "scope" in inputs ? inputs.scope : undefined,
        { seal, readCurrent: readCited },
        job.replayGuidance ? { asOf: replayCut, guidance: job.replayGuidance } : undefined
      );
    let mode = seal.instructions_revision
      ? effectiveMode(activeConfig, latestRecords, work.kind, work.project)
      : "shadow";
    if (verdict.verdict !== "cannot_judge") {
      try {
        mode = await modeFor(activeConfig, latestRecords);
      } catch (error) {
        verdict = unreadableJudgement(error);
      }
    }
    if (mode === "off") {
      await cancel();
      return;
    }
    const finalVerdict =
      verdict.verdict === "act"
        ? { ...verdict, act_text: withAttribution(verdict.act_text) }
        : verdict;
    requireTime();
    const entry = newEntry({
      ...fields,
      ...prior,
      ...guidanceReceipt,
      ...seal,
      ...finalVerdict,
      type: "verdict",
      state: "final",
      mode: work.mode === "shadow" ? "shadow" : mode,
      finished,
      due: judgeDue(work),
      sample: recordedJudgeSample(latestRecords, work),
      model: config.model,
      cost: (completedModel?.cost() ?? 0) + verificationCost,
      ...(verdict.verdict === "hold" &&
        result.verdict_before.verdict !== "hold" &&
        verdict.evidence.length === 0 && {
          reason: "No hold quotation could be confirmed in the late argument",
        }),
      new_fact_link: result.new_fact ? work.item : undefined,
    });
    try {
      latest = await appendVerdict(
        ledger,
        entry,
        latestRecords,
        validateFinalAppend &&
          (async (records) => {
            const config = readActiveConfig();
            const refusal = await validateFinalAppend({
              job,
              entry,
              seal,
              config,
              records,
              canDecide: async () =>
                (await modeFor(config, records, (sources) =>
                  readCurrent(sources, true, config)
                )) === "decide",
            });
            if (refusal) throw new FinalAppendCancelled(refusal.reason);
          })
      );
    } catch (error) {
      if (!(error instanceof FinalAppendCancelled)) throw error;
      await cancel(error.message);
      return;
    }
    if (stopIsCurrent(await readRecords())) {
      await cancel();
      return;
    }
  } catch (error) {
    if (model) finished = await model.close();
    if (error instanceof LedgerConflictError) return;
    if (stopIsCurrent(await readRecords())) {
      await cancel();
      return;
    }
    readActiveConfig();
    if (error instanceof JudgeInstructionsChanged) {
      await recordJudgeRetry(ledger, job, latest, records, error, finished);
      return;
    }
    const failure: JudgeFailureReceipt = {
      failure_class: error instanceof InvalidJudgement ? "invalid_judgement" : "transient",
      reason: error instanceof Error ? error.message : String(error),
    };
    await writeFile(failurePath, JSON.stringify(failure), { mode: 0o600 }).catch(
      (receiptError: unknown) => {
        console.error("Could not save the judge failure receipt:", receiptError);
      }
    );
    await recordJudgeRetry(ledger, job, latest, records, error, finished);
    throw error;
  }
  if (
    !job.standalone &&
    latest.type === "verdict" &&
    latest.verdict === "act" &&
    latest.mode === "decide"
  ) {
    await actForEntry(latest.id, job.configPath, session);
  }
}

if (import.meta.main) {
  try {
    const session = Bun.argv[2];
    if (!session) throw new Error("The judgement process needs its session id");
    await preloadJudgePolicies();
    await withJudgeLedger(session, runJudge);
  } catch (error) {
    console.error(error instanceof Error ? error.message : String(error));
    process.exitCode = 1;
  }
}
