import { describe, expect, test } from "bun:test";
import {
  chmodSync,
  copyFileSync,
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  symlinkSync,
} from "node:fs";
import { join } from "node:path";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { hostGate, hostTool, requireHostTools } from "@legion/test-fixtures/host-tools";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";
import { gitBinary } from "@legion/test-fixtures/version-control-tools";
import { batchSlots, object, present, put, strings } from "./carry-root-replay-fixture";

type RecordValue = Record<string, unknown>;
type Pins = {
  P0: string;
  main: string;
  Pprime: string;
  Pprime_tree: string;
  origin: string;
  folded_modules: string[];
  root_module: string;
  evidence_variable: string;
  fixture_ref_prefix: string;
  heads: Record<string, string>;
};
type Entry = { mode: string; kind: "blob" | "tree"; oid: string };
type Conflict = {
  exit: number;
  conflicted_paths: string[];
  conflicted_path_count: number;
  blocks: number;
  per_path: Record<string, { blocks: number; stages?: number[] }>;
  tree: string;
  command: string[];
};
type Slot = {
  id: string;
  arm: string;
  layout: string;
  class: string;
  tree: string;
  head_commit: string;
  pr?: number;
  sequence?: number;
  production_exit?: number;
  commit_sha?: string;
  stage_commit?: string;
  control_conflicts?: Conflict;
  carry_conflicts?: Conflict;
  arm1_control_conflicts?: Conflict;
  refusal?: { kind: string; text: string }[];
  head_edit_overlaps?: RecordValue;
  patch_reference?: unknown;
  r2_conditions?: { path: string; conditions: Record<string, boolean> }[];
  merge_tree_references?: { arm2: Conflict; arm4: Conflict };
};
type Manifest = {
  kind: string;
  carry_commit: string;
  pprime_commit: string;
  pprime_tree: string;
  merge_base_B: string;
  main_parent: string;
  producer: {
    commit: string;
    tools_tree: string;
    harness_sha256?: string;
    pins: Omit<Pins, "heads">;
  };
  sequences: Record<string, { map_id: string; move_commit: string; move_tree: string }>;
  patch_hunks: RecordValue;
  overlap_definition: string;
  slot_rules: RecordValue;
  chain: string[];
  slots: Slot[];
};

// One run of the driver: its exit status, its evidence directory and verdict, and its output.
type Run = { code: number; evidence: string; verdict: RecordValue; text: string };

function readPins(path: string): Pins {
  const value = object(JSON.parse(readFileSync(path, "utf8")));
  const text = (key: string) => {
    const field = value[key];
    if (typeof field !== "string") throw new Error(`pins lack ${key}`);
    return field;
  };
  const heads = Object.fromEntries(
    Object.entries(object(value.heads)).map(([pr, head]) => {
      if (typeof head !== "string") throw new Error(`pins lack head ${pr}`);
      return [pr, head];
    })
  );
  return {
    P0: text("P0"),
    main: text("main"),
    Pprime: text("Pprime"),
    Pprime_tree: text("Pprime_tree"),
    origin: text("origin"),
    folded_modules: strings(value.folded_modules),
    root_module: text("root_module"),
    evidence_variable: text("evidence_variable"),
    fixture_ref_prefix: text("fixture_ref_prefix"),
    heads,
  };
}

const helper = join(import.meta.dir, "carry-root-replay.py");
// The Python lines that load the driver named by the first argument as `replay`, which only defines
// its names; each inline Python source below starts with them.
const loadDriver =
  `import importlib.util,sys\n` +
  `spec=importlib.util.spec_from_file_location('replay',sys.argv[1])\n` +
  `replay=importlib.util.module_from_spec(spec);spec.loader.exec_module(replay)\n`;
const fixedPins = readPins(join(import.meta.dir, "carry-root-replay.pins.json"));
const programs = ["python3", "go", "gcc", "g++", "ld", "dpkg-query", "git", "df"];
// The fixture's ten heads, and its own split heads: every head's root slots run in the tiny cohort.
const fixtureHeads = Array.from({ length: 10 }, (_, index) => String(index + 1));
const splitHeads = ["1", "2"];
// Head 3's Arm1 control is a merge-tree result whose conflict markers sit in a Go test file's import
// block, so its inventory, listing, build and vet fail there, and each of its carries stages that path
// as an ordinary pre-move conflict, so no Arm3 of the head runs.
const conflictHead = "3";
const conflictPath = "packages/envoy/conflict_test.go";
const conflictedTest =
  'package fixture\n\nimport (\n<<<<<<< ours\n\t"strings"\n=======\n\t"fmt"\n>>>>>>> theirs\n)\n';
// The same test file in a package api, where the Arm1 rule's own rows put it.
const apiTest = conflictedTest.replace("package fixture", "package api");
// The failure a run gets from a memory reader that reads neither figure (Fixture.runWithoutMemory).
const plantedMemoryFailure =
  "missing prerequisite: memory figures: memory.current and memory.peak planted unreadable";

// The driver fails a run that reads neither memory figure of its own cgroup v2 directory, so the
// fixture's rows need a host that has them, as a GitHub runner does.
function cgroupMemoryReason(): string {
  const absent = "This host has no cgroup v2 memory.current or memory.peak for this process.";
  let table: string;
  try {
    table = readFileSync("/proc/self/cgroup", "utf8");
  } catch {
    return absent;
  }
  const line = table.split("\n").find((entry) => entry.startsWith("0::"));
  if (line === undefined) return absent;
  const directory = `/sys/fs/cgroup${line.slice(3)}`;
  return ["memory.current", "memory.peak"].some((name) => existsSync(join(directory, name)))
    ? ""
    : absent;
}

const host = hostGate({ programs, never: ["python3"], reason: cgroupMemoryReason() });
// The Arm1 rule's row on a tiny real module needs go and python3 alone.
const goHost = hostGate({ programs: ["go"], never: ["python3"] });
const tools = Object.fromEntries(programs.map((name) => [name, hostTool(name)]));
const work = temporaryDirectory("carry-root-replay", { removeInBackground: true });

function json(path: string): RecordValue {
  return object(JSON.parse(readFileSync(path, "utf8")));
}

function caseRecord(evidence: string, id: string): RecordValue {
  const summary = object(json(join(evidence, "results.json"))[id]);
  if (typeof summary.commands_file !== "string") throw new Error(`missing case record: ${id}`);
  return object(json(join(evidence, summary.commands_file)).case);
}

function slot(manifest: Manifest, id: string): Slot {
  const found = manifest.slots.find((entry) => entry.id === id);
  if (!found) throw new Error(`fixture lacks slot ${id}`);
  return found;
}

// Git objects and refs below belong only to this test's local fixture repositories.
class Fixture {
  checkout = join(work, "checkout");
  remote = join(work, "fixture.git");
  pins: Pins = structuredClone(fixedPins);
  manifest!: Manifest;
  original = "";
  root = "";
  toolsTree = "";
  execution = "";
  driver = join(this.checkout, "scripts/e2e/lib/carry-root-replay.py");
  pinFile = join(this.checkout, "scripts/e2e/lib/carry-root-replay.pins.json");
  batchesFile = join(this.checkout, "scripts/e2e/lib/carry-root-replay.batches.json");
  published = "";
  ref = "";
  serial = 0;
  // A tree or commit depends only on its arguments and on env's fixed identity and dates, and no
  // object leaves these repositories during the row, so each one is built once per fixture.
  made = new Map<string, string>();
  stageRootEntries?: Record<string, Entry>;

  constructor(
    readonly git: string,
    readonly env: Record<string, string>
  ) {}

  command(repo: string, args: string[], input?: string) {
    const result = Bun.spawnSync([this.git, "-C", repo, ...args], {
      env: this.env,
      stdin: input === undefined ? undefined : Buffer.from(input),
      stdout: "pipe",
      stderr: "pipe",
    });
    if (result.exitCode !== 0) {
      throw new Error(
        `fixture git ${args.join(" ")}: exit ${result.exitCode}: ${result.stderr.toString()}`
      );
    }
    return result.stdout.toString().trim();
  }

  once(key: unknown[], make: () => string) {
    const id = JSON.stringify(key);
    let made = this.made.get(id);
    if (made === undefined) {
      made = make();
      this.made.set(id, made);
    }
    return made;
  }

  blob(repo: string, content: string, mode = "100644"): Entry {
    return {
      mode,
      kind: "blob",
      oid: this.command(repo, ["hash-object", "-w", "--stdin"], content),
    };
  }

  entries(repo: string, tree: string): Record<string, Entry> {
    const entries: Record<string, Entry> = {};
    for (const line of this.command(repo, ["ls-tree", "-z", tree]).split("\0")) {
      if (line === "") continue;
      const [metadata, name] = line.split("\t", 2);
      const [mode, kind, oid] = metadata.split(" ");
      if (kind !== "blob" && kind !== "tree") throw new Error(`unexpected tree entry ${line}`);
      entries[name] = { mode, kind, oid };
    }
    return entries;
  }

  // P' root without .github: every stage tree, and F's tree without its manifest.
  stageRoot(): Record<string, Entry> {
    this.stageRootEntries ??= Object.fromEntries(
      Object.entries(this.entries(this.remote, this.original)).filter(
        ([name]) => name !== ".github"
      )
    );
    return { ...this.stageRootEntries };
  }

  tree(repo: string, files: Record<string, string | Entry>): string {
    return this.once(["tree", repo, files], () => {
      const nested = new Map<string, Record<string, string | Entry>>();
      const entries: Record<string, Entry> = {};
      for (const [path, value] of Object.entries(files)) {
        const slash = path.indexOf("/");
        if (slash === -1) {
          entries[path] = typeof value === "string" ? this.blob(repo, value) : value;
        } else {
          const name = path.slice(0, slash);
          const children = nested.get(name) ?? {};
          nested.set(name, children);
          children[path.slice(slash + 1)] = value;
        }
      }
      for (const [name, children] of nested)
        entries[name] = { mode: "040000", kind: "tree", oid: this.tree(repo, children) };
      return this.command(
        repo,
        ["mktree", "-z"],
        Object.entries(entries)
          .sort(([a], [b]) => a.localeCompare(b))
          .map(([name, entry]) => `${entry.mode} ${entry.kind} ${entry.oid}\t${name}\0`)
          .join("")
      );
    });
  }

  commit(repo: string, tree: string, parents: string[], message: string) {
    return this.once(["commit", repo, tree, parents, message], () => {
      return this.command(
        repo,
        ["commit-tree", tree, ...parents.flatMap((parent) => ["-p", parent])],
        `${message}\n`
      );
    });
  }

  // Writes every parent header as given, a duplicate included, which commit-tree would drop.
  rawCommit(repo: string, tree: string, parents: string[], message: string) {
    return this.once(["raw commit", repo, tree, parents, message], () => {
      const template = this.commit(repo, tree, [...new Set(parents)], message);
      const raw = this.command(repo, ["cat-file", "commit", template]);
      const [header, ...body] = raw.split("\n\n");
      const headers = header.split("\n").filter((line) => !line.startsWith("parent "));
      return this.command(
        repo,
        ["hash-object", "-t", "commit", "-w", "--stdin"],
        [
          headers[0],
          ...parents.map((parent) => `parent ${parent}`),
          ...headers.slice(1),
          "",
          body.join("\n\n"),
          "",
        ].join("\n")
      );
    });
  }

  conflict(tree: string, paths: Record<string, number> = {}, exit = 0): Conflict {
    return {
      exit,
      conflicted_paths: Object.keys(paths),
      conflicted_path_count: Object.keys(paths).length,
      blocks: Object.values(paths).reduce((a, b) => a + b, 0),
      per_path: Object.fromEntries(
        Object.entries(paths).map(([path, blocks]) => [path, { blocks }])
      ),
      tree,
      command: ["git", "merge-tree", "--write-tree"],
    };
  }

  prepare() {
    mkdirSync(this.checkout, { recursive: true });
    this.command(this.checkout, ["init", "-q"]);
    this.command(work, ["init", "--bare", "-q", this.remote]);
    const checkoutTree = this.tree(this.checkout, { "tools/input.txt": "fixed producer input\n" });
    this.execution = this.commit(this.checkout, checkoutTree, [], "Fixture checkout");
    this.command(this.checkout, ["update-ref", "HEAD", this.execution]);
    this.toolsTree = this.command(this.checkout, ["rev-parse", "HEAD:tools"]);
    put(join(this.checkout, "tools/input.txt"), "fixed producer input\n");
    mkdirSync(join(this.checkout, "scripts/e2e/lib"), { recursive: true });
    copyFileSync(helper, this.driver);
    // As in the repository, scripts/nats-census declares `module census`, which the driver maps to
    // its root path.
    const oldPaths = [
      "github.com/sjawhar/envoy",
      "github.com/sjawhar/legion/daemon",
      "github.com/sjawhar/envoy/infra",
      "github.com/sjawhar/legion/tools",
      "census",
    ];
    const originalFiles: Record<string, string> = {
      ".github/workflows/ci.yaml": "name: fixture\non: push\n",
    };
    const rootFiles: Record<string, string> = {
      "go.mod": `module ${this.pins.root_module}\n\ngo 1.24.0\n`,
    };
    this.pins.folded_modules.forEach((module, index) => {
      // As in the repository, scripts/nats-census is one main package: a plain `go build ./...`
      // writes its executable into the module directory.
      const source =
        index === 4 ? "package main\n\nfunc main() {}\n" : "package fixture\nconst Value = 1\n";
      originalFiles[`${module}/go.mod`] = `module ${oldPaths[index]}\n\ngo 1.24.0\n`;
      originalFiles[`${module}/unit.go`] = source;
      rootFiles[`${module}/unit.go`] = source;
    });
    originalFiles["go.work"] = `go 1.24.0\nuse (\n${this.pins.folded_modules
      .slice(0, 4)
      .map((module) => `./${module}`)
      .join("\n")}\n)\n`;
    this.original = this.tree(this.remote, originalFiles);
    this.root = this.tree(this.remote, rootFiles);
    this.pins.P0 = this.commit(this.remote, this.original, [], "Base");
    this.pins.main = this.commit(this.remote, this.original, [], "Main");
    this.pins.Pprime = this.commit(
      this.remote,
      this.original,
      [this.pins.P0, this.pins.main],
      "Target"
    );
    this.pins.Pprime_tree = this.original;
    this.pins.origin = `file://${this.remote}`;
    this.pins.heads = Object.fromEntries(
      fixtureHeads.map((pr, index) => [
        pr,
        // Head 1's message is multibyte UTF-8, so the driver's batch read must frame by bytes.
        this.commit(
          this.remote,
          this.original,
          [this.pins.P0],
          index === 0 ? "Head 1: café" : `Head ${pr}`
        ),
      ])
    );
    this.ref = `refs/heads/${this.pins.fixture_ref_prefix}${this.toolsTree.slice(0, 12)}`;
    const { heads: _, ...producerPins } = this.pins;
    const slots: Slot[] = [];
    for (const [pr, head] of Object.entries(this.pins.heads)) {
      const shared = { pr: Number(pr), head_commit: head };
      slots.push({
        ...shared,
        id: `${pr}/H`,
        arm: "H",
        layout: "five original modules",
        class: "run",
        tree: this.original,
      });
      const conflicted = pr === conflictHead;
      const arm1Tree = conflicted
        ? this.tree(this.remote, { ...originalFiles, [conflictPath]: conflictedTest })
        : this.original;
      const control = conflicted
        ? this.conflict(arm1Tree, { [conflictPath]: 1 }, 1)
        : this.conflict(arm1Tree);
      slots.push({
        ...shared,
        id: `${pr}/Arm1`,
        arm: "Arm1",
        layout: "five original modules",
        class: "run",
        tree: arm1Tree,
        control_conflicts: control,
      });
      for (const sequence of [1, 2, 3]) {
        const common = {
          ...shared,
          sequence,
          layout: "root",
          class: "run",
          production_exit: 0,
          tree: this.root,
        };
        slots.push({
          ...common,
          id: `${pr}/s${sequence}/T(H)`,
          arm: "T(H)",
          refusal: [],
          head_edit_overlaps: {},
          patch_reference: null,
        });
        const carry = conflicted
          ? this.conflict(this.root, { [conflictPath]: 1 }, 2)
          : this.conflict(this.root);
        if (conflicted) carry.per_path[conflictPath].stages = [1, 2, 3];
        slots.push({
          ...common,
          ...(conflicted && { production_exit: 2, class: "ordinary_pre_move_conflict" }),
          id: `${pr}/s${sequence}/Arm3`,
          arm: "Arm3",
          carry_conflicts: carry,
          arm1_control_conflicts: structuredClone(control),
          r2_conditions: [],
          patch_reference: null,
          merge_tree_references: { arm2: this.conflict(this.root), arm4: this.conflict(this.root) },
        });
      }
    }
    for (const sequence of [1, 2, 3])
      slots.push({
        id: `pprime/s${sequence}`,
        arm: "T(Pprime)",
        sequence,
        layout: "root",
        class: "run",
        head_commit: this.pins.Pprime,
        tree: this.root,
      });
    this.manifest = {
      kind: "fresh case inventory with control and R2 reference data at the producer commit",
      carry_commit: this.execution,
      pprime_commit: this.pins.Pprime,
      pprime_tree: this.original,
      merge_base_B: this.pins.P0,
      main_parent: this.pins.main,
      producer: {
        commit: this.execution,
        tools_tree: this.toolsTree,
        harness_sha256: "a".repeat(64),
        pins: producerPins,
      },
      sequences: Object.fromEntries(
        [1, 2, 3].map((sequence) => [
          String(sequence),
          { map_id: `fixed-${sequence}`, move_commit: this.pins.Pprime, move_tree: this.root },
        ])
      ),
      patch_hunks: {},
      overlap_definition: "Native patch hunk overlaps the head hunk.",
      slot_rules: {},
      chain: [],
      slots,
    };
    this.makeCases(this.manifest);
    put(this.pinFile, JSON.stringify(this.pins));
    put(this.batchesFile, JSON.stringify({ split_heads: splitHeads }));
  }

  makeCases(manifest: Manifest) {
    for (const entry of manifest.slots) {
      if (entry.class !== "run") {
        delete entry.commit_sha;
        delete entry.stage_commit;
        continue;
      }
      const parents =
        entry.arm === "T(Pprime)"
          ? [this.pins.Pprime]
          : entry.arm === "T(H)"
            ? [entry.head_commit]
            : [entry.head_commit, this.pins.Pprime];
      entry.commit_sha =
        entry.arm === "H"
          ? entry.head_commit
          : this.commit(this.remote, entry.tree, parents, `Replay fixture case ${entry.id}`);
    }
  }

  makeStages(
    manifest: Manifest,
    mutate?: (
      index: number,
      stage: { entries: Record<string, string | Entry>; parents: string[] }
    ) => void,
    layout?: (batches: Slot[][]) => Slot[][]
  ) {
    const root = this.stageRoot();
    const heads = Object.keys(this.pins.heads).sort((a, b) => Number(a) - Number(b));
    const runSlots = manifest.slots
      .filter((entry) => entry.class === "run")
      .toSorted((a, b) => (a.id < b.id ? -1 : a.id > b.id ? 1 : 0));
    const grouped: Slot[][] = [
      [],
      ...heads.map((pr, index) =>
        runSlots.filter(
          (entry) => entry.pr === Number(pr) || (index === 0 && entry.arm === "T(Pprime)")
        )
      ),
    ];
    const batches = layout?.(grouped) ?? grouped;
    const chain: string[] = [];
    for (const [index, batch] of batches.entries()) {
      const stage = {
        entries: { ...root },
        parents: [
          chain[index - 1] ?? this.pins.Pprime,
          ...batch.map((entry) => present(entry.commit_sha, `commit_sha of ${entry.id}`)),
        ],
      };
      mutate?.(index, stage);
      const tree = this.tree(this.remote, stage.entries);
      const message = `Replay fixture stage ${index} for producer tools tree ${manifest.producer.tools_tree.slice(0, 12)}`;
      const commit =
        new Set(stage.parents).size === stage.parents.length
          ? this.commit(this.remote, tree, stage.parents, message)
          : this.rawCommit(this.remote, tree, stage.parents, message);
      chain.push(commit);
      for (const entry of batch) entry.stage_commit = commit;
    }
    manifest.chain = chain.reverse();
  }

  publish(
    manifest = this.manifest,
    options: {
      first?: string;
      parents?: string[];
      index?: (entries: Record<string, string | Entry>) => void;
      stage?: Parameters<Fixture["makeStages"]>[1];
      batches?: Parameters<Fixture["makeStages"]>[2];
      staged?: (manifest: Manifest) => void;
    } = {}
  ) {
    this.makeStages(manifest, options.stage, options.batches);
    const newestStage = manifest.chain[0];
    options.staged?.(manifest);
    const entries: Record<string, string | Entry> = this.stageRoot();
    entries["manifest.json"] = JSON.stringify(manifest);
    options.index?.(entries);
    const parents = options.parents ?? [newestStage];
    const tree = this.tree(this.remote, entries);
    const commit = this.commit(
      this.remote,
      tree,
      [options.first ?? this.pins.Pprime, ...parents],
      `Fixture ${this.serial++}`
    );
    this.command(this.remote, ["update-ref", this.ref, commit]);
    return commit;
  }

  run(name: string, batch: string, pins = this.pins, path = this.env.PATH): Run {
    return this.drive(name, [this.driver, batch], pins, path);
  }

  // The driver's own main with a memory reader that reads neither figure, as on a host whose
  // cgroup has none: the driver takes no input that points it at other files.
  runWithoutMemory(name: string, batch: string): Run {
    const source =
      loadDriver +
      `def unreadable(): raise replay.Failure(${JSON.stringify(plantedMemoryFailure)})\n` +
      `replay.memory_figures=unreadable\n` +
      `sys.exit(replay.main(sys.argv[2:]))\n`;
    return this.drive(name, ["-B", "-c", source, this.driver, batch]);
  }

  drive(name: string, args: string[], pins = this.pins, path = this.env.PATH): Run {
    put(this.pinFile, JSON.stringify(pins));
    const evidence = join(work, `evidence-${name}`);
    const run = Bun.spawnSync([present(tools.python3, "python3"), ...args], {
      cwd: this.checkout,
      env: {
        ...this.env,
        PATH: path,
        RUNNER_TEMP: work,
        TMPDIR: work,
        CARRY_ROOT_REPLAY_EVIDENCE_DIR: evidence,
        GITHUB_SHA: this.execution,
        GITHUB_RUN_ID: "fixture-run",
        GITHUB_RUN_ATTEMPT: "1",
        ImageOS: "fixture-linux",
        ImageVersion: "fixture-1",
      },
      stdout: "pipe",
      stderr: "pipe",
    });
    const verdict = json(join(evidence, "verdict.json"));
    const named = strings(verdict.failures).join("; ");
    console.log(`${name}: exit ${run.exitCode}${named ? `; ${named}` : ""}`);
    return {
      code: run.exitCode,
      evidence,
      verdict,
      text: run.stdout.toString() + run.stderr.toString(),
    };
  }

  judge(name: string, evidence: string, body: string) {
    const source =
      loadDriver +
      `import json,pathlib\n` +
      `root=pathlib.Path(sys.argv[2]); summaries=json.loads((root/'results.json').read_text())\n` +
      `records={label:json.loads((root/summary['commands_file']).read_text())['case'] for label,summary in summaries.items()}\n` +
      `pins=json.loads(pathlib.Path(sys.argv[3]).read_text()); policy=json.loads((root/'toolchain.json').read_text())['policy']\n` +
      body;
    const run = Bun.spawnSync(
      [present(tools.python3, "python3"), "-B", "-c", source, this.driver, evidence, this.pinFile],
      {
        cwd: this.checkout,
        env: this.env,
        stdout: "pipe",
        stderr: "pipe",
      }
    );
    const text = run.stdout.toString() + run.stderr.toString();
    console.log(`${name}: exit ${run.exitCode}; ${text.trim()}`);
    return { code: run.exitCode, text, record: object(JSON.parse(run.stdout.toString())) };
  }

  bracketFault(name: string, phase: string, path: string) {
    const source =
      loadDriver +
      `import json,pathlib\n` +
      `pins=json.loads(pathlib.Path(sys.argv[3]).read_text());work=pathlib.Path(sys.argv[4])\n` +
      `runner=replay.Runner(dict(__import__('os').environ))\n` +
      `runner.git(pathlib.Path(sys.argv[2]),'worktree','add','--detach',str(work),pins['Pprime'])\n` +
      `runner.git(work,'read-tree','--reset','-u',sys.argv[5]);runner.git(work,'clean','-ffdxq')\n` +
      `cases=replay.Cases(runner,work,pins,'0'*64);cases.tree=sys.argv[5];cases.files=['go.mod','go.sum']\n` +
      `result={'brackets':{}};loaded=cases.bracket('loaded',result)\n` +
      `previous=cases.bracket('before_build',result,loaded)\n` +
      `if sys.argv[6]=='after_vet': previous=cases.bracket('between_build_and_vet',result,previous)\n` +
      `command=cases.command([sys.executable,'-c',"from pathlib import Path; p=Path("+repr(sys.argv[7])+"); p.write_text((p.read_text() if p.exists() else '')+'\\\\n// planted mutation\\\\n')"],work,{})\n` +
      `try:\n` +
      ` cases.bracket(sys.argv[6],result,previous)\n` +
      `except replay.Failure as error:\n` +
      ` print(json.dumps({'failure':str(error),'brackets':result['brackets'],'source_state_failure':result['source_state_failure'],'command':command}));sys.exit(1)\n` +
      `print(json.dumps({'failure':'mutation was accepted'}));sys.exit(0)\n`;
    const run = Bun.spawnSync(
      [
        present(tools.python3, "python3"),
        "-B",
        "-c",
        source,
        this.driver,
        this.remote,
        this.pinFile,
        join(work, name),
        this.root,
        phase,
        path,
      ],
      {
        cwd: this.checkout,
        env: this.env,
        stdout: "pipe",
        stderr: "pipe",
      }
    );
    const text = run.stdout.toString() + run.stderr.toString();
    const record = object(JSON.parse(run.stdout.toString()));
    console.log(`${name}: exit ${run.exitCode}; ${String(record.failure)}`);
    return { code: run.exitCode, text, record };
  }
}

// The fixture's checkout, published index and the PATH of real programs its runs take.
async function makeFixture(): Promise<Fixture> {
  const realGit = await gitBinary(work);
  const bin = join(work, "bin");
  mkdirSync(bin);
  for (const name of programs) {
    const program = name === "git" ? realGit : present(tools[name], name);
    symlinkSync(program, join(bin, name));
  }
  const env = {
    ...versionControlEnvironment(join(work, "home")),
    PATH: `${bin}:/usr/bin:/bin`,
    TMPDIR: work,
    LANG: "C.UTF-8",
    GIT_AUTHOR_NAME: "Replay fixture",
    GIT_AUTHOR_EMAIL: "replay-fixture@example.invalid",
    GIT_COMMITTER_NAME: "Replay fixture",
    GIT_COMMITTER_EMAIL: "replay-fixture@example.invalid",
    GIT_AUTHOR_DATE: "2026-12-08T15:00:00Z",
    GIT_COMMITTER_DATE: "2026-12-08T15:00:00Z",
    GIT_ALLOW_PROTOCOL: "file",
  };
  const fixture = new Fixture(realGit, env);
  fixture.prepare();
  fixture.published = fixture.publish();
  return fixture;
}

// These rows run the repository's own driver, pins and batches file with python3 alone: a refusal
// of the batch argument ends before any fetch, the memory figures come from files a row writes,
// and the census module's mapping reads listing records a row builds.
describe("carry-root-replay.py takes one known batch, reads its own memory figures and maps census", () => {
  test("exits 2 naming the batches its wrappers pass, for none, two, an unknown one and a sub-batch of an unsplit head", () => {
    requireHostTools("python3");
    const python = present(tools.python3, "python3");
    const proofs = join(import.meta.dir, "..");
    const wrappers = readdirSync(proofs)
      .map((name) => /^carry-root-replay-(.+)\.sh$/.exec(name)?.[1])
      .filter((name): name is string => name !== undefined);
    expect(wrappers).toHaveLength(29);
    for (const name of wrappers) {
      const text = readFileSync(join(proofs, `carry-root-replay-${name}.sh`), "utf8");
      expect(text.trimEnd().split("\n").at(-1)).toBe(
        `exec python3 "$root/scripts/e2e/lib/carry-root-replay.py" ${name}`
      );
    }
    const refusals: [string, string[]][] = [
      ["no-batch", []],
      ["two-batches", ["6106", "pprime"]],
      ["unknown-batch", ["6106-s4"]],
      ["unsplit-head", ["7470-s1"]],
    ];
    for (const [name, args] of refusals) {
      const evidence = join(work, `refused-${name}`);
      const run = Bun.spawnSync([python, "-B", helper, ...args], {
        env: {
          PATH: process.env.PATH ?? "",
          RUNNER_TEMP: work,
          CARRY_ROOT_REPLAY_EVIDENCE_DIR: evidence,
        },
        stdout: "pipe",
        stderr: "pipe",
      });
      const lines = run.stderr.toString().trimEnd().split("\n");
      console.log(`${name}: exit ${run.exitCode}; ${lines.join(" | ")}`);
      expect(run.exitCode, lines.join("\n")).toBe(2);
      expect(lines).toHaveLength(1);
      const known = present(
        /give exactly one batch name of: (.+)$/.exec(lines[0])?.[1],
        `the known batches in ${lines[0]}`
      ).split(", ");
      expect(known.toSorted()).toEqual(wrappers.toSorted());
      expect(existsSync(evidence)).toBe(false);
    }
  });

  test("records both figures of its cgroup, records one it cannot read, and fails naming both when it reads neither", () => {
    requireHostTools("python3");
    const python = present(tools.python3, "python3");
    const scope = "job.slice/batch.scope";
    // A v1 line precedes the v2 one, as on a host that mounts both: only `0::` names the cgroup.
    const table = "4:memory:/legacy\n0::/job.slice/batch.scope\n";
    function figures(name: string, cgroups: string, files: Record<string, string>) {
      const root = join(work, `memory-${name}`);
      put(join(root, "cgroup"), cgroups);
      mkdirSync(join(root, "sys"), { recursive: true });
      for (const [path, text] of Object.entries(files)) put(join(root, "sys", scope, path), text);
      const source =
        loadDriver +
        `import json\n` +
        `try:\n` +
        ` print(json.dumps({'figures':replay.memory_figures(sys.argv[2],sys.argv[3])}))\n` +
        `except replay.Failure as error:\n` +
        ` print(json.dumps({'failure':str(error)}));sys.exit(1)\n`;
      const run = Bun.spawnSync(
        [python, "-B", "-c", source, helper, join(root, "cgroup"), join(root, "sys")],
        { env: { PATH: process.env.PATH ?? "" }, stdout: "pipe", stderr: "pipe" }
      );
      const text = run.stdout.toString() + run.stderr.toString();
      console.log(`memory-${name}: exit ${run.exitCode}; ${text.trim()}`);
      return {
        code: run.exitCode,
        text,
        record: object(JSON.parse(run.stdout.toString())),
        cgroupFile: join(root, "cgroup"),
        directory: join(root, "sys", scope),
      };
    }

    const both = figures("both", table, { "memory.current": "4096\n", "memory.peak": "8192\n" });
    expect(both.code, both.text).toBe(0);
    expect(both.record.figures).toEqual({
      cgroup_file: both.cgroupFile,
      cgroup: "/job.slice/batch.scope",
      "memory.current": { path: join(both.directory, "memory.current"), bytes: 4096 },
      "memory.peak": { path: join(both.directory, "memory.peak"), bytes: 8192 },
    });

    const noPeak = figures("no-peak", table, { "memory.current": "4096\n" });
    expect(noPeak.code, noPeak.text).toBe(0);
    const kept = object(noPeak.record.figures);
    expect(kept["memory.current"]).toEqual({
      path: join(noPeak.directory, "memory.current"),
      bytes: 4096,
    });
    expect(object(kept["memory.peak"]).path).toBe(join(noPeak.directory, "memory.peak"));
    expect(String(object(kept["memory.peak"]).unreadable)).toContain("FileNotFoundError");

    const unparsable = figures("unparsable", table, {
      "memory.current": "max\n",
      "memory.peak": "8192\n",
    });
    expect(unparsable.code, unparsable.text).toBe(0);
    const parsed = object(unparsable.record.figures);
    expect(object(parsed["memory.current"]).path).toBe(
      join(unparsable.directory, "memory.current")
    );
    expect(String(object(parsed["memory.current"]).unreadable)).toContain("not an integer");
    expect(object(parsed["memory.peak"]).bytes).toBe(8192);

    const neither = figures("neither", table, {});
    expect(neither.code, neither.text).toBe(1);
    const refused = String(neither.record.failure);
    expect(refused).toContain("missing prerequisite: memory figures");
    for (const name of ["memory.current", "memory.peak"])
      expect(refused).toContain(`${name} unreadable at ${join(neither.directory, name)}`);

    const legacy = figures("cgroup-v1", "4:memory:/legacy\n", {
      "memory.current": "4096\n",
      "memory.peak": "8192\n",
    });
    expect(legacy.code, legacy.text).toBe(1);
    for (const name of ["memory.current", "memory.peak"])
      expect(String(legacy.record.failure)).toContain(
        `${name} unreadable at ${legacy.cgroupFile}: no single cgroup v2 line 0::<path>`
      );
  });

  test("maps the census module's package and diagnostics to scripts/nats-census's root path", () => {
    requireHostTools("python3");
    const python = present(tools.python3, "python3");
    const census = "github.com/cybermonklabs/legion/scripts/nats-census";
    // One listing record per layout, in the shape coverage_snapshot reads: the original layout's
    // package is `census`, the module path scripts/nats-census declares in the repository.
    const source =
      loadDriver +
      `import json\n` +
      `pprime,tree='1'*40,'2'*40\n` +
      `policy={name:'fixed' for name in replay.ENVIRONMENT if name!='GOWORK'}\n` +
      `pins={'folded_modules':['scripts/nats-census'],'Pprime':pprime}\n` +
      `def record(layout,module,package):\n` +
      ` state={'HEAD':pprime,'tree':tree,'status':'','blobs':{'scripts/nats-census/go.mod':'3'*40}}\n` +
      ` listing={'argv':['go','list','-e','-find','-f',replay.PACKAGE_FORMAT,'./...'],'cwd':module,\n` +
      `  'start':'start','end':'end','exit':0,'stdout':package+'\\t/work/scripts/nats-census\\t\\n',\n` +
      `  'stderr':'','env':{**policy,'GOWORK':'off'},'before':state,'after':dict(state)}\n` +
      ` return {'id':layout,'tree':tree,'layout':layout,'modules':{module:{'listing':listing}}}\n` +
      `original=replay.coverage_snapshot(record('original','scripts/nats-census','census'),pins,policy)\n` +
      `root=replay.coverage_snapshot(record('root','.',sys.argv[2]),pins,policy)\n` +
      `print(json.dumps({'original':original,'root':root,\n` +
      ` 'coverage':replay.coverage_comparison(original,root),\n` +
      ` 'diagnostics':replay.normalized(sys.argv[3],'.')}))\n`;
    const nested = "scripts/nats-census/main.go:3:2: undefined: thing";
    const envoy = "github.com/cybermonklabs/legion/packages/envoy";
    // vet names a package's test variant `[<path>.test]`, and a file name such as census.go is no
    // module path.
    const variants =
      "# census [census.test]\n# [github.com/sjawhar/envoy.test]\nvet: census.go:1:1: x\n";
    const diagnostics = `# census\n# [census]\n# ${census}\n${nested}\n${variants}`;
    const run = Bun.spawnSync([python, "-B", "-c", source, helper, census, diagnostics], {
      env: { PATH: process.env.PATH ?? "" },
      stdout: "pipe",
      stderr: "pipe",
    });
    const text = run.stdout.toString() + run.stderr.toString();
    console.log(`census-mapping: exit ${run.exitCode}; ${text.trim()}`);
    expect(run.exitCode, text).toBe(0);
    const result = object(JSON.parse(run.stdout.toString()));
    expect(result.original).toEqual({
      id: "original",
      tree: "2".repeat(40),
      state: "measured",
      packages: [census],
      failures: [],
    });
    expect(object(result.root).packages).toEqual([census]);
    expect(result.coverage).toEqual({
      before: "original",
      after: "root",
      state: "met",
      missing_from_root: [],
      root_only: [],
      failures: [],
    });
    // `census` is rewritten where it is a whole token, never inside `nats-census` or in `census.go`.
    expect(result.diagnostics).toEqual([
      `# ${census}`,
      `# [${census}]`,
      `# ${census}`,
      nested,
      `# ${census} [${census}.test]`,
      `# [${envoy}.test]`,
      "vet: census.go:1:1: x",
    ]);
  });

  // Arm1 case records in the shape the driver writes them, with one module whose test file holds a
  // conflict block in its import block: the inventory, the listing, the build and the vet each report
  // the error Go reports there, and go mod download and go mod verify passed after the inventory.
  test("records an Arm1 failure as a source failure only where each error has a position in a listed conflict block, and fails each pair against it", () => {
    requireHostTools("python3");
    const python = present(tools.python3, "python3");
    const tree = join(work, "arm1-records");
    const conflicted = "packages/envoy/internal/api/kind_test.go";
    put(join(tree, conflicted), apiTest);
    const source =
      loadDriver +
      `import json\n` +
      `work,conflicted=sys.argv[2],{sys.argv[3]};cwd=work+'/packages/envoy'\n` +
      `pprime,tree='1'*40,'2'*40\n` +
      `policy={name:'fixed' for name in replay.ENVIRONMENT if name!='GOWORK'}\n` +
      `pins={'folded_modules':['packages/envoy'],'Pprime':pprime}\n` +
      `state={'HEAD':pprime,'tree':tree,'status':'','blobs':{'packages/envoy/go.mod':'3'*40}}\n` +
      `def command(argv,exit=0,stdout='',stderr='',where=cwd):\n` +
      ` return {'argv':argv,'cwd':where,'start':'start','end':'end','exit':exit,'stdout':stdout,'stderr':stderr,\n` +
      `  'env':{**policy,'GOWORK':'off'},'before':state,'after':dict(state)}\n` +
      `def listing(error,where=cwd):\n` +
      ` return command(['go','list','-e','-find','-f',replay.PACKAGE_FORMAT,'./...'],0,\n` +
      `  'example.invalid/envoy\\t'+where+'\\t\\nexample.invalid/envoy/internal/api\\t'+where+'/internal/api\\t'+(error and 'ERR '+error)+'\\n',where=where)\n` +
      `def record(case,layout,module,unit):\n` +
      ` return {'id':case,'tree':tree,'layout':layout,'worktree':work,'toolchain_sha256':'4'*64,'state':'measured','modules':{module:unit}}\n` +
      `error='internal/api/kind_test.go:4:1: missing import path'\n` +
      `def arm1(listed,build,vet):\n` +
      ` return record('3/Arm1','original','packages/envoy',{\n` +
      `  'dependencies':command(['go','list','-deps','-test','-f',replay.DEPENDENCY_FORMAT,'./...'],1,'',error+'\\n'),\n` +
      `  'download':command(['go','mod','download']),'verify':command(['go','mod','verify'],0,'all modules verified\\n'),\n` +
      `  'listing':listing(listed),'build':command(['go','build','-o','/dev/null','./...'],1,'',build),\n` +
      `  'vet':command(['go','vet','./...'],1,'',vet)})\n` +
      `header='# example.invalid/envoy/internal/api\\n'\n` +
      `covered=arm1(error,header+error+'\\n',header+'vet: '+error+'\\n')\n` +
      `uncovered=arm1('found packages api (api.go) and other (other.go) in '+cwd+'/internal/api',\n` +
      ` header+'link: running gcc failed: exit status 1\\n',header+error+'\\ninternal/api/api.go:3:7: undefined: thing\\n')\n` +
      `for case in (covered,uncovered): case['source_failures']=replay.source_failures(case,conflicted)\n` +
      `arm3=record('3/s1/Arm3','root','.',{'listing':listing('',work),'build':command(['go','build','-o','/dev/null','./...'],where=work),\n` +
      ` 'vet':command(['go','vet','./...'],where=work)})\n` +
      `coverage=replay.coverage_snapshot(covered,pins,policy)\n` +
      `print(json.dumps({'covered':covered['source_failures'],'uncovered':uncovered['source_failures'],\n` +
      ` 'summary':replay.result_summary(covered),'coverage':coverage,'gap':replay.coverage_snapshot(uncovered,pins,policy),\n` +
      ` 'comparison':replay.compare(covered,arm3,pins,policy),\n` +
      ` 'covering':replay.coverage_comparison(coverage,replay.coverage_snapshot(arm3,pins,policy))}))\n`;
    const run = Bun.spawnSync([python, "-B", "-c", source, helper, tree, conflicted], {
      env: { PATH: process.env.PATH ?? "" },
      stdout: "pipe",
      stderr: "pipe",
    });
    const text = run.stdout.toString() + run.stderr.toString();
    console.log(`arm1-records: exit ${run.exitCode}; ${text.trim()}`);
    expect(run.exitCode, text).toBe(0);
    const result = object(JSON.parse(run.stdout.toString()));
    const failure = (command: string) => ({
      module: "packages/envoy",
      command,
      conflicted_path: conflicted,
      positions: [`${conflicted}:4:1`],
    });
    expect(result.covered).toEqual(["dependencies", "listing", "build", "vet"].map(failure));
    expect(object(result.summary)).toMatchObject({
      state: "measured",
      source_failures: result.covered,
    });
    expect(result.coverage).toEqual({
      id: "3/Arm1",
      tree: "2".repeat(40),
      state: "source_failure",
      packages: ["example.invalid/envoy", "example.invalid/envoy/internal/api"],
      failures: ["dependencies", "listing", "build", "vet"].map(
        (command) =>
          `packages/envoy: ${command}: source failure at ${conflicted}:4:1 in conflicted path ${conflicted}`
      ),
    });
    // A listing error with no position stays a gap, so a missing prerequisite, though go mod download
    // and go mod verify passed; a build failure with no position and a vet failure with a position
    // outside the listed path stay compared data.
    expect(result.uncovered).toEqual([failure("dependencies")]);
    const gap = object(result.gap);
    expect(gap.state).toBe("unmeasured");
    expect(strings(gap.failures)).toEqual([
      `package error or malformed listing: packages/envoy: example.invalid/envoy/internal/api\t${tree}/packages/envoy/internal/api\tERR found packages api (api.go) and other (other.go) in ${tree}/packages/envoy/internal/api`,
    ]);
    // A run Arm3 compared or covered against the Arm1 that carries them fails by name.
    const comparison = object(result.comparison);
    expect(comparison.state).toBe("source_failure");
    expect(strings(comparison.failures)[0]).toBe(
      "3/s1/Arm3: compared against 3/Arm1, which carries a recorded source failure"
    );
    expect(object(result.covering)).toMatchObject({
      state: "source_failure",
      failures: ["3/s1/Arm3: covered against 3/Arm1, which carries a recorded source failure"],
    });
  });
});

goHost.describe(
  "carry-root-replay.py applies the Arm1 control-conflict rule to a tiny real module",
  () => {
    // Each case is a module with no dependency under a worktree of its own, run with the real go, no
    // proxy and no workspace, through the driver's own module inventory. A stand-in go first on PATH
    // fails the one `go mod` subcommand REPLAY_FAIL names, and runs the real go for everything else.
    goHost.test(
      "covers a failed Arm1 inventory only at a listed conflict block with a position, and only once go mod download and go mod verify pass",
      () => {
        const python = present(tools.python3, "python3");
        const root = join(work, "arm1-module");
        const bin = join(root, "bin");
        put(
          join(bin, "go"),
          `#!/bin/sh\nif [ "$1" = mod ] && [ "$2" = "$REPLAY_FAIL" ]; then echo "planted failure of go mod $2" >&2; exit 1; fi\nexec "$REPLAY_GO" "$@"\n`
        );
        chmodSync(join(bin, "go"), 0o755);
        const kind = "packages/envoy/internal/api/kind_test.go";
        const readme = "packages/envoy/README.md";
        const module = (test: Record<string, string>) => ({
          "packages/envoy/go.mod": "module example.invalid/envoy\n\ngo 1.24.0\n",
          "packages/envoy/internal/api/api.go": "package api\n\nconst Value = 1\n",
          [readme]: "<<<<<<< ours\nold\n=======\nnew\n>>>>>>> theirs\n",
          ...test,
        });
        const cases: Record<
          string,
          { files: Record<string, string>; conflicted: string[]; fail: string }
        > = {
          covered: { files: module({ [kind]: apiTest }), conflicted: [kind], fail: "" },
          outside: { files: module({ [kind]: apiTest }), conflicted: [readme], fail: "" },
          "download-fails": {
            files: module({ [kind]: apiTest }),
            conflicted: [kind],
            fail: "download",
          },
          "verify-fails": {
            files: module({ [kind]: apiTest }),
            conflicted: [kind],
            fail: "verify",
          },
          // The error lies in the listed file, which holds no `<<<<<<<` line, or a NUL byte after it.
          "no-marker": {
            files: module({ [kind]: 'package api\n\nimport (\n=======\n\t"fmt"\n)\n' }),
            conflicted: [kind],
            fail: "",
          },
          binary: {
            files: module({ [kind]: `${apiTest}\n// \0\n` }),
            conflicted: [kind],
            fail: "",
          },
          // An import cycle, which Go reports with no position, beside a listed conflict block.
          "no-position": {
            files: module({
              "packages/envoy/internal/a/a.go":
                'package a\n\nimport _ "example.invalid/envoy/internal/b"\n',
              "packages/envoy/internal/b/b.go":
                'package b\n\nimport _ "example.invalid/envoy/internal/a"\n',
            }),
            conflicted: [readme],
            fail: "",
          },
        };
        for (const [name, entry] of Object.entries(cases))
          for (const [path, text] of Object.entries(entry.files)) put(join(root, name, path), text);
        const env = {
          PATH: `${bin}:/usr/bin:/bin`,
          HOME: join(root, "home"),
          GOCACHE: join(root, "gocache"),
          GOMODCACHE: join(root, "gomodcache"),
          GOPATH: join(root, "gopath"),
          GOFLAGS: "-mod=mod",
          GOPROXY: "off",
          GOSUMDB: "off",
          GOTOOLCHAIN: "local",
          GOENV: "off",
          REPLAY_GO: present(tools.go, "go"),
        };
        const source =
          loadDriver +
          `import json,pathlib\n` +
          `root,env=pathlib.Path(sys.argv[2]),json.loads(sys.argv[3]);out={}\n` +
          `for name,case in json.loads(sys.argv[4]).items():\n` +
          ` work=root/name;cwd=work/'packages/envoy';select={'GOWORK':'off'};conflicted=set(case['conflicted'])\n` +
          ` runner=replay.Runner(env|{'REPLAY_FAIL':case['fail']});cases=replay.Cases(runner,work,{},'0'*64)\n` +
          ` acquired=[runner.run(['go','mod',step],cwd,select)['exit'] for step in ('download','verify')]\n` +
          ` runner.records=[];unit={}\n` +
          ` try:\n` +
          `  cases.inventory(unit,'packages/envoy',cwd,select,conflicted);failure=None\n` +
          ` except replay.Failure as error:\n` +
          `  failure=str(error)\n` +
          ` out[name]={'failure':failure,'acquired':acquired,'ran':[record['argv'][1:3] for record in runner.records],\n` +
          `  'commands':{kind:{'argv':command['argv'],'exit':command['exit'],'GOWORK':command['env']['GOWORK'],\n` +
          `   'output':command['stdout']+command['stderr']} for kind,command in unit.items()},\n` +
          `  'source_failures':None if failure else replay.source_failures({'modules':{'packages/envoy':unit},'worktree':str(work)},conflicted)}\n` +
          `print(json.dumps(out))\n`;
        const run = Bun.spawnSync(
          [python, "-B", "-c", source, helper, root, JSON.stringify(env), JSON.stringify(cases)],
          { cwd: root, env: { PATH: process.env.PATH ?? "" }, stdout: "pipe", stderr: "pipe" }
        );
        const text = run.stdout.toString() + run.stderr.toString();
        console.log(`arm1-module: exit ${run.exitCode}; ${text.trim()}`);
        expect(run.exitCode, text).toBe(0);
        const result = object(JSON.parse(run.stdout.toString()));
        const outcome = (name: string) => object(result[name]);
        const commands = (name: string) => object(outcome(name).commands);
        const inventoryFailure =
          "missing prerequisite: module acquisition/dependency inventory: packages/envoy (exit 1)";

        // The error lies in the listed file's conflict block, and go mod download and go mod verify pass.
        expect(outcome("covered").failure).toBeNull();
        expect(Object.keys(commands("covered"))).toEqual([
          "dependencies",
          "download",
          "verify",
          "listing",
        ]);
        expect(object(commands("covered").dependencies)).toMatchObject({ exit: 1, GOWORK: "off" });
        expect(String(object(commands("covered").dependencies).output)).toContain(
          "internal/api/kind_test.go:4:1: missing import path"
        );
        expect(object(commands("covered").download)).toMatchObject({
          argv: ["go", "mod", "download"],
          exit: 0,
          GOWORK: "off",
        });
        expect(object(commands("covered").verify)).toMatchObject({
          argv: ["go", "mod", "verify"],
          exit: 0,
        });
        expect(String(object(commands("covered").listing).output)).toContain(
          "\tERR internal/api/kind_test.go:4:1: missing import path"
        );
        expect(outcome("covered").source_failures).toEqual(
          ["dependencies", "listing"].map((command) => ({
            module: "packages/envoy",
            command,
            conflicted_path: kind,
            positions: [`${kind}:4:1`],
          }))
        );

        // Each other case stays a named missing prerequisite and records no source failure.
        for (const name of ["outside", "no-marker", "binary", "no-position"]) {
          expect(outcome(name).failure, name).toBe(inventoryFailure);
          expect(outcome(name).ran, name).toEqual([["list", "-deps"]]);
        }
        expect(String(object(commands("no-marker").dependencies).output)).toContain(
          "internal/api/kind_test.go:4:1:"
        );
        expect(String(object(commands("binary").dependencies).output)).toContain(
          "internal/api/kind_test.go:4:1:"
        );
        expect(String(object(commands("no-position").dependencies).output)).toContain(
          "import cycle not allowed"
        );
        expect(outcome("no-position").acquired).toEqual([0, 0]);
        expect(outcome("download-fails").failure).toBe(
          "missing prerequisite: module acquisition/download: packages/envoy (exit 1)"
        );
        expect(outcome("download-fails").ran).toEqual([
          ["list", "-deps"],
          ["mod", "download"],
        ]);
        expect(outcome("verify-fails").failure).toBe(
          "missing prerequisite: module acquisition/verification: packages/envoy (exit 1)"
        );
        expect(object(commands("verify-fails").download).exit).toBe(0);
      }
    );
  }
);

host.describe("carry-root-replay.py runs fixed batches of fresh fixture commits", () => {
  // The rows share one fixture, which the first row that needs it makes and publishes, and one run
  // of each batch, which a later row reads. Each batch compiles in a Go cache of its own, as each
  // job does, so each batch is a row of its own. The faults row is last: it republishes the fixture.
  let made: Promise<Fixture> | undefined;
  const runs = new Map<string, Run>();
  function ready() {
    made ??= makeFixture();
    return made;
  }
  async function batch(name: string): Promise<Run> {
    const fixture = await ready();
    const done = runs.get(name);
    if (done !== undefined) return done;
    const run = fixture.run(`batch-${name}`, name);
    runs.set(name, run);
    return run;
  }
  const cohort = [...fixtureHeads, "pprime"];

  for (const name of [...cohort, `${splitHeads[0]}-s2`]) {
    host.test(
      `runs batch ${name} complete and passing, with exactly its slots in order`,
      async () => {
        useRowGuard(90_000);
        const fixture = await ready();
        const run = await batch(name);
        const labels = batchSlots(name);
        // A slot whose class is not run, such as each Arm3 of head 3, is accounted by its class.
        const measured = labels.filter(
          (label) => label === "pprime/original" || slot(fixture.manifest, label).class === "run"
        );
        expect(run.code, run.text).toBe(0);
        expect(run.verdict).toMatchObject({
          batch: name,
          batch_slots: labels,
          complete: true,
          pass: true,
          slots: labels.length,
          accounted_slots: labels.length,
          failures: [],
        });
        expect(json(join(run.evidence, "run.json")).batch).toBe(name);
        const records = json(join(run.evidence, "results.json"));
        expect(Object.keys(records)).toEqual(labels);
        expect(labels.map((label) => object(records[label]).state)).toEqual(
          labels.map((label) => (measured.includes(label) ? "measured" : "accounted"))
        );
        expect(Object.keys(json(join(run.evidence, "timings.json")))).toEqual(labels);
        expect(Object.keys(json(join(run.evidence, "comparisons.json")))).toEqual(
          measured.filter((label) => label.endsWith("/T(H)") || label.endsWith("/Arm3"))
        );
      },
      90_000
    );
  }

  host.test(
    `records head ${conflictHead}'s Arm1, whose control conflicts in a test file's import block, as a source failure of a passing batch`,
    async () => {
      useRowGuard(90_000);
      const run = await batch(conflictHead);
      expect(run.code, run.text).toBe(0);
      const arm1 = `${conflictHead}/Arm1`;
      const summary = object(json(join(run.evidence, "results.json"))[arm1]);
      expect(summary.state).toBe("measured");
      // Each command of the module fails at the conflicted file alone; go mod download and the
      // go mod verify after it prove the module's acquisition, and the other modules pass.
      expect(summary.source_failures).toEqual(
        ["dependencies", "listing", "build", "vet"].map((command) => ({
          module: "packages/envoy",
          command,
          conflicted_path: conflictPath,
          positions: [`${conflictPath}:4:1`],
        }))
      );
      expect(object(summary.exits)["packages/envoy"]).toEqual({
        go_environment: 0,
        dependencies: 1,
        download: 0,
        verify: 0,
        listing: 0,
        build: 1,
        vet: 1,
      });
      expect(object(object(summary.exits).tools).download).toBeUndefined();
      const modules = object(caseRecord(run.evidence, arm1).modules);
      expect(object(object(modules["packages/envoy"]).download).argv).toEqual([
        "go",
        "mod",
        "download",
      ]);
      expect(String(object(object(modules["packages/envoy"]).dependencies).stderr)).toContain(
        "conflict_test.go:4:1: missing import path"
      );
      const coverage = object(json(join(run.evidence, "coverage.json"))[arm1]);
      expect(coverage.state).toBe("source_failure");
      expect(strings(coverage.failures)).toEqual(
        ["dependencies", "listing", "build", "vet"].map(
          (command) =>
            `packages/envoy: ${command}: source failure at ${conflictPath}:4:1 in conflicted path ${conflictPath}`
        )
      );
      // H runs clean beside it and keeps its comparisons; no Arm3 of the head is compared or covered.
      expect(
        object(json(join(run.evidence, "results.json"))[`${conflictHead}/H`]).source_failures
      ).toBeUndefined();
      expect(
        Object.keys(json(join(run.evidence, "comparisons.json"))).filter((label) =>
          label.endsWith("/Arm3")
        )
      ).toEqual([]);
    },
    90_000
  );

  host.test(
    "the eleven batches account for each of the 83 slots and P′'s listing exactly once",
    async () => {
      useRowGuard(90_000);
      const fixture = await ready();
      const accounted: string[] = [];
      for (const name of cohort)
        accounted.push(...strings((await batch(name)).verdict.batch_slots));
      const every = [...fixture.manifest.slots.map((entry) => entry.id), "pprime/original"];
      expect(new Set(every).size).toBe(84);
      expect(accounted.toSorted()).toEqual(every.toSorted());
    },
    90_000
  );

  host.test(
    "records batch 1's cases, its whole verified fixture, and each case's checkpoint",
    async () => {
      useRowGuard(90_000);
      const fixture = await ready();
      const passing = await batch("1");
      expect(passing.code, passing.text).toBe(0);
      const entries = readdirSync(passing.evidence).sort();
      console.log(
        `passing evidence: ${entries.join(", ")}; cases/: ${readdirSync(join(passing.evidence, "cases")).length} files`
      );
      expect(entries).toEqual(
        expect.arrayContaining([
          "run.json",
          "toolchain.json",
          "manifest.json",
          "results.json",
          "timings.json",
          "comparisons.json",
          "coverage.json",
          "verdict.json",
          "cases",
        ])
      );
      const identity = json(join(passing.evidence, "run.json"));
      expect(identity).toMatchObject({
        batch: "1",
        checkout_head: fixture.execution,
        fixture_commit: fixture.published,
        producer_commit: fixture.execution,
        checkout_tools_tree: fixture.toolsTree,
      });
      // Every batch verifies the whole fixture, so its identity names the case commit of each of its
      // 80 run slots: all 83 but head 3's three Arm3.
      expect(Object.keys(object(identity.case_commits)).toSorted()).toEqual(
        fixture.manifest.slots
          .filter((entry) => entry.class === "run")
          .map((entry) => entry.id)
          .toSorted()
      );
      expect(Object.keys(object(identity.case_commits))).toHaveLength(80);
      const records = json(join(passing.evidence, "results.json"));
      expect(Object.keys(records)).toHaveLength(8);
      expect(Object.keys(json(join(passing.evidence, "comparisons.json")))).toHaveLength(6);
      expect(Object.values(records).every((record) => object(record).state === "measured")).toBe(
        true
      );
      const original = caseRecord(passing.evidence, "1/H");
      const brackets = object(original.brackets);
      expect(Object.keys(brackets)).toEqual([
        "loaded",
        "before_build",
        "between_build_and_vet",
        "after_vet",
      ]);
      expect(object(records["1/H"]).modules).toBeUndefined();
      expect(object(object(object(records["1/H"]).exits).tools).build).toBe(0);
      expect(object(object(object(records["1/H"]).aggregate).build).diagnostic_count).toBe(0);
      expect(json(join(passing.evidence, "coverage.json"))["1/H"]).toMatchObject({
        package_count: 5,
      });
      expect(object(json(join(passing.evidence, "coverage.json"))["1/H"]).packages).toBeUndefined();
      const comparisonSummary = object(
        json(join(passing.evidence, "comparisons.json"))["1/s1/T(H)"]
      );
      expect(object(comparisonSummary.build).new_diagnostic_count).toBe(0);
      expect(object(comparisonSummary.build).new_diagnostic_lines).toBeUndefined();
      const modules = object(original.modules);
      const toolModule = object(modules.tools);
      const build = object(toolModule.build);
      expect(Object.keys(modules)).toHaveLength(5);
      expect(build.argv).toEqual(["go", "build", "-o", "/dev/null", "./..."]);
      expect(object(toolModule.vet).argv).toEqual(["go", "vet", "./..."]);
      expect(object(toolModule.dependencies).argv).toContain("-deps");
      expect(object(toolModule.go_environment).before).toEqual(brackets.loaded);
      expect(object(toolModule.go_environment).after).toEqual(brackets.before_build);
      expect(build.before).toEqual(brackets.before_build);
      expect(build.after).toEqual(brackets.between_build_and_vet);
      expect(object(toolModule.vet).before).toEqual(brackets.between_build_and_vet);
      expect(object(toolModule.vet).after).toEqual(brackets.after_vet);
      expect(object(build.before)).toMatchObject({
        HEAD: fixture.pins.Pprime,
        tree: fixture.original,
      });
      expect(build.before).toEqual(build.after);
      expect(build.env).toMatchObject({ GOFLAGS: "-p=4", GOTOOLCHAIN: "local", GOENV: "off" });
      expect(Object.keys(object(build.env)).sort()).toEqual(
        [
          "CC",
          "CGO_ENABLED",
          "CXX",
          "GOCACHE",
          "GOENV",
          "GOFLAGS",
          "GOMODCACHE",
          "GOPATH",
          "GOPROXY",
          "GOSUMDB",
          "GOTOOLCHAIN",
          "GOWORK",
        ].sort()
      );
      const timing = object(json(join(passing.evidence, "timings.json"))["1/H"]);
      expect(object(object(timing.resources).df).exit).toBe(0);
      // The host gate requires a readable figure, and the run records the cgroup it read them in.
      const memory = object(object(timing.resources).memory);
      expect(typeof memory.cgroup).toBe("string");
      expect(
        ["memory.current", "memory.peak"].some(
          (name) => typeof object(memory[name]).bytes === "number"
        )
      ).toBe(true);
    },
    90_000
  );

  host.test(
    "rejects planted fixture and measurement faults in a batch that holds each one",
    async () => {
      useRowGuard(90_000);
      const fixture = await ready();
      // The judge controls below read this run's evidence; it runs before any fault is published.
      const passing = await batch("1");

      function fault(
        name: string,
        named: string,
        mutate: (manifest: Manifest) => void,
        {
          batch: inBatch = "1",
          ...publish
        }: Parameters<Fixture["publish"]>[1] & { batch?: string } = {}
      ) {
        const manifest = structuredClone(fixture.manifest);
        mutate(manifest);
        fixture.publish(manifest, publish);
        const run = fixture.run(name, inBatch);
        expect(run.code, run.text).not.toBe(0);
        expect(run.text).toContain(named);
        expect(run.verdict).toMatchObject({
          batch: inBatch,
          batch_slots: batchSlots(inBatch),
          complete: false,
          pass: false,
        });
        expect(json(join(run.evidence, "toolchain.json"))).toEqual({});
        const commands: unknown = JSON.parse(
          readFileSync(join(run.evidence, "last-commands.json"), "utf8")
        );
        expect(Array.isArray(commands)).toBe(true);
        if (!Array.isArray(commands)) throw new Error("missing command inventory");
        expect(
          commands.some((command: unknown) => {
            const argv = strings(object(command).argv);
            return argv[0] === "go" && argv[1] === "build";
          })
        ).toBe(false);
      }
      // Head 1's Arm1 conflicts at one path with one block, and its s1 carry stages that path with
      // `blocks` blocks: one is an ordinary pre-move conflict, two an added block.
      function carriedConflict(manifest: Manifest, blocks: number) {
        const control = fixture.conflict(fixture.original, { "conflict.txt": 1 }, 1);
        slot(manifest, "1/Arm1").control_conflicts = control;
        for (const entry of manifest.slots.filter(
          (entry) => entry.pr === 1 && entry.arm === "Arm3"
        )) {
          entry.arm1_control_conflicts = structuredClone(control);
        }
        const entry = slot(manifest, "1/s1/Arm3");
        entry.production_exit = 2;
        entry.class = "ordinary_pre_move_conflict";
        delete entry.commit_sha;
        entry.carry_conflicts = fixture.conflict(fixture.root, { "conflict.txt": blocks }, 2);
        entry.carry_conflicts.per_path["conflict.txt"].stages = [1, 2, 3];
      }
      const addedBlock = "1/s1/Arm3: added conflict block";
      fault("added-conflict-block", addedBlock, (manifest) => carriedConflict(manifest, 2));
      // Every batch judges the class of every slot, so a broken slot of head 1 fails batch pprime too.
      fault(
        "added-conflict-block-other-batch",
        addedBlock,
        (manifest) => carriedConflict(manifest, 2),
        { batch: "pprime" }
      );
      // A valid class that is not run, on a head the batches file splits, fails before any case runs.
      fault(
        "split-head-not-run",
        "split head 1: 1/s1/Arm3 is ordinary_pre_move_conflict, not run",
        (manifest) => {
          carriedConflict(manifest, 1);
          delete slot(manifest, "1/s1/Arm3").stage_commit;
        },
        { batch: "1-s1" }
      );
      fault("not-applicable-refusal", "unexpected carry refusal", (manifest) => {
        const entry = slot(manifest, "1/s1/Arm3");
        const carry = present(entry.carry_conflicts, "carry_conflicts of 1/s1/Arm3");
        entry.production_exit = carry.exit = 1;
        entry.class = "not_applicable";
        delete entry.commit_sha;
      });
      fault("false-r2-condition", "R2 condition is false at MODULE.bazel", (manifest) => {
        const entry = slot(manifest, "1/s2/Arm3");
        entry.production_exit = 2;
        entry.class = "r2_required_patch_conflict";
        delete entry.commit_sha;
        entry.carry_conflicts = fixture.conflict(fixture.root, { "MODULE.bazel": 1 }, 2);
        entry.carry_conflicts.per_path["MODULE.bazel"].stages = [1, 2, 3];
        entry.r2_conditions = [
          {
            path: "MODULE.bazel",
            conditions: {
              "1_head_edit_overlaps_patch_hunk": true,
              "2_conflict_equals_reference": true,
              "3_exit2_stages_123_sided_markers": true,
              "4_other_paths_as_clean_as_arm1": false,
            },
          },
        ];
      });
      // The popped slot is the last, pprime/s3, so batch pprime holds the fault.
      fault(
        "missing-slot",
        "missing slot",
        (manifest) => {
          manifest.slots.pop();
        },
        { batch: "pprime" }
      );
      fault("duplicate-slot", "duplicate slot: 1/H", (manifest) => {
        manifest.slots.push(manifest.slots[0]);
      });
      fault("wrong-index-parent", "wrong index parent", () => {}, { first: fixture.pins.P0 });
      fault("producer-tools-tree", "producer tools-tree mismatch", (manifest) => {
        manifest.producer.tools_tree = "b".repeat(40);
      });
      fault("case-tree-id", "1/H: case tree differs from manifest", (manifest) => {
        manifest.slots[0].tree = fixture.root;
      });
      fault("missing-provenance", "provenance field harness_sha256", (manifest) => {
        delete manifest.producer.harness_sha256;
      });
      const finalParents = "wrong index parents: F must have exactly [P', chain[0]]";
      fault("extra-index-parent", finalParents, () => {}, {
        parents: [fixture.manifest.chain[0], fixture.pins.P0],
      });
      fault("missing-index-parent", finalParents, () => {}, { parents: [] });
      fault("wrong-index-stage-parent", finalParents, () => {}, {
        parents: [fixture.manifest.chain[1]],
      });
      fault("reordered-index-parents", "wrong index parent", () => {}, {
        first: fixture.manifest.chain[0],
        parents: [fixture.pins.Pprime],
      });
      fault("non-parent-case-commit", "commit_sha is not a direct stage parent", () => {}, {
        staged: (manifest) => {
          slot(manifest, "1/s1/T(H)").commit_sha = fixture.pins.P0;
        },
      });
      const stageTreeRule = "fixture stage tree must be P' tree without .github";
      fault("bad-stage-tree", stageTreeRule, () => {}, {
        stage: (index, stage) => {
          if (index === 1) stage.entries["extra.txt"] = "not in P'\n";
        },
      });
      fault("stage-kept-github", stageTreeRule, () => {}, {
        stage: (index, stage) => {
          if (index === 1)
            stage.entries[".github"] = fixture.entries(fixture.remote, fixture.original)[".github"];
        },
      });
      fault("stage-added-manifest", stageTreeRule, () => {}, {
        stage: (index, stage) => {
          if (index === 1) stage.entries["manifest.json"] = "{}\n";
        },
      });
      fault("broken-stage-first-parent", "broken stage first-parent link", () => {}, {
        stage: (index, stage) => {
          if (index === 2) {
            stage.parents.push(stage.parents[0]);
            stage.parents[0] = fixture.pins.Pprime;
          }
        },
      });
      fault("s0-case-parent", "S0 must have only P' as parent", () => {}, {
        stage: (index, stage) => {
          if (index === 0) stage.parents.push(fixture.pins.heads["1"]);
        },
      });
      fault("empty-later-stage", "stage introduces no run case", () => {}, {
        // S2 has only S1 as parent; every case keeps its stage, so no other rule refuses it.
        batches: (batches) => [...batches.slice(0, 2), [], ...batches.slice(2)],
      });
      fault("stage-parent-cap", "stage must have at most 25 parents", () => {}, {
        stage: (index, stage) => {
          if (index !== 1) return;
          for (let extra = 0; stage.parents.length <= 25; extra++)
            stage.parents.push(
              fixture.commit(fixture.remote, fixture.original, [], `Extra stage case ${extra}`)
            );
        },
      });
      const stageCaseRule = "missing, extra, duplicate or unordered stage case parent";
      fault("duplicate-stage-case", stageCaseRule, () => {}, {
        stage: (index, stage) => {
          if (index === 1) stage.parents.push(stage.parents[1]);
        },
      });
      fault("extra-stage-case", stageCaseRule, () => {}, {
        stage: (index, stage) => {
          if (index === 1) stage.parents.push(fixture.pins.P0);
        },
      });
      // Stage 1's last case parent is pprime/s3, so batch pprime holds the case it drops.
      fault("missing-stage-case", "pprime/s3: commit_sha is not a direct stage parent", () => {}, {
        batch: "pprime",
        stage: (index, stage) => {
          if (index === 1) stage.parents.pop();
        },
      });
      fault("unordered-stage-cases", stageCaseRule, () => {}, {
        stage: (index, stage) => {
          if (index === 1)
            stage.parents.splice(1, stage.parents.length - 1, ...stage.parents.slice(1).reverse());
        },
      });
      fault("duplicate-case-assignment", "duplicate case commit in manifest", () => {}, {
        staged: (manifest) => {
          slot(manifest, "1/s1/T(H)").commit_sha = slot(manifest, "1/s1/Arm3").commit_sha;
        },
      });
      fault("absent-stage-commit", "provenance field stage_commit", () => {}, {
        staged: (manifest) => {
          delete slot(manifest, "1/H").stage_commit;
        },
      });
      fault("unknown-stage-commit", "stage_commit is not in chain", () => {}, {
        staged: (manifest) => {
          slot(manifest, "1/H").stage_commit = fixture.pins.P0;
        },
      });
      fault("wrong-stage-commit", "commit_sha is not a direct stage parent", () => {}, {
        staged: (manifest) => {
          slot(manifest, "1/H").stage_commit = manifest.chain[0];
        },
      });
      const chainLength = "fixture chain length must be between 1 and run slots plus S0";
      fault("chain-empty", chainLength, () => {}, {
        staged: (manifest) => {
          manifest.chain = [];
        },
      });
      const chainUnique = "fixture chain must contain unique stages distinct from P'";
      fault("chain-duplicate", chainUnique, () => {}, {
        staged: (manifest) => {
          manifest.chain[1] = manifest.chain[0];
        },
      });
      // Distinct well-formed IDs, one more than the run slots plus S0,
      // so only the length bound can refuse them.
      fault("chain-too-long", chainLength, () => {}, {
        staged: (manifest) => {
          const runs = manifest.slots.filter((entry) => entry.class === "run").length;
          const ids = Array.from({ length: runs + 2 }, (_, index) => index + 1);
          manifest.chain = ids.map((id) => id.toString(16).padStart(40, "0"));
        },
      });
      fault("chain-unreadable", "fixture chain stage is not a 40-hex object identity", () => {}, {
        staged: (manifest) => {
          manifest.chain[0] = "not-an-object-id";
        },
      });
      fault("wrong-case-parents", "1/s1/T(H): wrong case-commit parents", (manifest) => {
        slot(manifest, "1/s1/T(H)").commit_sha = fixture.commit(
          fixture.remote,
          fixture.root,
          [fixture.pins.Pprime],
          "Wrong parents"
        );
      });
      const treeRule = "fixture index tree must be P' tree without .github plus manifest.json";
      fault("extra-index-entry", `${treeRule}: extra entry extra.txt`, () => {}, {
        index: (entries) => {
          entries["extra.txt"] = "not in P'\n";
        },
      });
      fault("kept-github", `${treeRule}: .github kept`, () => {}, {
        index: (entries) => {
          entries[".github"] = fixture.entries(fixture.remote, fixture.original)[".github"];
        },
      });
      fault("changed-index-entry", `${treeRule}: changed entry go.work`, () => {}, {
        index: (entries) => {
          entries["go.work"] = "go 1.24.0\n";
        },
      });
      fault("missing-index-entry", `${treeRule}: missing entry go.work`, () => {}, {
        index: (entries) => {
          delete entries["go.work"];
        },
      });
      fault(
        "manifest-mode",
        `${treeRule}: manifest.json is 100755 blob, not 100644 blob`,
        () => {},
        {
          index: (entries) => {
            const manifest = entries["manifest.json"];
            if (typeof manifest !== "string") throw new Error("manifest entry is not text");
            entries["manifest.json"] = fixture.blob(fixture.remote, manifest, "100755");
          },
        }
      );
      fixture.command(fixture.remote, ["update-ref", "-d", fixture.ref]);
      const absent = fixture.run("absent-fixture-ref", "1");
      expect(absent.code).not.toBe(0);
      expect(absent.text).toContain(`fixture ref ${fixture.ref}`);
      expect(json(join(absent.evidence, "toolchain.json"))).toEqual({});
      const unreachable = fixture.run("unreachable-fixture-ref", "1", {
        ...fixture.pins,
        origin: `file://${join(work, "absent.git")}`,
      });
      expect(unreachable.code).not.toBe(0);
      expect(unreachable.text).toContain(`fixture ref ${fixture.ref}`);
      put(fixture.pinFile, JSON.stringify(fixture.pins));
      fixture.publish();
      const hiddenToolPath = join(work, "without-cxx");
      mkdirSync(hiddenToolPath);
      for (const name of programs.filter((name) => name !== "g++")) {
        const program = name === "git" ? fixture.git : present(tools[name], name);
        symlinkSync(program, join(hiddenToolPath, name));
      }
      const missingTool = fixture.run("missing-g++", "1", fixture.pins, hiddenToolPath);
      expect(missingTool.code).toBe(1);
      expect(missingTool.text).toContain("missing prerequisite: tool g++");
      expect(json(join(missingTool.evidence, "toolchain.json"))).toEqual({});
      // A checkpoint that reads neither memory figure fails the run after the case it follows,
      // whose own record stays: batch pprime's first case is measured, and no later case runs.
      const memoryOnly = fixture.runWithoutMemory("memory-unreadable", "pprime");
      expect(memoryOnly.code, memoryOnly.text).toBe(1);
      expect(memoryOnly.verdict).toMatchObject({
        batch: "pprime",
        complete: false,
        pass: false,
        failures: [plantedMemoryFailure],
      });
      expect(Object.keys(json(join(memoryOnly.evidence, "results.json")))).toEqual([
        "pprime/original",
      ]);
      expect(caseRecord(memoryOnly.evidence, "pprime/original").state).toBe("measured");
      const memoryTiming = object(
        json(join(memoryOnly.evidence, "timings.json"))["pprime/original"]
      );
      expect(object(memoryTiming.resources).failure).toBe(plantedMemoryFailure);

      const trackedMutation = fixture.bracketFault(
        "tracked-mutation",
        "between_build_and_vet",
        "packages/envoy/unit.go"
      );
      expect(trackedMutation.code, trackedMutation.text).toBe(1);
      expect(trackedMutation.record.failure).toBe(
        "source-state mutation at bracket between_build_and_vet"
      );
      expect(object(trackedMutation.record.source_state_failure).diff).toContain(
        "planted mutation"
      );
      const trackedBrackets = object(trackedMutation.record.brackets);
      expect(object(trackedMutation.record.command).before).toEqual(trackedBrackets.before_build);
      expect(object(trackedMutation.record.command).after).toEqual(
        trackedBrackets.between_build_and_vet
      );
      const untrackedMutation = fixture.bracketFault(
        "untracked-mutation",
        "after_vet",
        "untracked-proof.txt"
      );
      expect(untrackedMutation.code, untrackedMutation.text).toBe(1);
      expect(untrackedMutation.record.failure).toBe("source-state mutation at bracket after_vet");
      const untrackedBrackets = object(untrackedMutation.record.brackets);
      expect(object(untrackedBrackets.after_vet).status).toContain("?? untracked-proof.txt");
      expect(typeof object(untrackedMutation.record.source_state_failure).diff).toBe("string");
      expect(object(untrackedMutation.record.command).before).toEqual(
        untrackedBrackets.between_build_and_vet
      );
      expect(object(untrackedMutation.record.command).after).toEqual(untrackedBrackets.after_vet);

      const paritySetup =
        `before=records['1/H'];after=records['1/s1/T(H)']\n` +
        `before['modules']['packages/envoy']['build'].update(exit=1,stderr='./unit.go:3:2: old diagnostic\\n')\n` +
        `after['modules']['.']['build'].update(exit=1,stderr='packages/envoy/unit.go:3:2: old diagnostic\\n')\n`;
      const unchanged = fixture.judge(
        "unchanged-old-failure",
        passing.evidence,
        paritySetup +
          `result=replay.compare(before,after,pins,policy);print(json.dumps(result));sys.exit(result['state']!='equal')\n`
      );
      expect(unchanged.code, unchanged.text).toBe(0);
      expect(object(unchanged.record.build).label).toBe("unchanged old failure");
      const diagnostic = fixture.judge(
        "changed-diagnostic",
        passing.evidence,
        paritySetup +
          `after['modules']['.']['build']['stderr']='packages/envoy/unit.go:3:2: changed diagnostic\\n'\n` +
          `result=replay.compare(before,after,pins,policy);print(json.dumps(result));sys.exit(result['state']!='equal')\n`
      );
      expect(diagnostic.code).toBe(1);
      expect(strings(diagnostic.record.failures).join(" ")).toContain("changed diagnostic");
      expect(object(diagnostic.record.build).label).toBe("different");
      const multiset = fixture.judge(
        "diagnostic-multiplicity",
        passing.evidence,
        paritySetup +
          `after['modules']['.']['build']['stderr']*=2\n` +
          `result=replay.compare(before,after,pins,policy);print(json.dumps(result));sys.exit(result['state']!='equal')\n`
      );
      expect(multiset.code).toBe(1);
      expect(object(multiset.record.build).new_diagnostic_lines).toHaveLength(1);
      const omitted = fixture.judge(
        "omitted-folded-package",
        passing.evidence,
        `before=records['1/H'];after=records['1/s1/T(H)']\n` +
          `listing=after['modules']['.']['listing'];listing['stdout']='\\n'.join(line for line in listing['stdout'].splitlines() if '/tools\\t' not in line)+'\\n'\n` +
          `result=replay.coverage_comparison(replay.coverage_snapshot(before,pins,policy),replay.coverage_snapshot(after,pins,policy))\n` +
          `print(json.dumps(result));sys.exit(result['state']!='met')\n`
      );
      expect(omitted.code).toBe(1);
      expect(omitted.record.missing_from_root).toEqual([`${fixture.pins.root_module}/tools`]);
      expect(strings(omitted.record.failures)[0]).toContain("folded-module package omitted");

      // Head 1's Arm1 and its s1 carry both conflict at two modify/delete paths, where native Git
      // leaves one side's stage missing and no marker block.
      const stageSetup =
        `manifest=json.loads((root/'manifest.json').read_text());tools=json.loads((root/'run.json').read_text())['checkout_tools_tree']\n` +
        `slots={entry['id']:entry for entry in manifest['slots']};ordinary={'delete-modify.txt':[1,2],'modify-delete.txt':[1,3]}\n` +
        `control=slots['1/Arm1']['control_conflicts'];control.update(exit=1,conflicted_paths=list(ordinary),conflicted_path_count=2,per_path={path:{'blocks':0} for path in ordinary})\n` +
        `for sequence in (1,2,3): slots[f'1/s{sequence}/Arm3']['arm1_control_conflicts']=json.loads(json.dumps(control))\n` +
        `carried=slots['1/s1/Arm3'];carried['production_exit']=2;carried['class']='ordinary_pre_move_conflict';del carried['commit_sha'],carried['stage_commit']\n` +
        `carried['carry_conflicts'].update(exit=2,conflicted_paths=list(ordinary),conflicted_path_count=2,per_path={path:{'blocks':0,'stages':stages} for path,stages in ordinary.items()})\n`;
      const refused =
        `try:\n` +
        ` replay.validate_manifest(manifest,pins,tools)\n` +
        `except replay.Failure as error:\n` +
        ` print(json.dumps({'failure':str(error)}));sys.exit(1)\n` +
        `print(json.dumps({'failure':'manifest was accepted'}))\n`;
      const ordinaryStages = fixture.judge(
        "ordinary-modify-delete-stages",
        passing.evidence,
        stageSetup +
          `classes=replay.validate_manifest(manifest,pins,tools)[1];print(json.dumps({'class':classes['1/s1/Arm3']}))\n`
      );
      expect(ordinaryStages.code, ordinaryStages.text).toBe(0);
      expect(ordinaryStages.record.class).toBe("ordinary_pre_move_conflict");
      const missingR2Stage = fixture.judge(
        "r2-missing-stage",
        passing.evidence,
        stageSetup +
          `carried['class']='r2_required_patch_conflict';carried['r2_conditions']=[{'path':'modify-delete.txt','conditions':{name:True for name in replay.CONDITIONS}}]\n` +
          refused
      );
      expect(missingR2Stage.code, missingR2Stage.text).toBe(1);
      expect(missingR2Stage.record.failure).toBe(
        "1/s1/Arm3: staged path lacks stages 1/2/3: modify-delete.txt"
      );
      const emptyStages = fixture.judge(
        "empty-stage-inventory",
        passing.evidence,
        stageSetup +
          `carried['carry_conflicts']['per_path']['modify-delete.txt']['stages']=[]\n` +
          refused
      );
      expect(emptyStages.code, emptyStages.text).toBe(1);
      expect(emptyStages.record.failure).toBe(
        "1/s1/Arm3: staged path has an unreadable stage inventory: modify-delete.txt"
      );

      const acquisition = structuredClone(fixture.manifest);
      const missingModule = fixture.tree(fixture.remote, {
        "packages/envoy/go.mod":
          "module github.com/sjawhar/envoy\n\ngo 1.24.0\nrequire example.invalid/missing v0.0.0\nreplace example.invalid/missing => ./absent\n",
        "packages/envoy/unit.go": 'package fixture\nimport _ "example.invalid/missing"\n',
        ...Object.fromEntries(
          fixture.pins.folded_modules.slice(1).flatMap((module) => [
            [`${module}/go.mod`, `module example.invalid/${module}\n\ngo 1.24.0\n`],
            [`${module}/unit.go`, "package fixture\n"],
          ])
        ),
      });
      const changedHead = fixture.commit(
        fixture.remote,
        missingModule,
        [fixture.pins.P0],
        "Missing local module"
      );
      fixture.pins.heads["1"] = changedHead;
      for (const entry of acquisition.slots.filter((entry) => entry.pr === 1))
        entry.head_commit = changedHead;
      slot(acquisition, "1/H").tree = missingModule;
      fixture.makeCases(acquisition);
      fixture.publish(acquisition);
      const missing = fixture.run("module-acquisition", "1");
      expect(missing.code).toBe(1);
      expect(missing.text).toContain(
        "missing prerequisite: module acquisition/dependency inventory"
      );
      const failed = caseRecord(missing.evidence, "1/H");
      expect(failed.state).toBe("failed");
      expect(object(object(failed.modules)["packages/envoy"]).build).toBeUndefined();
      expect(missing.text).not.toContain("unchanged old failure");
      // When the checkpoint after a failed case fails too, the case's own failure stays first.
      const both = fixture.runWithoutMemory("module-acquisition-memory-unreadable", "1");
      expect(both.code, both.text).toBe(1);
      const named = strings(both.verdict.failures);
      expect(named).toHaveLength(2);
      expect(named[0]).toContain("missing prerequisite: module acquisition/dependency inventory");
      expect(named[1]).toBe(plantedMemoryFailure);
      expect(caseRecord(both.evidence, "1/H").state).toBe("failed");
    },
    90_000
  );
});
