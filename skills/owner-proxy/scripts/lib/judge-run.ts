import { appendFile, readFile, rm } from "node:fs/promises";
import { join } from "node:path";
import { promptFor, revisePrompt, verdictFor } from "../kinds/github/judgement.ts";
import { GitHubAuthorityChanged, githubVerdictValidator } from "../kinds/github/register.ts";
import { effectiveMode, type ProxyConfig } from "./config.ts";
import { newEntry, type ProxyEntry } from "./entry.ts";
import {
  type InstructionSeal,
  instructionSealMatches,
  sealInstructions,
} from "./instruction-seal.ts";
import { field, isStrings, stringField } from "./json.ts";
import {
  instructionDecisionRead,
  latestDecisionRead,
  resolveVerdictCitations,
  setDecisionReadTime,
} from "./judge-citation-reads.ts";
import { DECISION_READ_FAILURE_FILE } from "./judge-context.ts";
import {
  prepareJudgeInputs,
  readJudgeArgument,
  readJudgeFacts,
  requireSavedQuestionFacts,
} from "./judge-files.ts";
import { rereadInstructionDecisions } from "./judge-instruction-decisions.ts";
import { finalJudgeMode } from "./judge-instructions.ts";
import {
  FIRST_PROMPT,
  type JudgeModelSession,
  judgeModel,
  readRevisionJudgement,
  verifyRevisionFact,
} from "./judge-model.ts";
import { decisionEvidenceCut } from "./judge-packet.ts";
import { PersistentJudgeReadFailure, UnreadableJudgeFact } from "./judge-read-failures.ts";
import { recordedJudgeSample, recordJudgeRetry } from "./judge-records.ts";
import { judgeDirectory, loadActiveJudgeConfig, withJudgeLedger } from "./judge-runtime.ts";
import {
  type JudgeVerdict,
  judgeInStages,
  LateStageUnavailable,
  REVISION_PROMPT,
} from "./judge-stages.ts";
import { readFirstJudgement, withAttribution } from "./judge-verdict.ts";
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

function unreadableCitation(error: unknown): Extract<JudgeVerdict, { verdict: "cannot_judge" }> {
  if (!(error instanceof UnreadableJudgeFact || error instanceof PersistentJudgeReadFailure))
    throw error;
  return { verdict: "cannot_judge", cannot_judge_reason: error.message, evidence: [] };
}

async function runJudge(job: JudgeJob) {
  const { session, work } = job;
  const github = work.kind === "code_owner_reviews" || work.kind === "deployments";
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
      const arrived = work.revision_arrived ?? work.arrived;
      if (!arrived) throw new Error("The saved question has no readable arrival");
      requireSavedQuestionFacts(initialReads, arrived);
    }
    const mayPrompt = !first || stringField(first.verdict_before, "verdict") === "act";
    const refreshGuidance = github && work.mode === "decide" && !!first?.instructions_revision;
    const inputs = work.packetDir
      ? await (mayPrompt || refreshGuidance
          ? prepareJudgeInputs(directory, job, config, records)
          : readJudgeFacts(job))
      : undefined;
    const savedMissing = first?.missing_approved_specs;
    const savedArchitecture = first?.missing_architecture;
    const { guidanceRevision, ...readReceipt } =
      (inputs && "guidanceReceipt" in inputs ? inputs.guidanceReceipt : undefined) ?? {};
    const guidanceReceipt = {
      ...readReceipt,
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
    const readCurrent = (sources: readonly string[], config = readActiveConfig()) =>
      rereadInstructionDecisions(sources, instructionDecisionRead(config, work, replayCut));
    let firstDecision = latestDecisionRead(initialReads);
    let revisedDecision: ReturnType<typeof latestDecisionRead>;
    let revisedVerdict: JudgeVerdict | undefined;
    const useModel = mayPrompt && inputs && !inputs.facts.cannotRead;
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
    const initialPrompt = github ? promptFor(work.kind) : FIRST_PROMPT;
    const decode =
      github && inputs
        ? (output: unknown) => verdictFor(work.kind, inputs.facts, output, config.always_ask)
        : undefined;
    const result = await judgeInStages({
      initial: async () => {
        const prompt = () => {
          if (!useModel) throw new Error("The judgement has no readable facts packet");
          return startModel().prompt(initialPrompt);
        };
        const read = (unreadableFact?: string) =>
          readFirstJudgement(
            logPath,
            prompt,
            config.always_ask,
            { kind: work.kind, unreadableFact },
            decode
          );
        if (useModel) await setDecisionReadTime(directory, replayCut);
        const { verdict, reads } = await read(inputs?.facts.cannotRead)
          .finally(checkDecisionRead)
          .catch((error: unknown) => {
            if (!(error instanceof LateStageUnavailable)) throw error;
            return read(error.message);
          });
        initialReads = reads;
        firstDecision = latestDecisionRead(reads);
        try {
          firstSeal = sealInstructions(
            guidanceRevision,
            await resolveVerdictCitations(verdict.evidence, firstDecision, config, work)
          );
        } catch (error) {
          return unreadableCitation(error);
        }
        if (github && inputs && !reads && verdict.verdict === "cannot_judge") {
          return verdictFor(
            work.kind,
            { ...inputs.facts, cannotRead: verdict.cannot_judge_reason },
            verdict,
            config.always_ask
          );
        }
        return verdict;
      },
      initialReads: () => initialReads,
      resume: fixed,
      skipEmptyArgument: github,
      unreadableFact: inputs?.facts.cannotRead,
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
        if (!useModel) throw new Error("The late judgement response did not complete");
        if (firstSeal.instructions_revision && guidanceRevision) {
          const current = await instructionSealMatches(
            firstSeal,
            guidanceRevision,
            readCurrent
          ).catch((error: unknown) => {
            throw new LateStageUnavailable(unreadableCitation(error).cannot_judge_reason);
          });
          if (!current) {
            if (github) return { verdict: before };
            throw new LateStageUnavailable("The instructions changed after the first judgement");
          }
        }
        if (
          firstDecision?.records.some(
            ({ kind, link }) =>
              kind !== "principle" && before.evidence.some((point) => point.link === link)
          ) &&
          !firstSeal.cited_decisions?.length
        ) {
          throw new LateStageUnavailable("The saved verdict did not seal its cited decision");
        }
        const file = Bun.file(logPath);
        const previous = (await file.exists()) ? (await file.text()).length : 0;
        await setDecisionReadTime(directory, replayCut);
        const context = { before, argument, link: work.item };
        const prompt = github
          ? `${fixed ? "" : "Call dispatch_decision_support again for this verdict. "}${revisePrompt(work.kind, context, fixed ? initialPrompt : undefined)}`
          : `${fixed ? `${FIRST_PROMPT}\nReread the tools before the revised judgement. ` : "Call dispatch_decision_support again for this verdict. "}${REVISION_PROMPT}\n${JSON.stringify(context)}`;
        const revised = await readRevisionJudgement(
          () => startModel().prompt(prompt),
          config.always_ask,
          {
            argument,
            item: work.item,
            kind: work.kind,
            option_labels: optionLabels,
            multiple,
            decode,
          }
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
    if (revisedVerdict && verdict === revisedVerdict) {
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
        verdict = unreadableCitation(error);
      }
    }
    const modeFor = (config: ProxyConfig, records: readonly ProxyEntry[]) =>
      finalJudgeMode(
        config,
        work,
        records,
        seal.instructions_revision,
        guidanceRevision,
        inputs && "scope" in inputs ? inputs.scope : undefined,
        { seal, readCurrent: (sources) => readCurrent(sources, config) }
      );
    const mode = await modeFor(activeConfig, latestRecords);
    if (mode === "off") {
      await cancel();
      return;
    }
    const finalVerdict =
      verdict.verdict === "act"
        ? { ...verdict, act_text: withAttribution(verdict.act_text) }
        : verdict;
    const verdictMode = work.mode === "shadow" ? "shadow" : mode;
    const validate = githubVerdictValidator(
      { ...work, mode: verdictMode, instructions_revision: seal.instructions_revision },
      job.configPath,
      async (config, snapshot) => (await modeFor(config, snapshot)) === "decide"
    );
    requireTime();
    latest = await appendVerdict(
      ledger,
      newEntry({
        ...fields,
        ...prior,
        ...guidanceReceipt,
        ...seal,
        ...finalVerdict,
        type: "verdict",
        state: "final",
        mode: verdictMode,
        finished,
        due: judgeDue(work),
        sample: recordedJudgeSample(latestRecords, work),
        model: config.model,
        cost: (completedModel?.cost() ?? 0) + verificationCost,
        reason:
          verdict.verdict === "hold" &&
          result.verdict_before.verdict !== "hold" &&
          verdict.evidence.length === 0
            ? "No hold quotation could be confirmed in the late argument"
            : finalVerdict.verdict === "act"
              ? finalVerdict.reason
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
