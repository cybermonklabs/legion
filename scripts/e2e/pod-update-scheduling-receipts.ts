#!/usr/bin/env bun
import { createHash } from "node:crypto";
import { existsSync, mkdirSync, readFileSync, renameSync, statSync, writeFileSync } from "node:fs";
import { dirname, isAbsolute, join, relative, resolve } from "node:path";
import { isDeepStrictEqual } from "node:util";
import {
  controls,
  evaluate,
  pauseProofFailures,
  rfc3339Nanos,
} from "./pod-update-scheduling-report";

const BASE = "b7563a8277b6f7c0f422231635dc920d5f053ce0";
const STANDING = "9b6ba5cb924b896dee803de008261bf209a4629a";
const MAX_BYTES = 32 * 1024 * 1024;
const SHA = /^[0-9a-f]{40}$/;
const HASH = /^[0-9a-f]{64}$/;
const DIGEST = /^sha256:[0-9a-f]{64}$/;

type ProofCase = { id: string; arm: string; variant: string; test: string; order: number };
type Artifact = { path: string; sha256: string };
type CaseArtifacts = {
  driverLog: Artifact;
  exitStatus: Artifact;
  driverExecutableHash: Artifact;
  daemonLog: Artifact;
  podsLog: Artifact;
  cohort: Artifact;
};
type CaseReceipt = {
  id: string;
  test: string;
  armRevision: string;
  driverImageDigest: string;
  armImageDigest: string;
  driverExecutableSha256: string;
  exitStatus: number;
  artifacts: CaseArtifacts;
};
type ReportEvidence = {
  mainCohort: Artifact;
  unansweredCohort: Artifact;
  combinedCohort: Artifact;
  reportOutput: Artifact;
  controlsOutput: Artifact;
};

export type Receipt = {
  schema: 1;
  group: string;
  testedSha: string;
  baseSha: string;
  standingSha: string;
  images: { revision: string; digest: string; version: Artifact }[];
  cases: CaseReceipt[];
  report?: ReportEvidence;
};

type Selection = {
  mode: "run" | "build" | "list" | "verify";
  groups: string[];
  cases: ProofCase[];
  expectedSha?: string;
  receipts?: string[];
};

function proofCase(arm: string, variant: string, order: number): ProofCase {
  return {
    id: `${arm}-${variant}`,
    arm,
    variant,
    test:
      variant === "main"
        ? "TestPodUpdateSchedulingLive"
        : variant === "records"
          ? "TestPodUpdateSchedulingRecordsLive"
          : "TestPodUpdateSchedulingHoldsLive",
    order,
  };
}

const GROUPS: Record<string, ProofCase[]> = {
  "head-main-unanswered": [proofCase("head", "main", 0), proofCase("head", "unanswered", 6)],
  "head-records": [proofCase("head", "records", 1)],
  "head-gone": [proofCase("head", "gone", 2)],
  "head-fallback": [proofCase("head", "fallback", 3)],
  "head-restart": [proofCase("head", "restart", 4)],
  "head-nearbound": [proofCase("head", "nearbound", 5)],
  "head-noprocess": [proofCase("head", "noprocess", 7)],
  "head-unread": [proofCase("head", "unread", 8)],
  "head-split": [proofCase("head", "split", 9)],
  "head-pause": [proofCase("head", "pause", 10)],
  "base-main": [proofCase("base", "main", 11)],
  "partial-main": [proofCase("partial", "main", 12)],
  "holdgate-unread": [proofCase("holdgate", "unread", 13)],
  "standing-records": [proofCase("standing", "records", 14)],
};

export class ReceiptError extends Error {
  constructor(
    readonly receipt: string,
    readonly kind: string,
    detail: string
  ) {
    super(`${receipt}: ${kind}: ${detail}`);
    this.name = "ReceiptError";
  }
}

export function parseSelection(args: string[]): Selection {
  const refuse = (): never => {
    throw new ReceiptError(
      "selector",
      "usage",
      "use no arguments, --group NAME, --build-only [--group NAME], --list-groups, or --verify-receipts SHA RECEIPT..."
    );
  };
  if (args.some((arg) => arg.length === 0)) refuse();
  if (args[0] === "--list-groups") {
    if (args.length !== 1) refuse();
    return { mode: "list", groups: Object.keys(GROUPS), cases: [] };
  }
  if (args[0] === "--verify-receipts") {
    const [, expectedSha, ...receipts] = args;
    if (
      !expectedSha ||
      !SHA.test(expectedSha) ||
      receipts.length === 0 ||
      receipts.some((file) => file.startsWith("--"))
    )
      refuse();
    return { mode: "verify", groups: [], cases: [], expectedSha, receipts };
  }
  let group: string | undefined;
  let build = false;
  for (let index = 0; index < args.length; index++) {
    const arg = args[index];
    if (arg === "--build-only" && !build) build = true;
    else if (arg === "--group" && group === undefined) {
      group = args[++index];
      if (!group || !Object.hasOwn(GROUPS, group)) refuse();
    } else refuse();
  }
  const groups = group ? [group] : Object.keys(GROUPS);
  return {
    mode: build ? "build" : "run",
    groups,
    cases: groups.flatMap((name) => GROUPS[name]).sort((a, b) => a.order - b.order),
  };
}

function missedEnqueue(lines: string[], issue: string): boolean {
  const suffix = `-${issue.toLowerCase()}-tester`;
  if (
    lines.some((line) => {
      const missing = /^FAIL ask-row\/([^:\s]+): exactly one committed ask required; got 0$/.exec(
        line
      );
      return missing?.[1].endsWith(suffix) ?? false;
    })
  )
    return true;
  for (const line of lines) {
    if (!line.startsWith("CLAIM-TIMES ")) continue;
    let row: Record<string, unknown>;
    try {
      const value: unknown = JSON.parse(line.slice("CLAIM-TIMES ".length));
      if (typeof value !== "object" || value === null || Array.isArray(value)) continue;
      row = value as Record<string, unknown>;
    } catch {
      continue;
    }
    if (
      row.issue !== issue ||
      row.role !== "tester" ||
      typeof row.claim !== "string" ||
      !row.claim.endsWith(suffix) ||
      !lines.some((candidate) => candidate.startsWith(`FAIL ask-deadline/${row.claim}:`)) ||
      !Array.isArray(row.committedRows) ||
      row.committedRows.length === 0
    )
      continue;
    const opened = rfc3339Nanos(row.openedAt);
    const ready = rfc3339Nanos(row.lastReady);
    if (opened === undefined || ready === undefined) continue;
    let first: bigint | undefined;
    let valid = true;
    for (const written of row.committedRows) {
      if (typeof written !== "object" || written === null || Array.isArray(written)) {
        valid = false;
        break;
      }
      const at = rfc3339Nanos((written as Record<string, unknown>).rowAt);
      if (at === undefined) {
        valid = false;
        break;
      }
      if (first === undefined || at < first) first = at;
    }
    let deadline = opened + 120_000_000_000n;
    if (ready > opened) deadline = ready + 120_000_000_000n;
    if (valid && first !== undefined && first > deadline) return true;
  }
  return false;
}

function pauseDecisionRow(lines: string[]) {
  const rows = lines
    .filter((line) => line.startsWith("DECISION-TIMES "))
    .map((line) => {
      try {
        return JSON.parse(line.slice("DECISION-TIMES ".length));
      } catch {
        return undefined;
      }
    });
  return rows.length === 1 &&
    rows[0] !== null &&
    typeof rows[0] === "object" &&
    !Array.isArray(rows[0])
    ? (rows[0] as Record<string, unknown>)
    : undefined;
}

export function validateCase(
  entry: Pick<ProofCase, "id" | "arm" | "test">,
  status: number,
  log: string
): { kind: string; message: string }[] {
  const findings: { kind: string; message: string }[] = [];
  const lines = log.split("\n").map((line) => (line.startsWith("\x16") ? line.slice(1) : line));
  const check = (condition: boolean, kind: string, message: string): void => {
    if (!condition) findings.push({ kind, message });
  };
  check(
    log.includes("IMAGE-PROBE-STAND-IN runtime=*sandbox.Runtime"),
    "case-probe",
    `${entry.id}: the driver log shows no run of the image-probe stand-in`
  );
  if (entry.arm === "head") {
    check(status === 0, "case-status", `the head driver exited ${status}`);
    if (status === 0) {
      check(
        lines.some((line) => line.startsWith(`--- PASS: ${entry.test} (`)),
        "case-pass",
        `the head driver printed no --- PASS line for ${entry.test}: it skipped, or -test.run matched no test`
      );
    }
    if (entry.id === "head-pause") {
      const row = pauseDecisionRow(lines);
      check(
        row !== undefined && pauseProofFailures(row).length === 0,
        "case-pause",
        "head-pause needs independent clearance, active-turn and scheduler decision-boundary evidence"
      );
    }
  } else {
    check(
      status !== 0 && log.includes("OBSERVATIONS-COMPLETE"),
      "case-boundary",
      `${entry.arm} control failed to reach its assertion boundary (status ${status})`
    );
    const setup =
      entry.arm === "base"
        ? ["setup-margin/SCHED-1", "setup-margin/SCHED-2"]
        : entry.arm === "partial"
          ? ["setup-margin/SCHED-1", "setup-margin/SCHED-2", "P-answer-margin", "Q-both-barriers"]
          : entry.arm === "holdgate"
            ? ["watch-before-bound/unread"]
            : entry.arm === "standing"
              ? ["setup-margin/SCHED-40"]
              : [];
    if (["base", "partial", "standing"].includes(entry.arm)) {
      for (const issue of entry.arm === "standing" ? ["SCHED-40"] : ["SCHED-1", "SCHED-2"])
        setup.push(`C-turn-started/${issue}`, `C-turn-settled/${issue}`);
    }
    for (const key of setup) {
      check(
        lines.includes(`ok ${key}`) && !lines.some((line) => line.startsWith(`FAIL ${key}:`)),
        "case-setup",
        `${entry.id}: ${key} must be established without a setup-envelope failure`
      );
    }
    if (entry.arm === "partial") {
      check(
        !lines.some((line) => line.startsWith("FAIL P-call-before-Q:")),
        "case-setup",
        `${entry.id}: P-call-before-Q must not fail at Q's resume checkpoint`
      );
    }
    if (entry.arm === "holdgate") {
      check(
        log.includes("FAIL hold-crossed/unread:"),
        "case-control",
        "hold control did not reject crossing the unreadable-pod hold"
      );
    } else if (entry.arm === "standing") {
      check(
        /FAIL within-30s\/ask\/.*sched-40-tester:/.test(log),
        "case-control",
        "standing control did not miss C's ask deadline by 30 s"
      );
      check(
        log.includes("FAIL within-30s/call/SCHED-40:"),
        "case-control",
        "standing control did not miss Q's decision deadline by 30 s"
      );
    } else {
      check(
        log.includes("Q-BOUND-OBSERVED"),
        "case-control",
        "control omitted Q bound observation"
      );
      check(
        missedEnqueue(lines, "SCHED-2"),
        "case-control",
        "control did not establish a missing or late first Q C enqueue"
      );
      check(
        log.includes("FAIL decided-by-deadline/SCHED-2:"),
        "case-control",
        "control did not reject Q decision deadline"
      );
      if (entry.arm === "base") {
        check(
          missedEnqueue(lines, "SCHED-1"),
          "case-control",
          "base did not establish a missing or late first P C enqueue"
        );
        check(
          log.includes("FAIL decided-before-bound/SCHED-1:"),
          "case-control",
          "base did not reject missing or late P decision"
        );
      }
    }
  }
  return findings;
}

function object(value: unknown, file: string, field: string): Record<string, unknown> {
  if (typeof value !== "object" || value === null || Array.isArray(value))
    throw new ReceiptError(file, "schema", `${field} must be an object`);
  return value as Record<string, unknown>;
}

function text(value: unknown, file: string, field: string, pattern?: RegExp): string {
  if (typeof value !== "string" || value.length === 0 || (pattern && !pattern.test(value)))
    throw new ReceiptError(file, "schema", `${field} is invalid`);
  return value;
}

function artifactSchema(value: unknown, file: string): Artifact {
  const entry = object(value, file, "artifact");
  return {
    path: text(entry.path, file, "artifact.path"),
    sha256: text(entry.sha256, file, "artifact.sha256", HASH),
  };
}

export function readReceipt(file: string): Receipt {
  let raw: unknown;
  try {
    if (statSync(file).size > MAX_BYTES) throw new Error(`input exceeds ${MAX_BYTES} bytes`);
    raw = JSON.parse(readFileSync(file, "utf8"));
  } catch (error) {
    throw new ReceiptError(file, "artifact-json", String(error));
  }
  const value = object(raw, file, "receipt");
  if (value.schema !== 1 || !Array.isArray(value.images) || !Array.isArray(value.cases))
    throw new ReceiptError(file, "schema", "schema must be 1 with images and cases arrays");
  const receipt: Receipt = {
    schema: 1,
    group: text(value.group, file, "group"),
    testedSha: text(value.testedSha, file, "testedSha", SHA),
    baseSha: text(value.baseSha, file, "baseSha", SHA),
    standingSha: text(value.standingSha, file, "standingSha", SHA),
    images: value.images.map((item) => {
      const image = object(item, file, "image");
      return {
        revision: text(image.revision, file, "image.revision", SHA),
        digest: text(image.digest, file, "image.digest", DIGEST),
        version: artifactSchema(image.version, file),
      };
    }),
    cases: value.cases.map((item) => {
      const entry = object(item, file, "case");
      const artifacts = object(entry.artifacts, file, "case.artifacts");
      if (
        typeof entry.exitStatus !== "number" ||
        !Number.isInteger(entry.exitStatus) ||
        entry.exitStatus < 0 ||
        entry.exitStatus > 255
      )
        throw new ReceiptError(
          file,
          "schema",
          "case.exitStatus must be an original process exit status"
        );
      return {
        id: text(entry.id, file, "case.id"),
        test: text(entry.test, file, "case.test"),
        armRevision: text(entry.armRevision, file, "case.armRevision", SHA),
        driverImageDigest: text(entry.driverImageDigest, file, "case.driverImageDigest", DIGEST),
        armImageDigest: text(entry.armImageDigest, file, "case.armImageDigest", DIGEST),
        driverExecutableSha256: text(
          entry.driverExecutableSha256,
          file,
          "case.driverExecutableSha256",
          HASH
        ),
        exitStatus: entry.exitStatus,
        artifacts: {
          driverLog: artifactSchema(artifacts.driverLog, file),
          exitStatus: artifactSchema(artifacts.exitStatus, file),
          driverExecutableHash: artifactSchema(artifacts.driverExecutableHash, file),
          daemonLog: artifactSchema(artifacts.daemonLog, file),
          podsLog: artifactSchema(artifacts.podsLog, file),
          cohort: artifactSchema(artifacts.cohort, file),
        },
      };
    }),
  };
  if (value.report !== undefined) {
    const report = object(value.report, file, "report");
    receipt.report = {
      mainCohort: artifactSchema(report.mainCohort, file),
      unansweredCohort: artifactSchema(report.unansweredCohort, file),
      combinedCohort: artifactSchema(report.combinedCohort, file),
      reportOutput: artifactSchema(report.reportOutput, file),
      controlsOutput: artifactSchema(report.controlsOutput, file),
    };
  }
  return receipt;
}

function retained(file: string, artifact: Artifact): string {
  if (isAbsolute(artifact.path))
    throw new ReceiptError(
      file,
      "artifact-path",
      `${artifact.path} is not relative to the receipt`
    );
  const path = resolve(dirname(file), artifact.path);
  if (!existsSync(path)) throw new ReceiptError(file, "artifact-missing", artifact.path);
  let body: Buffer;
  try {
    body = readFileSync(path);
  } catch (error) {
    throw new ReceiptError(file, "artifact-missing", `${artifact.path}: ${String(error)}`);
  }
  if (createHash("sha256").update(body).digest("hex") !== artifact.sha256)
    throw new ReceiptError(file, "artifact-hash", artifact.path);
  return body.toString("utf8");
}

function readCohort(
  body: string,
  file: string,
  entry: CaseReceipt,
  definition: ProofCase
): Record<string, unknown> {
  let raw: unknown;
  try {
    raw = JSON.parse(body);
  } catch (error) {
    throw new ReceiptError(file, "cohort-json", `${entry.id}: ${String(error)}`);
  }
  const cohort = object(raw, file, `${entry.id} cohort`);
  if (
    cohort.schema !== 1 ||
    cohort.source !== "fixture" ||
    ["claims", "rounds", "slowSteps"].some((key) => {
      const rows = cohort[key];
      return (
        !Array.isArray(rows) ||
        rows.some((row) => typeof row !== "object" || row === null || Array.isArray(row))
      );
    })
  )
    throw new ReceiptError(
      file,
      "cohort-schema",
      `${entry.id}: expected schema 1, fixture source and claims, rounds and slowSteps object arrays`
    );
  const provenance = object(cohort.provenance, file, `${entry.id} cohort provenance`);
  if (provenance.arm !== definition.arm)
    throw new ReceiptError(
      file,
      "cohort-arm",
      `${entry.id}: captured arm differs from the inventory`
    );
  if (provenance.variant !== definition.variant)
    throw new ReceiptError(
      file,
      "cohort-variant",
      `${entry.id}: captured variant differs from the inventory`
    );
  if (provenance.revision !== entry.armRevision)
    throw new ReceiptError(
      file,
      "cohort-revision",
      `${entry.id}: captured revision differs from the arm revision`
    );
  const image = typeof provenance.image === "string" ? provenance.image.split("@") : [];
  if (image.length !== 2 || !image[0] || image[1] !== entry.armImageDigest)
    throw new ReceiptError(
      file,
      "cohort-image",
      `${entry.id}: captured worker image differs from the arm image digest`
    );
  const configured = (
    provenance.configuration as
      | { runtime?: { kubernetes?: { image?: unknown } } }
      | undefined
      | null
  )?.runtime?.kubernetes?.image;
  const configuredImage = typeof configured === "string" ? configured.split("@") : [];
  const field = "provenance.configuration.runtime.kubernetes.image";
  if (
    configuredImage.length !== 2 ||
    !/^\S+$/.test(configuredImage[0]) ||
    !DIGEST.test(configuredImage[1])
  )
    throw new ReceiptError(
      file,
      "cohort-configured-image",
      `${entry.id}: ${field} must name a digest-pinned worker image`
    );
  if (configuredImage[1] !== entry.armImageDigest)
    throw new ReceiptError(
      file,
      "cohort-configured-image",
      `${entry.id}: ${field} differs from the arm image digest`
    );
  return cohort;
}

function verifyGroup(
  file: string,
  receipt: Receipt,
  expectedSha: string,
  imageDigests: Map<string, string>
): void {
  if (!Object.hasOwn(GROUPS, receipt.group))
    throw new ReceiptError(file, "group-unknown", receipt.group);
  const expected = GROUPS[receipt.group];
  if (receipt.testedSha !== expectedSha)
    throw new ReceiptError(file, "tested-sha", `expected ${expectedSha}, got ${receipt.testedSha}`);
  if (receipt.baseSha !== BASE || receipt.standingSha !== STANDING)
    throw new ReceiptError(file, "control-pin", "base or standing revision differs from its pin");
  if (
    !isDeepStrictEqual(
      receipt.cases.map((entry) => entry.id),
      expected.map((entry) => entry.id)
    )
  )
    throw new ReceiptError(
      file,
      "group-cases",
      `expected exactly ${expected.map((entry) => entry.id).join(", ")}`
    );
  const revisionOf = (arm: string): string =>
    arm === "base" || arm === "partial" ? BASE : arm === "standing" ? STANDING : expectedSha;
  const revisions = new Set([expectedSha, ...expected.map((entry) => revisionOf(entry.arm))]);
  if (
    receipt.images.length !== revisions.size ||
    new Set(receipt.images.map((image) => image.revision)).size !== revisions.size
  )
    throw new ReceiptError(
      file,
      "image-revisions",
      "images must name exactly the selected revisions"
    );
  const localImages = new Map<string, string>();
  for (const image of receipt.images) {
    if (!revisions.has(image.revision))
      throw new ReceiptError(file, "image-revisions", image.revision);
    const prior = imageDigests.get(image.revision);
    if (prior !== undefined && prior !== image.digest)
      throw new ReceiptError(file, "image-digest", `mixed image digests for ${image.revision}`);
    imageDigests.set(image.revision, image.digest);
    localImages.set(image.revision, image.digest);
    const firstLine = retained(file, image.version).split("\n")[0];
    if (!firstLine.startsWith("legion ") || !firstLine.endsWith(` commit ${image.revision}`))
      throw new ReceiptError(file, "image-version", `version file must name ${image.revision}`);
  }
  const cohorts: Record<string, unknown>[] = [];
  for (const [index, entry] of receipt.cases.entries()) {
    const definition = expected[index];
    if (entry.test !== definition.test || entry.armRevision !== revisionOf(definition.arm))
      throw new ReceiptError(
        file,
        "case-revision",
        `${entry.id} test or arm revision differs from the inventory`
      );
    if (
      entry.driverImageDigest !== localImages.get(expectedSha) ||
      entry.armImageDigest !== localImages.get(entry.armRevision)
    )
      throw new ReceiptError(
        file,
        "image-digest",
        `${entry.id} driver or arm image differs from its revision's image`
      );
    const artifacts = Object.fromEntries(
      Object.entries(entry.artifacts).map(([name, artifact]) => [name, retained(file, artifact)])
    );
    if (artifacts.exitStatus !== `${entry.exitStatus}\n`)
      throw new ReceiptError(
        file,
        "case-status",
        `${entry.id} status differs from the retained original exit status`
      );
    if (artifacts.driverExecutableHash !== `${entry.driverExecutableSha256}\n`)
      throw new ReceiptError(
        file,
        "driver-hash",
        `${entry.id} executable hash differs from its retained build hash`
      );
    const finding = validateCase(definition, entry.exitStatus, artifacts.driverLog)[0];
    if (finding) throw new ReceiptError(file, finding.kind, finding.message);
    const cohort = readCohort(artifacts.cohort, file, entry, definition);
    if (entry.id === "head-pause") {
      const row = pauseDecisionRow(
        artifacts.driverLog
          .split("\n")
          .map((line) => (line.startsWith("\x16") ? line.slice(1) : line))
      );
      if (row === undefined || !isDeepStrictEqual(cohort.rounds, [row]))
        throw new ReceiptError(
          file,
          "cohort-pause",
          "head-pause cohort must retain exactly the driver's DECISION-TIMES round"
        );
    }
    cohorts.push(cohort);
  }
  if (receipt.group !== "head-main-unanswered") {
    if (receipt.report !== undefined)
      throw new ReceiptError(
        file,
        "report-group",
        "only head-main-unanswered owns report evidence"
      );
    return;
  }
  const evidence = receipt.report;
  if (!evidence)
    throw new ReceiptError(file, "report-missing", "main and U report evidence is required");
  const body = Object.fromEntries(
    Object.entries(evidence).map(([name, artifact]) => [name, retained(file, artifact)])
  );
  if (
    !isDeepStrictEqual(evidence.mainCohort, receipt.cases[0].artifacts.cohort) ||
    !isDeepStrictEqual(evidence.unansweredCohort, receipt.cases[1].artifacts.cohort)
  )
    throw new ReceiptError(
      file,
      "report-combination",
      "report must use the selected cases' cohorts"
    );
  try {
    const [main, unanswered] = cohorts;
    const combined = {
      ...main,
      claims: [...(main.claims as unknown[]), ...(unanswered.claims as unknown[])],
      rounds: [...(main.rounds as unknown[]), ...(unanswered.rounds as unknown[])],
      snapshots: [...(main.snapshots as unknown[]), ...(unanswered.snapshots as unknown[])],
      observedAt: unanswered.observedAt,
    };
    const captured = object(JSON.parse(body.combinedCohort), file, "combined cohort");
    if (!isDeepStrictEqual(captured, combined))
      throw new ReceiptError(
        file,
        "report-combination",
        "combined cohort differs from main plus U"
      );
    const report = evaluate(captured);
    if (report.verdict !== "pass") throw new ReceiptError(file, "report-verdict", report.reason);
    const expectedReport = `${JSON.stringify(report, null, 2)}\npod update scheduling report: PASS — ${report.reason}\n`;
    if (body.reportOutput !== expectedReport)
      throw new ReceiptError(file, "report-output", "retained report differs from evaluation");
    const expectedControls = `${controls(captured).join("\n")}\npod update scheduling report controls: PASS\n`;
    if (body.controlsOutput !== expectedControls)
      throw new ReceiptError(
        file,
        "report-controls",
        "retained controls differ from rerun controls"
      );
  } catch (error) {
    if (error instanceof ReceiptError) throw error;
    throw new ReceiptError(file, "report-evidence", String(error));
  }
}

export function verifyReceipts(expectedSha: string, files: string[]): void {
  if (!SHA.test(expectedSha))
    throw new ReceiptError("receipts", "tested-sha", "expected SHA must be a full commit SHA");
  const seen = new Set<string>();
  const imageDigests = new Map<string, string>();
  for (const file of files) {
    const receipt = readReceipt(file);
    if (seen.has(receipt.group)) throw new ReceiptError(file, "group-duplicate", receipt.group);
    seen.add(receipt.group);
    verifyGroup(file, receipt, expectedSha, imageDigests);
  }
  const missing = Object.keys(GROUPS).filter((group) => !seen.has(group));
  if (missing.length > 0) throw new ReceiptError("receipts", "group-missing", missing.join(", "));
}

export function writeReceipt(
  directory: string,
  group: string,
  testedSha: string,
  images: { head: string; base?: string; standing?: string }
): string {
  const file = join(directory, group, "receipt.json");
  if (!Object.hasOwn(GROUPS, group)) throw new ReceiptError(file, "group-unknown", group);
  const definitions = GROUPS[group];
  if (!SHA.test(testedSha))
    throw new ReceiptError(file, "tested-sha", "expected a full commit SHA");
  if (existsSync(file))
    throw new ReceiptError(file, "receipt-exists", "use a fresh evidence directory");
  const artifact = (path: string): Artifact => {
    try {
      return {
        path: relative(dirname(file), path),
        sha256: createHash("sha256").update(readFileSync(path)).digest("hex"),
      };
    } catch (error) {
      throw new ReceiptError(file, "artifact-missing", `${path}: ${String(error)}`);
    }
  };
  const revisionOf = (arm: string): string =>
    arm === "base" || arm === "partial" ? BASE : arm === "standing" ? STANDING : testedSha;
  const imageOf = (revision: string): string => {
    const image =
      revision === testedSha ? images.head : revision === BASE ? images.base : images.standing;
    const digest = image?.split("@")[1];
    if (!digest || !DIGEST.test(digest))
      throw new ReceiptError(file, "image-digest", `no pinned image for ${revision}`);
    return digest;
  };
  const receipt: Receipt = {
    schema: 1,
    group,
    testedSha,
    baseSha: BASE,
    standingSha: STANDING,
    images: [...new Set([testedSha, ...definitions.map((entry) => revisionOf(entry.arm))])].map(
      (revision) => ({
        revision,
        digest: imageOf(revision),
        version: artifact(
          join(
            directory,
            revision === testedSha
              ? "worker-image-version.txt"
              : `worker-image-version-${revision.slice(0, 12)}.txt`
          )
        ),
      })
    ),
    cases: definitions.map((entry) => {
      const caseDirectory = join(directory, entry.id);
      const status = readFileSync(join(caseDirectory, "driver.status"), "utf8");
      if (!/^(0|[1-9][0-9]{0,2})\n$/.test(status) || Number(status) > 255)
        throw new ReceiptError(file, "case-status", `${entry.id} has no original exit status`);
      const executableHash = readFileSync(
        join(caseDirectory, "driver-executable.sha256"),
        "utf8"
      ).trimEnd();
      if (!HASH.test(executableHash))
        throw new ReceiptError(file, "driver-hash", `${entry.id} has no executable SHA-256`);
      return {
        id: entry.id,
        test: entry.test,
        armRevision: revisionOf(entry.arm),
        driverImageDigest: imageOf(testedSha),
        armImageDigest: imageOf(revisionOf(entry.arm)),
        driverExecutableSha256: executableHash,
        exitStatus: Number(status),
        artifacts: {
          driverLog: artifact(join(caseDirectory, "driver.log")),
          exitStatus: artifact(join(caseDirectory, "driver.status")),
          driverExecutableHash: artifact(join(caseDirectory, "driver-executable.sha256")),
          daemonLog: artifact(join(caseDirectory, "daemon.jsonl")),
          podsLog: artifact(join(caseDirectory, "pods.log")),
          cohort: artifact(join(caseDirectory, "cohort.json")),
        },
      };
    }),
  };
  if (group === "head-main-unanswered") {
    receipt.report = {
      mainCohort: receipt.cases[0].artifacts.cohort,
      unansweredCohort: receipt.cases[1].artifacts.cohort,
      combinedCohort: artifact(join(directory, "cohort.json")),
      reportOutput: artifact(join(directory, "report.log")),
      controlsOutput: artifact(join(directory, "report-controls.log")),
    };
  }
  verifyGroup(file, receipt, testedSha, new Map());
  mkdirSync(dirname(file), { recursive: true });
  const temporary = `${file}.${process.pid}.tmp`;
  writeFileSync(temporary, `${JSON.stringify(receipt, null, 2)}\n`, { flag: "wx" });
  renameSync(temporary, file);
  return file;
}

if (import.meta.main) {
  try {
    const [command, ...args] = process.argv.slice(2);
    if (command === "select") {
      const selection = parseSelection(args);
      if (selection.mode === "list") console.log(selection.groups.join("\n"));
      else if (selection.mode === "verify") {
        verifyReceipts(selection.expectedSha ?? "", selection.receipts ?? []);
        console.log("pod update scheduling kind e2e: PASS (verified complete proof receipts)");
      } else {
        console.log(`mode=${selection.mode}`);
        console.log(`groups=(${selection.groups.join(" ")})`);
        console.log(
          `cases=(${selection.cases.map((entry) => `${entry.arm}:${entry.variant}:${entry.test}`).join(" ")})`
        );
        console.log(`arms=(${[...new Set(selection.cases.map((entry) => entry.arm))].join(" ")})`);
        console.log(`base=${BASE}\nstanding=${STANDING}`);
      }
    } else if (command === "validate-case") {
      const [id, statusFile, logFile, ...extra] = args;
      const entry = Object.values(GROUPS)
        .flat()
        .find((candidate) => candidate.id === id);
      if (!entry || !statusFile || !logFile || extra.length > 0)
        throw new ReceiptError("case", "usage", "validate-case ID STATUS_FILE LOG_FILE");
      const status = readFileSync(statusFile, "utf8");
      if (!/^(0|[1-9][0-9]{0,2})\n$/.test(status) || Number(status) > 255)
        throw new ReceiptError(logFile, "case-status", "invalid original exit status");
      const findings = validateCase(entry, Number(status), readFileSync(logFile, "utf8"));
      for (const finding of findings) {
        console.error(`${logFile}: ${finding.kind}: ${finding.message}`);
      }
      if (findings.length > 0) process.exitCode = 1;
    } else if (command === "write") {
      const [directory, group, sha, head, base, standing, ...extra] = args;
      if (!directory || !group || !sha || !head || extra.length > 0)
        throw new ReceiptError(
          "receipt",
          "usage",
          "write DIRECTORY GROUP SHA HEAD_IMAGE [BASE_IMAGE STANDING_IMAGE]"
        );
      console.log(writeReceipt(directory, group, sha, { head, base, standing }));
    } else throw new ReceiptError("receipt", "usage", "use select, validate-case, or write");
  } catch (error) {
    console.error(String(error));
    process.exitCode = error instanceof ReceiptError && error.kind === "usage" ? 2 : 1;
  }
}
