// The target process proof's two genuine-capture cases (verification-results-targets.ts): the
// hosted envoy-client run's target report, replayed through the actual action with its captured
// workflow bytes and compared with the independent oracle, and the hosted changes job's selection,
// replayed through the existing selector's observation code, compared with its graph/reached
// oracle and sent as ci.yaml's selection-report job relays it.
import { execFileSync } from "node:child_process";
import { cpSync, readFileSync } from "node:fs";
import { join, resolve } from "node:path";
import { z } from "zod";
import {
  type CapturedIdentity,
  capturedIdentity,
  caseSchema,
  compareCapturedReport,
  equalEvidence,
  rawSchema,
  selectionSchema,
  summarySchema,
} from "../ci-target-results-compare";
import { producerWords } from "./verification-results-target-action";
import type { TargetRig } from "./verification-results-target-rig";

const recordSchema = rawSchema.extend({
  tags: z
    .array(z.string())
    .nullable()
    .transform((tags) => tags ?? []),
  cases: z
    .array(caseSchema)
    .nullable()
    .transform((cases) => cases ?? []),
});
const snapshotSchema = selectionSchema.extend({ tested_tree: z.string() });

export async function runGenuineCases(rig: TargetRig, captured: CapturedIdentity): Promise<void> {
  const capture = join(rig.work, "genuine-envoy-client");
  cpSync(join(rig.fixtures, "envoy-client"), capture, { recursive: true });
  await rig.proof.runCase("p1-genuine-target-report", () =>
    genuineTargetReport(rig, captured, capture)
  );
  await rig.proof.runCase("p1-genuine-changes-selection-report", () => genuineSelectionReport(rig));
}

async function genuineTargetReport(
  { proof, fixtures, fakes, actionRun }: TargetRig,
  { head: capturedHead, tree: capturedTree, base: capturedBase }: CapturedIdentity,
  capture: string
): Promise<undefined> {
  const workflowText = readFileSync(join(fixtures, "workflow.yaml"), "utf8");
  const replay = await actionRun({
    directory: capture,
    head: capturedHead,
    tree: capturedTree,
    base: capturedBase,
    workflowSha: capturedTree,
    workflowText,
    event: "pull_request",
  });
  const gitEnvironment = {
    PATH: process.env.PATH ?? "",
    PROOF_GIT_MATERIALIZATION: replay.git,
  };
  const materialized = Bun.spawnSync(
    [join(fakes, "git"), "show", `${capturedTree}:.github/workflows/ci-job-envoy-client.yaml`],
    { env: gitEnvironment }
  );
  equalEvidence("materialized workflow read", materialized.exitCode, 0);
  equalEvidence(
    "workflow attributed to exact fixture SHA/path",
    materialized.stdout.toString(),
    workflowText
  );
  for (const args of [
    ["cat-file", "-e", `${"e".repeat(40)}^{commit}`],
    ["show", `${"e".repeat(40)}:.github/workflows/ci-job-envoy-client.yaml`],
    ["show", `${capturedTree}:missing-workflow.yaml`],
    ["fetch", "--quiet", "--no-tags", "--depth=1", "origin", capturedHead],
    ["rev-parse", "HEAD"],
  ]) {
    const missing = Bun.spawnSync([join(fakes, "git"), ...args], { env: gitEnvironment });
    if (missing.exitCode === 0)
      throw new Error(`materialization admitted absent identity ${args.join(" ")}`);
  }
  const stored = z
    .object({
      configuration: z.string(),
      records: z.array(recordSchema),
      summaries: z.array(summarySchema),
    })
    .parse(
      JSON.parse(
        await proof.sql(
          `select jsonb_build_object('configuration',min(h.bazel_configuration),'records',(select jsonb_agg(x) from ci_target_reports h2 join ci_target_rows r2 on r2.report_id=h2.id cross join lateral jsonb_array_elements(r2.records) x where h2.project_key='TGT' and h2.commit_sha='${capturedHead}'),'summaries',(select jsonb_agg(x) from ci_target_reports h2 join ci_target_rows r2 on r2.report_id=h2.id cross join lateral jsonb_array_elements(r2.summaries) x where h2.project_key='TGT' and h2.commit_sha='${capturedHead}')) from ci_target_reports h where h.project_key='TGT' and h.commit_sha='${capturedHead}'`
        )
      )
    );
  const unit = z
    .object({
      runs: z.array(
        z.object({
          steps: z.array(z.object({ command: z.string(), flags: z.array(z.string()) })),
        })
      ),
    })
    .parse(
      JSON.parse(readFileSync(join(fixtures, "graph/units.json"), "utf8"))["envoy-client"][
        "envoy-client"
      ]
    );
  const declared = unit.runs.flatMap((run) => run.steps).filter((step) => step.command === "test");
  if (declared.length === 0) throw new Error("captured unit has no test invocation");
  for (const step of declared) equalEvidence("captured plain unit flags", step.flags, []);
  const started = z
    .array(
      z.object({
        started: z.object({ optionsDescription: z.string() }).optional(),
      })
    )
    .parse(
      readFileSync(join(capture, "bep.json"), "utf8")
        .trim()
        .split("\n")
        .map((line) => JSON.parse(line))
    )
    .flatMap((event) => (event.started ? [event.started.optionsDescription] : []));
  equalEvidence(
    "captured BEP common configuration",
    started.flatMap((options) =>
      [...options.matchAll(/(?:^|\s)--config(?:=|\s+)(\S+)/g)].map((match) => match[1])
    ),
    ["ci"]
  );
  equalEvidence(
    "derived configuration metadata",
    JSON.parse(readFileSync(join(capture, "configs.json"), "utf8")),
    []
  );
  compareCapturedReport(stored, capture, join(fixtures, "graph/graph.jsonl"));
  console.log(
    `   genuine capture: ${stored.records.length} targets, ${stored.records.reduce((count, row) => count + row.cases.length, 0)} exact cases; external and untagged targets; declared plain flags`
  );
  return undefined;
}

// The relay job this head's ci.yaml adds beside the captured run's changes job: the captured run
// predates it, so the replay's tested file holds the captured bytes with this job after them, and
// Dispatch maps the replay's sender to it.
const relayJob =
  "  selection-report:\n    needs: changes\n    runs-on: ubuntu-24.04-arm\n    steps:\n      - uses: ./.github/actions/dispatch-results\n";

async function genuineSelectionReport({
  proof,
  root,
  work,
  fixtures,
  actionRun,
  relay: nextRelay,
}: TargetRig): Promise<undefined> {
  const selectionCapture = resolve(fixtures, "../recorded-selection");
  const replay = join(work, "captured-selector-replay");
  const relay = nextRelay();
  // The changes job's own words of itself, as its runner hands them to report-selection.
  const words = producerWords(relay.producer);
  execFileSync(
    "python3",
    [
      join(root, "scripts/e2e/lib/verification-results-selection.py"),
      root,
      selectionCapture,
      replay,
    ],
    {
      cwd: root,
      env: {
        PATH: process.env.PATH,
        PYTHONDONTWRITEBYTECODE: "1",
        GITHUB_JOB: String(words.job),
        CHECK_RUN_ID: String(words.check_run_id),
        GITHUB_RUN_ID: String(words.run_id),
        GITHUB_RUN_ATTEMPT: String(words.run_attempt),
      },
      encoding: "utf8",
    }
  );
  const path = join(replay, "selection.json");
  const written = JSON.parse(readFileSync(path, "utf8"));
  const snapshots = z.array(snapshotSchema).parse(written);
  const oracle = z
    .array(snapshotSchema)
    .parse(JSON.parse(readFileSync(join(replay, "oracle.json"), "utf8")));
  equalEvidence("selector observation against captured graph/reached oracle", snapshots, oracle);
  equalEvidence(
    "each snapshot names its producer, the changes job, in its own words",
    z
      .array(z.object({ producer: z.record(z.string(), z.unknown()) }))
      .parse(written)
      .map((row) => row.producer),
    snapshots.map(() => words)
  );
  const first = oracle[0];
  const capturedSelectionHead = capturedIdentity(selectionCapture).head;
  await actionRun({
    selection: path,
    relay,
    head: capturedSelectionHead,
    tree: first.tested_tree,
    base: first.base,
    workflowSha: first.tested_tree,
    workflowText: readFileSync(join(selectionCapture, "workflow.yaml"), "utf8") + relayJob,
  });
  const stored = z
    .array(
      z.object({
        configuration: z.string(),
        base: z.string(),
        commit: z.string(),
        tested_tree: z.string(),
        universe: z.array(
          z.object({ label: z.string(), tags: z.array(z.string()), selected: z.boolean() })
        ),
      })
    )
    .parse(
      JSON.parse(
        await proof.sql(
          `select jsonb_agg(jsonb_build_object('commit',h.commit_sha,'tested_tree',h.header->>'tested_tree','configuration',h.bazel_configuration,'base',h.base_sha,'universe',(select jsonb_agg(jsonb_build_object('label',r.target,'tags',r.tags,'selected',r.selected) order by r.target) from ci_selection_rows r where r.report_id=h.id)) order by h.bazel_configuration) from ci_selection_reports h where project_key='TGT' and commit_sha='${capturedSelectionHead}'`
        )
      )
    );
  equalEvidence(
    "all selection configuration sets",
    stored.map((row) => row.configuration).sort(),
    oracle.map((row) => row.configuration).sort()
  );
  for (const expected of oracle) {
    const got = stored.find((row) => row.configuration === expected.configuration);
    if (!got) throw new Error(`stored selection omitted configuration ${expected.configuration}`);
    equalEvidence("captured selection head", got.commit, capturedSelectionHead);
    equalEvidence("captured selection tested tree", got.tested_tree, expected.tested_tree);
    equalEvidence("captured selection base", got.base, expected.base);
    equalEvidence(
      "captured universe/tags",
      got.universe
        .map(({ selected: _selected, ...row }) => row)
        .sort((a, b) => (a.label < b.label ? -1 : a.label > b.label ? 1 : 0)),
      expected.universe
    );
    equalEvidence(
      "captured reached",
      got.universe
        .filter((row) => row.selected)
        .map((row) => row.label)
        .sort(),
      expected.reached
    );
    equalEvidence(
      "captured explicit complement",
      got.universe
        .filter((row) => !row.selected)
        .map((row) => row.label)
        .sort(),
      expected.not_selected
    );
  }
  console.log(
    `   genuine reached/base/graph replay: ${snapshots.length} configuration snapshots, exact complements and external tags; not an original selection.json artifact`
  );
  return undefined;
}
