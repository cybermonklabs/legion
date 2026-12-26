import { afterEach, expect, test } from "bun:test";
import { createHash } from "node:crypto";
import {
  existsSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  rmSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join, relative } from "node:path";
import {
  parseSelection,
  type Receipt,
  ReceiptError,
  readReceipt,
  validateCase,
  verifyReceipts,
  writeReceipt,
} from "./pod-update-scheduling-receipts";
import { controls, evaluate } from "./pod-update-scheduling-report";

const script = join(import.meta.dir, "pod-update-scheduling-kind.sh");
const sha = "1111111111111111111111111111111111111111";
const otherSha = "2222222222222222222222222222222222222222";
const base = "b7563a8277b6f7c0f422231635dc920d5f053ce0";
const standing = "9b6ba5cb924b896dee803de008261bf209a4629a";
const headDigest = `sha256:${"a".repeat(64)}`;
const baseDigest = `sha256:${"b".repeat(64)}`;
const standingDigest = `sha256:${"c".repeat(64)}`;
const otherDigest = `sha256:${"e".repeat(64)}`;
const executableHash = "d".repeat(64);
const probe = "IMAGE-PROBE-STAND-IN runtime=*sandbox.Runtime\n";
const groups = [
  ["head-main-holding", "head-main", "head-holding"],
  ["head-records", "head-records"],
  ["head-gone", "head-gone"],
  ["head-fallback", "head-fallback"],
  ["head-restart", "head-restart"],
  ["head-nearbound", "head-nearbound"],
  ["head-noprocess", "head-noprocess"],
  ["head-unread", "head-unread"],
  ["head-split", "head-split"],
  ["head-pause", "head-pause"],
  ["base-main", "base-main"],
  ["partial-main", "partial-main"],
  ["holdgate-holding", "holdgate-holding"],
  ["standing-records", "standing-records"],
];
const directories: string[] = [];

afterEach(() => {
  for (const directory of directories.splice(0)) rmSync(directory, { recursive: true });
});

function scratch(): string {
  const directory = mkdtempSync(join(tmpdir(), "synthetic-pod-update-receipts-"));
  directories.push(directory);
  return directory;
}

function digest(body: string): string {
  return createHash("sha256").update(body).digest("hex");
}

function artifact(receipt: string, file: string, body: string) {
  mkdirSync(dirname(file), { recursive: true });
  writeFileSync(file, body);
  return { path: relative(dirname(receipt), file), sha256: digest(body) };
}

function testOf(id: string): string {
  if (id.endsWith("-main")) return "TestPodUpdateSchedulingLive";
  if (id.endsWith("-records")) return "TestPodUpdateSchedulingRecordsLive";
  return "TestPodUpdateSchedulingHoldsLive";
}

function revisionOf(id: string): string {
  if (id.startsWith("base-") || id.startsWith("partial-")) return base;
  return id.startsWith("standing-") ? standing : sha;
}

function digestOf(revision: string): string {
  if (revision === base) return baseDigest;
  return revision === standing ? standingDigest : headDigest;
}

function logOf(id: string): string {
  if (id.startsWith("head-")) return `${probe}\x16--- PASS: ${testOf(id)} (1.00s)\n`;
  const lines = ["OBSERVATIONS-COMPLETE"];
  if (id === "holdgate-holding") lines.push("FAIL hold-crossed/holding: synthetic");
  else if (id === "standing-records") {
    lines.push("FAIL within-30s/ask/synthetic-sched-40-tester: synthetic");
    lines.push("FAIL within-30s/call/SCHED-40: synthetic");
  } else {
    lines.push("Q-BOUND-OBSERVED");
    lines.push("FAIL ask-row/synthetic-sched-2-tester: synthetic");
    lines.push("FAIL decided-by-deadline/SCHED-2: synthetic");
  }
  if (id === "base-main") {
    lines.push("FAIL ask-deadline/synthetic-sched-1-tester: synthetic");
    lines.push("FAIL decided-before-bound/SCHED-1: synthetic");
  }
  return `${probe}${lines.join("\n")}\n`;
}

function cohort(holding: boolean) {
  const at = (minute: number) => `2026-01-01T00:${String(minute).padStart(2, "0")}:00.000Z`;
  const id = holding ? "synthetic-H" : "synthetic-main";
  return {
    schema: 1,
    source: "fixture",
    synthetic: true,
    observationStarted: at(0),
    observedAt: at(holding ? 16 : 15),
    clockKnown: true,
    provenance: { revision: sha },
    claims: [
      {
        id,
        issue: id,
        role: "tester",
        claim: id,
        session: id,
        state: "ready",
        pod: id,
        round: id,
        openedAt: at(0),
        lastReady: at(0),
        effectiveBound: at(10),
        snapshotAt: at(0),
        selectedBeforeEvents: true,
        eligibilityKnown: true,
        clockKnown: true,
        eligible: true,
        ...(holding ? { replacementHeldByOtherClaim: "synthetic-suspended-role" } : {}),
        enqueues: [
          {
            claim: id,
            session: id,
            round: id,
            enqueuedAt: at(1),
            roundOpenedAt: at(0),
            lastReady: at(0),
            rowAt: at(1),
            rowId: id,
          },
        ],
        publications: [{ at: at(1), topic: `notifications.role.${id}`, round: id }],
      },
    ],
    rounds: [
      {
        id: `${id}-round`,
        issue: id,
        round: id,
        openedAt: at(0),
        effectiveBound: at(10),
        selectedBeforeEvents: true,
        holdKnown: true,
        clockKnown: true,
        holds: holding
          ? [{ kind: "suspended", startedAt: at(0), endedAt: null, evidence: "synthetic hold" }]
          : [],
        dueAtBound: !holding,
        decisions: holding ? [] : [{ decidedAt: at(11), effectiveBound: at(10) }],
        completions: holding ? [] : [{ at: at(13), evidence: "synthetic completion" }],
        launches: [],
      },
    ],
    slowSteps: [
      {
        step: "synthetic-orphans",
        startedAt: at(0),
        endedAt: at(14),
        seconds: 840,
        sharedSweep: true,
      },
    ],
  };
}

function combine<T extends { claims: unknown[]; rounds: unknown[]; observedAt: string }>(
  main: T,
  holding: T
) {
  return {
    ...main,
    claims: [...main.claims, ...holding.claims],
    rounds: [...main.rounds, ...holding.rounds],
    observedAt: holding.observedAt,
  };
}

function evidence() {
  const directory = scratch();
  const receipts = groups.map(([group, ...ids]) => {
    const file = join(directory, group, "receipt.json");
    const receipt: Receipt = {
      schema: 1,
      group,
      testedSha: sha,
      baseSha: base,
      standingSha: standing,
      images: [...new Set([sha, ...ids.map(revisionOf)])].map((revision) => {
        const name =
          revision === sha
            ? "worker-image-version.txt"
            : `worker-image-version-${revision.slice(0, 12)}.txt`;
        return {
          revision,
          digest: digestOf(revision),
          version: artifact(
            file,
            join(directory, name),
            `legion synthetic commit ${revision}\nsynthetic\n`
          ),
        };
      }),
      cases: ids.map((id) => {
        const keep = (name: string, body: string) =>
          artifact(file, join(directory, id, name), body);
        const exitStatus = id.startsWith("head-") ? 0 : 1;
        return {
          id,
          test: testOf(id),
          armRevision: revisionOf(id),
          driverImageDigest: headDigest,
          armImageDigest: digestOf(revisionOf(id)),
          driverExecutableSha256: executableHash,
          exitStatus,
          artifacts: {
            driverLog: keep("driver.log", logOf(id)),
            exitStatus: keep("driver.status", `${exitStatus}\n`),
            driverExecutableHash: keep("driver-executable.sha256", `${executableHash}\n`),
            daemonLog: keep("daemon.jsonl", '{"synthetic":true}\n'),
            podsLog: keep("pods.log", "synthetic pod logs\n"),
            cohort: keep("cohort.json", `${JSON.stringify(cohort(id === "head-holding"))}\n`),
          },
        };
      }),
    };
    if (group === "head-main-holding") {
      const combined = combine(cohort(false), cohort(true));
      const report = evaluate(combined);
      expect(report.verdict).toBe("pass");
      receipt.report = {
        mainCohort: receipt.cases[0].artifacts.cohort,
        holdingCohort: receipt.cases[1].artifacts.cohort,
        combinedCohort: artifact(
          file,
          join(directory, "cohort.json"),
          `${JSON.stringify(combined)}\n`
        ),
        reportOutput: artifact(
          file,
          join(directory, "report.log"),
          `${JSON.stringify(report, null, 2)}\npod update scheduling report: PASS — ${report.reason}\n`
        ),
        controlsOutput: artifact(
          file,
          join(directory, "report-controls.log"),
          `${controls(combined).join("\n")}\npod update scheduling report controls: PASS\n`
        ),
      };
    }
    mkdirSync(dirname(file), { recursive: true });
    writeFileSync(file, JSON.stringify(receipt));
    return file;
  });
  return { directory, receipts };
}

function editReceipt(file: string, change: (receipt: Receipt) => void): void {
  const receipt = readReceipt(file);
  change(receipt);
  writeFileSync(file, JSON.stringify(receipt));
}

function replaceArtifact(
  file: string,
  entry: { path: string; sha256: string },
  body: string
): void {
  writeFileSync(join(dirname(file), entry.path), body);
  entry.sha256 = digest(body);
}

function reportOf(receipt: Receipt) {
  if (!receipt.report) throw new Error("the synthetic receipt holds no report");
  return receipt.report;
}

type Refusal = { name: string; kind: string; at?: number; change: (paths: string[]) => void };

const refusals: Refusal[] = [
  {
    name: "a missing group",
    kind: "group-missing",
    change: (paths) => {
      paths.pop();
    },
  },
  {
    name: "a group given twice",
    kind: "group-duplicate",
    at: 0,
    change: (paths) => {
      paths.push(paths[0]);
    },
  },
  {
    name: "an unknown group",
    kind: "group-unknown",
    at: 1,
    change: (paths) =>
      editReceipt(paths[1], (receipt) => {
        receipt.group = "unknown";
      }),
  },
  {
    name: "an inherited object name as a group",
    kind: "group-unknown",
    at: 1,
    change: (paths) =>
      editReceipt(paths[1], (receipt) => {
        receipt.group = "toString";
      }),
  },
  {
    name: "a right case in the wrong group",
    kind: "group-cases",
    at: 1,
    change: (paths) => {
      const [gone] = readReceipt(paths[2]).cases;
      editReceipt(paths[1], (receipt) => {
        receipt.cases = [gone];
      });
    },
  },
  {
    name: "a duplicate case",
    kind: "group-cases",
    at: 1,
    change: (paths) =>
      editReceipt(paths[1], (receipt) => {
        receipt.cases.push(receipt.cases[0]);
      }),
  },
  {
    name: "a missing case",
    kind: "group-cases",
    at: 1,
    change: (paths) =>
      editReceipt(paths[1], (receipt) => {
        receipt.cases = [];
      }),
  },
  {
    name: "an unknown case",
    kind: "group-cases",
    at: 1,
    change: (paths) =>
      editReceipt(paths[1], (receipt) => {
        receipt.cases[0].id = "unknown";
      }),
  },
  {
    name: "another tested SHA",
    kind: "tested-sha",
    at: 1,
    change: (paths) =>
      editReceipt(paths[1], (receipt) => {
        receipt.testedSha = otherSha;
      }),
  },
  {
    name: "another control pin",
    kind: "control-pin",
    at: 1,
    change: (paths) =>
      editReceipt(paths[1], (receipt) => {
        receipt.baseSha = otherSha;
      }),
  },
  {
    name: "another head image digest",
    kind: "image-digest",
    at: 1,
    change: (paths) =>
      editReceipt(paths[1], (receipt) => {
        receipt.images[0].digest = otherDigest;
        receipt.cases[0].driverImageDigest = otherDigest;
        receipt.cases[0].armImageDigest = otherDigest;
      }),
  },
  {
    name: "a version file naming another revision",
    kind: "image-version",
    at: 10,
    change: (paths) =>
      editReceipt(paths[10], (receipt) => {
        receipt.images[1].version = receipt.images[0].version;
      }),
  },
  {
    name: "a control with a setup-only log",
    kind: "case-boundary",
    at: 10,
    change: (paths) =>
      editReceipt(paths[10], (receipt) => {
        const { driverLog } = receipt.cases[0].artifacts;
        replaceArtifact(paths[10], driverLog, `${probe}setup failed\n`);
      }),
  },
  {
    name: "a head log with no PASS line",
    kind: "case-pass",
    at: 1,
    change: (paths) =>
      editReceipt(paths[1], (receipt) => {
        replaceArtifact(paths[1], receipt.cases[0].artifacts.driverLog, `${probe}PASS\n`);
      }),
  },
  {
    name: "a changed exit status",
    kind: "case-status",
    at: 10,
    change: (paths) =>
      editReceipt(paths[10], (receipt) => {
        receipt.cases[0].exitStatus = 2;
      }),
  },
  {
    name: "a missing artifact",
    kind: "artifact-missing",
    at: 1,
    change: (paths) => {
      const { driverLog } = readReceipt(paths[1]).cases[0].artifacts;
      rmSync(join(dirname(paths[1]), driverLog.path));
    },
  },
  {
    name: "an edited artifact",
    kind: "artifact-hash",
    at: 1,
    change: (paths) => {
      const { podsLog } = readReceipt(paths[1]).cases[0].artifacts;
      writeFileSync(join(dirname(paths[1]), podsLog.path), "edited\n");
    },
  },
  {
    name: "a cohort whose report does not pass",
    kind: "report-verdict",
    at: 0,
    change: (paths) =>
      editReceipt(paths[0], (receipt) => {
        const main = cohort(false);
        main.claims[0].enqueues = [];
        const report = reportOf(receipt);
        replaceArtifact(paths[0], receipt.cases[0].artifacts.cohort, JSON.stringify(main));
        report.mainCohort = receipt.cases[0].artifacts.cohort;
        const combined = combine(main, cohort(true));
        replaceArtifact(paths[0], report.combinedCohort, JSON.stringify(combined));
      }),
  },
  {
    name: "a combined cohort that is not main plus H",
    kind: "report-combination",
    at: 0,
    change: (paths) =>
      editReceipt(paths[0], (receipt) => {
        const { combinedCohort } = reportOf(receipt);
        replaceArtifact(paths[0], combinedCohort, JSON.stringify(cohort(false)));
      }),
  },
  {
    name: "missing controls evidence",
    kind: "artifact-missing",
    at: 0,
    change: (paths) => {
      const { controlsOutput } = reportOf(readReceipt(paths[0]));
      rmSync(join(dirname(paths[0]), controlsOutput.path));
    },
  },
  {
    name: "controls output without the four controls",
    kind: "report-controls",
    at: 0,
    change: (paths) =>
      editReceipt(paths[0], (receipt) => {
        const { controlsOutput } = reportOf(receipt);
        const verdict = "pod update scheduling report controls: PASS\n";
        replaceArtifact(paths[0], controlsOutput, verdict);
      }),
  },
];

for (const { name, kind, at, change } of refusals) {
  test(`verification refuses ${name}`, () => {
    const { receipts } = evidence();
    change(receipts);
    let refusal: unknown;
    try {
      verifyReceipts(sha, receipts);
    } catch (error) {
      refusal = error;
    }
    if (!(refusal instanceof ReceiptError)) throw new Error(`not refused: ${String(refusal)}`);
    expect(refusal.kind).toBe(kind);
    if (at !== undefined) expect(refusal.receipt).toBe(receipts[at]);
  });
}

test("a complete evidence set is accepted, with a receipt the writer made", () => {
  const { directory, receipts } = evidence();
  verifyReceipts(sha, receipts);
  rmSync(receipts[0]);
  const written = writeReceipt(directory, "head-main-holding", sha, {
    head: `synthetic@${headDigest}`,
  });
  expect(written).toBe(receipts[0]);
  verifyReceipts(sha, receipts);
});

test("a group whose case fails leaves no receipt", () => {
  const { directory, receipts } = evidence();
  rmSync(receipts[1]);
  writeFileSync(join(directory, "head-records", "driver.log"), `${probe}setup only\n`);
  expect(() =>
    writeReceipt(directory, "head-records", sha, { head: `synthetic@${headDigest}` })
  ).toThrow(ReceiptError);
  expect(existsSync(receipts[1])).toBe(false);
});

test("a head case needs its own PASS line at line start", () => {
  const entry = { id: "head-main", arm: "head", test: testOf("head-main") };
  expect(validateCase(entry, 0, logOf("head-main"))).toEqual([]);
  const quoted = logOf("head-main").replace("\x16---", "quoted ---");
  expect(validateCase(entry, 0, quoted).map(({ kind }) => kind)).toEqual(["case-pass"]);
  const other = `${probe}--- PASS: ${testOf("head-records")} (1.00s)\n`;
  expect(validateCase(entry, 0, other).map(({ kind }) => kind)).toEqual(["case-pass"]);
});

test("a control needs a nonzero status and each of its named lines", () => {
  for (const id of ["base-main", "partial-main", "holdgate-holding", "standing-records"]) {
    const entry = { id, arm: id.split("-")[0], test: testOf(id) };
    const log = logOf(id);
    expect(validateCase(entry, 1, log)).toEqual([]);
    expect(validateCase(entry, 0, log).map(({ kind }) => kind)).toEqual(["case-boundary"]);
    for (const line of log.trimEnd().split("\n")) {
      const findings = validateCase(entry, 1, log.replace(`${line}\n`, ""));
      expect({ line, broken: findings.length }).toEqual({ line, broken: 1 });
    }
  }
});

test("the complete proof keeps its order and a group selects its own cases", () => {
  expect(parseSelection([]).cases.map(({ id }) => id)).toEqual([
    "head-main",
    "head-records",
    "head-gone",
    "head-fallback",
    "head-restart",
    "head-nearbound",
    "head-holding",
    "head-noprocess",
    "head-unread",
    "head-split",
    "head-pause",
    "base-main",
    "partial-main",
    "holdgate-holding",
    "standing-records",
  ]);
  for (const [group, ...ids] of groups) {
    const selection = parseSelection(["--group", group]);
    expect(selection.cases.map(({ id }) => id)).toEqual(ids);
    expect(parseSelection(["--build-only", "--group", group])).toEqual({
      ...selection,
      mode: "build",
    });
  }
});

function sealedPath(real: string[], refused: string[]) {
  const directory = scratch();
  const bin = join(directory, "bin");
  const reached = join(directory, "reached");
  mkdirSync(bin);
  const find = (name: string): string => {
    const found = Bun.which(name);
    if (!found) throw new Error(`${name} is not on PATH`);
    return found;
  };
  const bash = find("bash");
  const stub = (name: string, body: string) =>
    writeFileSync(join(bin, name), `#!${bash}\n${body}\n`, { mode: 0o755 });
  symlinkSync(process.execPath, join(bin, "bun"));
  for (const name of real) symlinkSync(find(name), join(bin, name));
  for (const name of refused) stub(name, `echo ${name} >>'${reached}'; exit 99`);
  const run = (args: string[], env: Record<string, string>) =>
    Bun.spawnSync([bash, script, ...args], { env: { ...process.env, PATH: bin, ...env } });
  return { directory, reached, stub, run };
}

const prerequisites = [
  "curl",
  "docker",
  "git",
  "go",
  "jq",
  "kind",
  "kubectl",
  "mkdir",
  "mktemp",
  "sha256sum",
  "sha512sum",
  "tar",
  "uname",
  "zstd",
];

const refusedSelectors = [
  ["--unknown"],
  [""],
  ["--group"],
  ["--group", ""],
  ["--group", "unknown"],
  ["--group", "toString"],
  ["--group", "head-records", "--group", "head-gone"],
  ["--build-only", "--build-only"],
  ["--list-groups", "--list-groups"],
  ["--list-groups", "--group", "head-records"],
  ["--list-groups", "--build-only"],
  ["--verify-receipts"],
  ["--verify-receipts", sha],
  ["--verify-receipts", "", "receipt.json"],
  ["--verify-receipts", sha, ""],
  ["--verify-receipts", sha, "receipt.json", "--group", "head-records"],
  ["--verify-receipts", "short-sha", "receipt.json"],
  ["--verify-receipts", sha, "receipt.json", "--verify-receipts", sha, "receipt.json"],
  ["--build-only", "--verify-receipts", sha, "receipt.json"],
  ["--group", "head-records", "--verify-receipts", sha, "receipt.json"],
];

test("listing and every refused selector stop before any prerequisite or scratch", () => {
  const sealed = sealedPath([], prerequisites);
  const env = {
    TMPDIR: join(sealed.directory, "no-scratch"),
    POD_UPDATE_SCHEDULING_EVIDENCE_DIR: join(sealed.directory, "no-evidence"),
  };
  const listed = sealed.run(["--list-groups"], env);
  expect(listed.exitCode).toBe(0);
  expect(listed.stdout.toString()).toBe(`${groups.map(([group]) => group).join("\n")}\n`);
  for (const args of refusedSelectors) {
    const { exitCode, stdout } = sealed.run(args, env);
    expect({ args, exitCode, stdout: stdout.toString() }).toEqual({
      args,
      exitCode: 2,
      stdout: "",
    });
  }
  expect(existsSync(sealed.reached)).toBe(false);
  expect(existsSync(env.TMPDIR)).toBe(false);
  expect(existsSync(env.POD_UPDATE_SCHEDULING_EVIDENCE_DIR)).toBe(false);
}, 30_000);

test("offline CLI prints the complete PASS only for a complete receipt set", () => {
  const { receipts } = evidence();
  const sealed = sealedPath([], prerequisites);
  const complete = sealed.run(["--verify-receipts", sha, ...receipts], {});
  expect(complete.stderr.toString()).toBe("");
  expect(complete.exitCode).toBe(0);
  expect(complete.stdout.toString()).toStartWith("pod update scheduling kind e2e: PASS");
  const partial = sealed.run(["--verify-receipts", sha, ...receipts.slice(1)], {});
  expect(partial.exitCode).toBe(1);
  expect(partial.stdout.toString()).toBe("");
  expect(existsSync(sealed.reached)).toBe(false);
}, 30_000);

test("build-only builds the selected driver alone and reaches no image or cluster tool", () => {
  const sealed = sealedPath(
    ["mkdir", "mktemp", "rm", "tee"],
    ["curl", "docker", "jq", "kind", "kubectl", "sha256sum", "sha512sum", "tar", "zstd"]
  );
  const builds = join(sealed.directory, "builds");
  sealed.stub("uname", '[ "$1" = -s ] && echo Linux || echo x86_64');
  sealed.stub("git", `[ "$3 $4" = "rev-parse HEAD" ] || exit 99; echo ${sha}`);
  sealed.stub("go", `echo "$*" >>'${builds}'`);
  const evidenceDirectory = join(sealed.directory, "evidence");
  const run = sealed.run(["--build-only", "--group", "head-records"], {
    TMPDIR: sealed.directory,
    LEGION_E2E_IMAGE: "not-an-image",
    POD_UPDATE_SCHEDULING_EVIDENCE_DIR: evidenceDirectory,
  });
  expect({ exitCode: run.exitCode, stderr: run.stderr.toString() }).toEqual({
    exitCode: 0,
    stderr: "",
  });
  expect(run.stdout.toString()).not.toContain("PASS");
  const built = readFileSync(builds, "utf8").trimEnd().split("\n");
  expect(built).toHaveLength(1);
  expect(built[0]).toEndWith("/head.test ./internal/daemon");
  expect(existsSync(sealed.reached)).toBe(false);
  expect(existsSync(join(evidenceDirectory, "head-records", "receipt.json"))).toBe(false);
}, 30_000);
