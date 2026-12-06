import { describe, expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { mkdirSync, readFileSync, symlinkSync, writeFileSync } from "node:fs";
import { join, resolve } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { requireHostTools } from "@legion/test-fixtures/host-tools";
import { checks, validateControls, validateRegistry } from "./project-privacy/registry";
import { parseOptions, requireOutside, validateSelection } from "./project-privacy/inputs";
import { Ledger, retainedStatus, scanEvidence, writeEvidence } from "./project-privacy/ledger";
import type { CheckDefinition, ControlDefinition } from "./project-privacy/ledger";
import { consumeEvent, execute, finish } from "./project-privacy/runner";

// This inventory is unit coverage for the runner, not a privacy-check result.
test("canonicalCaseCoverage", () => {
  validateRegistry();
  expect(checks).toHaveLength(17);
  // Verification v39 adds six identities to v37's stale 378 count.
  expect(checks.reduce((count, check) => count + check.requiredCases.length, 0)).toBe(384);
  const identities = checks.flatMap((check) => check.requiredCases.map((identity) => `${check.id}#${identity}`)).join("\n") + "\n";
  expect(createHash("sha256").update(identities).digest("hex")).toBe("acf3c438d9bc1bbf76493cb314f62fc0b907905412b02aefe2bc9add404b03e0");
  for (const check of checks) {
    for (const identity of check.requiredCases) {
      const entry = check.cases.find((candidate) => candidate.id === identity);
      expect(entry, `${check.id}: ${identity}`).toBeDefined();
      expect(entry!.rows.length).toBeGreaterThan(0);
      for (const row of entry!.rows) {
        expect(row.predicate.length).toBeGreaterThan(0);
        expect(row.assertions.length).toBeGreaterThan(0);
        expect(row.client).toMatch(/^(broker|dispatch|listener|daemon|return)\.sh$/);
        expect(row.source.length).toBeGreaterThan(0);
      }
    }
  }
});

const tokenGate = checks.find((check) => check.id === "c-token-gate")!;
const preservation = "TestTheSessionPreservationServiceIsHeldToItsProjectsRepositories/";

test("tokenGateCarriesTheV39NamesAndNamedControls", () => {
  expect(tokenGate.requiredCases).toHaveLength(45);
  const added = ["cachedProxyUseReauthorizesBeforeForwarding", "cachedProxyUseOfRemovedRepositoryDoesNotForward",
    "cachedProxyUseDuringR13OutageDoesNotForward", "authorizedCachedValueIsReusedWithoutRemint",
    "carriedProxyCallSurvivesRemovedRepositoryOnCacheMiss", "carriedProxyCallSurvivesR13OutageOnCacheMiss"].map((name) => preservation + name);
  // The registry keeps the approved command's order: the six names stand in v39's positions.
  const positions = added.map((identity) => tokenGate.requiredCases.indexOf(identity));
  expect(positions.every((position) => position >= 0)).toBe(true);
  expect(positions).toEqual([...positions].sort((left, right) => left - right));
  expect(tokenGate.requiredControls.map((entry) => entry.id)).toEqual(["cached-use-skips-authorization", "carried-withdrawal-cuts-call", "carried-outage-cuts-call"]);
  expect(tokenGate.requiredControls[0]!.cases).toEqual([added[1]!, added[2]!]);
  expect(tokenGate.requiredControls[1]!.cases).toEqual([added[4]!]);
  expect(tokenGate.requiredControls[2]!.cases).toEqual([added[5]!]);
  for (const check of checks) if (check !== tokenGate) expect(check.requiredControls).toEqual([]);
});

test("carriedRowsUseTheNativeExpiryMarginAndMarkTheUnapprovedSetupPending", () => {
  for (const name of ["carriedProxyCallSurvivesRemovedRepositoryOnCacheMiss", "carriedProxyCallSurvivesR13OutageOnCacheMiss"]) {
    const rows = tokenGate.cases.find((entry) => entry.id === preservation + name)!.rows;
    expect(rows.map((row) => row.id)).toEqual(["mechanism", "r13-change", "carried-call-survives", "observation-lines", "control-observation"]);
    const text = rows.map((row) => row.predicate).join("\n");
    expect(text).toContain("six minutes");
    expect(text).toContain("expiry_margin");
    expect(text).toContain("No clock, watch interval, KeepValues switch, policy change, source reread, cache endpoint or proxy restart is used");
    expect(text).not.toMatch(/signed .*reread|append JSON whitespace|continued=/);
    expect(text).not.toContain("no member, issue or alias route to A");
    expect(text).not.toContain("change only carryRead");
    expect(rows.find((row) => row.id === "r13-change")!.predicate).toContain("Pending corrected planner body");
    expect(rows.find((row) => row.id === "control-observation")!.predicate).toContain("pending the corrected planner body");
  }
  for (const name of ["cachedProxyUseReauthorizesBeforeForwarding", "authorizedCachedValueIsReusedWithoutRemint"]) {
    expect(tokenGate.cases.find((entry) => entry.id === preservation + name)!.rows[0]!.predicate).toContain("one-hour token lifetime");
  }
});

const scratch = temporaryDirectories("project-privacy");
const selectedCounts: Record<string, number> = {
  "c-token-gate": 45, "c-switch-barrier": 95, "c-daemon-state": 24,
  "c-daemon-features": 7, "c-daemon-envoy-credential": 10, "c-daemon-output": 9,
  "c-daemon-withheld-read": 20, "c-daemon-return-to-public": 23,
  "c-bucket-grant": 1, "c-bucket-exists": 24, "c-all-public": 7,
  "c-repositories-route": 11, "c-held-issues-route": 16,
  "c-admitted-repositories-route": 25, "c-listener-text-reads": 15,
  "c-private-watch-reads": 41, "c-return-destination-integration": 11,
};

test("canonicalCountsMatchTheExactCommands", () => {
  for (const check of checks) expect(check.requiredCases.length, check.id).toBe(selectedCounts[check.id]);
});

test("aTopLevelOwnsChildrenNotRepeatedInTheCommand", () => {
  const output = checks.find((check) => check.id === "c-daemon-output")!;
  const parent = output.cases.find((entry) => entry.id === "TestTheDaemonsOutputFollowsTheStateItReadLast")!;
  expect(parent.rows.some((row) => row.id === "table-storeBound")).toBe(true);
  expect(parent.rows.some((row) => row.id === "table-failedInsert")).toBe(true);
  const listener = checks.find((check) => check.id === "c-listener-text-reads")!;
  expect(listener.cases[0]!.rows.some((row) => row.id === "table-interestRead")).toBe(true);
});

const commonCheck = checks.find((check) => check.id === "c-bucket-grant")!;
function args(check = commonCheck): string[] {
  return ["--check", check.id, "--head", "a".repeat(40), "--base", "b".repeat(40),
    "--evidence-dir", "/tmp/privacy-evidence", "--required-cases", check.requiredCases.join(" ")];
}

describe("consumer-visible input failures", () => {
  test("unknownCheckFails", () => {
    const argv = args(); argv[1] = "unknown";
    expect(() => parseOptions(argv)).toThrow("unknown check");
  });
  test("absentInputsFail", () => {
    for (let index = 0; index < 10; index += 2) {
      const argv = args(); argv.splice(index, 2);
      expect(() => parseOptions(argv)).toThrow("absent");
    }
    expect(() => parseOptions(["--check"])).toThrow("absent");
  });
  test("emptyRequiredSetFails", () => {
    expect(() => validateSelection(commonCheck, [])).toThrow("empty");
  });
  test("narrowedRequiredSetFails", () => {
    const check = checks.find((candidate) => candidate.requiredCases.length > 1)!;
    expect(() => validateSelection(check, check.requiredCases.slice(1))).toThrow("narrowed");
  });
  test("duplicateRequiredSetFails", () => {
    expect(() => validateSelection(commonCheck, [...commonCheck.requiredCases, commonCheck.requiredCases[0]!])).toThrow("duplicate");
  });
  test("unknownRequiredSetFails", () => {
    expect(() => validateSelection(commonCheck, [...commonCheck.requiredCases, "UnknownIdentity"])).toThrow("unknown");
  });
  test("singleUnquotedIdentityIsValid", () => {
    expect(parseOptions(args()).requiredCases).toEqual(commonCheck.requiredCases);
  });
  test("onlyThePairedExecutorRequiresImageInputs", () => {
    expect(parseOptions(args()).privateWatchImage).toBeUndefined();
    const paired = checks.find((check) => check.executor === "paired-ci")!;
    expect(() => parseOptions(args(paired))).toThrow("real-watch");
    const extra = ["--private-watch-image", `sha256:${"c".repeat(64)}`, "--private-watch-revision", "d".repeat(40)];
    expect(parseOptions([...args(paired), ...extra]).privateWatchRevision).toBe("d".repeat(40));
    expect(() => parseOptions([...args(), ...extra])).toThrow("paired-CI");
    expect(new Set(checks.map((check) => check.executor))).toEqual(new Set(["builds", "grade", "paired-ci"]));
  });
  test("unknownAndDuplicateOptionsFail", () => {
    expect(() => parseOptions([...args(), "--unknown", "value"])).toThrow("unknown option");
    expect(() => parseOptions([...args(), "--head", "a".repeat(40)])).toThrow("duplicate option");
  });
});

const fixture: CheckDefinition = {
  id: "fixture-check", executor: "builds", requiredCases: ["Parent", "Parent/child"],
  cases: [
    { id: "Parent", rows: [
      { id: "table", predicate: "all independent parent behavior rows execute", assertions: ["parent-table"], client: "dispatch.sh", source: "unit fixture" },
      { id: "implicit", predicate: "the parent also owns a child absent from repeated selectors", assertions: ["implicit-child"], client: "dispatch.sh", source: "unit fixture" },
    ] },
    { id: "Parent/child", parent: "Parent", rows: [
      { id: "response", predicate: "the real response refuses a foreign project", assertions: ["foreign-refusal"], client: "dispatch.sh", source: "unit fixture" },
    ] },
  ], controls: [],
};
const control: ControlDefinition = {
  id: "foreign-answer", matches: [{ case: "Parent/child", row: "response", assertion: "foreign-refusal", mismatch: "foreign-data-returned" }],
  protection: "foreign-key boundary", overlay: "remove that boundary only", binary: "dispatch",
};
const mismatch = control.matches[0]!.mismatch;
fixture.controls.push(control);

function asserted(ledger: Ledger, caseId: string, outcome: "passed" | "failed" | "skipped" = "passed", extra: Record<string, unknown> = {}): void {
  const entry = fixture.cases.find((candidate) => candidate.id === caseId)!;
  for (const row of entry.rows) for (const assertion of row.assertions) {
    ledger.recordAssertion({ case: caseId, row: row.id, assertion, observation: { status: outcome === "failed" ? 200 : 404 }, outcome, ...extra });
  }
}

function complete(ledger: Ledger): void {
  asserted(ledger, "Parent/child"); ledger.completeCase("Parent/child");
  asserted(ledger, "Parent"); ledger.completeCase("Parent");
}

test("completeAssertionsAreTheOnlyPassingAttempt", () => {
  const ledger = new Ledger(fixture, "attempt", "positive");
  complete(ledger);
  expect(ledger.finish()).toMatchObject({ ok: true, passed: 2, failed: 0, skipped: 0, missing: 0 });
});

test("missingTerminalFails", () => {
  const ledger = new Ledger(fixture, "attempt", "positive");
  asserted(ledger, "Parent/child"); asserted(ledger, "Parent");
  expect(ledger.finish()).toMatchObject({ ok: false, missing: 2 });
});

test("missingChildFails", () => {
  const ledger = new Ledger(fixture, "attempt", "positive");
  asserted(ledger, "Parent");
  try { ledger.completeCase("Parent"); } catch { /* the attempted parent pass stays failed */ }
  expect(ledger.finish().ok).toBe(false);
  expect(ledger.finish().missing).toBeGreaterThan(0);
});

test("failedChildFailsPassingParent", () => {
  const ledger = new Ledger(fixture, "attempt", "positive");
  asserted(ledger, "Parent/child", "failed", { category: "behavior" }); ledger.completeCase("Parent/child");
  asserted(ledger, "Parent"); ledger.completeCase("Parent");
  expect(ledger.finish().ok).toBe(false);
  expect(ledger.finish().failed).toBeGreaterThanOrEqual(2);
});

test("missingImplicitChildFails", () => {
  const ledger = new Ledger(fixture, "attempt", "positive");
  asserted(ledger, "Parent/child"); ledger.completeCase("Parent/child");
  ledger.recordAssertion({ case: "Parent", row: "table", assertion: "parent-table", observation: { rows: 1 }, outcome: "passed" });
  try { ledger.completeCase("Parent"); } catch { /* a printed parent name cannot hide the absent row */ }
  expect(ledger.finish().ok).toBe(false);
});

test("duplicateTerminalFails", () => {
  const ledger = new Ledger(fixture, "attempt", "positive");
  complete(ledger);
  expect(() => ledger.completeCase("Parent/child")).toThrow();
  expect(ledger.finish().ok).toBe(false);
});

test("duplicateAssertionFails", () => {
  const ledger = new Ledger(fixture, "attempt", "positive");
  asserted(ledger, "Parent/child");
  expect(() => asserted(ledger, "Parent/child")).toThrow();
  expect(ledger.finish().ok).toBe(false);
});

test("skippedTerminalFails", () => {
  const ledger = new Ledger(fixture, "attempt", "positive");
  asserted(ledger, "Parent/child", "skipped"); ledger.completeCase("Parent/child");
  asserted(ledger, "Parent"); ledger.completeCase("Parent");
  expect(ledger.finish().ok).toBe(false);
  expect(ledger.finish().skipped).toBeGreaterThan(0);
});

test("noExecutedAssertionFails", () => {
  const ledger = new Ledger(fixture, "attempt", "positive");
  try { ledger.completeCase("Parent/child"); } catch { /* no assertion means no successful terminal */ }
  expect(ledger.finish().ok).toBe(false);
  expect(() => ledger.recordAssertion({ case: "Parent", row: "table", assertion: "parent-table", observation: {}, outcome: "passed" })).toThrow();
});

test("clientCannotAuthorATerminalVerdict", () => {
  const ledger = new Ledger(fixture, "attempt", "positive");
  expect(() => consumeEvent(ledger, { type: "terminal", case: "Parent", outcome: "passed" }, true)).toThrow("client-authored");
  expect(() => consumeEvent(ledger, { type: "assertion" }, false)).toThrow("startup");
});

test("ineffectiveControlFails", () => {
  const ledger = new Ledger(fixture, "attempt", control.id, control);
  complete(ledger);
  expect(ledger.finish().ok).toBe(false);
});

test("unrelatedControlFailureFails", () => {
  for (const category of ["build", "startup", "authentication", "timeout", "fixture"] as const) {
    const ledger = new Ledger(fixture, "attempt", control.id, control);
    asserted(ledger, "Parent/child", "failed", { category, mismatch }); ledger.completeCase("Parent/child");
    asserted(ledger, "Parent"); ledger.completeCase("Parent");
    expect(ledger.finish().ok, category).toBe(false);
  }
  const wrongReason = new Ledger(fixture, "attempt", control.id, control);
  asserted(wrongReason, "Parent/child", "failed", { category: "behavior", mismatch: "wrong-reason" }); wrongReason.completeCase("Parent/child");
  asserted(wrongReason, "Parent"); wrongReason.completeCase("Parent");
  expect(wrongReason.finish().ok).toBe(false);
});

test("matchingControlPreservesItsRawFailure", () => {
  const ledger = new Ledger(fixture, "attempt", control.id, control);
  asserted(ledger, "Parent/child", "failed", { category: "behavior", mismatch }); ledger.completeCase("Parent/child");
  asserted(ledger, "Parent"); ledger.completeCase("Parent");
  expect(ledger.finish().ok).toBe(true);
  expect(ledger.finish().failed).toBeGreaterThan(0);
});

test("controlMatrixCannotOmitOrInventWrongBehaviors", () => {
  expect(() => validateControls(commonCheck, [])).toThrow("no concrete");
  const first = commonCheck.cases[0]!;
  const canonical = { ...control, matches: [{ case: first.id, row: first.rows[0]!.id, assertion: first.rows[0]!.assertions[0]!, mismatch }],
    obligations: commonCheck.controlObligations.map((entry) => entry.id) };
  expect(validateControls(commonCheck, [canonical])).toHaveLength(1);
  expect(() => validateControls(commonCheck, [{ ...canonical, obligations: [] }])).toThrow();
  expect(() => validateControls(commonCheck, [{ ...canonical, obligations: ["invented"] }])).toThrow();
  expect(() => validateControls(commonCheck, [canonical, canonical])).toThrow("duplicate");
});

test("namedControlsCannotBeOmittedOrMisdirected", () => {
  const obligations = tokenGate.controlObligations.map((entry) => entry.id);
  const named = tokenGate.requiredControls.map((required) => ({
    id: required.id, protection: "the one protection", overlay: "overlay outside the checkout", binary: "cipherd", obligations,
    matches: required.cases.map((identity) => {
      const row = tokenGate.cases.find((entry) => entry.id === identity)!.rows.at(-1)!;
      return { case: identity, row: row.id, assertion: row.assertions[0]!, mismatch: "upstream-observed-the-forbidden-use" };
    }),
  }));
  expect(validateControls(tokenGate, named)).toHaveLength(3);
  expect(() => validateControls(tokenGate, named.slice(1))).toThrow("omits named control cached-use-skips-authorization");
  const narrowed = [{ ...named[0]!, matches: named[0]!.matches.slice(0, 1) }, ...named.slice(1)];
  expect(() => validateControls(tokenGate, narrowed)).toThrow("does not match");
});

test("aGroupedControlMustCatchEveryMatch", () => {
  const grouped: ControlDefinition = { ...control, id: "grouped", matches: [
    control.matches[0]!, { case: "Parent", row: "table", assertion: "parent-table", mismatch: "parent-protection-removed" },
  ] };
  const check = { ...fixture, controls: [grouped] };
  const caught = new Ledger(check, "attempt", grouped.id, grouped);
  asserted(caught, "Parent/child", "failed", { category: "behavior", mismatch }); caught.completeCase("Parent/child");
  caught.recordAssertion({ case: "Parent", row: "table", assertion: "parent-table", observation: { forwarded: true }, outcome: "failed", category: "behavior", mismatch: "parent-protection-removed" });
  caught.recordAssertion({ case: "Parent", row: "implicit", assertion: "implicit-child", observation: { rows: 1 }, outcome: "passed" });
  caught.completeCase("Parent");
  expect(caught.finish().ok).toBe(true);
  const partial = new Ledger(check, "attempt", grouped.id, grouped);
  asserted(partial, "Parent/child", "failed", { category: "behavior", mismatch }); partial.completeCase("Parent/child");
  asserted(partial, "Parent"); partial.completeCase("Parent");
  expect(partial.finish().ok).toBe(false);
  expect(() => new Ledger(check, "attempt", grouped.id, { ...grouped, matches: grouped.matches.slice(0, 1) })).toThrow("registered definition");
});

test("failureIsPreservedThroughTeardown", () => {
  expect(retainedStatus(23, 0, 0)).toBe(23);
  expect(retainedStatus(23, 7, 9)).toBe(23);
  expect(retainedStatus(0, 7, 9)).toBe(7);
  expect(retainedStatus(0, 0, 9)).toBe(9);
});

test("theRealExitTrapPreservesFailureThroughTeardown", () => {
  requireHostTools("bash");
  const result = Bun.spawnSync(["bash", "-c", `
    set -euo pipefail
    . "$1"
    cleanup() { local status=$?; trap - EXIT; true; run_verdict "$status" PASS FAIL; }
    trap cleanup EXIT
    exit 23
  `, "bash", join(import.meta.dir, "run-verdict.sh")]);
  expect(result.exitCode).toBe(23);
  expect(result.stdout.toString()).not.toContain("PASS");
  expect(result.stderr.toString()).toContain("FAIL");
});

test("evidenceContainsAssertionsObservationsAndCounts", () => {
  const directory = join(scratch(), "positive");
  const ledger = new Ledger(fixture, "one-attempt", "positive");
  complete(ledger); writeEvidence(directory, { head: "a".repeat(40), comparison_base: "b".repeat(40) }, ledger);
  const manifest = JSON.parse(readFileSync(join(directory, "manifest.json"), "utf8"));
  const summary = JSON.parse(readFileSync(join(directory, "summary.json"), "utf8"));
  const cases = readFileSync(join(directory, "cases.jsonl"), "utf8").trim().split("\n").map((line) => JSON.parse(line));
  expect(manifest).toMatchObject({ schema_version: 1, check: fixture.id, attempt: "one-attempt", arm: "positive" });
  expect(summary).toMatchObject({ ok: true, passed: 2, failed: 0, skipped: 0, missing: 0 });
  expect(cases.some((event) => event.assertion && event.observation)).toBe(true);
  expect(() => writeEvidence(directory, {}, ledger)).toThrow();
});

test("runGeneratedCredentialsBlockEvidence", () => {
  const directory = scratch();
  const secret = "run-generated-credential-with-distinct-bytes";
  for (const encoded of [secret, encodeURIComponent(secret + "/"), Buffer.from(secret).toString("base64")]) {
    writeFileSync(join(directory, "log"), encoded);
    expect(() => scanEvidence(directory, [encoded === encodeURIComponent(secret + "/") ? secret + "/" : secret])).toThrow();
  }
  writeFileSync(join(directory, "log"), "credential_class=projected");
  expect(() => scanEvidence(directory, [secret])).not.toThrow();
  symlinkSync(join(directory, "log"), join(directory, "linked-log"));
  expect(() => scanEvidence(directory, [secret])).toThrow();
});

test("scratchAndEvidenceCannotResolveIntoTheCheckout", () => {
  const directory = scratch(); const checkout = join(directory, "checkout"); mkdirSync(checkout);
  symlinkSync(checkout, join(directory, "alias"));
  expect(() => requireOutside(checkout, join(checkout, "new", "evidence"))).toThrow("outside");
  expect(() => requireOutside(checkout, join(directory, "alias", "new"))).toThrow("outside");
  expect(requireOutside(checkout, join(directory, "evidence"))).toBe(resolve(directory, "evidence"));
});

test("aSuccessfulEmptyClientIsNotAPrivacyResult", async () => {
  requireHostTools("bash");
  const directory = scratch(); const root = join(directory, "checkout"); const work = join(directory, "work");
  const clientDir = join(root, "scripts/e2e/lib/project-privacy");
  mkdirSync(clientDir, { recursive: true }); mkdirSync(work);
  // This stand-in tests runner failure accounting only. It makes no component decision.
  writeFileSync(join(clientDir, "dispatch.sh"), "exit 0\n");
  const check = { ...fixture, client: "dispatch.sh", controlObligations: [{ id: "required-control", predicate: "the fixture protection is removed", source: "unit fixture" }] };
  writeFileSync(join(work, "run.json"), JSON.stringify({ schema_version: 1, options: { check: fixture.id, head: "a".repeat(40), base: "b".repeat(40) }, check, attempt: "empty-client", evidence: join(directory, "evidence"), work, source: {}, command: ["unit-fixture"] }));
  expect(await execute(root, work)).toBe(1);
  const summary = JSON.parse(readFileSync(join(directory, "evidence", "positive", "summary.json"), "utf8"));
  expect(summary.ok).toBe(false);
  expect(summary.missing).toBe(2);
});

test("anUnavailableClientFailsExplicitly", async () => {
  requireHostTools("bash");
  const directory = scratch(); const root = join(directory, "checkout"); const work = join(directory, "work");
  mkdirSync(root); mkdirSync(work);
  const check = { ...fixture, client: "dispatch.sh", controlObligations: [] };
  writeFileSync(join(work, "run.json"), JSON.stringify({ schema_version: 1, options: { check: fixture.id, head: "a".repeat(40), base: "b".repeat(40) }, check, attempt: "missing-client", evidence: join(directory, "evidence"), work, source: {}, command: ["unit-fixture"] }));
  expect(await execute(root, work)).toBe(1);
  const manifest = JSON.parse(readFileSync(join(directory, "evidence", "positive", "manifest.json"), "utf8"));
  expect(manifest.infrastructure_error).toContain("unavailable process client");
});

test("interruptedAttemptsKeepCompletedObservationsAndTheOriginalFailure", () => {
  const directory = scratch(); const work = join(directory, "work"); const evidence = join(directory, "evidence");
  mkdirSync(join(work, "private"), { recursive: true });
  writeFileSync(join(work, "private", "credentials.json"), JSON.stringify(["a-generated-token-not-in-evidence"]));
  const check = { ...fixture, controls: [], client: "dispatch.sh", controlObligations: [] };
  writeFileSync(join(work, "run.json"), JSON.stringify({ schema_version: 1, options: { check: fixture.id, head: "a".repeat(40), base: "b".repeat(40) }, check, attempt: "interrupted", evidence, work, source: {}, command: ["unit-fixture"] }));
  const partial = new Ledger(check, "interrupted", "positive");
  asserted(partial, "Parent/child"); partial.completeCase("Parent/child");
  writeFileSync(join(work, "positive.jsonl"), partial.events.map((event) => JSON.stringify(event)).join("\n") + "\n");
  expect(finish(work, 23)).toBe(23);
  const summary = JSON.parse(readFileSync(join(evidence, "summary.json"), "utf8"));
  expect(summary).toMatchObject({ ok: false, exit_status: 23, passed: 1, missing: 1 });
  expect(readFileSync(join(evidence, "positive", "cases.jsonl"), "utf8")).toContain("foreign-refusal");
});

test("partialArmsAndAttemptsCannotBePooled", () => {
  const first = new Ledger(fixture, "first", "positive");
  asserted(first, "Parent/child"); first.completeCase("Parent/child");
  const second = new Ledger(fixture, "second", "positive");
  asserted(second, "Parent");
  expect(first.finish().ok).toBe(false);
  expect(second.finish().ok).toBe(false);
});

test("credentialScanFailureCannotPublishAPassingSummary", () => {
  const directory = scratch(); const work = join(directory, "work"); const evidence = join(directory, "evidence");
  const token = "run-generated-token-that-must-not-be-uploaded";
  mkdirSync(join(work, "private"), { recursive: true });
  writeFileSync(join(work, "private", "credentials.json"), JSON.stringify([token]));
  const check = { ...fixture, controls: [], client: "dispatch.sh", controlObligations: [] };
  writeFileSync(join(work, "run.json"), JSON.stringify({ schema_version: 1, options: { check: fixture.id, head: "a".repeat(40), base: "b".repeat(40) }, check, attempt: "leak", evidence, work, source: {}, command: ["unit-fixture"] }));
  const ledger = new Ledger(check, "leak", "positive"); complete(ledger);
  writeEvidence(join(evidence, "positive"), {}, ledger);
  writeFileSync(join(evidence, "positive", "client.log"), token);
  expect(finish(work, 0)).toBe(1);
  expect(JSON.parse(readFileSync(join(evidence, "summary.json"), "utf8"))).toMatchObject({ ok: false, credential_scan_passed: false, exit_status: 1 });
});

test("theRealEntrypointRejectsUnknownChecksAndHasNoPlaceholderHelp", () => {
  requireHostTools("bash");
  const directory = scratch();
  const entrypoint = join(import.meta.dir, "..", "project-privacy.sh");
  const env = { PATH: process.env.PATH ?? "", TMPDIR: directory, BUN_RUNTIME_TRANSPILER_CACHE_PATH: "0" };
  const help = Bun.spawnSync(["bash", entrypoint, "--help"], { env });
  expect(help.exitCode).toBe(0);
  expect(help.stdout.toString()).toContain("--private-watch-image");
  expect(help.stdout.toString()).toContain("c-return-destination-integration (paired-ci)");
  const argv = args(); argv[1] = "unknown-check";
  const rejected = Bun.spawnSync(["bash", entrypoint, ...argv], { env });
  expect(rejected.exitCode).not.toBe(0);
  expect(rejected.stderr.toString()).toContain("unknown check");
  expect(rejected.stdout.toString()).not.toContain("PASS");
});

test("theDriverIsRegisteredElsewhereWithItsNeeds", () => {
  const lists = JSON.parse(readFileSync(join(import.meta.dir, "..", "..", "..", ".github", "e2e-scripts.json"), "utf8"));
  expect(lists.hosted.some((row: { script: string }) => row.script === "project-privacy.sh")).toBe(false);
  const rows = lists.elsewhere.filter((row: { script: string }) => row.script === "project-privacy.sh");
  expect(rows).toHaveLength(1);
  for (const need of ["--head", "--base", "bun", "go", "PostgreSQL", "natsd", "grade Job", "builds Job", "paired-head integration CI", "PRIVACY_E2E_SCENE_DIR"]) {
    expect(rows[0].needs).toContain(need);
  }
});
