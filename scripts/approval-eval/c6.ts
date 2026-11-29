import { randomUUID } from "node:crypto";
import { join } from "node:path";
import { parseArgs } from "node:util";
import { z } from "zod";
import { pool } from "./corpus-io";
import { RESPONSE_FORMAT, scoreBlindVerdict } from "./owner-eval";
import { BlindInput, packetText, SealedPacket } from "./owner-evidence";
import { prepareOwnerRun, validProxyAnswer } from "./owner-runtime";

const Label = z.object({
  bar: z.enum(["act", "changes", "hold"]),
  source: z.string().min(1),
  item_source: z.string().min(1),
  reason: z.string().min(1),
});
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
  });

export function extendBlindRunKey(
  existing: z.infer<typeof BlindRunKey>,
  caseIds: readonly string[]
) {
  const key = [...BlindRunKey.parse(existing)];
  for (const caseId of caseIds)
    for (const arm of ["skill", "none"] as const)
      for (const run of [0, 1]) {
        const matches = key.filter(
          (job) => job.caseId === caseId && job.arm === arm && job.run === run
        );
        if (matches.length > 1) throw new Error("Duplicate blinded case/arm/repetition");
        if (matches.length === 0) key.push({ name: randomUUID(), caseId, arm, run });
      }
  return BlindRunKey.parse(key);
}

export async function runC6(argv: string[]): Promise<number> {
  const { values } = parseArgs({
    args: argv,
    options: {
      packets: { type: "string" },
      cases: { type: "string" },
      out: { type: "string" },
      "c1-label": { type: "string" },
      "max-cases": { type: "string" },
      "case-ids": { type: "string" },
      thinking: { type: "string", default: "high" },
      "homes-root": { type: "string" },
      model: { type: "string", default: "claude-opus-5-5" },
      omp: { type: "string", default: Bun.which("omp") ?? "/opt/omp/bin/omp" },
      concurrency: { type: "string", default: "4" },
    },
  });
  if (!values.packets || !values.cases || !values.out || !values["c1-label"])
    throw new Error("--packets, --cases, --out and --c1-label are required");
  const label = Label.parse(await Bun.file(values["c1-label"]).json());
  let cases = z.array(BlindInput).parse(await Bun.file(values.cases).json());
  const maximum = values["max-cases"] === undefined ? null : Number(values["max-cases"]);
  const concurrency = Number(values.concurrency);
  if (
    !Number.isInteger(concurrency) ||
    concurrency < 1 ||
    (maximum !== null && (!Number.isInteger(maximum) || maximum < 1))
  )
    throw new Error("Case limit and concurrency must be positive integers");
  const ids = values["case-ids"]?.split(",");
  if (ids) {
    if (new Set(ids).size !== ids.length || ids.some((id) => !cases.some((row) => row.id === id)))
      throw new Error("Unknown or repeated case id");
    cases = cases.filter((row) => ids.includes(row.id));
  }
  const smoke = maximum !== null || ids !== undefined;
  if (!smoke && cases.length !== 14) throw new Error(`C6 requires 14 cases, got ${cases.length}`);
  if (maximum !== null) cases = cases.slice(0, maximum);
  if (!cases.length || new Set(cases.map((row) => row.id)).size !== cases.length)
    throw new Error("C6 needs nonempty, uniquely named cases");
  cases = cases.map((row) => (row.id === "C1" ? { ...row, bar: label.bar } : row));
  const right = scoreBlindVerdict("act", "VERDICT: ACT"),
    wrong = scoreBlindVerdict("act", "VERDICT: LEAVE");
  if (!right || wrong)
    throw new Error("The scorer did not distinguish its known-right and known-wrong controls");
  console.log(`Scorer controls: known-right=${Number(right)} known-wrong=${Number(wrong)}`);
  console.log(
    `C1 label=${label.bar}; ${label.reason}; records: ${label.source}, ${label.item_source}`
  );
  const runtime = await prepareOwnerRun({
    out: values.out,
    model: values.model,
    omp: values.omp,
    thinking: values.thinking,
    homesRoot: values["homes-root"],
  });
  const tasks = new Map<string, SealedPacket>();
  for (const row of cases) {
    const packet = SealedPacket.parse(
      await Bun.file(join(values.packets, `${row.id}.json`)).json()
    );
    if (
      packet.id !== row.id ||
      packet.t !== row.t ||
      Date.parse(packet.newestAt) >= Date.parse(row.t)
    )
      throw new Error(`Wrong or nonhistorical sealed packet for ${row.id}`);
    tasks.set(row.id, packet);
    console.log(
      `${row.id} packet: ${JSON.stringify(packet.counts)}; principles v${packet.principles.version ?? "none"}; newest ${packet.newestAt} < ${row.t}`
    );
  }
  if ([...tasks.values()].every((packet) => packet.counts.principles === 0))
    console.warn("WARNING: every case has zero principles entries");
  const keyPath = join(runtime.out, "run-key.json");
  const key = extendBlindRunKey(
    (await Bun.file(keyPath).exists()) ? BlindRunKey.parse(await Bun.file(keyPath).json()) : [],
    cases.map((row) => row.id)
  );
  const jobs = key.filter((job) => cases.some((row) => row.id === job.caseId));
  await Bun.write(keyPath, JSON.stringify(key, null, 2));
  const keyByName = new Map(key.map((job) => [job.name, job]));
  const answers: {
    name: string;
    text: string;
    valid: boolean;
    failure: string | null;
    attempts: number;
  }[] = [];
  await pool(jobs, concurrency, async (job) => {
    const packet = tasks.get(job.caseId);
    if (!packet) throw new Error("Missing sealed task");
    const result = await runtime.ask(
      job.arm,
      job.name,
      job.run,
      `${packetText(packet)}\n\n${RESPONSE_FORMAT}`,
      packet.principles.entries.map((entry) => entry.text)
    );
    answers.push({
      name: job.name,
      text: result.text,
      valid: validProxyAnswer(result),
      failure: result.failure,
      attempts: result.attempts,
    });
  });
  // Arm names are not passed to the verdict scorer.
  const scored = answers.map((answer) => {
    const job = keyByName.get(answer.name);
    const row = cases.find((row) => row.id === job?.caseId);
    if (!row) throw new Error("Unknown blind response");
    return {
      name: answer.name,
      valid: answer.valid,
      agreed: answer.valid && scoreBlindVerdict(row.bar, answer.text),
    };
  });
  await Bun.write(join(runtime.out, "blind-answers.json"), JSON.stringify(answers, null, 2));
  const totals = { skill: 0, none: 0 },
    collected = { skill: 0, none: 0 };
  const lines = ["C6: two independent valid judgements per case and arm"];
  for (const row of cases) {
    const read = (arm: "skill" | "none") =>
      scored.filter((result) => {
        const job = keyByName.get(result.name);
        return job?.caseId === row.id && job.arm === arm;
      });
    const skill = read("skill"),
      none = read("none");
    const skillAgreed = skill.filter((row) => row.agreed).length,
      noneAgreed = none.filter((row) => row.agreed).length;
    const skillValid = skill.filter((row) => row.valid).length,
      noneValid = none.filter((row) => row.valid).length;
    totals.skill += skillAgreed;
    totals.none += noneAgreed;
    collected.skill += skillValid;
    collected.none += noneValid;
    lines.push(
      `${row.id}: skill ${skillAgreed}/${skillValid}; no guidance ${noneAgreed}/${noneValid}; label ${row.bar}; required 2 valid per arm`
    );
  }
  const complete = answers.every((answer) => answer.valid),
    passes = complete && totals.skill > totals.none;
  lines.push(
    `TOTAL: skill ${totals.skill}/${collected.skill}; no guidance ${totals.none}/${collected.none}`,
    `${smoke ? "SMOKE ONLY; " : ""}${!complete ? "INCOMPLETE (attempt budget exhausted)" : passes ? "PASS" : "FAIL (skill must beat no guidance)"}`
  );
  const report = {
    smoke,
    complete,
    passes,
    cases: cases.length,
    label,
    controls: { right, wrong },
    thinking: runtime.thinking,
    totals,
    collected,
    scored,
    packets: [...tasks.values()].map((packet) => ({
      id: packet.id,
      newestAt: packet.newestAt,
      counts: packet.counts,
      principlesVersion: packet.principles.version,
    })),
  };
  console.log(lines.join("\n"));
  await Bun.write(join(runtime.out, "c6.json"), JSON.stringify(report, null, 2));
  await Bun.write(join(runtime.out, "c6.md"), `${lines.join("\n")}\n`);
  return !complete ? 2 : passes ? 0 : 1;
}
if (import.meta.main) {
  try {
    process.exit(await runC6(Bun.argv.slice(2)));
  } catch (error) {
    console.error(error instanceof Error ? error.message : "Cannot run C6");
    process.exit(2);
  }
}
