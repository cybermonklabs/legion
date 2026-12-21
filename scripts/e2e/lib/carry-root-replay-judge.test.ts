import { describe, expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { readFileSync, rmSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { hostTool, requireHostTools } from "@legion/test-fixtures/host-tools";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { batchSlots, object, present, put, sequences, strings } from "./carry-root-replay-fixture";

type Json = Record<string, unknown>;
// One batch's evidence directory before it is written: its JSON records by file name, each case
// record by its path under the directory, and its copy of the manifest.
type Batch = {
  name: string;
  records: Record<string, Json>;
  cases: Record<string, Json>;
  manifest: string;
};
type Verdict = { accepted: boolean; batches: Json[]; refusals: string[] };
type Judged = { code: number; verdict: Verdict; text: string };

function digest(algorithm: "sha1" | "sha256", text: string): string {
  return createHash(algorithm).update(text).digest("hex");
}

// The judge reads the repository's own batches file and driver from beside itself; the cohort below
// takes its heads from the repository's own pins, as each batch's run.json repeats them.
const judge = join(import.meta.dir, "carry-root-replay-judge.py");
const pins = object(
  JSON.parse(readFileSync(join(import.meta.dir, "carry-root-replay.pins.json"), "utf8"))
);
const heads = Object.keys(object(pins.heads));
const splitHeads = strings(
  object(JSON.parse(readFileSync(join(import.meta.dir, "carry-root-replay.batches.json"), "utf8")))
    .split_heads
);
const folded = strings(pins.folded_modules);
const python = hostTool("python3");
const work = temporaryDirectory("carry-root-replay-judge");

// The pre-dispatch record's values, and another commit a mismatched batch reports.
const Y = "a1".repeat(20);
const F = "b2".repeat(20);
const X = "c3".repeat(20);
const OTHER = "d4".repeat(20);
const STAMP = "2026-12-12T10:00:00+00:00";
const split = present(splitHeads[0], "a split head");
const subs = sequences.map((sequence) => `${split}-s${sequence}`);
// The batch table's order, in which the judge lists batches: heads, pprime, then sub-batches.
const splitCohort = [...heads.filter((head) => head !== split), "pprime", ...subs];
const wholeCohort = [...heads, "pprime"];

// The published manifest's classes: #7470's later sequences meet a required patch conflict, and the
// Arm3 of three heads an ordinary pre-move conflict; every other slot runs.
const patchConflicts = ["7470/s2/T(H)", "7470/s2/Arm3", "7470/s3/T(H)", "7470/s3/Arm3"];
const premoveConflicts = ["7722", "7782", "7807"].flatMap((pr) =>
  sequences.map((sequence) => `${pr}/s${sequence}/Arm3`)
);

function slotClass(slot: string): string {
  if (patchConflicts.includes(slot)) return "r2_required_patch_conflict";
  if (premoveConflicts.includes(slot)) return "ordinary_pre_move_conflict";
  return "run";
}

const slots = [
  ...heads.flatMap((pr) => [
    `${pr}/H`,
    `${pr}/Arm1`,
    ...sequences.flatMap((sequence) => [`${pr}/s${sequence}/T(H)`, `${pr}/s${sequence}/Arm3`]),
  ]),
  ...sequences.map((sequence) => `pprime/s${sequence}`),
];
const manifestText = `${JSON.stringify(
  {
    kind: "fresh case inventory with control and R2 reference data at the producer commit",
    carry_commit: X,
    producer: { commit: X },
    slots: slots.map((id) => ({ id, class: slotClass(id) })),
  },
  null,
  2
)}\n`;
const manifestSha = digest("sha256", manifestText);

// One batch's evidence as the driver writes it after a complete, passing run. Every case of the
// split head carries one old `go vet` failure, whose path names the batch's own worktree, so only
// the driver's rewrite of diagnostics makes its sub-batches' measurements agree.
function makeBatch(name: string, index: number): Batch {
  const scratch = `/home/runner/work/_temp/carry-root-replay-${name}-${index}`;
  const worktree = `${scratch}/worktree`;
  const policy = {
    GOFLAGS: "-p=4",
    GOTOOLCHAIN: "local",
    GOENV: "off",
    GOPROXY: "https://proxy.golang.org|direct",
    GOSUMDB: "sum.golang.org",
    GOCACHE: `${scratch}/gocache`,
    GOMODCACHE: `${scratch}/gomodcache`,
    GOPATH: `${scratch}/gopath`,
    CGO_ENABLED: "1",
    CC: "gcc",
    CXX: "g++",
  };
  const command = (argv: string[], cwd: string, exit = 0, stdout = "", stderr = ""): Json => ({
    argv,
    cwd,
    start: STAMP,
    env: { ...policy, GOWORK: "off" },
    exit,
    stdout,
    stderr,
    end: STAMP,
    seconds: 0.01,
  });
  const labels = batchSlots(name);
  const results: Json = {};
  const comparisons: Json = {};
  const coverage: Json = {};
  const timings: Json = {};
  const cases: Record<string, Json> = {};
  for (const label of labels) {
    const file = `cases/${label.replaceAll("/", "_").replaceAll(/[()]/g, "")}.json`;
    const kind = label === "pprime/original" ? "run" : slotClass(label);
    if (kind !== "run") {
      const record = { id: label, class: kind, state: "accounted", commands_file: file };
      results[label] = { ...record, exits: {}, aggregate: {} };
      cases[file] = { case: record, commands: [], coverage: null, comparison: null };
    } else {
      // H, Arm1 and P''s listing run in the original layout; every other case runs at the root.
      const root = !(
        label.endsWith("/H") ||
        label.endsWith("/Arm1") ||
        label === "pprime/original"
      );
      const modules = root ? ["."] : folded;
      const listingsOnly = label === "pprime/original";
      const failing = label.startsWith(`${split}/`);
      const tree = digest("sha1", label);
      const packages = [
        ...(root ? ["github.com/cybermonklabs/legion"] : []),
        ...folded.map((module) => `github.com/cybermonklabs/legion/${module}`),
      ].sort();
      const units: Json = {};
      const exits: Json = {};
      for (const module of modules) {
        const cwd = module === "." ? worktree : `${worktree}/${module}`;
        const old = failing && (module === "." || module === "packages/daemon");
        const header = root
          ? "# github.com/cybermonklabs/legion/packages/daemon/cmd/legion"
          : "# github.com/sjawhar/legion/daemon/cmd/legion";
        const listed = packages
          .filter((path) => root || path.endsWith(`/${module}`))
          .map((path) => `${path}\t${cwd}\t\n`)
          .join("");
        const unit: Json = {
          selection: { GOWORK: "off" },
          go_environment: command(["go", "env", "-json"], cwd, 0, "{}\n"),
          selected_blobs: {},
          dependencies: command(["go", "list", "-deps", "-test", "./..."], cwd),
          verify: command(["go", "mod", "verify"], cwd, 0, "all modules verified\n"),
          listing: command(["go", "list", "-e", "-find", "./..."], cwd, 0, listed),
        };
        if (!listingsOnly) {
          unit.build = command(["go", "build", "-o", "/dev/null", "./..."], cwd);
          unit.vet = old
            ? command(
                ["go", "vet", "./..."],
                cwd,
                1,
                "",
                `${header}\nvet: ${worktree}/packages/daemon/cmd/legion/rank_test.go:53:24: undefined: thing\n`
              )
            : command(["go", "vet", "./..."], cwd);
        }
        units[module] = unit;
        exits[module] = Object.fromEntries(
          Object.entries(unit)
            .filter(([key]) => key !== "selection" && key !== "selected_blobs")
            .map(([key, value]) => [key, object(value).exit])
        );
      }
      const aggregate = listingsOnly
        ? {}
        : {
            build: { exit: 0, diagnostic_count: 0 },
            vet: { exit: failing ? 1 : 0, diagnostic_count: failing ? 2 : 0 },
          };
      const result = {
        id: label,
        class: "run",
        state: "measured",
        tree,
        layout: root ? "root" : "original",
        worktree,
        toolchain_sha256: digest("sha256", `toolchain ${name}`),
        modules: units,
        brackets: {},
        commands_file: file,
      };
      const before = label.startsWith("pprime/")
        ? "pprime/original"
        : `${label.split("/")[0]}/${label.endsWith("/T(H)") ? "H" : "Arm1"}`;
      const snapshot: Json = { id: label, tree, state: "measured", packages, failures: [] };
      const summary: Json = {
        id: label,
        tree,
        state: "measured",
        failures: [],
        commands_file: file,
        package_count: packages.length,
      };
      if (root) {
        snapshot.comparison = {
          before,
          after: label,
          state: "met",
          missing_from_root: [],
          root_only: ["github.com/cybermonklabs/legion"],
          failures: [],
        };
        summary.comparison = {
          before,
          after: label,
          state: "met",
          failures: [],
          missing_package_count: 0,
          root_only_package_count: 1,
        };
      }
      let comparison: Json | null = null;
      if (label.endsWith("/T(H)") || label.endsWith("/Arm3")) {
        const pair = (exit: number) => ({
          before_aggregate_exit: exit,
          after_aggregate_exit: exit,
          same_aggregate_exit: true,
          same_normalized_diagnostics: true,
          label: exit === 0 ? "clean" : "unchanged old failure",
        });
        comparison = {
          before,
          after: label,
          state: "equal",
          failures: [],
          build: pair(0),
          vet: pair(failing ? 1 : 0),
        };
        comparisons[label] = {
          ...comparison,
          commands_file: file,
          build: { ...pair(0), new_diagnostic_count: 0, missing_diagnostic_count: 0 },
          vet: { ...pair(failing ? 1 : 0), new_diagnostic_count: 0, missing_diagnostic_count: 0 },
        };
      }
      results[label] = {
        id: label,
        class: "run",
        state: "measured",
        tree,
        commands_file: file,
        exits,
        aggregate,
      };
      coverage[label] = summary;
      cases[file] = { case: result, commands: [], coverage: snapshot, comparison };
    }
    timings[label] = {
      start: STAMP,
      end: STAMP,
      seconds: 1.5,
      resources: {
        df: command(["df", "-k", scratch], scratch, 0, "Filesystem 1K-blocks Used Available\n"),
        memory: {
          cgroup_file: "/proc/self/cgroup",
          cgroup: "/system.slice/runner.service",
          "memory.current": {
            path: "/sys/fs/cgroup/system.slice/runner.service/memory.current",
            bytes: 2147483648,
          },
          "memory.peak": {
            path: "/sys/fs/cgroup/system.slice/runner.service/memory.peak",
            bytes: 4294967296,
          },
        },
      },
    };
  }
  const goRoot = "/opt/hostedtoolcache/go/1.27.3/x64";
  const goEnvironment = {
    CC: "gcc",
    CGO_CFLAGS: "-O2 -g",
    CGO_CPPFLAGS: "",
    CGO_CXXFLAGS: "-O2 -g",
    CGO_ENABLED: "1",
    CGO_FFLAGS: "-O2 -g",
    CGO_LDFLAGS: "-O2 -g",
    CXX: "g++",
    GOARCH: "amd64",
    GOCACHE: policy.GOCACHE,
    GOMODCACHE: policy.GOMODCACHE,
    GOOS: "linux",
    GOPATH: policy.GOPATH,
    GOROOT: goRoot,
    GOTOOLDIR: `${goRoot}/pkg/tool/linux_amd64`,
    GOVERSION: "go1.27.3",
  };
  const tools: Json = { go: { path: `${goRoot}/bin/go`, sha256: digest("sha256", "go") } };
  for (const tool of ["compile", "link", "vet", "asm", "cgo"])
    tools[tool] = {
      path: `${goRoot}/pkg/tool/linux_amd64/${tool}`,
      sha256: digest("sha256", tool),
    };
  for (const [tool, path, version] of [
    ["gcc", "/usr/bin/x86_64-linux-gnu-gcc-13", "gcc-13 (Ubuntu 13.3.0-6ubuntu2~24.04.1) 13.3.0\n"],
    ["g++", "/usr/bin/x86_64-linux-gnu-g++-13", "g++-13 (Ubuntu 13.3.0-6ubuntu2~24.04.1) 13.3.0\n"],
    ["ld", "/usr/bin/x86_64-linux-gnu-ld.bfd", "GNU ld (GNU Binutils for Ubuntu) 2.42\n"],
  ] as const)
    tools[tool] = {
      path,
      sha256: digest("sha256", tool),
      version: command([path, "--version"], scratch, 0, version),
    };
  const records: Record<string, Json> = {
    "run.json": {
      batch: name,
      checkout_head: Y,
      GITHUB_SHA: Y,
      run_id: String(49000000000 + index),
      attempt: "1",
      checkout_tools_tree: digest("sha1", "tools"),
      fixture_ref: `refs/heads/${pins.fixture_ref_prefix}${digest("sha1", "tools").slice(0, 12)}`,
      fixture_commit: F,
      manifest_sha256: manifestSha,
      producer_commit: X,
      case_commits: {},
      pprime_tree: pins.Pprime_tree,
      chain: [digest("sha1", "stage")],
      stage_commits: {},
      fetch_depth: 4,
      pins,
      started: STAMP,
    },
    "toolchain.json": {
      tools,
      go_environment: command(
        ["go", "env", "-json"],
        scratch,
        0,
        `${JSON.stringify(goEnvironment, null, "\t")}\n`
      ),
      packages: command(
        ["dpkg-query", "-W", "gcc", "g++", "binutils", "libc6-dev"],
        scratch,
        0,
        "binutils\t2.42-4ubuntu2.11\ng++\t4:13.2.0-7ubuntu1\ngcc\t4:13.2.0-7ubuntu1\n"
      ),
      image: { ImageOS: "ubuntu24", ImageVersion: "20261129.29.1" },
      policy,
    },
    "verdict.json": {
      batch: name,
      batch_slots: labels,
      complete: true,
      pass: true,
      slots: labels.length,
      accounted_slots: labels.length,
      failures: [],
      fixture_commit: F,
      finished: STAMP,
    },
    "results.json": results,
    "comparisons.json": comparisons,
    "coverage.json": coverage,
    "timings.json": timings,
  };
  return { name, records, cases, manifest: manifestText };
}

function cohort(names = splitCohort): Batch[] {
  return names.map((name, index) => makeBatch(name, index));
}

function find(batches: Batch[], name: string): Batch {
  return present(
    batches.find((batch) => batch.name === name),
    `batch ${name}`
  );
}

function at(record: Json, ...path: string[]): Json {
  return path.reduce((value, key) => object(value[key]), record);
}

// Writes each batch's evidence directory under the row's own directory, in the order given.
function write(row: string, batches: Batch[]): string[] {
  return batches.map((batch, index) => {
    const directory = join(work, row, `${String(index).padStart(2, "0")}-${batch.name}`);
    for (const [name, value] of Object.entries(batch.records))
      put(join(directory, name), `${JSON.stringify(value, null, 2)}\n`);
    for (const [path, value] of Object.entries(batch.cases))
      put(join(directory, path), `${JSON.stringify(value, null, 2)}\n`);
    put(join(directory, "manifest.json"), batch.manifest);
    return directory;
  });
}

function spawn(argv: string[]) {
  requireHostTools("python3");
  const child = Bun.spawnSync([present(python, "python3"), "-B", judge, ...argv], {
    env: { PATH: process.env.PATH ?? "" },
    stdout: "pipe",
    stderr: "pipe",
  });
  return { code: child.exitCode, stdout: child.stdout.toString(), stderr: child.stderr.toString() };
}

function run(directories: string[]): Judged {
  const flags = ["--y", Y, "--fixture", F, "--manifest-sha256", manifestSha, "--producer", X];
  const child = spawn([...flags, ...directories]);
  const text = child.stdout + child.stderr;
  let verdict: Verdict;
  try {
    verdict = object(JSON.parse(child.stdout)) as Verdict;
  } catch {
    throw new Error(`the judge printed no JSON verdict (exit ${child.code}): ${text}`);
  }
  console.log(`exit ${child.code}; ${verdict.refusals.join(" | ") || "no refusal"}`);
  return { code: child.code, verdict, text };
}

function refusedWith(judged: Judged, refusals: string[]) {
  expect(judged.code, judged.text).toBe(1);
  expect(judged.verdict.accepted).toBe(false);
  expect(judged.verdict.refusals).toEqual(refusals);
}

function refusedIncluding(judged: Judged, refusals: string[]) {
  expect(judged.code, judged.text).toBe(1);
  expect(judged.verdict.accepted).toBe(false);
  for (const refusal of refusals) expect(judged.verdict.refusals).toContain(refusal);
}

// The image part every toolchain refusal ends with: each batch's ImageOS and ImageVersion.
function images(batches: Batch[]): string {
  return batches
    .map((batch) => {
      const image = at(batch.records["toolchain.json"] ?? {}, "image");
      return `${batch.name} (ImageOS ${JSON.stringify(image.ImageOS)}, ImageVersion ${JSON.stringify(image.ImageVersion)})`;
    })
    .join("; ");
}

function others(batches: Batch[], name: string): string {
  return batches
    .filter((batch) => batch.name !== name)
    .map((batch) => batch.name)
    .join(", ");
}

// Removes every slot after the first `kept` from a batch's records, as a run its job's timeout
// stopped leaves them, with the verdict the driver writes before the first case.
function cutOff(batch: Batch, kept: number) {
  const labels = batchSlots(batch.name);
  for (const name of ["results.json", "comparisons.json", "coverage.json", "timings.json"]) {
    const record = present(batch.records[name], name);
    for (const label of labels.slice(kept)) delete record[label];
  }
  batch.records["verdict.json"] = {
    batch: batch.name,
    batch_slots: labels,
    complete: false,
    pass: false,
    failures: [],
  };
}

// Records a head's Arm1 as the driver writes a source failure under its Arm1 control-conflict rule: the
// slot stays measured and lists the failure, and its coverage entry is `source_failure`, naming it. The
// failure is the inventory error of a test file whose import block holds conflict markers.
function recordSourceFailure(batch: Batch, head: string) {
  const slot = `${head}/Arm1`;
  const path = "packages/envoy/internal/dispatch/api/role_document_kind_test.go";
  const failure = {
    module: "packages/envoy",
    command: "dependencies",
    conflicted_path: path,
    positions: [`${path}:13:1`],
  };
  const named = `packages/envoy: dependencies: source failure at ${path}:13:1 in conflicted path ${path}`;
  at(batch.records["results.json"] ?? {}, slot).source_failures = [failure];
  Object.assign(at(batch.records["coverage.json"] ?? {}, slot), {
    state: "source_failure",
    failures: [named],
  });
  const record = present(batch.cases[`cases/${head}_Arm1.json`], `case record of ${slot}`);
  at(record, "case").source_failures = [failure];
  Object.assign(at(record, "coverage"), { state: "source_failure", failures: [named] });
}

describe("carry-root-replay-judge.py accepts a whole cohort and names each refusal", () => {
  test("accepts a cohort whose split head is given as its three sub-batches, on differing images", () => {
    const batches = cohort();
    at(find(batches, "7820").records["toolchain.json"] ?? {}, "image").ImageVersion =
      "20261206.31.1";
    const directories = write("accepted-split", batches);
    const judged = run(directories);
    expect(judged.code, judged.text).toBe(0);
    expect(judged.verdict.accepted).toBe(true);
    expect(judged.verdict.refusals).toEqual([]);
    expect(judged.verdict.batches).toEqual(
      batches.map((batch, index) => ({
        batch: batch.name,
        directory: directories[index],
        run_id: String(49000000000 + index),
        attempt: "1",
        ImageOS: "ubuntu24",
        ImageVersion: batch.name === "7820" ? "20261206.31.1" : "20261129.29.1",
      }))
    );
  });

  test("accepts the ten head batches and pprime", () => {
    const judged = run(write("accepted-whole", cohort(wholeCohort)));
    expect(judged.code, judged.text).toBe(0);
    expect(judged.verdict.refusals).toEqual([]);
  });

  test("accepts an Arm1 recorded as a source failure whose head's Arm3 slots are all classed", () => {
    const batches = cohort();
    recordSourceFailure(find(batches, "7807"), "7807");
    const judged = run(write("accepted-source-failure", batches));
    expect(judged.code, judged.text).toBe(0);
    expect(judged.verdict.refusals).toEqual([]);
  });

  test("exits 2 for a usage error: a missing value, a malformed commit, no evidence directory", () => {
    const flags = ["--y", Y, "--fixture", F, "--manifest-sha256", manifestSha];
    const directory = join(work, "usage");
    for (const [argv, named] of [
      [[...flags, directory], "--producer"],
      [[...flags.slice(2), "--y", "abc", "--producer", X, directory], "--y"],
      [[...flags, "--producer", X], "evidence"],
    ] as const) {
      const child = spawn([...argv]);
      expect(child.code, child.stderr).toBe(2);
      expect(child.stdout).toBe("");
      expect(child.stderr).toContain(named);
    }
  });

  test("refuses a missing batch", () => {
    const batches = cohort().filter((batch) => batch.name !== "7470");
    refusedWith(run(write("missing-batch", batches)), ["cohort batch 7470 is missing"]);
  });

  test("refuses a partial split: a head given as only two of its sub-batches", () => {
    const batches = cohort().filter((batch) => batch.name !== subs[2]);
    refusedWith(run(write("partial-split", batches)), [
      `head ${split} is given as sub-batches ${subs[0]}, ${subs[1]} without ${subs[2]}; its sub-batches stand in for batch ${split} only all three together`,
    ]);
  });

  test("refuses a batch directory that lacks a record or holds an unreadable one", () => {
    const batches = cohort();
    const directories = write("partial-batch", batches);
    const lacking = present(directories[splitCohort.indexOf("7722")], "7722");
    const broken = present(directories[splitCohort.indexOf("7782")], "7782");
    rmSync(join(lacking, "coverage.json"));
    writeFileSync(join(broken, "results.json"), '{"7782/H": ');
    const judged = run(directories);
    expect(judged.code, judged.text).toBe(1);
    expect(
      judged.verdict.refusals.filter((refusal) =>
        refusal.startsWith("batch 7722: missing or unreadable coverage.json (FileNotFoundError: ")
      )
    ).toHaveLength(1);
    expect(
      judged.verdict.refusals.filter((refusal) =>
        refusal.startsWith("batch 7782: missing or unreadable results.json (JSONDecodeError: ")
      )
    ).toHaveLength(1);
    expect(judged.verdict.refusals).toContain("slot 7782/H is accounted in no batch");
  });

  test("refuses an unknown batch: a sub-batch of a head the batches file does not split", () => {
    const batches = cohort();
    const stranger = makeBatch("7470-s1", batches.length);
    batches.push(stranger);
    const judged = run(write("unknown-batch", batches));
    const known = [
      ...heads,
      "pprime",
      ...splitHeads.flatMap((head) => sequences.map((each) => `${head}-s${each}`)),
    ];
    refusedIncluding(judged, [
      `batch 7470-s1: unknown batch '7470-s1'; the known batches are ${known.join(", ")}`,
    ]);
  });

  test("refuses a batch given twice", () => {
    const batches = [...cohort(), makeBatch("7470", splitCohort.length)];
    const directories = write("twice", batches);
    refusedWith(run(directories), [
      `batch 7470 is given 2 times: ${directories[0]}, ${directories.at(-1)}`,
    ]);
  });

  test("refuses a head given both as its batch and as its sub-batches", () => {
    const batches = [...cohort(), makeBatch(split, splitCohort.length)];
    refusedWith(run(write("both-forms", batches)), [
      `head ${split} is given both as batch ${split} and as sub-batches ${subs.join(", ")}; a cohort holds one of the two`,
    ]);
  });

  test("refuses a timed-out batch, whose verdict is incomplete", () => {
    const batches = cohort();
    cutOff(find(batches, "7782"), 2);
    refusedIncluding(run(write("timed-out", batches)), [
      "batch 7782: verdict.json is not complete and passing (complete false, pass false); it records no failure, as a run cut off by its timeout leaves it",
      "slot 7782/s1/T(H) is accounted in no batch",
    ]);
  });

  test("refuses a batch at another Y", () => {
    const batches = cohort();
    const run7722 = present(find(batches, "7722").records["run.json"], "run.json");
    run7722.checkout_head = OTHER;
    run7722.GITHUB_SHA = OTHER;
    refusedWith(run(write("other-y", batches)), [
      `batch 7722: run.json checkout_head is "${OTHER}", not --y ${Y}`,
      `batch 7722: run.json GITHUB_SHA is "${OTHER}", not --y ${Y}`,
    ]);
  });

  test("refuses a batch of another fixture commit F", () => {
    const batches = cohort();
    present(find(batches, "7733").records["run.json"], "run.json").fixture_commit = OTHER;
    refusedWith(run(write("other-f", batches)), [
      `batch 7733: run.json fixture_commit is "${OTHER}", not --fixture ${F}`,
    ]);
  });

  test("refuses a batch of another manifest", () => {
    const batches = cohort();
    const batch = find(batches, "7807");
    batch.manifest = manifestText.replace("fresh case inventory", "another case inventory");
    const other = digest("sha256", batch.manifest);
    present(batch.records["run.json"], "run.json").manifest_sha256 = other;
    refusedWith(run(write("other-manifest", batches)), [
      `batch 7807: run.json manifest_sha256 is "${other}", not --manifest-sha256 ${manifestSha}`,
      `batch 7807: manifest.json has sha256 ${other}, not --manifest-sha256 ${manifestSha}; every batch's copy must be byte-identical`,
    ]);
  });

  test("refuses a batch of another producer X", () => {
    const batches = cohort();
    present(find(batches, "7810").records["run.json"], "run.json").producer_commit = OTHER;
    refusedWith(run(write("other-x", batches)), [
      `batch 7810: run.json producer_commit is "${OTHER}", not --producer ${X}`,
    ]);
  });

  test("refuses a different Go SDK, naming the batch, both values and every image", () => {
    const batches = cohort();
    const toolchain = present(find(batches, "7733").records["toolchain.json"], "toolchain.json");
    at(toolchain, "tools", "compile").sha256 = digest("sha256", "another compile");
    at(toolchain, "image").ImageVersion = "20261206.31.1";
    refusedWith(run(write("other-go", batches)), [
      `the Go SDK differs between batches at tools.compile.sha256: "${digest("sha256", "compile")}" in ${others(batches, "7733")}; "${digest("sha256", "another compile")}" in 7733; each batch's image: ${images(batches)}`,
    ]);
  });

  test("refuses a different native toolchain, naming the batch, both values and every image", () => {
    const batches = cohort();
    const toolchain = present(find(batches, "7816").records["toolchain.json"], "toolchain.json");
    const before = String(at(toolchain, "tools", "g++", "version").stdout);
    const after = "g++-13 (Ubuntu 13.3.0-6ubuntu2~24.04.2) 13.3.0\n";
    at(toolchain, "tools", "g++", "version").stdout = after;
    refusedWith(run(write("other-native", batches)), [
      `the native toolchain differs between batches at tools.g++.version.stdout: ${JSON.stringify(before)} in ${others(batches, "7816")}; ${JSON.stringify(after)} in 7816; each batch's image: ${images(batches)}`,
    ]);
  });

  test("refuses a different policy, naming the batch, both values and every image", () => {
    const batches = cohort();
    const name = present(subs[1], "a sub-batch");
    at(find(batches, name).records["toolchain.json"] ?? {}, "policy").GOFLAGS = "-p=2";
    refusedWith(run(write("other-policy", batches)), [
      `the policy differs between batches at policy.GOFLAGS: "-p=4" in ${others(batches, name)}; "-p=2" in ${name}; each batch's image: ${images(batches)}`,
    ]);
  });

  test("refuses a policy cache outside the batch's own scratch directory", () => {
    const batches = cohort();
    const policy = at(find(batches, "pprime").records["toolchain.json"] ?? {}, "policy");
    const scratch = String(policy.GOCACHE).replace(/\/gocache$/, "");
    policy.GOMODCACHE = "/home/runner/go/pkg/mod";
    refusedWith(run(write("outside-scratch", batches)), [
      `batch pprime: policy GOMODCACHE "/home/runner/go/pkg/mod" does not lie in its scratch directory "${scratch}", the parent of its GOCACHE`,
    ]);
  });

  test("refuses a slot no batch accounts", () => {
    const batches = cohort();
    delete present(find(batches, "7470").records["results.json"], "results.json")["7470/s2/T(H)"];
    refusedWith(run(write("unaccounted", batches)), ["slot 7470/s2/T(H) is accounted in no batch"]);
  });

  test("refuses a slot two batches account", () => {
    const batches = cohort();
    const owner = find(batches, "7733");
    const stranger = find(batches, "7722");
    for (const name of ["results.json", "comparisons.json", "coverage.json"])
      present(stranger.records[name], name)["7733/s1/T(H)"] = present(owner.records[name], name)[
        "7733/s1/T(H)"
      ];
    refusedWith(run(write("accounted-twice", batches)), [
      "batch 7722: results.json accounts 7733/s1/T(H), which is no slot of batch 7722",
      "slot 7733/s1/T(H) is accounted in 2 batches, 7722, 7733; each slot is accounted in exactly one",
    ]);
  });

  test("refuses a sub-batch that reports its split head's H as accounted, not measured", () => {
    const batches = cohort();
    at(find(batches, `${subs[1]}`).records["results.json"] ?? {}, `${split}/H`).state = "accounted";
    refusedWith(run(write("h-accounted", batches)), [
      `slot ${split}/H of split head ${split} must be measured in each of its sub-batches ${subs.join(", ")}; it is measured in ${subs[0]}, ${subs[2]}`,
    ]);
  });

  test("refuses sub-batches whose H diagnostics differ after the rewrite", () => {
    const batches = cohort();
    const record = present(find(batches, `${subs[1]}`).cases[`cases/${split}_H.json`], "case");
    const vet = at(record, "case", "modules", "packages/daemon", "vet");
    vet.stderr = String(vet.stderr).replace("undefined: thing", "undefined: other");
    refusedWith(run(write("h-differs", batches)), [
      `split head ${split}: ${split}/H differs between sub-batches ${subs[0]} and ${subs[1]} in vet normalized diagnostics: only in ${subs[0]} ["vet: packages/daemon/cmd/legion/rank_test.go:53:24: undefined: thing"], only in ${subs[1]} ["vet: packages/daemon/cmd/legion/rank_test.go:53:24: undefined: other"]`,
    ]);
  });

  test("refuses sub-batches whose Arm1 exits differ", () => {
    const batches = cohort();
    const summary = at(find(batches, `${subs[2]}`).records["results.json"] ?? {}, `${split}/Arm1`);
    at(summary, "exits", "tools").build = 1;
    at(summary, "aggregate", "build").exit = 1;
    const judged = run(write("arm1-differs", batches));
    refusedIncluding(judged, [
      `split head ${split}: ${split}/Arm1 differs between sub-batches ${subs[0]} and ${subs[2]} in build aggregate exit: 0 in ${subs[0]}, 1 in ${subs[2]}`,
    ]);
    const exits = judged.verdict.refusals.filter((refusal) =>
      refusal.startsWith(
        `split head ${split}: ${split}/Arm1 differs between sub-batches ${subs[0]} and ${subs[2]} in build exits: `
      )
    );
    expect(exits).toHaveLength(1);
    expect(judged.verdict.refusals).toHaveLength(2);
  });

  test("refuses sub-batches whose H package listings differ", () => {
    const batches = cohort();
    const record = present(find(batches, `${subs[1]}`).cases[`cases/${split}_H.json`], "case");
    const coverage = at(record, "coverage");
    coverage.packages = strings(coverage.packages).filter((name) => !name.endsWith("/tools"));
    refusedWith(run(write("listing-differs", batches)), [
      `split head ${split}: ${split}/H differs between sub-batches ${subs[0]} and ${subs[1]} in coverage packages: only in ${subs[0]} ["github.com/cybermonklabs/legion/tools"], only in ${subs[1]} []`,
    ]);
  });

  test("refuses a failing comparison", () => {
    const batches = cohort();
    const entry = at(find(batches, "7810").records["comparisons.json"] ?? {}, "7810/s2/Arm3");
    entry.state = "different";
    entry.failures = ["7810/s2/Arm3: vet: changed diagnostic"];
    refusedWith(run(write("failing-comparison", batches)), [
      'batch 7810: the comparison of "7810/Arm1" and "7810/s2/Arm3" at 7810/s2/Arm3 does not pass: state "different", failures ["7810/s2/Arm3: vet: changed diagnostic"]',
    ]);
  });

  test("refuses incomplete coverage", () => {
    const batches = cohort();
    const entry = at(
      find(batches, "7812").records["coverage.json"] ?? {},
      "7812/s1/T(H)",
      "comparison"
    );
    const omitted =
      "7812/s1/T(H): folded-module package omitted from root: github.com/cybermonklabs/legion/tools";
    entry.state = "UNMET";
    entry.failures = [omitted];
    refusedWith(run(write("incomplete-coverage", batches)), [
      `batch 7812: the coverage of 7812/s1/T(H) is not complete: comparison state "UNMET", comparison failures ["${omitted}"]`,
    ]);
  });

  test("refuses each run Arm3 compared or covered against an Arm1 that carries a recorded source failure", () => {
    const batches = cohort();
    const batch = find(batches, "7810");
    recordSourceFailure(batch, "7810");
    const arms = sequences.map((sequence) => `7810/s${sequence}/Arm3`);
    // As the driver writes each pair of a run Arm3 whose Arm1 carries a recorded source failure.
    for (const slot of arms) {
      Object.assign(at(batch.records["comparisons.json"] ?? {}, slot), {
        state: "source_failure",
        failures: [`${slot}: compared against 7810/Arm1, which carries a recorded source failure`],
      });
      Object.assign(at(batch.records["coverage.json"] ?? {}, slot, "comparison"), {
        state: "source_failure",
        failures: [`${slot}: covered against 7810/Arm1, which carries a recorded source failure`],
      });
    }
    refusedWith(run(write("source-failure-paired", batches)), [
      ...arms.map(
        (slot) =>
          `batch 7810: ${slot} is compared against 7810/Arm1, which carries a recorded source failure`
      ),
      ...arms.map(
        (slot) =>
          `batch 7810: ${slot} is covered against 7810/Arm1, which carries a recorded source failure`
      ),
    ]);
  });
});
