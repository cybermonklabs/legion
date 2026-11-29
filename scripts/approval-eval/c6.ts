import { randomUUID } from "node:crypto";
import { join } from "node:path";
import { parseArgs } from "node:util";
import { z } from "zod";
import { blindPacket, datedPrinciples, scoreBlindVerdict } from "./owner-eval";
import { prepareOwnerRun, validProxyAnswer } from "./owner-runtime";
import { pool } from "./corpus-io";

const Case = z.object({ id: z.string(), t: z.iso.datetime({ offset: true }), item: z.string(), bar: z.enum(["act", "changes", "hold"]), settled_by: z.string() });
const Label = z.object({ bar: z.enum(["act", "changes", "hold"]), source: z.string().min(1), item_source: z.string().min(1), reason: z.string().min(1) });
const Key = z.array(z.object({ name: z.string(), caseId: z.string(), arm: z.enum(["skill", "none"]), run: z.number().int().min(0).max(1) }));

export async function runC6(argv: string[]): Promise<number> {
  const { values } = parseArgs({ args: argv, options: {
    packets: { type: "string" }, out: { type: "string" }, "c1-label": { type: "string" }, principles: { type: "string" }, "max-cases": { type: "string" },
    model: { type: "string", default: "claude-opus-5-5" }, omp: { type: "string", default: Bun.which("omp") ?? "/opt/omp/bin/omp" }, concurrency: { type: "string", default: "4" },
  }});
  if (!values.packets || !values.out || !values["c1-label"]) throw new Error("--packets, --out and --c1-label are required; C1 must be settled before scoring");
  const label = Label.parse(await Bun.file(values["c1-label"]).json());
  let cases = z.array(Case).parse(await Bun.file(join(values.packets, "cases.json")).json());
  const maximum = values["max-cases"] === undefined ? null : Number(values["max-cases"]);
  const concurrency = Number(values.concurrency);
  if (!Number.isInteger(concurrency) || concurrency < 1 || maximum !== null && (!Number.isInteger(maximum) || maximum < 1)) throw new Error("Case limit and concurrency must be positive integers");
  if (maximum === null && cases.length !== 14) throw new Error(`C6 requires 14 cases, got ${cases.length}`);
  if (maximum !== null) cases = cases.slice(0, maximum);
  if (cases.length === 0 || new Set(cases.map(c => c.id)).size !== cases.length) throw new Error("C6 needs nonempty, uniquely named cases");
  cases = cases.map(c => c.id === "C1" ? { ...c, bar: label.bar } : c);
  const right = scoreBlindVerdict("act", "VERDICT: ACT"), wrong = scoreBlindVerdict("act", "VERDICT: LEAVE");
  if (!right || wrong) throw new Error("The same scorer did not distinguish known-right and known-wrong controls");
  console.log(`Scorer controls: known-right=${Number(right)} known-wrong=${Number(wrong)}`);
  console.log(`C1 label=${label.bar}; ${label.reason}; records: ${label.source}, ${label.item_source}`);
  const runtime = await prepareOwnerRun({ out: values.out, model: values.model, omp: values.omp });
  const keyPath = join(runtime.out, "run-key.json");
  const key = await Bun.file(keyPath).exists() ? Key.parse(await Bun.file(keyPath).json()) : cases.flatMap(c => (["skill", "none"] as const).flatMap(arm => [0, 1].map(run => ({ name: randomUUID(), caseId: c.id, arm, run }))));
  const expected = cases.length * 4;
  if (key.length !== expected || cases.some(c => (["skill", "none"] as const).some(arm => [0, 1].some(run => key.filter(k => k.caseId === c.id && k.arm === arm && k.run === run).length !== 1)))) throw new Error("Existing blind run key names different cases or repetitions; choose another --out");
  await Bun.write(keyPath, JSON.stringify(key, null, 2));
  const rawPrinciples = values.principles ? await Bun.file(values.principles).text() : "";
  const tasks = cases.map(c => ({ caseId: c.id, packet: blindPacket(c), principles: datedPrinciples(rawPrinciples, c.t) }));
  await Bun.write(join(runtime.out, "tasks.json"), JSON.stringify(tasks, null, 2));
  const answers: { name: string; text: string; valid: boolean; failure: string | null }[] = [];
  await pool(key, concurrency, async job => {
    const task = tasks.find(t => t.caseId === job.caseId)!;
    const result = await runtime.ask(job.arm, job.name, job.run, task.packet, task.principles);
    answers.push({ name: job.name, text: result.text, valid: validProxyAnswer(result), failure: result.failure });
  });
  // This scorer sees a random run name and the verdict only, never the skill/none arm.
  const scored = answers.map(a => {
    const job = key.find(k => k.name === a.name)!;
    const bar = cases.find(c => c.id === job.caseId)!.bar;
    return { name: a.name, agreed: a.valid && scoreBlindVerdict(bar, a.text) };
  });
  await Bun.write(join(runtime.out, "blind-answers.json"), JSON.stringify(answers, null, 2));
  const totals = { skill: 0, none: 0 };
  const lines = ["C6: two independent judgements per case and arm"];
  for (const c of cases) {
    const read = (arm: "skill" | "none") => scored.filter(s => { const k = key.find(k => k.name === s.name)!; return k.caseId === c.id && k.arm === arm && s.agreed; }).length;
    const skill = read("skill"), none = read("none");
    totals.skill += skill; totals.none += none;
    lines.push(`${c.id}: skill ${skill}/2; no guidance ${none}/2; label ${c.bar}`);
  }
  const passes = totals.skill > totals.none && answers.every(a => a.valid);
  const report = { smoke: maximum !== null, passes, cases: cases.length, label, controls: { right, wrong }, totals, scored };
  lines.push(`TOTAL: skill ${totals.skill}/${cases.length * 2}; no guidance ${totals.none}/${cases.length * 2}`, `${maximum !== null ? "SMOKE ONLY; " : ""}${passes ? "PASS" : "FAIL"} (skill must beat no guidance)`);
  console.log(lines.join("\n"));
  await Bun.write(join(runtime.out, "c6.json"), JSON.stringify(report, null, 2));
  await Bun.write(join(runtime.out, "c6.md"), lines.join("\n") + "\n");
  return passes ? 0 : 1;
}
if (import.meta.main) { try { process.exit(await runC6(Bun.argv.slice(2))); } catch (error) { console.error(error instanceof Error ? error.message : "Cannot run C6"); process.exit(2); } }
