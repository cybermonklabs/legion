// The target process proof's target cases (verification-results-targets.ts), from deliberate
// semantic inputs: the unadmitted entry event that sends nothing, target rows 1-10 (row 9 on the
// genuine report's job, row 10 with its external reuse and base), and row 11's legacy job check,
// which reads the genuine report's job and refuses a manual result.
import { equalEvidence } from "../ci-target-results-compare";
import { base, block, checksSchema, source, terminal } from "./verification-results-target-common";
import type { TargetRig } from "./verification-results-target-rig";

interface TargetRow {
  id: string;
  want: string;
  execution?: string;
  status?: string;
  base?: boolean;
  noReport?: boolean;
  selected?: boolean;
  genuine?: boolean;
  test?: string;
  external?: boolean;
}

const targetRows: TargetRow[] = [
  { id: "target-row-1-executed-pass", execution: "executed", want: "pass" },
  { id: "target-row-2-local-cache-pass", execution: "reused-local", want: "pass" },
  { id: "target-row-3-remote-cache-pass", execution: "reused-remote", want: "pass" },
  { id: "target-row-4-explicit-nonselection-base-pass", base: true, want: "pass" },
  { id: "target-row-5-base-has-no-pass", base: true, noReport: true, want: "no_result" },
  { id: "target-row-6-selected-without-report", base: true, selected: true, want: "no_result" },
  { id: "target-row-7-target-failed", status: "FAILED", want: "fail" },
  { id: "target-row-8-target-skipped", status: "SKIPPED", want: "no_result" },
  {
    id: "target-row-9-missing-named-case",
    genuine: true,
    test: "ThisCaseIsAbsentFromTheCapturedRunnerLog",
    want: "no_result",
  },
  {
    id: "target-row-10-external-reuse-and-base",
    external: true,
    execution: "reused-remote",
    want: "no_result",
  },
];

export async function runTargetRows(rig: TargetRig, capturedHead: string): Promise<void> {
  await rig.proof.runCase("p1-unadmitted-entry-event-sends-nothing", () =>
    unadmittedEntryEvent(rig)
  );
  for (const row of targetRows)
    await rig.proof.runCase(row.id, () => targetRow(rig, capturedHead, row));
  await rig.proof.runCase("target-row-11-legacy-job-only", () => legacyJobOnly(rig, capturedHead));
}

async function unadmittedEntryEvent({
  proof,
  actionRun,
  bundle,
  outcome,
}: TargetRig): Promise<undefined> {
  const before = await proof.sql("select count(*) from ci_target_reports where project_key='TGT'");
  const label = "//proof:unadmitted";
  const issue = await proof.seedIssue(
    "TGT",
    "Unadmitted invocation cannot prove a target",
    block("unadmitted", label)
  );
  const run = await actionRun({
    directory: bundle(label),
    head: source,
    event: "pull_request",
    workflow: ".github/workflows/docs-site.yaml",
  });
  equalEvidence("unadmitted action does not join or send", run.joined, false);
  if (
    !run.log.includes("event=pull_request") ||
    !run.log.includes("workflow=cybermonklabs/legion/.github/workflows/docs-site.yaml")
  )
    throw new Error("unadmitted action notice omitted event/workflow");
  equalEvidence(
    "unadmitted action persisted nothing",
    await proof.sql("select count(*) from ci_target_reports where project_key='TGT'"),
    before
  );
  await outcome(issue, "unadmitted", source, "no_result");
  return undefined;
}

async function targetRow(
  { proof, actionRun, bundle, selection, outcome }: TargetRig,
  capturedHead: string,
  row: TargetRow
): Promise<undefined> {
  const label = row.genuine ? "//packages/envoy-client:bun_test_long" : `//proof:${row.id}`;
  const head = row.genuine ? capturedHead : source;
  const issue = await proof.seedIssue("TGT", row.id, block("target", label, undefined, row.test));
  if (!row.genuine && !row.noReport)
    await actionRun({
      directory: bundle(label, row),
      head: row.base ? base : head,
    });
  if (row.base) await selection(label, head, base, row);
  await outcome(issue, "target", head, row.want, {
    execution: row.execution ?? "executed",
    base: row.base ? base : undefined,
    terminal: row.base ? base : head,
    test: row.test,
  });
  if (row.external) {
    await selection(label, terminal, base, { external: true });
    await actionRun({ directory: bundle(label, { external: true }), head: base });
    await outcome(issue, "target", terminal, "pass", {
      execution: "executed",
      base,
      terminal: base,
    });
    for (const execution of ["reused-local", "reused-remote"]) {
      const externalLabel = `//proof:external-${execution}`;
      const externalIssue = await proof.seedIssue(
        "TGT",
        `External ${execution}`,
        block("target", externalLabel)
      );
      await actionRun({
        directory: bundle(externalLabel, { execution, external: true }),
        head: source,
      });
      await outcome(externalIssue, "target", source, "no_result");
    }
  }
  return undefined;
}

async function legacyJobOnly(
  { proof, headFor }: TargetRig,
  capturedHead: string
): Promise<undefined> {
  // Reuse the admitted captured job's successful check run; a target label is never its job name.
  const issue = await proof.seedIssue(
    "TGT",
    "Legacy job check",
    `:::check{#legacy serves="dispatch://%KEY%/spec#b-r1" ci_check="envoy-client / envoy-client-share" negative_control="Fail the job."}\nThe legacy job check still reads its job.\n:::\n`
  );
  await headFor(issue, capturedHead);
  const read = checksSchema.parse(
    await proof.asSession("GET", `/api/v1/issues/${issue}/results?at=${capturedHead}`)
  );
  equalEvidence("legacy successful job verdict", read.checks[0]?.ci?.state, "pass");
  const printed = await proof.resultsCommand(issue, capturedHead);
  if (!printed.includes("envoy-client / envoy-client-share"))
    throw new Error("legacy CLI omitted the CI job");
  const refused = await proof.refusal("POST", `/api/v1/issues/${issue}/results`, {
    check: "legacy",
    role: "tester",
    verdict: "pass",
    commit: capturedHead,
  });
  equalEvidence("legacy manual result refusal", refused.answer, "409 CHECK_PROVED_BY_CI");
  return undefined;
}
