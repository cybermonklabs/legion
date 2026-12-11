import { expect } from "bun:test";
import {
  copyFileSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { join } from "node:path";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { hostGate, hostTool } from "@legion/test-fixtures/host-tools";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";
import { gitBinary } from "@legion/test-fixtures/version-control-tools";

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
  slots: Slot[];
};

function object(value: unknown): RecordValue {
  if (value === null || typeof value !== "object" || Array.isArray(value))
    throw new Error("expected a JSON object");
  return value as RecordValue;
}

function strings(value: unknown): string[] {
  if (!Array.isArray(value) || !value.every((item) => typeof item === "string"))
    throw new Error("expected JSON strings");
  return value;
}

function present<T>(value: T | null | undefined, what: string): T {
  if (value === null || value === undefined) throw new Error(`missing ${what}`);
  return value;
}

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
const fixedPins = readPins(join(import.meta.dir, "carry-root-replay.pins.json"));
const programs = ["python3", "go", "gcc", "g++", "ld", "dpkg-query", "git", "df"];
const host = hostGate({ programs, never: ["python3"] });
const tools = Object.fromEntries(programs.map((name) => [name, hostTool(name)]));
const work = temporaryDirectory("carry-root-replay", { removeInBackground: true });

function write(path: string, text: string) {
  mkdirSync(join(path, ".."), { recursive: true });
  writeFileSync(path, text);
}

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
  ref = "";
  serial = 0;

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

  tree(repo: string, files: Record<string, string | Entry>): string {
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
  }

  commit(repo: string, tree: string, parents: string[], message: string) {
    return this.command(
      repo,
      ["commit-tree", tree, ...parents.flatMap((parent) => ["-p", parent])],
      `${message}\n`
    );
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
    write(join(this.checkout, "tools/input.txt"), "fixed producer input\n");
    mkdirSync(join(this.checkout, "scripts/e2e/lib"), { recursive: true });
    copyFileSync(helper, this.driver);
    const oldPaths = [
      "github.com/sjawhar/envoy",
      "github.com/sjawhar/legion/daemon",
      "github.com/sjawhar/envoy/infra",
      "github.com/sjawhar/legion/tools",
      `${this.pins.root_module}/scripts/nats-census`,
    ];
    const originalFiles: Record<string, string> = {
      ".github/workflows/ci.yaml": "name: fixture\non: push\n",
    };
    const rootFiles: Record<string, string> = {
      "go.mod": `module ${this.pins.root_module}\n\ngo 1.24.0\n`,
    };
    this.pins.folded_modules.forEach((module, index) => {
      originalFiles[`${module}/go.mod`] = `module ${oldPaths[index]}\n\ngo 1.24.0\n`;
      originalFiles[`${module}/unit.go`] = "package fixture\nconst Value = 1\n";
      rootFiles[`${module}/unit.go`] = "package fixture\nconst Value = 1\n";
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
      Array.from({ length: 10 }, (_, index) => [
        String(index + 1),
        this.commit(this.remote, this.original, [this.pins.P0], `Head ${index + 1}`),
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
      const control = this.conflict(this.original);
      slots.push({
        ...shared,
        id: `${pr}/Arm1`,
        arm: "Arm1",
        layout: "five original modules",
        class: "run",
        tree: this.original,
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
        slots.push({
          ...common,
          id: `${pr}/s${sequence}/Arm3`,
          arm: "Arm3",
          carry_conflicts: this.conflict(this.root),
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
      slots,
    };
    this.makeCases(this.manifest);
    write(this.pinFile, JSON.stringify(this.pins));
  }

  makeCases(manifest: Manifest) {
    for (const entry of manifest.slots) {
      if (entry.class !== "run") {
        delete entry.commit_sha;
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

  publish(
    manifest = this.manifest,
    options: {
      first?: string;
      parents?: string[];
      index?: (entries: Record<string, string | Entry>) => void;
    } = {}
  ) {
    const entries: Record<string, string | Entry> = Object.fromEntries(
      Object.entries(this.entries(this.remote, this.original)).filter(
        ([name]) => name !== ".github"
      )
    );
    entries["manifest.json"] = JSON.stringify(manifest);
    options.index?.(entries);
    const parents =
      options.parents ??
      manifest.slots
        .filter((entry) => entry.class === "run")
        .sort((a, b) => (a.id < b.id ? -1 : a.id > b.id ? 1 : 0))
        .map((entry) => present(entry.commit_sha, `commit_sha of ${entry.id}`));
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

  run(name: string, pins = this.pins, path = this.env.PATH) {
    write(this.pinFile, JSON.stringify(pins));
    const evidence = join(work, `evidence-${name}`);
    const run = Bun.spawnSync([present(tools.python3, "python3"), this.driver], {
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
      `import importlib.util,json,pathlib,sys\n` +
      `spec=importlib.util.spec_from_file_location('replay',sys.argv[1])\n` +
      `replay=importlib.util.module_from_spec(spec);spec.loader.exec_module(replay)\n` +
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
      `import importlib.util,json,pathlib,sys\n` +
      `spec=importlib.util.spec_from_file_location('replay',sys.argv[1])\n` +
      `replay=importlib.util.module_from_spec(spec);spec.loader.exec_module(replay)\n` +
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

host.describe("carry-root-replay.py uses fresh fixture commits", () => {
  // The cohort deliberately executes all 83 slots, so this row needs more than Bun's 5 s default.
  host.test(
    "accounts for a complete tiny cohort and rejects planted fixture and measurement faults",
    async () => {
      useRowGuard(90_000);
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
      const fixtureCommit = fixture.publish();
      const passing = fixture.run("complete");
      expect(passing.code, passing.text).toBe(0);
      expect(passing.verdict).toMatchObject({
        complete: true,
        pass: true,
        slots: 83,
        accounted_slots: 83,
        failures: [],
      });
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
        checkout_head: fixture.execution,
        fixture_commit: fixtureCommit,
        producer_commit: fixture.execution,
        checkout_tools_tree: fixture.toolsTree,
      });
      expect(Object.keys(object(identity.case_commits))).toHaveLength(83);
      const records = json(join(passing.evidence, "results.json"));
      expect(Object.keys(records)).toHaveLength(84);
      expect(Object.keys(json(join(passing.evidence, "comparisons.json")))).toHaveLength(60);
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
      expect(build.argv).toEqual(["go", "build", "./..."]);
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

      function fault(
        name: string,
        named: string,
        mutate: (manifest: Manifest) => void,
        options: Parameters<Fixture["publish"]>[1] = {}
      ) {
        const manifest = structuredClone(fixture.manifest);
        mutate(manifest);
        fixture.publish(manifest, options);
        const run = fixture.run(name);
        expect(run.code, run.text).not.toBe(0);
        expect(run.text).toContain(named);
        expect(run.verdict).toMatchObject({ complete: false, pass: false });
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
      fault("added-conflict-block", "1/s1/Arm3: added conflict block", (manifest) => {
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
        entry.carry_conflicts = fixture.conflict(fixture.root, { "conflict.txt": 2 }, 2);
        entry.carry_conflicts.per_path["conflict.txt"].stages = [1, 2, 3];
      });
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
      fault("missing-slot", "missing slot", (manifest) => {
        manifest.slots.pop();
      });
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
      const published = fixture.manifest.slots
        .toSorted((a, b) => (a.id < b.id ? -1 : a.id > b.id ? 1 : 0))
        .map((entry) => present(entry.commit_sha, `commit_sha of ${entry.id}`));
      fault("extra-index-parent", "missing, extra or unordered index parent", () => {}, {
        parents: [...published, fixture.pins.P0],
      });
      fault("missing-index-parent", "commit_sha is not a direct index parent", () => {}, {
        parents: published.slice(1),
      });
      fault(
        "non-parent-case-commit",
        "commit_sha is not a direct index parent",
        (manifest) => {
          slot(manifest, "1/s1/T(H)").commit_sha = fixture.pins.P0;
        },
        { parents: published }
      );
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
      const absent = fixture.run("absent-fixture-ref");
      expect(absent.code).not.toBe(0);
      expect(absent.text).toContain(`fixture ref ${fixture.ref}`);
      expect(json(join(absent.evidence, "toolchain.json"))).toEqual({});
      const unreachable = fixture.run("unreachable-fixture-ref", {
        ...fixture.pins,
        origin: `file://${join(work, "absent.git")}`,
      });
      expect(unreachable.code).not.toBe(0);
      expect(unreachable.text).toContain(`fixture ref ${fixture.ref}`);
      write(fixture.pinFile, JSON.stringify(fixture.pins));
      fixture.publish();
      const hiddenToolPath = join(work, "without-cxx");
      mkdirSync(hiddenToolPath);
      for (const name of programs.filter((name) => name !== "g++")) {
        const program = name === "git" ? realGit : present(tools[name], name);
        symlinkSync(program, join(hiddenToolPath, name));
      }
      const missingTool = fixture.run("missing-g++", fixture.pins, hiddenToolPath);
      expect(missingTool.code).toBe(1);
      expect(missingTool.text).toContain("missing prerequisite: tool g++");
      expect(json(join(missingTool.evidence, "toolchain.json"))).toEqual({});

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
      const missing = fixture.run("module-acquisition");
      expect(missing.code).toBe(1);
      expect(missing.text).toContain(
        "missing prerequisite: module acquisition/dependency inventory"
      );
      const failed = caseRecord(missing.evidence, "1/H");
      expect(failed.state).toBe("failed");
      expect(object(object(failed.modules)["packages/envoy"]).build).toBeUndefined();
      expect(missing.text).not.toContain("unchanged old failure");
    },
    90_000
  );
});
