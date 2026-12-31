import { createHash } from "node:crypto";
import { mkdir, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { parseArgs } from "node:util";
import { loadPacketBuilder } from "./c8-packets";
import { outDirectory, pool } from "./corpus-io";
import { dispatchSocketReader } from "./judge-replay";
import { optionKey } from "./owner-eval";
import { type OwnerRuntime, prepareOwnerRun } from "./owner-runtime";
import { type PolicyAttempt, type PolicyCase, scorePolicyRound } from "./policy-round";
import {
  type PreparedReplay,
  type ProductionAttempt,
  runProductionAttempt,
} from "./production-attempt";
import { compareReplayTimes, replayNanoseconds } from "./replay-time";
import { scoreQuestionDecision, substantiveProxyAnswer } from "./semantic-score";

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
  sampled?: boolean;
}

const HELP = `usage: bun scripts/approval-eval/c8-production.ts --cases <sealed-cases.json> --labels <private-labels.json>
  --checkout <pinned-production-checkout> --revision <commit> --cut <ISO time> --out <private directory>
  --model <model> --approval-minimum <N> --question-minimum <N> [--k <N>] [--omp <executable>]
  [--require-complete-dispatch] [--dispatch-read-socket <dated GET socket>]
  Requires complete dated Dispatch reads by default. Missing reads and unsafe replies make a kind incomplete.

Reads dated fact and argument packets through the production judge in shadow mode. The label holds
the answer time, action, selected options and answer text. For questions it also holds the full
question and offered option labels. Only the scorer reads the label file.
Run again on the previous checkout with the same files, and with --principles <case-id-to-text.json> for a
principles-only comparison. The output holds the case results, first and final verdicts, and all tool traces.
`;

export async function runProductionRound(argv: string[]) {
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
      principles: { type: "string" },
      "dispatch-read-socket": { type: "string" },
      "require-complete-dispatch": { type: "boolean", default: true },
    },
  });
  if (values.help) {
    console.log(HELP.trimEnd());
    return 0;
  }
  const { cases, labels, checkout, revision, cut, out, model, omp } = values;
  if (!cases || !labels || !checkout || !revision || !cut || !out || !model)
    throw new Error(HELP.trimEnd());
  const readDispatchAt = dispatchSocketReader(values["dispatch-read-socket"]);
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
  const { decisionEvidenceCut: evidenceCut } = await loadPacketBuilder(checkout, revision);
  const destination = await outDirectory(out);
  await mkdir(destination, { recursive: true, mode: 0o700 });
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
  const principlesText = values.principles ? await Bun.file(values.principles).text() : undefined;
  const principles = principlesText
    ? new Map(Object.entries(JSON.parse(principlesText)) as [string, string][])
    : null;
  if (
    principles &&
    (principles.size !== docket.length ||
      docket.some((item) => !principles.get(item.caseId)?.trim()))
  ) {
    throw new Error("The principles-only arm needs nonempty replacements on the same cohort");
  }
  const counts = { approvals: { before: 0, after: 0 }, questions: { before: 0, after: 0 } };
  const selected = docket.flatMap((input) => {
    const label = byCase.get(input.caseId);
    if (!label) throw new Error(`No label for ${input.caseId}`);
    const later = compareReplayTimes(label.answeredAt, cut) >= 0;
    counts[input.facts.item.kind][later ? "after" : "before"]++;
    return later ? [{ input, label }] : [];
  });
  const readings: Record<string, ProductionAttempt[]> = Object.fromEntries(
    selected.map(({ input }) => [input.caseId, []])
  );
  const faults: { caseId: string; kind: string; repeat: number; reason: string }[] = [];
  await pool(
    selected.flatMap((row) => Array.from({ length: k }, (_, repeat) => ({ ...row, repeat }))),
    concurrency,
    async ({ input, label, repeat }) => {
      const packet = principles ? { ...input, principles: principles.get(input.caseId) } : input;
      try {
        readings[input.caseId][repeat] = await runProductionAttempt(packet, {
          checkout,
          output: destination,
          model,
          omp,
          evidenceCut,
          readDispatchAt,
          requireCompleteDispatch: values["require-complete-dispatch"],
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
    JSON.stringify({ revision, model, cut, readings, faults }, null, 2),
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
        model,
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
      sampled: label.sampled,
      baselineAgreed,
      attempts,
    });
  }
  const report = {
    project: "INFRA",
    issue: "INFRA-2897",
    revision,
    cut,
    model,
    k,
    dispatchCoverage: {
      mode: "strict",
      source: readDispatchAt ? "sealed-tape-and-dated-dispatch" : "sealed-tape",
    },
    counts,
    cohort: createHash("sha256")
      .update(JSON.stringify([cut, inputs, privateLabels]))
      .digest("hex"),
    principles: principlesText ? createHash("sha256").update(principlesText).digest("hex") : null,
    measuredAt: new Date().toISOString(),
    readings,
    faults,
    registration: "unregistered",
    rounds: [
      ...(!incomplete.has("approvals")
        ? [scorePolicyRound(scored, "approvals", approvalMinimum)]
        : []),
      ...(!incomplete.has("questions")
        ? [scorePolicyRound(scored, "questions", questionMinimum)]
        : []),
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
  if (incomplete.size) console.error(`Incomplete kinds: ${[...incomplete].sort().join(", ")}`);
  return incomplete.size ? 2 : 0;
}

if (import.meta.main) {
  try {
    process.exitCode = await runProductionRound(Bun.argv.slice(2));
  } catch (error) {
    console.error(String(error));
    process.exitCode = 2;
  }
}
