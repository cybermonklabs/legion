// The target process proof's configuration cases (verification-results-targets.ts): the plain,
// race and natslive race producers through the existing declared-flags reader, configuration rows
// 1-11 against a `race` selector, and row 12's refusals of a selector before the schema creates
// one.
import { z } from "zod";
import { equalEvidence } from "../ci-target-results-compare";
import {
  base,
  block,
  source,
  terminal,
  withReaderOnlySelectors,
} from "./verification-results-target-common";
import type { TargetRig } from "./verification-results-target-rig";

interface ConfigurationRow {
  id: string;
  want: string;
  flags?: string;
  failure?: boolean;
  base?: boolean;
  selection?: string;
  two?: boolean;
  second?: string;
  noSelector?: boolean;
}

const configRows: ConfigurationRow[] = [
  { id: "configuration-row-1-race-head-pass", flags: "--config=race", want: "pass" },
  { id: "configuration-row-2-plain-head-no-pass", want: "no_result" },
  {
    id: "configuration-row-3-plain-failure-dominates",
    flags: "--config=race",
    failure: true,
    want: "fail",
  },
  {
    id: "configuration-row-4-superset-no-pass",
    flags: "--config=race --config=natslive",
    want: "no_result",
  },
  {
    id: "configuration-row-5-race-base-pass",
    base: true,
    selection: "race",
    flags: "--config=race",
    want: "pass",
  },
  {
    id: "configuration-row-6-plain-first-base-no-pass",
    base: true,
    selection: "race",
    want: "no_result",
  },
  {
    id: "configuration-row-7-plain-link-no-pass",
    base: true,
    flags: "--config=race",
    want: "no_result",
  },
  {
    id: "configuration-row-8-two-race-links-pass",
    base: true,
    two: true,
    selection: "race",
    second: "race",
    flags: "--config=race",
    want: "pass",
  },
  {
    id: "configuration-row-9-two-links-plain-terminal-no-pass",
    base: true,
    two: true,
    selection: "race",
    second: "race",
    want: "no_result",
  },
  {
    id: "configuration-row-10-second-link-plain-no-pass",
    base: true,
    two: true,
    selection: "race",
    flags: "--config=race",
    want: "no_result",
  },
  { id: "configuration-row-11-no-selector-preserves-r1", noSelector: true, want: "pass" },
];

export async function runConfigurationRows(rig: TargetRig): Promise<void> {
  await rig.proof.runCase("configuration-producers-plain-race-natslive-race", () =>
    configurationProducers(rig)
  );
  for (const row of configRows) await rig.proof.runCase(row.id, () => configurationRow(rig, row));
  await rig.proof.runCase("configuration-row-12-reader-before-create-refusals", () =>
    readerBeforeCreateRefusals(rig)
  );
}

async function configurationProducers({
  proof,
  actionRun,
  bundle,
  selection,
}: TargetRig): Promise<undefined> {
  const label = "//proof:declared-configurations";
  const configs = [
    ["--config=ci", ""],
    ["--config=ci --config=race", "race"],
    ["--config=race --config=natslive --config=ci", "natslive race"],
  ];
  for (const [flags, expected] of configs) {
    const directory = bundle(label, { flags });
    await actionRun({ directory, head: source });
    await selection(label, source, base, { configuration: expected });
  }
  const targets = await proof.sql(
    `select string_agg(bazel_configuration,',' order by bazel_configuration) from ci_target_reports h join ci_target_rows r on r.report_id=h.id where project_key='TGT' and r.target='${label}'`
  );
  equalEvidence(
    "persisted plain-report and declared target configuration sets",
    targets,
    ",natslive race,race"
  );
  const selections = await proof.sql(
    `select string_agg(bazel_configuration,',' order by bazel_configuration) from ci_selection_reports h join ci_selection_rows r on r.report_id=h.id where project_key='TGT' and r.target='${label}'`
  );
  equalEvidence(
    "persisted declared selection configuration sets",
    selections,
    ",natslive race,race"
  );
  return undefined;
}

async function configurationRow(
  { proof, actionRun, bundle, selection, outcome }: TargetRig,
  row: ConfigurationRow
): Promise<undefined> {
  const label = `//proof:${row.id}`;
  const issue = await proof.seedIssue(
    "TGT",
    row.id,
    block("target", label, row.noSelector ? undefined : "race")
  );
  const reportHead = row.two ? terminal : row.base ? base : source;
  await actionRun({
    directory: bundle(label, row),
    head: reportHead,
  });
  if (row.failure)
    await actionRun({ directory: bundle(label, { status: "FAILED" }), head: source });
  if (row.base) await selection(label, source, base, { configuration: row.selection });
  if (row.two) await selection(label, base, terminal, { configuration: row.second });
  await outcome(issue, "target", source, row.want, {
    execution: "executed",
    base: row.base ? base : undefined,
    terminal: reportHead,
    configuration: row.noSelector ? undefined : "race",
  });
  return undefined;
}

async function readerBeforeCreateRefusals({ proof }: TargetRig): Promise<undefined> {
  const readerIssue = await proof.seedIssue(
    "TGT",
    "Reader-only target document",
    block("target", "//proof:reader-only")
  );
  const malformed = await proof.seedIssue("TGT", "A plain issue for malformed selectors", "");
  const withoutTarget = await proof.refusal("POST", `/api/v1/issues/${malformed}/artifacts`, {
    name: "invalid.md",
    content: `:::check{#invalid ci_config="race" negative_control="Fail."}\nNo target.\n:::\n`,
  });
  equalEvidence(
    "configuration without target refusal",
    withoutTarget.answer,
    "400 INVALID_CI_CHECK"
  );
  if (!withoutTarget.error.includes("ci_target"))
    throw new Error("malformed configuration refusal did not name its missing target");
  const artifacts = z
    .array(z.object({ id: z.string(), name: z.string() }))
    .parse(await proof.asSession("GET", `/api/v1/issues/${readerIssue}/artifacts`));
  const artifact = artifacts.find((row) => row.name === "verification.md");
  if (!artifact) throw new Error("reader-only fixture lost its existing target document");
  const current = z
    .object({ token: z.string() })
    .parse(await proof.asSession("GET", `/api/v1/artifacts/${artifact.id}/text`));
  await withReaderOnlySelectors(proof, async () => {
    const content = block("target", "//proof:reader-only", "race").replaceAll("%KEY%", readerIssue);
    const refused = await proof.refusal("POST", `/api/v1/issues/${readerIssue}/artifacts`, {
      name: "verification.md",
      content,
      precondition: { document: current.token },
    });
    equalEvidence("reader-only configuration refusal", refused.answer, "400 INVALID_MARKDOWN");
    if (!refused.error.includes('"ci_config"'))
      throw new Error(`reader-only addition did not name ci_config: ${refused.error}`);
  });
  return undefined;
}
