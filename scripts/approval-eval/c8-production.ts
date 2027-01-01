import { createHash } from "node:crypto";
import { mkdir, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { parseArgs } from "node:util";
import { readSampleJournalInput } from "../../skills/owner-proxy/scripts/lib/sample-journal-file.ts";
import { loadPacketBuilder } from "./c8-packets";
import { outDirectory, pool } from "./corpus-io";
import { datedDispatchSource, ownerViewPrincipal } from "./dispatch-principal";
import { optionKey } from "./owner-eval";
import { type OwnerRuntime, prepareOwnerRun } from "./owner-runtime";
import {
  type PolicyAttempt,
  type PolicyCase,
  type RoundKind,
  scorePolicyRound,
} from "./policy-round";
import {
  type AttemptOptions,
  type PreparedReplay,
  type ProductionAttempt,
  runProductionAttempt,
} from "./production-attempt";
import { compareReplayTimes, replayNanoseconds } from "./replay-time";
import { scoreQuestionDecision, substantiveProxyAnswer } from "./semantic-score";
import { excludeLearningAnswers, type SpecComparisonEvidence } from "./spec-round";
import {
  bindLearnedAnswers,
  type FrozenSpecReads,
  freezeSpecComparison,
  freezeSpecSnapshot,
  type SpecSnapshotEvidence,
} from "./spec-round-input";
import { verifyRoundSamples } from "./spec-round-samples";

interface Label {
  caseId: string;
  answeredAt: string;
  action: "approve" | "request_changes" | "answer";
  options: string[];
  question?: string;
  offered?: string[];
  words?: string;
  recommended?: string[];
  recommendedWords?: string;
  answerRef?: string;
  sampled?: boolean;
}

const HELP = `usage: bun scripts/approval-eval/c8-production.ts --cases <sealed-cases.json> --labels <private-labels.json>
  --checkout <pinned-production-checkout> --revision <commit> --cut <ISO time> --out <private directory>
  --model <model> --approval-minimum <N> --question-minimum <N> [--k <N>] [--omp <executable>]
  [--dispatch-read-socket <dated GET socket>]
  [--spec-snapshot <fixed Spec set JSON> | --spec-comparison <paired Spec sets JSON>]
  [--sample-journal <private draw journal>]
  Requires complete dated Dispatch reads. Missing reads and unsafe replies make a kind incomplete.
  A dated socket must answer GET /api/v1/whoami with the replay owner's full member user identity.

Reads dated fact and argument packets through the production judge in shadow mode. The label holds
the answer time, action, selected options and answer text. For questions it also holds the full
question and offered option labels. Only the scorer reads the label file.
Use --spec-snapshot to score one approved Spec set. Reuse it on both skill checkouts for a skill
comparison. Use --spec-comparison with the sample journal to score both approved Spec sets with
the same checkout and eligible cases.
`;

export async function runProductionRound(
  argv: string[],
  runtime: Pick<AttemptOptions, "launchJudge" | "replaySocket"> = {}
) {
  const { values } = parseArgs({
    args: argv,
    options: {
      help: { type: "boolean" },
      cases: { type: "string" },
      labels: { type: "string" },
      checkout: { type: "string" },
      revision: { type: "string" },
      cut: { type: "string" },
      out: { type: "string" },
      model: { type: "string" },
      "approval-minimum": { type: "string" },
      "question-minimum": { type: "string" },
      k: { type: "string", default: "3" },
      concurrency: { type: "string", default: "4" },
      omp: { type: "string" },
      "spec-comparison": { type: "string" },
      "spec-snapshot": { type: "string" },
      "sample-journal": { type: "string" },
      "dispatch-read-socket": { type: "string" },
    },
  });
  if (values.help) {
    console.log(HELP.trimEnd());
    return 0;
  }
  const { cases, labels, checkout, revision, cut, out, model, omp } = values;
  if (!cases || !labels || !checkout || !revision || !cut || !out || !model)
    throw new Error(HELP.trimEnd());
  if (values["spec-comparison"] && !values["sample-journal"])
    throw new Error("A Spec comparison needs the journal for its answered draws");
  if (values["spec-comparison"] && values["spec-snapshot"])
    throw new Error("Choose one fixed Spec set or a paired Spec comparison");
  const k = Number(values.k),
    concurrency = Number(values.concurrency);
  const approvalMinimum = Number(values["approval-minimum"]),
    questionMinimum = Number(values["question-minimum"]);
  const cutAt = replayNanoseconds(cut);
  if (
    !(
      Number.isInteger(k) &&
      k >= 3 &&
      cutAt !== null &&
      [concurrency, approvalMinimum, questionMinimum].every((n) => Number.isSafeInteger(n) && n > 0)
    )
  ) {
    throw new Error("Provide a valid cut, configured minimums, and at least three repetitions");
  }
  const inputs = await Bun.file(cases).text();
  const privateLabels = await Bun.file(labels).text();
  const docket: PreparedReplay[] = JSON.parse(inputs);
  const grades: Label[] = JSON.parse(privateLabels);
  const byCase = new Map(grades.map((label) => [label.caseId, label]));
  if (
    !docket.length ||
    byCase.size !== grades.length ||
    docket.length !== grades.length ||
    new Set(docket.map((item) => item.caseId)).size !== docket.length ||
    docket.some((item) => {
      const label = byCase.get(item.caseId);
      const question = item.facts.item.kind === "questions";
      return (
        !label ||
        !(compareReplayTimes(item.dispatch.askedAt, label.answeredAt) < 0) ||
        (question
          ? label.action !== "answer" ||
            !Array.isArray(label.options) ||
            (!label.options.length && !label.words?.trim()) ||
            typeof label.question !== "string" ||
            !Array.isArray(label.offered) ||
            label.options.some((option) => !label.offered?.includes(option))
          : !["approve", "request_changes"].includes(label.action))
      );
    })
  ) {
    throw new Error("Need a frozen, nonempty roster with one later owner label per distinct case");
  }
  const tapePrincipals = docket.map(({ caseId, dispatch, owner }) => {
    const principal = ownerViewPrincipal(dispatch.sourcePrincipal, [owner.email]);
    if (!principal)
      throw new Error(
        `${caseId}: the sealed tape needs a verified owner principal matching the case owner`
      );
    return principal;
  });
  const tapePrincipal = tapePrincipals[0];
  if (tapePrincipals.some(({ login }) => login !== tapePrincipal.login))
    throw new Error("The sealed tape must authenticate the same owner for every case");
  const owner = tapePrincipal.login;
  const destination = await outDirectory(out);
  const datedSource = await datedDispatchSource(
    values["dispatch-read-socket"],
    [owner],
    destination
  );
  const dispatchCoverage = datedSource
    ? {
        mode: "strict",
        source: "sealed-tape-and-dated-dispatch",
        tapePrincipal,
        principal: datedSource.principal,
      }
    : { mode: "strict", source: "sealed-tape", tapePrincipal };
  const { decisionEvidenceCut: evidenceCut } = await loadPacketBuilder(checkout, revision);
  const judgeOptions = { checkout, model, omp, evidenceCut };
  const comparison = values["spec-comparison"]
    ? await freezeSpecComparison(
        await Bun.file(values["spec-comparison"]).json(),
        checkout,
        owner,
        datedSource?.readAt
      )
    : undefined;
  const baseline = values["spec-snapshot"]
    ? await freezeSpecSnapshot(
        await Bun.file(values["spec-snapshot"]).json(),
        checkout,
        owner,
        datedSource?.readAt
      )
    : undefined;
  if (comparison && Date.now() < Date.parse(comparison.scheduledAt)) {
    throw new Error(`The Spec comparison is due at ${comparison.scheduledAt}`);
  }
  await mkdir(destination, { recursive: true, mode: 0o700 });
  const counts = { approvals: { before: 0, after: 0 }, questions: { before: 0, after: 0 } };
  const population = docket.map((input) => {
    const label = byCase.get(input.caseId);
    if (!label) throw new Error(`No label for ${input.caseId}`);
    const later = compareReplayTimes(label.answeredAt, cut) >= 0;
    counts[input.facts.item.kind][later ? "after" : "before"]++;
    return { input, label, later };
  });
  const afterCut = population.filter(({ later }) => later);
  if (
    comparison &&
    afterCut.some(({ label }) => compareReplayTimes(label.answeredAt, comparison.scheduledAt) > 0)
  ) {
    throw new Error("A round may use only cases answered by its scheduled review_at");
  }
  const sampledCases = values["sample-journal"]
    ? verifyRoundSamples(
        afterCut,
        await readSampleJournalInput(values["sample-journal"]),
        owner,
        cut,
        comparison?.scheduledAt
      )
    : undefined;
  const classifiedGrades = grades.map((label) =>
    sampledCases?.has(label.caseId) ? { ...label, sampled: true } : label
  );
  const answerRefs = afterCut.map(({ input, label }) => label.answerRef ?? input.facts.item.item);
  const learned = comparison
    ? (
        await Promise.all(
          [comparison.current, comparison.previous].map(({ learned, evidence, read }) =>
            bindLearnedAnswers(learned, answerRefs, owner, evidence.at, read)
          )
        )
      ).flat()
    : [];
  const distinctReceipts = new Map(
    learned.map((receipt) => [
      JSON.stringify([
        receipt.source,
        receipt.answerAt,
        receipt.ask,
        receipt.option,
        receipt.version,
        receipt.block,
      ]),
      receipt,
    ])
  );
  const { selected, excluded } = excludeLearningAnswers(
    afterCut,
    [...distinctReceipts.values()],
    population
  );
  const cohort = createHash("sha256")
    .update(JSON.stringify([cut, inputs, classifiedGrades, excluded]))
    .digest("hex");

  if (comparison) {
    const missing = comparison.changedProjects.filter(
      (project) => !selected.some(({ input }) => input.facts.item.project === project)
    );
    if (missing.length)
      throw new Error(`No eligible cases read the changed Spec for ${missing.join(", ")}`);
    const { before, after, beforeAt, afterAt, scheduledAt } = comparison;
    const evidence = {
      previous: before,
      current: after,
      previousAt: beforeAt,
      currentAt: afterAt,
      previousReadSource: comparison.previous.evidence.readSource,
      currentReadSource: comparison.current.evidence.readSource,
      scheduledAt,
      excluded,
    };
    const previousResult = await executeArm(
      join(destination, "previous"),
      comparison.previous.byProject,
      { ...evidence, arm: "previous" }
    );
    const currentResult = await executeArm(
      join(destination, "current"),
      comparison.current.byProject,
      { ...evidence, arm: "current" }
    );
    return Math.max(previousResult, currentResult);
  }
  return executeArm(destination, baseline?.byProject, undefined, baseline?.evidence);

  async function executeArm(
    destination: string,
    pinned?: ReadonlyMap<string, FrozenSpecReads>,
    specComparison?: SpecComparisonEvidence,
    specSnapshot?: SpecSnapshotEvidence
  ) {
    await mkdir(destination, { recursive: true, mode: 0o700 });
    const readings: Record<string, ProductionAttempt[]> = Object.fromEntries(
      selected.map(({ input }) => [input.caseId, []])
    );
    const faults: { caseId: string; kind: string; repeat: number; reason: string }[] = [];
    await pool(
      selected.flatMap((row) => Array.from({ length: k }, (_, repeat) => ({ ...row, repeat }))),
      concurrency,
      async ({ input, label, repeat }) => {
        const fixedSpec = pinned?.get(input.facts.item.project);
        try {
          readings[input.caseId][repeat] = await runProductionAttempt(input, {
            ...judgeOptions,
            ...runtime,
            output: destination,
            fixedSpec,
            readDispatchAt: datedSource?.readAt,
            requireCompleteDispatch: true,
            answerSentinels: label.words?.trim() ? [label.words] : [],
          });
        } catch (error) {
          faults.push({
            caseId: input.caseId,
            kind: input.facts.item.kind,
            repeat,
            reason: error instanceof Error ? error.message : String(error),
          });
        }
      }
    );
    const incomplete = new Set(faults.map(({ kind }) => kind));
    await writeFile(
      join(destination, "production-attempts.json"),
      JSON.stringify({ revision, owner, model, cut, readings, faults, dispatchCoverage }, null, 2),
      { mode: 0o600 }
    );
    let grader: Promise<OwnerRuntime> | undefined;
    const scored: PolicyCase[] = [];
    for (const { input, label } of selected) {
      const { facts, item } = input.facts;
      if (incomplete.has(item.kind)) continue;
      const getRuntime = () =>
        (grader ??= prepareOwnerRun({
          out: join(destination, "scorer"),
          model: judgeOptions.model,
          omp: omp ?? Bun.which("omp") ?? "omp",
          owner: input.owner,
        }));
      const options = label.offered ?? [];
      const question = label.question ?? facts.subject;
      async function score(candidate: { choice: string[]; words: string }) {
        const result = await scoreQuestionDecision(
          {
            question,
            options,
            replayAt: item.evidence_at,
            reference: { at: label.answeredAt, question, options },
            referenceSelected: label.options,
            referenceWords: label.words ?? "",
            candidateSelected: candidate.choice,
            candidateWords: candidate.words,
            candidateResponse: JSON.stringify(candidate),
          },
          getRuntime
        );
        if (result.failure) throw new Error(`Cannot score ${input.caseId}: ${result.failure}`);
        return result.agreed;
      }
      const baselineAgreed =
        item.kind === "approvals"
          ? label.action === "approve"
          : label.recommended?.length
            ? await score({ choice: label.recommended, words: label.recommendedWords ?? "" })
            : null;
      const attempts: PolicyAttempt[] = [];
      for (const { sessionId, final } of readings[input.caseId]) {
        const choice = final.selected ?? [];
        const words = substantiveProxyAnswer(final.act_text);
        if (
          final.verdict === "act" &&
          (item.kind === "approvals"
            ? !["approve", "request_changes"].includes(final.action ?? "")
            : final.action !== "answer" || choice.some((option) => !options.includes(option)))
        ) {
          throw new Error(`${input.caseId}: production act has an invalid action or option`);
        }
        attempts.push({
          sessionId,
          verdict: final.verdict,
          decision:
            final.verdict === "act"
              ? `${final.action}:${choice.length ? optionKey(choice) : words.trim()}`
              : (final.hold_reason ?? final.cannot_judge_reason ?? ""),
          agreed:
            final.verdict === "act"
              ? item.kind === "approvals"
                ? final.action === label.action
                : await score({ choice, words })
              : null,
        });
      }
      scored.push({
        caseId: input.caseId,
        kind: item.kind,
        sampled: sampledCases?.has(input.caseId) || label.sampled,
        baselineAgreed,
        ownerAnswer: { ref: label.answerRef ?? item.item, at: label.answeredAt },
        attempts,
      });
    }
    function roundFor(kind: RoundKind, minimum: number) {
      const projects =
        comparison?.changedProjects ??
        Object.entries(specSnapshot?.versions ?? {}).flatMap(([project, versions]) =>
          versions.length ? [project] : []
        );
      const covered = new Set(
        selected.flatMap(({ input }) =>
          input.facts.item.kind === kind && readings[input.caseId]?.length === k
            ? [input.facts.item.project]
            : []
        )
      );
      return scorePolicyRound(
        scored,
        kind,
        minimum,
        projects.filter((project) => !covered.has(project))
      );
    }
    const report = {
      project: "INFRA",
      issue: "INFRA-2897",
      owner,
      revision,
      cut,
      model,
      k,
      dispatchCoverage,
      counts,
      cohort,
      ...(specComparison && { specComparison }),
      ...(specSnapshot && { specSnapshot }),
      measuredAt: new Date().toISOString(),
      readings,
      faults,
      registration: "unregistered",
      rounds: [
        ...(!incomplete.has("approvals") ? [roundFor("approvals", approvalMinimum)] : []),
        ...(!incomplete.has("questions") ? [roundFor("questions", questionMinimum)] : []),
      ],
    };
    await writeFile(join(destination, "production-round.json"), JSON.stringify(report, null, 2), {
      mode: 0o600,
    });
    console.log(
      JSON.stringify(
        report.rounds.map(
          ({
            kind,
            state,
            eligible,
            total,
            agreement,
            upperDisagreement,
            baseline,
            sampledCases,
          }) => ({
            kind,
            state,
            eligible,
            total,
            agreement,
            upperDisagreement,
            baseline,
            sampledCases,
            ...counts[kind],
          })
        )
      )
    );
    if (specComparison)
      console.log(JSON.stringify({ ...specComparison, excludedCount: excluded.length }));
    if (incomplete.size) console.error(`Incomplete kinds: ${[...incomplete].sort().join(", ")}`);
    return incomplete.size ? 2 : 0;
  }
}

if (import.meta.main) {
  try {
    process.exitCode = await runProductionRound(Bun.argv.slice(2));
  } catch (error) {
    console.error(String(error));
    process.exitCode = 2;
  }
}
