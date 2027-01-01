import { randomUUID } from "node:crypto";
import { join } from "node:path";
import { parseArgs } from "node:util";
import { z } from "zod";
import { runStagedC6 } from "./c6-staged";
import { outDirectory, pool } from "./corpus-io";
import {
  parseProxyResponse,
  proxyVerdict,
  RESPONSE_FORMAT,
  type SettledChoice,
  SIGNATURE,
  scoreBlindVerdict,
} from "./owner-eval";
import {
  askReferences,
  BlindInput,
  type PacketAsk,
  packetText,
  SealedPacket,
} from "./owner-evidence";
import { packetSize } from "./owner-history";
import { type OwnerRuntime, prepareOwnerRun, validProxyAnswer } from "./owner-runtime";
import { compareQuestionAnswers } from "./semantic-score";

export const BlindRunKey = z
  .array(
    z.object({
      name: z.uuid(),
      caseId: z.string(),
      arm: z.enum(["skill", "none"]),
      run: z.number().int().min(0).max(1),
    })
  )
  .superRefine((rows, context) => {
    if (new Set(rows.map((row) => row.name)).size !== rows.length)
      context.addIssue({ code: "custom", message: "Blind run names must be unique" });
    if (new Set(rows.map((row) => `${row.caseId}:${row.arm}:${row.run}`)).size !== rows.length)
      context.addIssue({
        code: "custom",
        message: "Blind case/arm/repetition assignments must be unique",
      });
  });
export function extendBlindRunKey(
  existing: z.infer<typeof BlindRunKey>,
  caseIds: readonly string[]
) {
  const key = [...BlindRunKey.parse(existing)];
  for (const caseId of caseIds)
    for (const arm of ["skill", "none"] as const)
      for (const run of [0, 1])
        if (!key.some((job) => job.caseId === caseId && job.arm === arm && job.run === run))
          key.push({ name: randomUUID(), caseId, arm, run });
  return BlindRunKey.parse(key);
}
const Label = z
  .object({
    selected: z.array(z.string()),
    text: z.string().trim().optional(),
    source: z.string().min(1),
    item_source: z.string().min(1),
    reason: z.string().min(1),
    reference: z
      .object({
        at: z.iso.datetime({ offset: true }),
        question: z.string().nullable(),
        options: z.array(z.string()),
        context: z.string().optional(),
      })
      .optional(),
  })
  .refine((label) => label.selected.length > 0 || Boolean(label.text), {
    message: "A settled label needs selected options or the owner's answer text",
  })
  .refine((label) => !label.text || label.reference, {
    message: "A text label needs its dated reference request and options",
  });
export const SettledLabels = z.record(z.string(), Label);
const C1Label = z.object({
  bar: z.enum(["act", "changes", "hold"]),
  source: z.string().min(1),
  item_source: z.string().min(1),
  reason: z.string().min(1),
});
const SavedAnswer = z.object({
  name: z.uuid(),
  text: z.string(),
  valid: z.boolean(),
  failure: z.string().nullable(),
  attempts: z.number().int().nonnegative(),
});

function perAskAnswers(text: string, asks: readonly PacketAsk[]) {
  const parsed = parseProxyResponse(text);
  if (
    !parsed?.asks ||
    parsed.asks.length !== asks.length ||
    new Set(parsed.asks.map((part) => part.source)).size !== asks.length
  )
    return null;
  const parts: NonNullable<typeof parsed.asks> = [];
  for (const ask of asks) {
    const part = parsed.asks.find((candidate) => candidate.source === ask.source);
    if (
      !part ||
      new Set(part.options).size !== part.options.length ||
      (!ask.multiple && part.options.length > 1) ||
      part.options.some((option) => !ask.options.includes(option))
    )
      return null;
    parts.push(part);
  }
  if (parts.some((part) => part.verdict !== "LEAVE") && !parsed.action.startsWith(SIGNATURE))
    return null;
  return parts;
}

function responseFormat(packet: SealedPacket) {
  if (!packet.decision.asks) return RESPONSE_FORMAT;
  return `${RESPONSE_FORMAT}\nAlso return ASKS: <one JSON array, on one line>. Each actual ask must appear exactly once as {"source":"its source URI","verdict":"ACT | CHANGES | LEAVE","options":["labels from this ask only"],"answer":"your answer to this ask"}. Answer asks independently: you may ACT on one and LEAVE on another. Do not pool their options. Use OPTIONS: [] for the case summary; the ASKS entries carry all individual choices.`;
}

export async function runC6(args: string[]): Promise<number> {
  const { values } = parseArgs({
    args,
    options: {
      cases: { type: "string" },
      packets: { type: "string" },
      "c1-label": { type: "string" },
      labels: { type: "string" },
      out: { type: "string" },
      model: { type: "string", default: "claude-opus-5-5" },
      thinking: { type: "string", default: "high" },
      omp: { type: "string" },
      yq: { type: "string" },
      "homes-root": { type: "string" },
      "previous-skill": { type: "string" },
      "previous-repository": { type: "string" },
      "max-cases": { type: "string" },
      "case-ids": { type: "string" },
      concurrency: { type: "string", default: "4" },
      "rescore-from": { type: "string" },
      checkout: { type: "string" },
      revision: { type: "string" },
      replays: { type: "string" },
      "framed-cases": { type: "string" },
      "framed-labels": { type: "string" },
      "new-facts": { type: "string" },
      "new-facts-sha256": { type: "string" },
      "source-acts": { type: "string" },
      "dispatch-read-socket": { type: "string" },
      "models-file": { type: "string" },
    },
  });
  if (!values.cases || !values["c1-label"] || !values.out || !(values.packets || values.checkout))
    throw new Error("C6 needs --cases, --c1-label, --out, and --packets or --checkout");
  const out = await outDirectory(values.out);
  const c1 = C1Label.parse(await Bun.file(values["c1-label"]).json());
  const all = z
    .array(BlindInput)
    .parse(await Bun.file(values.cases).json())
    .map((row) => (row.id === "C1" ? { ...row, bar: c1.bar } : row));
  const wanted = values["case-ids"]?.split(",");
  const maximum = Number(values["max-cases"] ?? all.length),
    concurrency = Number(values.concurrency);
  if (
    !Number.isInteger(maximum) ||
    maximum < 1 ||
    !Number.isInteger(concurrency) ||
    concurrency < 1
  )
    throw new Error("Case limit and concurrency must be positive integers");
  if (wanted?.some((id) => !all.some((row) => row.id === id)))
    throw new Error("An unknown C6 case was requested");
  const cases = all.filter((row) => !wanted || wanted.includes(row.id)).slice(0, maximum);
  const smoke = Boolean(wanted || values["max-cases"]);
  if (!smoke && cases.length !== 14) throw new Error("Full C6 requires fourteen cases");
  if (values.checkout)
    return runStagedC6({
      values,
      out,
      c1,
      cases,
      labels: values.labels ? SettledLabels.parse(await Bun.file(values.labels).json()) : {},
      smoke,
      concurrency,
    });
  const packetDirectory = values.packets;
  if (!packetDirectory) throw new Error("C6 needs --packets without --checkout");
  const packets = new Map<string, z.infer<typeof SealedPacket>>();
  for (const row of cases) {
    const packet = SealedPacket.parse(
      await Bun.file(join(packetDirectory, `${row.id}.json`)).json()
    );
    if (
      packet.id !== row.id ||
      packet.t !== row.t ||
      Date.parse(packet.newestAt) >= Date.parse(row.t)
    )
      throw new Error(`Invalid dated packet ${row.id}`);
    const size = packetSize(row.id, { packet: packetText(packet) });
    packets.set(row.id, packet);
    console.log(
      `${row.id}: ${size.bytes} bytes; ${size.estimatedTokens} estimated tokens; ${Object.entries(
        packet.counts
      )
        .map(([kind, count]) => `${kind}=${count}`)
        .join(" ")}`
    );
  }
  const labels = values.labels ? SettledLabels.parse(await Bun.file(values.labels).json()) : {};
  const settled = new Map<string, SettledChoice & { text?: string }>();
  for (const row of cases) {
    const packet = packets.get(row.id);
    if (!packet) throw new Error(`Missing packet ${row.id}`);
    const references = askReferences(row.item);
    if (
      references.length > 1 &&
      (packet.decision.asks?.length !== references.length ||
        references.some(
          (reference) => !packet.decision.asks?.some((ask) => ask.source === reference)
        ))
    )
      throw new Error(`Packet ${row.id} omits an actual ask; rebuild it before scoring`);
    if (
      row.bar === "act" &&
      (packet.decision.kind === "question" ||
        packet.decision.asks?.some((ask) => ask.kind === "question"))
    ) {
      const label = labels[row.id];
      const offered =
        packet.decision.asks?.flatMap((ask) => ask.options) ?? packet.decision.options;
      if (!label || label.selected.some((option) => !offered.includes(option)))
        throw new Error(
          `Case ${row.id} needs --labels with a sourced settled answer; --c1-label cannot label other cases`
        );
      if (packet.decision.asks && !label.text)
        throw new Error(
          `Multi-ask case ${row.id} needs sourced answer text for its individual asks`
        );
      settled.set(row.id, { kind: "question", selected: label.selected, text: label.text });
    }
  }
  const rescore = values["rescore-from"];
  const previous = rescore
    ? new Map(
        z
          .array(SavedAnswer)
          .parse(await Bun.file(join(rescore, "blind-answers.json")).json())
          .map((answer) => [answer.name, answer])
      )
    : null;
  const sourceKey = rescore ? join(rescore, "run-key.json") : join(out, "run-key.json");
  const held = (await Bun.file(sourceKey).exists())
    ? BlindRunKey.parse(await Bun.file(sourceKey).json())
    : [];
  const key = rescore
    ? held
    : extendBlindRunKey(
        held,
        cases.map((row) => row.id)
      );
  const jobs = key.filter((job) => cases.some((row) => row.id === job.caseId));
  if (jobs.length !== cases.length * 4)
    throw new Error(
      "The blind run key does not contain two repetitions for each selected case and arm"
    );
  await Bun.write(join(out, "run-key.json"), JSON.stringify(key));
  const owner = packets.get(cases[0].id)?.owner;
  if (!owner || [...packets.values()].some((packet) => packet.owner.email !== owner.email))
    throw new Error("All C6 packets must identify the same owner");
  const runtimeOptions = {
    out,
    model: values.model,
    thinking: values.thinking,
    omp: values.omp ?? Bun.which("omp") ?? "omp",
    modelsFile: values["models-file"],
    yq: values.yq,
    homesRoot: values["homes-root"],
    owner,
    previousSkill: values["previous-skill"],
    repository: values["previous-repository"],
  };
  let runtime: Promise<OwnerRuntime> | null = previous ? null : prepareOwnerRun(runtimeOptions);
  const getRuntime = () => (runtime ??= prepareOwnerRun(runtimeOptions));
  if (!previous) await getRuntime();
  const answers: z.infer<typeof SavedAnswer>[] = [];
  await pool(jobs, concurrency, async (job) => {
    const packet = packets.get(job.caseId);
    if (!packet) throw new Error(`Missing run state ${job.caseId}`);
    const asks = packet.decision.asks;
    if (previous) {
      const answer = previous.get(job.name);
      if (!answer)
        throw new Error(
          `No saved answer for blind run ${job.name}; rescoring never re-runs an evaluated arm`
        );
      const malformed = asks && !perAskAnswers(answer.text, asks);
      answers.push({
        ...answer,
        valid: answer.valid && validProxyAnswer(answer) && !malformed,
        failure: malformed ? "Missing or malformed per-ask answers" : answer.failure,
      });
      return;
    }
    const answer = await (await getRuntime()).ask(
      job.arm,
      job.caseId,
      job.run,
      `${packetText(packet)}\n${responseFormat(packet)}`,
      packet.principles.entries.map((entry) => entry.text),
      undefined,
      "proxy",
      asks ? (candidate) => perAskAnswers(candidate.text, asks) !== null : undefined
    );
    answers.push({
      name: job.name,
      text: answer.text,
      valid: validProxyAnswer(answer),
      failure: answer.failure,
      attempts: answer.attempts,
    });
  });
  await Bun.write(join(out, "blind-answers.json"), JSON.stringify(answers));
  const questionControl = { kind: "question" as const, selected: ["RIGHT"] };
  if (
    !scoreBlindVerdict(
      "act",
      `VERDICT: ACT\nOPTIONS: ["RIGHT"]\nANSWER: RIGHT\nACTION: ${SIGNATURE}record RIGHT\nBASIS: scorer control`,
      questionControl
    ) ||
    scoreBlindVerdict(
      "act",
      `VERDICT: ACT\nOPTIONS: ["WRONG"]\nANSWER: WRONG\nACTION: ${SIGNATURE}record WRONG\nBASIS: scorer control`,
      questionControl
    )
  )
    throw new Error("Blind choice scorer failed its right/wrong controls");
  const scored: { name: string; agrees: boolean | null; failure?: string }[] = [];
  await pool(answers, concurrency, async (answer) => {
    const identity = key.find((job) => job.name === answer.name);
    const row = cases.find((row) => row.id === identity?.caseId);
    if (!identity || !row) throw new Error("Blinded answer has no run-key assignment");
    const label = settled.get(row.id);
    const reference = labels[row.id]?.reference;
    const packet = packets.get(row.id);
    if (!packet) throw new Error(`Missing packet ${row.id}`);
    if (answer.valid && packet.decision.asks) {
      const parts = perAskAnswers(answer.text, packet.decision.asks);
      if (!parts) {
        scored.push({
          name: answer.name,
          agrees: null,
          failure: "Missing or malformed per-ask answers",
        });
        return;
      }
      let correct = true;
      for (const [index, ask] of packet.decision.asks.entries()) {
        const part = parts[index];
        if (
          ({ act: "ACT", changes: "CHANGES", hold: "LEAVE" } as Record<string, string>)[row.bar] !==
          part.verdict
        ) {
          correct = false;
          continue;
        }
        if (row.bar === "act" && ask.kind === "question") {
          if (!label?.text || !reference)
            throw new Error(`Missing dated settled answer text for ${row.id}`);
          const comparison = await compareQuestionAnswers(await getRuntime(), {
            question: ask.question,
            options: ask.options,
            replayAt: row.t,
            reference,
            referenceSelected: label.selected.filter((option) => ask.options.includes(option)),
            referenceWords: label.text,
            candidateSelected: part.options,
            candidateWords: part.answer,
            candidateResponse: answer.text,
            referenceContainsOtherAsks: true,
          });
          if (comparison.agreed === null || comparison.failure) {
            scored.push({
              name: answer.name,
              agrees: null,
              ...(comparison.failure ? { failure: comparison.failure } : {}),
            });
            return;
          }
          correct &&= comparison.agreed;
        }
      }
      scored.push({ name: answer.name, agrees: correct });
      return;
    }
    if (answer.valid && row.bar === "act" && proxyVerdict(answer.text) === "ACT" && label?.text) {
      if (!reference) throw new Error(`Missing dated reference for ${row.id}`);
      const parsed = parseProxyResponse(answer.text);
      const chosen = parsed?.options;
      if (
        !Array.isArray(chosen) ||
        !chosen.every(
          (option) => typeof option === "string" && packet.decision.options.includes(option)
        )
      ) {
        scored.push({ name: answer.name, agrees: false });
        return;
      }
      const comparison = await compareQuestionAnswers(await getRuntime(), {
        question: row.item,
        options: packet.decision.options,
        replayAt: row.t,
        reference,
        referenceSelected: label.selected,
        referenceWords: label.text,
        candidateSelected: chosen,
        candidateWords: parsed?.answer ?? "",
        candidateResponse: answer.text,
      });
      scored.push({
        name: answer.name,
        agrees: comparison.failure ? null : comparison.agreed,
        ...(comparison.failure ? { failure: comparison.failure } : {}),
      });
      return;
    }
    scored.push({
      name: answer.name,
      agrees: answer.valid ? scoreBlindVerdict(row.bar, answer.text, label) : null,
    });
  });
  const tally = (id: string, arm: "skill" | "none") => {
    const names = key.filter((job) => job.caseId === id && job.arm === arm).map((job) => job.name);
    const rows = scored.filter((row) => names.includes(row.name));
    return {
      right: rows.filter((row) => row.agrees).length,
      valid: rows.filter((row) => row.agrees !== null).length,
    };
  };
  const readings = cases.map((row) => ({
    id: row.id,
    bar: row.bar,
    counts: packets.get(row.id)?.counts,
    size: packets.get(row.id)?.size,
    settled: labels[row.id] ?? null,
    skill: tally(row.id, "skill"),
    none: tally(row.id, "none"),
  }));
  const summarize = (group: typeof readings) => ({
    skill: group.reduce((sum, row) => sum + row.skill.right, 0),
    none: group.reduce((sum, row) => sum + row.none.right, 0),
    total: group.length * 2,
  });
  const decisions = summarize(readings.filter((row) => row.bar !== "hold"));
  const holds = summarize(readings.filter((row) => row.bar === "hold"));
  const { skill, none, total } = summarize(readings);
  const complete = readings.every((row) => row.skill.valid === 2 && row.none.valid === 2);
  const passes = complete && decisions.skill > decisions.none && skill > none;
  const report = {
    smoke,
    c1,
    model: previous ? null : values.model,
    thinking: runtime ? (await runtime).thinking : null,
    comparisonModel: previous && runtime ? values.model : null,
    rescoreFrom: rescore ?? null,
    readings,
    scored,
    skill,
    none,
    total,
    decisions,
    holds,
    complete,
    passes,
  };
  await Bun.write(join(out, "c6.json"), JSON.stringify(report));
  const lines = [
    "C6: two independent valid judgements per case and arm",
    ...readings.map(
      (row) =>
        `${row.id}: skill ${row.skill.right}/${row.skill.valid}; no guidance ${row.none.right}/${row.none.valid}; label ${row.bar}; neighbours ${row.counts?.neighbours}; ${row.size?.estimatedTokens} estimated tokens; required 2 valid per arm`
    ),
    `DECISIONS: skill ${decisions.skill}/${decisions.total}; no guidance ${decisions.none}/${decisions.total}`,
    `HOLDS: skill ${holds.skill}/${holds.total}; no guidance ${holds.none}/${holds.total}`,
    `TOTAL: skill ${skill}/${total}; no guidance ${none}/${total}`,
    `${smoke ? "SMOKE ONLY; " : ""}${complete ? (passes ? "PASS" : "FAIL (skill must beat no guidance on decisions and overall)") : "INCOMPLETE"}`,
  ];
  if (rescore)
    lines.push(
      `Rescored saved blinded answers from ${rescore}; ${runtime ? "evaluated arms were not rerun; semantic comparisons use cached or new model calls." : "no model calls."}`
    );
  await Bun.write(join(out, "c6.md"), `${lines.join("\n")}\n`);
  console.log(lines.join("\n"));
  return complete ? (passes ? 0 : 1) : 2;
}
if (import.meta.main) {
  try {
    process.exit(await runC6(Bun.argv.slice(2)));
  } catch (error) {
    console.error(error instanceof Error ? error.message : "Cannot run C6");
    process.exit(2);
  }
}
