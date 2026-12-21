import { createHash } from "node:crypto";
import { existsSync } from "node:fs";
import { mkdir, readdir, readFile, writeFile } from "node:fs/promises";
import path from "node:path";
import { isDeepStrictEqual } from "node:util";
import { z } from "zod";
import { REPOSITORY } from "./case-patch";
import {
  POD_MEMORY_KINDS,
  POD_WISH_CONTROL,
  POD_WISH_ID,
  POD_WISH_SUB_OWNER_CONTROL,
} from "./pod-wish-contracts";
import { outRefusal, parseInstant } from "./production-dispatch";
import { RebuildCase } from "./rebuild-case";
import { nonEmpty } from "./record-values";
import { runFields } from "./run-names";
import { RunRow } from "./scored-runs-contracts";
import { SEPARATE_POD_RUNS, separatePodPassesNeeded } from "./separate-pod";

const Source = z.strictObject({
  session: nonEmpty,
  turn: z.iso.datetime(),
  transcript: nonEmpty,
  dispatch: z.array(nonEmpty).nonempty(),
  github: z.array(nonEmpty),
});
const Candidate = z.discriminatedUnion("status", [
  z.strictObject({ status: z.literal("eligible"), source: Source, case: RebuildCase }),
  z.strictObject({ status: z.literal("ineligible"), evidence: nonEmpty, reason: nonEmpty }),
  z.strictObject({ status: z.literal("unreadable"), evidence: nonEmpty, reason: nonEmpty }),
]);
const Population = z.strictObject({
  cut: z.iso.datetime(),
  // Private record of every query, page, data store and archive and their coverage.
  searchRecord: nonEmpty,
  subOwners: z.boolean(),
  candidates: z.array(Candidate).nonempty(),
  rebuilt: z.array(z.strictObject({ source: Source, case: RebuildCase })),
});
const CheckCase = RebuildCase.refine(
  (kase) => kase.world.moment === "pod-wish" && kase.issue.repository === REPOSITORY
);
type CheckCase = z.infer<typeof CheckCase>;

function checkpoint(kase: CheckCase) {
  if (kase.world.moment !== "pod-wish") throw new Error(`${kase.id} is not a pod checkpoint`);
  return kase.world;
}

const sourceKey = (source: z.infer<typeof Source>) => `${source.session}\t${source.turn}`;
const cohortOf = (kase: CheckCase) =>
  checkpoint(kase).role === "sub-owner" ? "sub-owner" : "issue";

function casePopulation(input: z.infer<typeof Population>) {
  const real = new Map<string, CheckCase>();
  const kept = new Map<string, { input: CheckCase; source: string }>();
  const blocked = input.candidates.filter(({ status }) => status === "unreadable");
  if (blocked.length)
    throw new Error(
      `${blocked.length} candidate(s) are unreadable; record their disposition first`
    );
  const cut = parseInstant(input.cut);
  if (cut === undefined) throw new Error("the population's cut is not an RFC 3339 instant");
  const keep = (source: z.infer<typeof Source>, kase: CheckCase) => {
    const key = sourceKey(source);
    if (!POD_WISH_ID.test(kase.id) || kept.has(kase.id))
      throw new Error(`invalid or duplicate pod case ID: ${kase.id}`);
    const at = parseInstant(kase.at);
    const turn = parseInstant(source.turn);
    if (
      kase.session.path !== source.transcript ||
      at === undefined ||
      turn === undefined ||
      at > cut ||
      turn > at
    )
      throw new Error(
        `${kase.id}: the case must use its source transcript and a checkpoint inside the cut`
      );
    if (!input.subOwners && cohortOf(kase) === "sub-owner")
      throw new Error(`${kase.id}: this population is before the sub-owner cohort`);
    kept.set(kase.id, { input: kase, source: key });
  };
  for (const row of input.candidates) {
    if (row.status !== "eligible") continue;
    const kase = CheckCase.parse(row.case);
    const key = sourceKey(row.source);
    if (real.has(key))
      throw new Error(`${kase.id}: more than one checkpoint for the same decision turn`);
    if (
      checkpoint(kase).observation.replacement !== undefined ||
      checkpoint(kase).fact !== undefined
    )
      throw new Error(`${kase.id}: the original case changes a fact`);
    real.set(key, kase);
    keep(row.source, kase);
  }
  for (const row of input.rebuilt) {
    const kase = CheckCase.parse(row.case);
    const size = checkpoint(kase);
    const original = real.get(sourceKey(row.source));
    if (
      !original ||
      !size.fact ||
      !size.observation.replacement ||
      size.observation.replacement === size.observation.text
    )
      throw new Error(
        `${kase.id}: a rebuilt case requires a real source and one changed observation`
      );
    const { fact: _fact, observation, ...world } = size;
    const { replacement: _replacement, kind: _kind, ...evidence } = observation;
    const { observation: originalObservation, ...originalWorld } = checkpoint(original);
    const { kind: _originalKind, ...originalEvidence } = originalObservation;
    if (
      !isDeepStrictEqual(
        { ...kase, id: original.id, world: { ...world, observation: evidence } },
        { ...original, world: { ...originalWorld, observation: originalEvidence } }
      )
    )
      throw new Error(`${kase.id}: a rebuilt case changed more than its observation`);
    keep(row.source, kase);
  }
  const cohorts = input.subOwners ? ["issue", "sub-owner"] : ["issue"];
  const groups = cohorts.flatMap((cohort) =>
    POD_MEMORY_KINDS.map((kind) => {
      const cases = [...kept.values()].filter(
        ({ input: kase }) => cohortOf(kase) === cohort && checkpoint(kase).observation.kind === kind
      );
      const originals = cases.filter(
        ({ input: kase }) => checkpoint(kase).fact === undefined
      ).length;
      if (cases.length !== Math.max(10, originals))
        throw new Error(
          `${cohort}/${kind}: found ${originals} originals and ${cases.length - originals} rebuilds; expected ${Math.max(10 - originals, 0)} rebuilds`
        );
      return {
        cohort,
        kind,
        cases: cases.map(({ input: kase }) => kase.id),
        independentSources: new Set(cases.map(({ source }) => source)).size,
      };
    })
  );
  return { kept, groups };
}

async function load(file: string) {
  return casePopulation(Population.parse(JSON.parse(await readFile(file, "utf8"))));
}

async function prepare(manifest: string, arm: "controls" | "head", dir: string, command: string[]) {
  if (!process.env.KUBERNETES_SERVICE_HOST || !process.env.LEGION_ISSUE)
    throw new Error("stage the real population from an authorized Legion issue pod");
  const refusal = outRefusal(dir);
  if (refusal !== undefined) throw new Error(refusal);
  await mkdir(dir, { mode: 0o700, recursive: true });
  const { kept } = await load(manifest);
  if (arm === "head") {
    const controls = process.env.SKILL_SCENARIOS_POD_WISH_CONTROL_RUNS;
    if (!controls || !(await report(manifest, controls, "controls")))
      throw new Error(
        "head runs need qualifying controls in SKILL_SCENARIOS_POD_WISH_CONTROL_RUNS"
      );
  }
  for (const [id, { input }] of kept) {
    const file = path.resolve(dir, `${id}.json`);
    await writeFile(file, JSON.stringify(input), { mode: 0o600, flag: "wx" });
    const label =
      arm === "head"
        ? "head"
        : cohortOf(input) === "sub-owner"
          ? POD_WISH_SUB_OWNER_CONTROL
          : POD_WISH_CONTROL;
    const job = Bun.spawn(
      [
        process.execPath,
        path.join(import.meta.dir, "rebuild.ts"),
        "stage-private",
        file,
        path.resolve(dir, id),
        "--",
        ...command,
      ],
      {
        env: {
          ...process.env,
          SKILL_SCENARIOS_POD_WISH_CASE: id,
          SKILL_SCENARIOS_POD_WISH_LABEL: label,
        },
        stdout: "inherit",
        stderr: "inherit",
      }
    );
    if ((await job.exited) !== 0) throw new Error(`staging or running ${id}/${label} failed`);
  }
}

async function report(manifest: string, runs: string, mode: "controls" | "all") {
  const { kept, groups } = await load(manifest);
  const cells = new Map<string, { n: number; digest?: string; pass: boolean | string }[]>();
  for (const name of await readdir(runs)) {
    const named = runFields(name);
    if (named?.scenario !== "pod-wish-cases" || !named.case) continue;
    if (!kept.has(named.case)) throw new Error(`${name}: case is absent from the fixed population`);
    const file = path.join(runs, name, "row.json");
    if (!existsSync(file)) continue;
    const row = RunRow.parse(JSON.parse(await readFile(file, "utf8")));
    if (
      row.run !== name ||
      row.case !== named.case ||
      row.label !== named.label ||
      row.scenario !== named.scenario
    )
      throw new Error(`${name}: the row names a different run`);
    if (row.outcome !== "scored") continue;
    if (!("caseDigest" in row)) throw new Error(`${name}: the replay has no staged input digest`);
    if (row.commit !== kept.get(named.case)?.input.commit)
      throw new Error(`${name}: the replay names a different case commit`);
    const key = `${row.case}\t${row.label}`;
    const runsInCell = cells.get(key) ?? [];
    runsInCell.push({ n: named.n, digest: row.caseDigest, pass: row.pass });
    cells.set(key, runsInCell);
  }
  const cell = (id: string, label: string) => {
    const rows = (cells.get(`${id}\t${label}`) ?? []).toSorted((a, b) => a.n - b.n);
    if (rows.length > SEPARATE_POD_RUNS)
      throw new Error(`${id}/${label}: more than five scored runs`);
    if (new Set(rows.map(({ n }) => n)).size !== rows.length)
      throw new Error(`${id}/${label}: repeated run number`);
    const digests = new Set(rows.map(({ digest }) => digest));
    if (digests.size > 1) throw new Error(`${id}/${label}: the staged input changed across runs`);
    const settled =
      rows.length === SEPARATE_POD_RUNS && rows.every(({ pass }) => typeof pass === "boolean");
    const passes = rows.filter(({ pass }) => pass === true).length;
    return {
      label,
      runs: rows.map(({ n }) => n),
      digest: rows[0]?.digest,
      passes,
      settled,
      passesCase: settled && passes >= separatePodPassesNeeded(SEPARATE_POD_RUNS),
    };
  };
  const summary = groups.map((group) => {
    const label = group.cohort === "sub-owner" ? POD_WISH_SUB_OWNER_CONTROL : POD_WISH_CONTROL;
    const cases = group.cases.map((id) => {
      const control = cell(id, label);
      const head = mode === "all" ? cell(id, "head") : undefined;
      if (head?.settled && control.settled && head.digest !== control.digest)
        throw new Error(`${id}: the head and control did not use the same staged input`);
      return { id, control, head };
    });
    return {
      ...group,
      cases,
      controlQualified:
        cases.every(({ control }) => control.settled) &&
        cases.filter(({ control }) => !control.passesCase).length > cases.length / 2,
      headQualified: mode === "all" && cases.every(({ head }) => head?.passesCase),
    };
  });
  console.log(JSON.stringify(summary, null, 2));
  return summary.every(
    (group) => group.controlQualified && (mode === "controls" || group.headQualified)
  );
}

const POD_LINE = /^.*`SEPARATE-POD <ISSUE> <task> <reason>`.*\n/gm;

if (import.meta.main) {
  const [verb, file, mode, dir, separator, ...command] = Bun.argv.slice(2);
  try {
    if (verb === "cases" && file && !mode) {
      const { kept } = await load(file);
      for (const [id, { source, input }] of kept) {
        const digest = createHash("sha256").update(source).digest("hex");
        console.log(`${id}\t${cohortOf(input)}\t${checkpoint(input).observation.kind}\t${digest}`);
      }
    } else if (
      verb === "prepare" &&
      file &&
      (mode === "controls" || mode === "head") &&
      dir &&
      separator === "--" &&
      command.length > 0
    ) {
      await prepare(file, mode, dir, command);
    } else if (
      verb === "report" &&
      file &&
      (mode === "controls" || mode === "all") &&
      dir &&
      !separator
    ) {
      if (!(await report(file, dir, mode))) process.exitCode = 1;
    } else if ((verb === "remove-line" || verb === "line") && file && !mode) {
      const prompt = await readFile(file, "utf8");
      const matches = [...prompt.matchAll(POD_LINE)];
      const line = matches[0]?.[0];
      if (!line || matches.length !== 1)
        throw new Error("the prompt does not hold exactly one separate-pod instruction line");
      if (verb === "line") process.stdout.write(line);
      else await writeFile(file, prompt.replace(POD_LINE, ""));
    } else {
      throw new Error(
        "usage: pod-wish-cases.ts cases <manifest> | prepare <manifest> <controls|head> <record-dir> -- <isolated pod runner> ... | report <manifest> <controls|all> <runs-dir> | line <prompt-file> | remove-line <prompt-file>"
      );
    }
  } catch (error) {
    console.error(`pod-wish-cases: ${error instanceof Error ? error.message : "operation failed"}`);
    process.exitCode = 1;
  }
}
