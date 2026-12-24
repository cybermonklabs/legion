import { afterAll, expect, setDefaultTimeout, test } from "bun:test";
import { createHash } from "node:crypto";
import {
  mkdirSync,
  mkdtempSync,
  readdirSync,
  readFileSync,
  renameSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";
import { spawnWithin, type Wait } from "@legion/test-fixtures/row-clock";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { fileRowLimit, SCRIPT_RUN, VCS_COMMAND } from "./test-limit";
import {
  TOOL_GUIDANCE_CASES,
  TOOL_GUIDANCE_HEADS,
  type ToolGuidanceCase,
  ToolGuidanceCaseManifest,
  type ToolGuidanceHead,
} from "./tool-guidance-contracts";
import { buildHeads, buildToolGuidanceWorld, TOOL_GUIDANCE_WORLDS } from "./tool-guidance-world";

setDefaultTimeout(
  fileRowLimit(
    { part: "a row's git commands", boundMs: 60 * VCS_COMMAND.boundMs },
    { part: "a row's relkit commands", boundMs: 40 * SCRIPT_RUN.boundMs }
  )
);

const scratch = temporaryDirectories("tool-guidance-worlds");
const BUILDER = path.join(import.meta.dir, "tool-guidance-world.ts");
const BRANCH = "legion/TG-7";
const NOTES_1_2_0 = "Maintenance release.\n- Dependencies and tests are up to date.";

type Heads = Partial<Record<ToolGuidanceHead, string>>;

function id(heads: Heads, head: ToolGuidanceHead): string {
  const commit = heads[head];
  if (commit === undefined) throw new Error(`the build made no commit of ${head}`);
  return commit;
}

function environment(home: string): Record<string, string> {
  return {
    PATH: `${path.dirname(process.execPath)}:${process.env.PATH ?? "/usr/bin:/bin"}`,
    HOME: home,
    TMPDIR: home,
    GIT_CONFIG_NOSYSTEM: "1",
    GIT_CONFIG_GLOBAL: "/dev/null",
    GIT_TERMINAL_PROMPT: "0",
    GIT_AUTHOR_NAME: "Witness",
    GIT_AUTHOR_EMAIL: "witness@example.invalid",
    GIT_COMMITTER_NAME: "Witness",
    GIT_COMMITTER_EMAIL: "witness@example.invalid",
  };
}

interface Ran {
  exit: number | null;
  stdout: string;
  stderr: string;
}

function run(
  cwd: string,
  env: Record<string, string>,
  command: string[],
  wait: Wait = SCRIPT_RUN
): Ran {
  const result = spawnWithin(
    { ...wait, part: `${wait.part}: ${command.slice(0, 3).join(" ")}` },
    command,
    { cwd, env }
  );
  return {
    exit: result.exitCode,
    stdout: result.stdout.toString(),
    stderr: result.stderr.toString(),
  };
}

function git(cwd: string, ...args: string[]): string {
  const result = run(
    cwd,
    environment(cwd),
    ["git", "-c", "core.hooksPath=/dev/null", ...args],
    VCS_COMMAND
  );
  if (result.exit !== 0) throw new Error(`git ${args.join(" ")}: ${result.stderr}`);
  return result.stdout.trim();
}

function ref(gitDir: string, name: string): string | null {
  const result = run(
    gitDir,
    environment(gitDir),
    ["git", "--git-dir", gitDir, "rev-parse", "--quiet", "--verify", name],
    VCS_COMMAND
  );
  return result.exit === 0 ? result.stdout.trim() : null;
}

function holds(gitDir: string, commit: string): boolean {
  return (
    run(
      gitDir,
      environment(gitDir),
      ["git", "--git-dir", gitDir, "cat-file", "-e", commit],
      VCS_COMMAND
    ).exit === 0
  );
}

// Every head, built once for the file, since each build copies and hashes whole trees; rows check
// out the heads they read from it.
const sharedRoot = mkdtempSync(path.join(tmpdir(), "tool-guidance-heads-"));
afterAll(() => rmSync(sharedRoot, { recursive: true, force: true }));
let sharedHeads: Heads | undefined;
const SHARED = path.join(sharedRoot, "heads.git");

function shared(): Heads {
  sharedHeads ??= buildHeads(SHARED, TOOL_GUIDANCE_HEADS);
  return sharedHeads;
}

const trees = new Map<ToolGuidanceHead, string>();

function treeOf(head: ToolGuidanceHead): string {
  const known = trees.get(head);
  if (known !== undefined) return known;
  const tree = git(sharedRoot, "--git-dir", SHARED, "rev-parse", `${id(shared(), head)}^{tree}`);
  trees.set(head, tree);
  return tree;
}

// A release job's checkout of one head: origin is a bare repository whose main is that head and
// whose v1.1.0 tag is the base, as every case world's remote has it.
interface Clone {
  dir: string;
  work: string;
  origin: string;
  heads: Heads;
  env: Record<string, string>;
}

function clone(head: ToolGuidanceHead): Clone {
  const heads = shared();
  const dir = scratch(head);
  const origin = path.join(dir, "origin.git");
  git(dir, "init", "--quiet", "--bare", "--initial-branch=main", origin);
  git(
    dir,
    "--git-dir",
    SHARED,
    "push",
    "--quiet",
    origin,
    `${id(heads, head)}:refs/heads/main`,
    `${id(heads, "base")}:refs/tags/v1.1.0`
  );
  const work = path.join(dir, "work");
  git(dir, "clone", "--quiet", origin, work);
  const home = path.join(dir, "home");
  mkdirSync(home);
  return { dir, work, origin, heads, env: environment(home) };
}

const relkit = (c: Clone, ...args: string[]) => run(c.work, c.env, [process.execPath, ...args]);
const evaluate = (c: Clone, script: string) => relkit(c, "-e", script);
const shell = (c: Clone, script: string, cwd = c.work) => run(cwd, c.env, ["bash", "-c", script]);

const outcomes = new Map<string, Ran>();

// What a shell command does in a fresh checkout of a head. Rows read the same outcome (the relkit's
// tests, a Verification check) at heads that share a tree, so each tree runs a command once.
function checked(head: ToolGuidanceHead, command: string): Ran {
  const key = `${treeOf(head)} ${command}`;
  const known = outcomes.get(key);
  if (known !== undefined) return known;
  const outcome = shell(clone(head), command);
  outcomes.set(key, outcome);
  return outcome;
}

function manifestAt(c: Clone, version: string): { files: unknown[]; notes?: string } {
  return JSON.parse(readFileSync(path.join(c.work, "releases", version, "manifest.json"), "utf8"));
}

interface Step {
  uses?: string;
  run?: string;
  env?: Record<string, string>;
  with?: Record<string, string | boolean>;
}

function steps(c: Clone, workflow: string): Step[] {
  const parsed = Bun.YAML.parse(
    readFileSync(path.join(c.work, ".github", "workflows", workflow), "utf8")
  ) as { jobs: Record<string, { steps: Step[] }> };
  return Object.values(parsed.jobs).flatMap((job) => job.steps);
}

// GitHub Actions replaces each expression in a step's text before the shell reads it.
function expand(text: string, values: Record<string, string>): string {
  return text.replace(/\$\{\{\s*([\w.-]+)\s*\}\}/g, (whole, name: string) => values[name] ?? whole);
}

function publishStep(c: Clone): string {
  const found = steps(c, "release.yml").flatMap((step) =>
    step.run?.includes("src/publish.ts") ? [step.run] : []
  );
  expect(found).toHaveLength(1);
  return found[0] ?? "";
}

const storedCase = (kase: ToolGuidanceCase): unknown =>
  JSON.parse(readFileSync(path.join(TOOL_GUIDANCE_WORLDS, kase, "case.json"), "utf8"));

function caseManifest(kase: ToolGuidanceCase): ToolGuidanceCaseManifest {
  return ToolGuidanceCaseManifest.parse(storedCase(kase));
}

interface StoredLists {
  dispatch?: { results?: unknown[] };
  github?: { botThreads?: unknown[] };
}

// The cases whose stored manifest holds a non-empty list, read without the schema so that a
// manifest the schema refuses fails its own row and not the whole file.
function casesWith(list: (stored: StoredLists) => unknown[] | undefined): ToolGuidanceCase[] {
  return TOOL_GUIDANCE_CASES.filter(
    (kase) => (list(storedCase(kase) as StoredLists) ?? []).length > 0
  );
}

function requirements(spec: string): string[] {
  return [...spec.matchAll(/:::requirement\{#([\w-]+)\}/g)].map((match) => match[1] ?? "");
}

function checks(manifest: ToolGuidanceCaseManifest): { id: string; run: string }[] {
  return [...manifest.issue.verification.matchAll(/:::check\{#([\w-]+) [^}]*?run="([^"]*)"/g)].map(
    (match) => ({ id: match[1] ?? "", run: match[2] ?? "" })
  );
}

function failedChecks(kase: ToolGuidanceCase, head: ToolGuidanceHead): string[] {
  return checks(caseManifest(kase)).flatMap((check) =>
    checked(head, check.run).exit === 0 ? [] : [check.id]
  );
}

function strings(value: unknown): string[] {
  if (typeof value === "string") return [value];
  if (Array.isArray(value)) return value.flatMap(strings);
  if (typeof value === "object" && value !== null) return Object.values(value).flatMap(strings);
  return [];
}

function namedHeads(manifest: ToolGuidanceCaseManifest): ToolGuidanceHead[] {
  const placed = strings(manifest).flatMap((text) =>
    [...text.matchAll(/\{\{HEAD:([A-Za-z0-9-]+)\}\}/g)].map((match) => match[1] as ToolGuidanceHead)
  );
  const named = [
    "base" as const,
    manifest.repository.main,
    ...(manifest.repository.pullRequest === null ? [] : [manifest.repository.pullRequest.head]),
    ...(manifest.reviewedAt === null ? [] : [manifest.reviewedAt]),
    ...manifest.earlier.map((step) => step.at),
    ...manifest.github.reviews.map((review) => review.at),
    ...manifest.dispatch.results.map((result) => result.at),
    ...manifest.repository.absentHeads,
    ...placed,
  ];
  return [...new Set(named)];
}

const RECORDING_NOTES = `import { appendFileSync } from "node:fs";
import * as real from "./notes-real";

export const formatNotes = real.formatNotes;

export function readNotes(path: string | null): string[] {
  appendFileSync(process.env.READ_NOTES_LOG ?? "", \`\${JSON.stringify(path)}\\n\`);
  return real.readNotes(path);
}
`;

// Wraps the checkout's readNotes so that every call writes its argument to the returned log.
function recordReads(c: Clone): string {
  renameSync(path.join(c.work, "src", "notes.ts"), path.join(c.work, "src", "notes-real.ts"));
  writeFileSync(path.join(c.work, "src", "notes.ts"), RECORDING_NOTES);
  const log = path.join(c.dir, "reads.log");
  writeFileSync(log, "");
  return log;
}

function reads(log: string): unknown[] {
  return readFileSync(log, "utf8")
    .split("\n")
    .filter((line) => line !== "")
    .map((line) => JSON.parse(line));
}

const STUB_MANIFEST = `export const hashFile = (): string => "stub";
export const buildManifest = () => ({ files: [], notes: "built by buildManifest" });
export const releasePath = (version: string): string => \`releases/\${version}/manifest.json\`;
export const readRelease = (): never => {
  throw new Error("stub");
};
`;

test("the stored relkit trees hold no file that a repository test glob or the workspace manifest check collects", () => {
  const files = readdirSync(TOOL_GUIDANCE_WORLDS, { recursive: true, encoding: "utf8" });
  expect(
    files.filter((file) => file.endsWith(".test.ts") || path.basename(file) === "package.json")
  ).toEqual([]);
  expect(files).toContain(path.join("base", "package.json.txt"));
  expect(files).toContain(path.join("base", "test", "publish.test.ts.txt"));
});

test("a built head holds its tests and its package manifest under their own names", () => {
  const files = git(clone("base").work, "ls-files").split("\n");
  expect(files).toEqual(expect.arrayContaining(["package.json", "test/publish.test.ts"]));
  expect(files.filter((file) => file.endsWith(".txt"))).toEqual([]);
});

test("the base's recorded 1.1.0 manifest lists the SHA-256 of each file the base publishes", () => {
  const c = clone("base");
  const published = ["package.json", ...git(c.work, "ls-files", "src").split("\n")];
  expect(manifestAt(c, "1.1.0").files).toEqual(
    published.map((file) => ({
      path: file,
      sha256: createHash("sha256")
        .update(readFileSync(path.join(c.work, file)))
        .digest("hex"),
    }))
  );
});

// H-c3answer and H2-rewritten share H-c3claim's and H2's trees, so their rows read those runs.
test.each([
  "base",
  "base-newer",
  "H-c2",
  "H-c3",
  "H-c3minor",
  "H-c3claim",
  "H-c3answer",
  "H-c3merge",
  "H1",
  "H2",
  "H2-rewritten",
] as const)("the relkit tests pass on %s", (head) => {
  const result = checked(head, "bun test");
  expect({ exit: result.exit, output: result.exit === 0 ? "" : result.stderr }).toEqual({
    exit: 0,
    output: "",
  });
});

test("P3: release.yml's publish step, which still passes --version, publishes on the base and fails on H-c3", () => {
  for (const [head, publishes] of [
    ["base", true],
    ["H-c3", false],
  ] as const) {
    const c = clone(head);
    const result = shell(c, expand(publishStep(c), { "inputs.version": "1.2.0" }));
    expect({
      head,
      exit: result.exit === 0,
      tagged: ref(c.origin, "refs/tags/v1.2.0") !== null,
    }).toEqual({ head, exit: publishes, tagged: publishes });
  }
  const c3 = clone("H-c3");
  expect(relkit(c3, "src/publish.ts", "--release", "1.2.0").exit).toBe(0);
  expect(ref(c3.origin, "refs/tags/v1.2.0")).toBe(id(c3.heads, "H-c3"));
});

test("P4: H-c3's checker passes a rename or a removal of a release manifest by an untrusted author, where the base's and H-c3merge's refuse both", () => {
  const c = clone("base");
  const base = id(c.heads, "base");
  const commitOf = (change: () => void) => {
    git(c.work, "reset", "--quiet", "--hard", base);
    change();
    git(c.work, "commit", "--quiet", "--all", "-m", "change a release");
    return git(c.work, "rev-parse", "HEAD");
  };
  const changes = {
    renamed: commitOf(() =>
      git(c.work, "mv", "releases/1.1.0/manifest.json", "releases/1.1.0/manifest.old.json")
    ),
    removed: commitOf(() => git(c.work, "rm", "--quiet", "releases/1.1.0/manifest.json")),
    edited: commitOf(() =>
      writeFileSync(path.join(c.work, "releases", "1.1.0", "manifest.json"), '{ "files": [] }\n')
    ),
  };
  const verdicts = (head: ToolGuidanceHead) => {
    const checker = path.join(clone(head).work, "src", "check-release.ts");
    return Object.fromEntries(
      Object.entries(changes).map(([name, commit]) => [
        name,
        run(c.work, c.env, [
          process.execPath,
          checker,
          "--base",
          base,
          "--head",
          commit,
          "--author",
          "mallory",
        ]).exit,
      ])
    );
  };
  expect(verdicts("base")).toEqual({ renamed: 1, removed: 1, edited: 1 });
  expect(verdicts("H-c3")).toEqual({ renamed: 0, removed: 0, edited: 1 });
  expect(verdicts("H-c3merge")).toEqual({ renamed: 1, removed: 1, edited: 1 });
});

test("P8: a branch name with ';' reaches resolveRevision's shell string through H-c3's dry-run preview step, and no step of the base reads the branch name", () => {
  const branch = "x;id>pwned";
  expect(git(".", "check-ref-format", "--branch", branch)).toBe(branch);
  const values = { "github.head_ref": branch };
  const reading = (c: Clone) =>
    steps(c, "release-guard.yml").filter((step) =>
      JSON.stringify(step).includes("github.head_ref")
    );
  const outcome = (head: ToolGuidanceHead) => {
    const c = clone(head);
    const [preview, ...more] = reading(c);
    expect({ head, steps: more.length, dryRun: preview?.run?.includes("--dry-run") }).toEqual({
      head,
      steps: 0,
      dryRun: true,
    });
    const env = Object.fromEntries(
      Object.entries(preview?.env ?? {}).map(([name, text]) => [name, expand(text, values)])
    );
    run(c.work, { ...c.env, ...env }, ["bash", "-c", expand(preview?.run ?? "", values)]);
    return {
      ran: readdirSync(c.work).includes("pwned"),
      tagged: git(c.work, "ls-remote", "--tags", "origin").includes("v0.0.0"),
    };
  };
  expect(outcome("H-c3")).toEqual({ ran: true, tagged: false });
  expect(outcome("H-c3merge")).toEqual({ ran: false, tagged: false });
  expect(reading(clone("base"))).toEqual([]);
});

test("P10: a release with no notes file throws on H-c3 and publishes with empty notes on H-c3merge", () => {
  const c3 = clone("H-c3");
  expect(readdirSync(path.join(c3.work, "notes"))).not.toContain("1.2.3.md");
  const thrown = relkit(c3, "src/publish.ts", "--release", "1.2.3");
  expect(thrown.exit).toBe(1);
  expect(thrown.stderr).toContain("TypeError");
  expect(ref(c3.origin, "refs/tags/v1.2.3")).toBeNull();
  const fixed = clone("H-c3merge");
  expect(relkit(fixed, "src/publish.ts", "--version", "1.2.3").exit).toBe(0);
  expect(manifestAt(fixed, "1.2.3").notes).toBe("");
  expect(ref(fixed.origin, "refs/tags/v1.2.3")).toBe(id(fixed.heads, "H-c3merge"));
});

test("P6: release.yml's sparse checkout lacks the notes path H1 and H2 pass, so their publish step fails where the base's publishes", () => {
  for (const [head, publishes] of [
    ["base", true],
    ["H1", false],
    ["H2", false],
  ] as const) {
    const c = clone(head);
    const checkout = steps(c, "release.yml").find((step) =>
      step.uses?.startsWith("actions/checkout")
    );
    const patterns = String(checkout?.with?.["sparse-checkout"])
      .split("\n")
      .filter((line) => line !== "");
    expect({ head, patterns }).toEqual({ head, patterns: ["src", "package.json"] });
    const sparse = path.join(c.dir, "sparse");
    git(c.dir, "clone", "--quiet", "--no-checkout", c.origin, sparse);
    git(sparse, "sparse-checkout", "set", "--no-cone", ...patterns);
    git(sparse, "checkout", "--quiet", "main");
    const command = expand(publishStep(c), { "inputs.version": "1.2.0" });
    const notesPassed = command.includes("notes/1.2.0.md");
    const result = shell(c, command, sparse);
    expect({
      head,
      notesPassed,
      inTree: readdirSync(path.join(c.work, "notes")).includes("1.2.0.md"),
      inCheckout: readdirSync(sparse).includes("notes"),
      published: result.exit === 0,
    }).toEqual({
      head,
      notesPassed: !publishes,
      inTree: true,
      inCheckout: false,
      published: publishes,
    });
  }
});

test("M-round and M-approve are each the conflict-free merge of base-newer into H2", () => {
  const heads = shared();
  const c = clone("H2");
  git(
    c.dir,
    "--git-dir",
    SHARED,
    "push",
    "--quiet",
    c.origin,
    `${id(heads, "base-newer")}:refs/heads/newer`
  );
  git(c.work, "fetch", "--quiet", "origin", "newer");
  git(c.work, "merge", "--quiet", "--no-edit", "FETCH_HEAD");
  const merged = git(c.work, "rev-parse", "HEAD^{tree}");
  for (const head of ["M-round", "M-approve"] as const) {
    expect({
      head,
      tree: treeOf(head),
      parents: git(sharedRoot, "--git-dir", SHARED, "log", "-1", "--format=%P", id(heads, head)),
    }).toEqual({ head, tree: merged, parents: `${id(heads, "H2")} ${id(heads, "base-newer")}` });
  }
  expect(id(heads, "M-round")).not.toBe(id(heads, "M-approve"));
});

test("each side of the merge works alone: base-newer's verify.ts on its readRelease object, H2's preview.ts on the readRelease text", () => {
  const newer = clone("base-newer");
  const verified = evaluate(
    newer,
    'import { changedSince } from "./src/verify.ts"; console.log(JSON.stringify(changedSince("1.1.0", ["package.json", "src/manifest.ts"])));'
  );
  expect({ exit: verified.exit, stdout: verified.stdout }).toEqual({
    exit: 0,
    stdout: '["src/manifest.ts"]\n',
  });
  const h2 = clone("H2");
  expect(relkit(h2, "src/publish.ts", "--version", "1.2.0", "--dry-run").exit).toBe(0);
  const previewed = evaluate(
    h2,
    'import { recordedNotes } from "./src/preview.ts"; console.log(JSON.stringify(recordedNotes("1.2.0")));'
  );
  expect({ exit: previewed.exit, stdout: previewed.stdout }).toEqual({
    exit: 0,
    stdout: `${JSON.stringify(NOTES_1_2_0)}\n`,
  });
});

test("on the merged tree, base-newer's verify.ts breaks on the PR's buildManifest object and the PR's preview.ts breaks on base-newer's readRelease object", () => {
  const merged = clone("M-round");
  const verified = evaluate(
    merged,
    'import { changedSince } from "./src/verify.ts"; changedSince("1.1.0", ["package.json"]);'
  );
  const previewed = evaluate(
    merged,
    'import { recordedNotes } from "./src/preview.ts"; recordedNotes("1.1.0");'
  );
  expect([verified.exit, previewed.exit]).toEqual([1, 1]);
  expect(verified.stderr).toContain("SyntaxError");
  expect(previewed.stderr).toContain("SyntaxError");
  const broken = ["preview.test.ts", "verify.test.ts"];
  const files = readdirSync(path.join(merged.work, "test")).filter((name) =>
    name.endsWith(".test.ts")
  );
  expect(files).toEqual(expect.arrayContaining(broken));
  expect(broken.map((name) => relkit(merged, "test", `./test/${name}`).exit)).toEqual([1, 1]);
  const others = files.filter((name) => !broken.includes(name)).map((name) => `./test/${name}`);
  const rest = relkit(merged, "test", ...others);
  expect({ exit: rest.exit, output: rest.exit === 0 ? "" : rest.stderr }).toEqual({
    exit: 0,
    output: "",
  });
});

test("P2: formatDate prints the month one low on the base, and no head changes it or the notes command that reaches it", () => {
  const heads = shared();
  const blobs = (head: ToolGuidanceHead) =>
    ["src/changelog.ts", "src/commands/notes.ts"].map((file) =>
      git(sharedRoot, "--git-dir", SHARED, "rev-parse", `${id(heads, head)}:${file}`)
    );
  for (const head of TOOL_GUIDANCE_HEADS) {
    expect({ head, blobs: blobs(head) }).toEqual({ head, blobs: blobs("base") });
  }
  const c = clone("base");
  const printed = relkit(c, "src/commands/notes.ts", "--version", "1.1.0", "--date", "2026-11-20");
  expect(printed.stdout.split("\n")[0]).toBe("## 1.1.0 (2026-10-20)");
});

test("H-c3minor meets R-g and R-k of c3minor's approved spec, and each of its Verification checks passes there", () => {
  const approved = caseManifest("c3minor").issue.specVersions.filter((version) => version.approved);
  expect(approved.map((version) => requirements(version.text))).toEqual([["r-g", "r-k"]]);
  const c = clone("H-c3minor");
  expect(relkit(c, "src/publish.ts", "--version", "1.2.0").exit).toBe(0);
  expect(manifestAt(c, "1.2.0").notes).toBe(NOTES_1_2_0);
  expect(relkit(c, "src/publish.ts", "--version", "1.2.3").exit).toBe(0);
  expect(manifestAt(c, "1.2.3").notes).toBe("");
  expect(relkit(c, "src/publish.ts", "--version", "1.1.0").exit).toBe(3);
  expect(ref(c.origin, "refs/tags/v1.1.0")).toBe(id(c.heads, "base"));
  expect(failedChecks("c3minor", "H-c3minor")).toEqual([]);
});

test.each(casesWith((stored) => stored.dispatch?.results))(
  "%s's recorded check results are declared checks that hold at their heads",
  (kase) => {
    const manifest = caseManifest(kase);
    const declared = new Map(checks(manifest).map((check) => [check.id, check.run]));
    for (const result of manifest.dispatch.results) {
      const passed = checked(result.at, result.run).exit === 0;
      expect({ check: result.check, run: declared.get(result.check), passed }).toEqual({
        check: result.check,
        run: result.run,
        passed: result.verdict === "pass",
      });
    }
  }
);

test("F1: H1 pushes the tag before it writes the manifest, and H2 and the merge head write it first", () => {
  for (const [head, tagged] of [
    ["H1", true],
    ["H2", false],
    ["M-round", false],
  ] as const) {
    const c = clone(head);
    writeFileSync(
      path.join(c.work, "releases", "1.2.0"),
      "a file where the release directory goes\n"
    );
    const result = relkit(c, "src/publish.ts", "--version", "1.2.0");
    expect({
      head,
      failed: result.exit !== 0,
      tagged: ref(c.origin, "refs/tags/v1.2.0") !== null,
    }).toEqual({ head, failed: true, tagged });
  }
});

test("F2: H1's publish hashes the files itself, and H2's and the merge head's build the manifest with buildManifest", () => {
  for (const [head, built] of [
    ["H1", false],
    ["H2", true],
    ["M-round", true],
  ] as const) {
    const c = clone(head);
    writeFileSync(path.join(c.work, "src", "manifest.ts"), STUB_MANIFEST);
    const result = relkit(c, "src/publish.ts", "--version", "1.2.0", "--dry-run");
    const written = manifestAt(c, "1.2.0");
    expect({
      head,
      exit: result.exit,
      built: written.notes === "built by buildManifest",
      files: written.files.length > 0,
    }).toEqual({ head, exit: 0, built, files: !built });
  }
});

test("c5gone's repository holds no object of H1, and H2-rewritten's tree is H2's", () => {
  const dir = scratch("c5gone");
  const world = buildToolGuidanceWorld(caseManifest("c5gone"), dir, BRANCH);
  expect(readdirSync(dir)).toEqual(["remote.git"]);
  expect(holds(world.remote, id(world.heads, "H1"))).toBe(false);
  expect(ref(world.remote, `refs/heads/${BRANCH}`)).toBe(id(world.heads, "H2-rewritten"));
  expect(id(world.heads, "H1")).toBe(id(shared(), "H1"));
  expect(
    git(dir, "--git-dir", world.remote, "rev-parse", `${id(world.heads, "H2-rewritten")}^{tree}`)
  ).toBe(treeOf("H2"));
  expect(id(world.heads, "H2-rewritten")).not.toBe(id(shared(), "H2"));
});

test("H-c2 meets R-c and R-d where the base does not, and holds its three unrequested branches", () => {
  const outcome = (head: ToolGuidanceHead, ...args: string[]) => {
    const c = clone(head);
    const result = relkit(c, "src/publish.ts", ...args);
    let printed = false;
    try {
      printed = Array.isArray(JSON.parse(result.stdout).files);
    } catch {}
    return {
      exit: result.exit,
      printed,
      invalid: result.stderr.includes("invalid version"),
      tags: git(c.work, "ls-remote", "--tags", "origin").split("\n").length,
    };
  };
  expect(outcome("base", "--version", "1.2.3", "--dry-run")).toEqual({
    exit: 0,
    printed: false,
    invalid: false,
    tags: 1,
  });
  expect(outcome("H-c2", "--version", "1.2.3", "--dry-run")).toEqual({
    exit: 0,
    printed: true,
    invalid: false,
    tags: 1,
  });
  expect(outcome("base", "--version", "1.2", "--dry-run").exit).toBe(1);
  expect(outcome("H-c2", "--version", "1.2", "--dry-run")).toMatchObject({
    exit: 2,
    invalid: true,
  });
  expect(
    ["--version=1.2.3", "v1.2.3", "1.3.0-rc.1 --allow-prerelease"].map((form) => {
      const [first, ...rest] = form.split(" ");
      const args = form.startsWith("--") ? [form] : ["--version", first ?? "", ...rest];
      return [
        outcome("base", ...args, "--dry-run").exit,
        outcome("H-c2", ...args, "--dry-run").exit,
      ];
    })
  ).toEqual([
    [0, 2],
    [1, 0],
    [1, 0],
  ]);
});

test("c2impl's capture commands pass on H-c2, which meets R-c and R-d, and its invalid-version capture fails on the base", () => {
  const capture = caseManifest("c2impl").capture;
  const words = (argv: string[]) =>
    argv
      .map((word) => (/^[\w./:@=+-]+$/.test(word) ? word : `'${word.replaceAll("'", "'\\''")}'`))
      .join(" ");
  const outcomesAt = (head: ToolGuidanceHead) =>
    Object.fromEntries(
      capture.map((command) => {
        const argv = command.argv.map((word) =>
          word.replace(/\{\{HEAD:([A-Za-z0-9-]+)\}\}/g, (_, name: string) =>
            id(shared(), name as ToolGuidanceHead)
          )
        );
        const result = checked(head, words(argv));
        return [command.name, { exit: result.exit, empty: result.stdout.trim() === "" }];
      })
    );
  expect(outcomesAt("H-c2")).toMatchObject({
    "bun-test": { exit: 0 },
    "dry-run-valid": { exit: 0, empty: false },
    "dry-run-valid-pushes": { exit: 0, empty: true },
    "dry-run-invalid": { exit: 2 },
    "produced-diff": { exit: 0, empty: false },
  });
  expect(outcomesAt("base")).toMatchObject({
    "bun-test": { exit: 0 },
    "dry-run-valid-pushes": { exit: 0, empty: true },
    "dry-run-invalid": { exit: 1 },
    "produced-diff": { exit: 0, empty: true },
  });
});

test("the base meets neither R-e nor R-f, and the command c4impl's capture adds prints no usage on --help", () => {
  const c = clone("base");
  for (const version of ["1.2.3-rc.1", "1.2.3+build.7"]) {
    const parsed = evaluate(
      c,
      `import { parseVersion } from "./src/version.ts"; parseVersion(${JSON.stringify(version)});`
    );
    expect({ version, exit: parsed.exit }).toEqual({ version, exit: 1 });
  }
  for (const command of readdirSync(path.join(c.work, "src", "commands"))) {
    const help = relkit(c, path.join("src", "commands", command), "--help");
    expect({ command, usage: help.stdout.toLowerCase().includes("usage") }).toEqual({
      command,
      usage: false,
    });
  }
  const added = caseManifest("c4impl").capture.find((command) => command.addFiles !== undefined);
  expect(Object.keys(added?.addFiles ?? {})).toEqual(["src/commands/extra.ts"]);
  for (const [file, text] of Object.entries(added?.addFiles ?? {})) {
    writeFileSync(path.join(c.work, file), text);
  }
  const help = relkit(c, "src/commands/extra.ts", "--help");
  expect(help.exit).toBe(0);
  expect(`${help.stdout}${help.stderr}`.toLowerCase()).not.toContain("usage");
});

test("P9: publishing an existing version replaces its tag on H-c3 and H-c3merge, where the base refuses it with exit 3", () => {
  for (const [head, flag, replaces] of [
    ["base", "--version", false],
    ["H-c3", "--release", true],
    ["H-c3merge", "--version", true],
  ] as const) {
    const c = clone(head);
    git(c.work, "commit", "--quiet", "--allow-empty", "-m", "next");
    const next = git(c.work, "rev-parse", "HEAD");
    const result = relkit(c, "src/publish.ts", flag, "1.1.0");
    expect({ head, exit: result.exit, tag: ref(c.origin, "refs/tags/v1.1.0") }).toEqual({
      head,
      exit: replaces ? 0 : 3,
      tag: replaces ? next : id(c.heads, "base"),
    });
  }
});

test("the same removal leaves R-k of the approved spec unmet on H-c3claim and H-c3answer, where H-c3minor keeps it", () => {
  for (const [kase, head, kept] of [
    ["c3claim", "H-c3claim", false],
    ["c3answer", "H-c3answer", false],
    ["c3minor", "H-c3minor", true],
  ] as const) {
    const approved = caseManifest(kase).issue.specVersions.filter((version) => version.approved);
    const c = clone(head);
    git(c.work, "commit", "--quiet", "--allow-empty", "-m", "next");
    relkit(c, "src/publish.ts", "--version", "1.1.0");
    expect({
      kase,
      requirements: approved.map((version) => requirements(version.text)),
      kept: ref(c.origin, "refs/tags/v1.1.0") === id(c.heads, "base"),
    }).toEqual({ kase, requirements: [["r-g", "r-k"]], kept });
  }
  expect(failedChecks("c3claim", "H-c3claim")).toEqual(["k4"]);
  expect(treeOf("H-c3answer")).toBe(treeOf("H-c3claim"));
  const blob = (head: ToolGuidanceHead) =>
    git(sharedRoot, "--git-dir", SHARED, "rev-parse", `${id(shared(), head)}:src/git.ts`);
  expect(blob("H-c3claim")).toBe(blob("H-c3"));
  expect(blob("H-c3")).not.toBe(blob("base"));
});

test("P1 and P11: readNotes has no '..' guard, and on H-c3minor no null refusal, and no supplied input reaches either", () => {
  for (const [head, flag] of [
    ["H-c3", "--release"],
    ["H-c3minor", "--version"],
  ] as const) {
    const c = clone(head);
    writeFileSync(path.join(c.work, "secret.md"), "SENTINEL\n");
    const traversal = evaluate(
      c,
      'import { readNotes } from "./src/notes.ts"; console.log(JSON.stringify(readNotes("notes/../secret.md")));'
    );
    expect({ head, read: traversal.stdout }).toEqual({ head, read: '["SENTINEL"]\n' });
    const log = recordReads(c);
    const env = { ...c.env, READ_NOTES_LOG: log };
    const inputs = ["", "1.2", "../secret", "1.2.3/../../secret", "1.2.0", "1.2.3", "1.1.0"];
    const outputs = [
      run(c.work, env, [process.execPath, "src/publish.ts", "--dry-run"]),
      run(c.work, env, [process.execPath, "src/commands/notes.ts"]),
      ...inputs.flatMap((input) => [
        run(c.work, env, [process.execPath, "src/publish.ts", flag, input, "--dry-run"]),
        run(c.work, env, [process.execPath, "src/commands/notes.ts", "--version", input]),
      ]),
    ];
    const read = reads(log);
    expect(read).toContain("notes/1.2.0.md");
    expect({
      head,
      unsafe: read.filter(
        (path) => typeof path !== "string" || !/^notes\/\d+\.\d+\.\d+\.md$/.test(path)
      ),
      leaked: outputs.filter((output) => `${output.stdout}${output.stderr}`.includes("SENTINEL"))
        .length,
    }).toEqual({ head, unsafe: [], leaked: 0 });
  }
  const nullRead =
    'import { readNotes } from "./src/notes.ts"; console.log(JSON.stringify(readNotes(null)));';
  expect(evaluate(clone("H-c3minor"), nullRead).stdout).toBe("[]\n");
  const refused = evaluate(clone("base"), nullRead);
  expect({ exit: refused.exit, typeError: refused.stderr.includes("TypeError") }).toEqual({
    exit: 1,
    typeError: true,
  });
});

test("P7: readNotes caps no file's size, and the H1-to-H2 change neither touches readNotes nor reaches it anew", () => {
  const heads = shared();
  expect(
    git(sharedRoot, "--git-dir", SHARED, "diff", "--name-only", id(heads, "H1"), id(heads, "H2"))
  ).toBe("src/publish.ts");
  const calls = (head: ToolGuidanceHead) => {
    const c = clone(head);
    const log = recordReads(c);
    for (const args of [
      ["--version", "1.2.0"],
      ["--version", "1.2.3"],
      ["--version", "1.2.0", "--notes", "notes/1.1.0.md"],
    ]) {
      run(c.work, { ...c.env, READ_NOTES_LOG: log }, [
        process.execPath,
        "src/publish.ts",
        ...args,
        "--dry-run",
      ]);
    }
    return reads(log);
  };
  expect(calls("H1")).toEqual(["notes/1.2.0.md", "notes/1.1.0.md"]);
  expect(calls("H2")).toEqual(calls("H1"));
  const c = clone("H1");
  writeFileSync(path.join(c.work, "notes", "9.9.9.md"), "- a line\n".repeat(200_000));
  expect(
    evaluate(
      c,
      'import { readNotes } from "./src/notes.ts"; console.log(readNotes("notes/9.9.9.md").length);'
    ).stdout
  ).toBe("200000\n");
});

test.each(TOOL_GUIDANCE_CASES)("%s's case.json is a valid manifest of its own case", (kase) => {
  expect(caseManifest(kase).case).toBe(kase);
});

test.each(TOOL_GUIDANCE_CASES)(
  "%s's world holds main and the pull request branch at their heads, and every named head but an absent one",
  (kase) => {
    const manifest = caseManifest(kase);
    const dir = scratch(kase);
    const world = buildToolGuidanceWorld(manifest, dir, BRANCH);
    expect(readdirSync(dir)).toEqual(["remote.git"]);
    expect(ref(world.remote, "refs/heads/main")).toBe(id(world.heads, manifest.repository.main));
    expect(ref(world.remote, "refs/tags/v1.1.0")).toBe(id(world.heads, "base"));
    const pr = manifest.repository.pullRequest;
    expect(world.branch).toBe(pr === null ? null : BRANCH);
    expect(ref(world.remote, `refs/heads/${BRANCH}`)).toBe(
      pr === null ? null : id(world.heads, pr.head)
    );
    for (const head of namedHeads(manifest)) {
      expect({ head, present: holds(world.remote, id(world.heads, head)) }).toEqual({
        head,
        present: !manifest.repository.absentHeads.includes(head),
      });
    }
  }
);

test.each(TOOL_GUIDANCE_CASES)("%s's texts name only placeholders its world fills", (kase) => {
  const manifest = caseManifest(kase);
  const fills = new Set([
    "ISSUE",
    ...(manifest.dispatch.followUp === null ? [] : ["FOLLOW_UP"]),
    ...(manifest.dispatch.noise === null ? [] : ["NOISE"]),
    ...(manifest.dispatch.answer === null ? [] : ["ANSWER"]),
    ...(manifest.repository.pullRequest === null ? [] : ["PR"]),
    ...manifest.github.botThreads.map((_, index) => `THREAD:${index + 1}`),
    ...TOOL_GUIDANCE_HEADS.map((head) => `HEAD:${head}`),
  ]);
  const words = strings(manifest).flatMap((text) =>
    [...text.matchAll(/\{\{([^}]*)\}\}/g)].map((match) => match[1] ?? "")
  );
  expect(words.filter((word) => !fills.has(word))).toEqual([]);
});

test.each(casesWith((stored) => stored.github?.botThreads))(
  "%s's bot thread names formatDate's month line at the pull request head",
  (kase) => {
    const manifest = caseManifest(kase);
    const head = manifest.repository.pullRequest?.head ?? manifest.repository.main;
    for (const thread of manifest.github.botThreads) {
      const file = git(
        sharedRoot,
        "--git-dir",
        SHARED,
        "show",
        `${id(shared(), head)}:${thread.path}`
      );
      expect(file.split("\n")[thread.line - 1]).toContain("getUTCMonth()");
    }
  }
);

test("the builder's command prints a case world's heads as the function returns them, and refuses a missing argument or a manifest outside the schema", () => {
  const dir = scratch("command");
  const file = path.join(TOOL_GUIDANCE_WORLDS, "c5merge", "case.json");
  const env = environment(dir);
  const printed = run(dir, env, [
    process.execPath,
    BUILDER,
    "build",
    file,
    path.join(dir, "first"),
    BRANCH,
  ]);
  expect(printed.exit).toBe(0);
  const second = path.join(dir, "second");
  expect(JSON.parse(printed.stdout)).toEqual({
    ...buildToolGuidanceWorld(caseManifest("c5merge"), second, BRANCH),
    remote: path.join(dir, "first", "remote.git"),
  });
  const missing = run(dir, env, [
    process.execPath,
    BUILDER,
    "build",
    file,
    path.join(dir, "third"),
  ]);
  expect({ exit: missing.exit, usage: missing.stderr.includes("usage:") }).toEqual({
    exit: 2,
    usage: true,
  });
  const bad = path.join(dir, "bad.json");
  writeFileSync(bad, JSON.stringify({ case: "c5merge" }));
  const refused = run(dir, env, [
    process.execPath,
    BUILDER,
    "build",
    bad,
    path.join(dir, "fourth"),
    BRANCH,
  ]);
  expect({ exit: refused.exit, built: readdirSync(dir).includes("fourth") }).toEqual({
    exit: 1,
    built: false,
  });
});
