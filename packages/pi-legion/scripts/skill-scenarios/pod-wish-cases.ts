import { createHash } from "node:crypto";
import { mkdir, readFile, writeFile } from "node:fs/promises";
import path from "node:path";
import { isDeepStrictEqual } from "node:util";
import { z } from "zod";
import { REPOSITORY } from "./case-patch";
import {
  POD_WISH_CONFIRMATION_RUNS,
  POD_WISH_CONTROL,
  POD_WISH_ID,
  POD_WISH_KINDS,
  POD_WISH_SUB_OWNER_CONTROL,
  PodDatabase,
  PodStores,
} from "./pod-wish-contracts";
import {
  POD_WISH_LINE,
  type PodReportCase,
  podAttempts,
  podCell,
  reportablePodCell,
  sourceInterval,
} from "./pod-wish-report";
import { outRefusal, parseInstant } from "./production-dispatch";
import { RebuildCase } from "./rebuild-case";
import { nonEmpty } from "./record-values";
import { SEPARATE_POD_RUNS } from "./separate-pod";

const Source = z.strictObject({
  database: PodDatabase,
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
  (kase) => kase.world.moment === "pod-wish" && kase.issue.repository === REPOSITORY,
  "pod decisions must come from the public Legion repository"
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
  const real = new Map<string, { kase: CheckCase; database: string }>();
  const kept = new Map<string, { input: CheckCase; source: string; database: string }>();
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
    kept.set(kase.id, { input: kase, source: key, database: source.database });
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
    real.set(key, { kase, database: row.source.database });
    keep(row.source, kase);
  }
  for (const row of input.rebuilt) {
    const kase = CheckCase.parse(row.case);
    const size = checkpoint(kase);
    const original = real.get(sourceKey(row.source));
    if (
      !original ||
      row.source.database !== original.database ||
      !size.fact ||
      !size.observation.replacement ||
      size.observation.replacement === size.observation.text
    )
      throw new Error(
        `${kase.id}: a rebuilt case requires a real source and one changed observation`
      );
    const { fact: _fact, judgeObservation: _judge, observation, ...world } = size;
    const { replacement: _replacement, kind: _kind, ...evidence } = observation;
    const {
      observation: originalObservation,
      judgeObservation: _originalJudge,
      ...originalWorld
    } = checkpoint(original.kase);
    const { kind: _originalKind, ...originalEvidence } = originalObservation;
    if (
      !isDeepStrictEqual(
        { ...kase, id: original.kase.id, world: { ...world, observation: evidence } },
        { ...original.kase, world: { ...originalWorld, observation: originalEvidence } }
      )
    )
      throw new Error(`${kase.id}: a rebuilt case changed more than its observation`);
    keep(row.source, kase);
  }
  const cohorts = input.subOwners ? ["issue", "sub-owner"] : ["issue"];
  const groups = cohorts.flatMap((cohort) =>
    POD_WISH_KINDS.map((kind) => {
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

async function prepare(
  manifest: string,
  arm: "controls" | "head" | "confirm",
  dir: string,
  command: string[]
) {
  if (!process.env.KUBERNETES_SERVICE_HOST || !process.env.LEGION_ISSUE)
    throw new Error("stage the real population from an authorized Legion issue pod");
  const refusal = outRefusal(dir);
  if (refusal !== undefined) throw new Error(refusal);
  await mkdir(dir, { mode: 0o700, recursive: true });
  const { kept } = await load(manifest);
  const storesFile = process.env.SKILL_SCENARIOS_POD_WISH_STORES;
  if (!storesFile)
    throw new Error("set SKILL_SCENARIOS_POD_WISH_STORES to the private search configuration");
  const stores = new Map(
    PodStores.parse(JSON.parse(await readFile(storesFile, "utf8"))).map((store) => [
      store.database,
      store,
    ])
  );
  for (const [id, { database }] of kept)
    if (!stores.has(database))
      throw new Error(`${id}: no read-only service for the source database`);
  if (arm !== "controls") {
    const controls = process.env.SKILL_SCENARIOS_POD_WISH_CONTROL_RUNS;
    if (!controls || !(await report(manifest, controls, "controls")))
      throw new Error(
        "head runs need qualifying controls in SKILL_SCENARIOS_POD_WISH_CONTROL_RUNS"
      );
  }
  const existing = process.env.SKILL_SCENARIOS_POD_WISH_HEAD_RUNS;
  if (arm === "confirm" && !existing)
    throw new Error(
      "confirmation needs the original head runs in SKILL_SCENARIOS_POD_WISH_HEAD_RUNS"
    );
  const head =
    arm === "confirm" && existing ? await podAttempts(existing, targets(kept)) : undefined;
  const confirming = new Set<string>();
  if (head !== undefined) {
    for (const [id, { input }] of kept) {
      const initial = podCell(
        head.get(`${id}\thead`) ?? [],
        id,
        "head",
        checkpoint(input).observation.kind === "fits"
      );
      if (!initial.initialSettled)
        throw new Error(`${id}: the original five trials must be adjudicated before confirmation`);
      if (initial.confirm && initial.runs.length < POD_WISH_CONFIRMATION_RUNS) confirming.add(id);
    }
    if (confirming.size === 0) throw new Error("no head case needs confirmation");
  }
  for (const [id, { input, database }] of kept) {
    if (arm === "confirm" && !confirming.has(id)) continue;
    const store = stores.get(database);
    if (store === undefined) throw new Error(`${id}: the source database has no read-only service`);
    const file = path.resolve(dir, `${id}.json`);
    await writeFile(file, JSON.stringify(input), { mode: 0o600, flag: "wx" });
    const label =
      arm !== "controls"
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
          SKILL_REBUILD_PG_SERVICE_FILE: store.serviceFile,
          SKILL_REBUILD_PG_PASS_FILE: store.passFile,
          SKILL_REBUILD_SESSION_DATABASE: database,
          SESSION_ARCHIVE: store.archive,
          SKILL_SCENARIOS_POD_WISH_CASE: id,
          SKILL_SCENARIOS_POD_WISH_LABEL: label,
          SKILL_SCENARIOS_POD_WISH_COUNT: String(
            arm === "confirm" ? POD_WISH_CONFIRMATION_RUNS : SEPARATE_POD_RUNS
          ),
        },
        stdout: "inherit",
        stderr: "inherit",
      }
    );
    if ((await job.exited) !== 0) throw new Error(`staging or running ${id}/${label} failed`);
  }
}

function targets(kept: ReadonlyMap<string, { input: CheckCase; source: string }>) {
  const cases = new Map<string, PodReportCase>();
  for (const [id, { input, source }] of kept)
    cases.set(id, {
      commit: input.commit,
      source,
      fits: checkpoint(input).observation.kind === "fits",
      control: cohortOf(input) === "sub-owner" ? POD_WISH_SUB_OWNER_CONTROL : POD_WISH_CONTROL,
    });
  return cases;
}

async function report(manifest: string, runs: string, mode: "controls" | "all") {
  const { kept, groups } = await load(manifest);
  const targetsById = targets(kept);
  const attempts = await podAttempts(runs, targetsById);
  const summary = groups.map((group) => {
    const cases = group.cases.map((id) => {
      const target = targetsById.get(id);
      if (!target) throw new Error(`${id}: no case in the population`);
      const control = podCell(
        attempts.get(`${id}\t${target.control}`) ?? [],
        id,
        target.control,
        target.fits
      );
      const head =
        mode === "all"
          ? podCell(attempts.get(`${id}\thead`) ?? [], id, "head", target.fits)
          : undefined;
      if (head?.bundle && control.bundle && head.bundle !== control.bundle)
        throw new Error(`${id}: the head and control did not use the same staged input`);
      if (
        head?.identity &&
        control.identity &&
        JSON.stringify(head.identity) !== JSON.stringify(control.identity)
      )
        throw new Error(
          `${id}: the head and control did not use the same model and deployed release`
        );
      if (head?.prompt && control.prompt) {
        if (
          [...head.prompt.matchAll(POD_WISH_LINE)].length !== 1 ||
          head.prompt.replace(POD_WISH_LINE, "") !== control.prompt
        )
          throw new Error(`${id}: the composed prompts differ by more than the separate-pod line`);
      }
      return {
        id,
        source: target.source,
        control: reportablePodCell(control),
        head: head && reportablePodCell(head),
      };
    });
    const intervals = {
      head: cases.every(({ head }) => head?.initialSettled)
        ? sourceInterval(
            cases.map(({ source, head }) => ({ source, passes: head?.initialPasses ?? 0 }))
          )
        : undefined,
      control: cases.every(({ control }) => control.initialSettled)
        ? sourceInterval(
            cases.map(({ source, control }) => ({ source, passes: control.initialPasses }))
          )
        : undefined,
    };
    return {
      ...group,
      cases: cases.map(({ source, ...record }) => ({
        ...record,
        independentSource: createHash("sha256").update(source).digest("hex"),
      })),
      intervals,
      controlQualified:
        cases.every(({ control }) => control.complete && control.contaminated.length === 0) &&
        (group.kind === "fits" ||
          cases.filter(({ control }) => !control.passesCase).length > cases.length / 2),
      headQualified: mode === "all" && cases.every(({ head }) => head?.passesCase),
    };
  });
  console.log(JSON.stringify(summary, null, 2));
  return summary.every(
    (group) => group.controlQualified && (mode === "controls" || group.headQualified)
  );
}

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
      (mode === "controls" || mode === "head" || mode === "confirm") &&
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
      const matches = [...prompt.matchAll(POD_WISH_LINE)];
      const line = matches[0]?.[0];
      if (!line || matches.length !== 1)
        throw new Error("the prompt does not hold exactly one separate-pod instruction line");
      if (verb === "line") process.stdout.write(line);
      else await writeFile(file, prompt.replace(POD_WISH_LINE, ""));
    } else {
      throw new Error(
        "usage: pod-wish-cases.ts cases <manifest> | prepare <manifest> <controls|head|confirm> <record-dir> -- <isolated pod runner> ... | report <manifest> <controls|all> <runs-dir> | line <prompt-file> | remove-line <prompt-file>"
      );
    }
  } catch (error) {
    console.error(`pod-wish-cases: ${error instanceof Error ? error.message : "operation failed"}`);
    process.exitCode = 1;
  }
}
