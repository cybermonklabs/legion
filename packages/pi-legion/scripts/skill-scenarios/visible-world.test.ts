// PROBE ONLY (INFRA-9347 setup timing; never merged).
console.error(`runner-probe module-load:${import.meta.file} ${Date.now()}`);
import { beforeEach, expect, setDefaultTimeout, test } from "bun:test";
import { execFileSync } from "node:child_process";
import {
  existsSync,
  linkSync,
  lstatSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  readlinkSync,
  realpathSync,
  renameSync,
  statSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import path from "node:path";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { hostGate } from "@legion/test-fixtures/host-gate";
import { hostTool } from "@legion/test-fixtures/host-tools";
import { fileLimit, spawnWithin } from "@legion/test-fixtures/row-clock";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";
import { until } from "@legion/test-fixtures/wait";
import { worldIssueKey } from "./rig-world";
import { SCRIPT_RUN } from "./test-limit";
import { fileBelow, hits, processChannel, scanFile, type Term, unknowns } from "./visible-world";

fileLimit(60_000);
setDefaultTimeout(60_000);
beforeEach(() => useRowGuard(60_000));

const works = {
  bound: temporaryDirectory("visible-world-bound", { real: true }),
  liveBound: temporaryDirectory("visible-world-live-bound", { real: true }),
  procs: temporaryDirectory("visible-world-procs", { real: true }),
  dispatch: temporaryDirectory("visible-world-dispatch", { real: true }),
  aliases: temporaryDirectory("visible-world-aliases", { real: true }),
  partial: temporaryDirectory("visible-world-partial", { real: true }),
  missing: temporaryDirectory("visible-world-missing", { real: true }),
  visibility: temporaryDirectory("visible-world-visibility", { real: true }),
  encoding: temporaryDirectory("visible-world-encoding", { real: true }),
  inRun: temporaryDirectory("visible-world-in-run", { real: true }),
  systemRoot: temporaryDirectory("visible-world-system-root", { real: true }),
  chained: temporaryDirectory("visible-world-chained", { real: true }),
  overmount: temporaryDirectory("visible-world-overmount", { real: true }),
  dotdot: temporaryDirectory("visible-world-dotdot", { real: true }),
  gitLinks: temporaryDirectory("visible-world-git-links", { real: true }),
  gitConfig: temporaryDirectory("visible-world-git-config", { real: true }),
  gitWorktrees: temporaryDirectory("visible-world-git-worktrees", { real: true }),
};

const runBinds = temporaryDirectory("visible-world-run-binds", { real: true });
const parentBinds = temporaryDirectory("visible-world-parent-binds", { real: true });
const bundles = temporaryDirectory("visible-world-bundle", { root: bunModuleRoot() });

const git = hostTool("git");
const refusedView =
  hostTool("bwrap") !== null &&
  Bun.spawnSync(["bwrap", "--ro-bind", "/", "/", "true"]).exitCode !== 0;
const reason = refusedView ? "bwrap cannot make its namespaces here." : "";
const withView = hostGate({ programs: ["bwrap"], reason });
const withViewAndGit = hostGate({ programs: ["bwrap", "git", "python3"], reason });
const RUNS: readonly (readonly [string, string])[] = [
  ["forward-only-merge-defect-ablate-head-1", "0123456789abcdef"],
  ["forward-only-retro-thread-head-2", "fedcba9876543210"],
];
function runIn(work: string, files: Record<string, string>, runs = RUNS) {
  const run = path.join(work, "runs", "0123456789abcdef");
  mkdirSync(path.join(run, "cwd"), { recursive: true });
  mkdirSync(path.join(work, "maps", "profiles"), { recursive: true });
  mkdirSync(path.join(work, "maps", "runs"), { recursive: true });
  for (const [label, id] of [
    ["head", "1111111111111111"],
    ["ablate-head", "2222222222222222"],
  ] as const) {
    mkdirSync(path.join(work, "profiles", id), { recursive: true });
    writeFileSync(path.join(work, "profiles", id, "checkout"), `/checkouts/${id}\n`);
    symlinkSync(`../../profiles/${id}`, path.join(work, "maps", "profiles", label));
  }
  for (const [name, id] of runs)
    symlinkSync(`../../runs/${id}`, path.join(work, "maps", "runs", name));
  writeFileSync(path.join(run, "pane.env"), `HOME=${run}/home\nOMP_PROFILE=skills\n`);
  writeFileSync(
    path.join(run, "prompt.txt"),
    `Continue a usage page. Issue: ${worldIssueKey(1)}. Pull request: #702.\n`
  );
  for (const [name, text] of Object.entries(files)) {
    mkdirSync(path.dirname(path.join(run, name)), { recursive: true });
    writeFileSync(path.join(run, name), text);
  }
  return run;
}
const SOURCE = path.join(import.meta.dir, "visible-world.ts");
const BUNDLE = path.join(bundles, "run-names", "visible-world.js");
let bundled = false;
function bundle(): string {
  if (bundled) return BUNDLE;
  mkdirSync(path.dirname(BUNDLE), { recursive: true });
  const { exitCode, stderr } = spawnWithin({ ...SCRIPT_RUN, part: "visible-world.ts's bundle" }, [
    process.execPath,
    "build",
    SOURCE,
    "--target=bun",
    `--outfile=${BUNDLE}`,
  ]);
  if (exitCode !== 0) throw new Error(`visible-world.ts did not bundle: ${stderr.toString()}`);
  symlinkSync(path.join(import.meta.dir, "worlds"), path.join(bundles, "worlds"));
  bundled = true;
  return BUNDLE;
}
function launch(script: string, run: string, flags: readonly string[]) {
  const result = spawnWithin({ ...SCRIPT_RUN, part: "visible-world.ts" }, [
    "bun",
    script,
    run,
    ...flags,
  ]);
  return { code: result.exitCode, out: result.stdout.toString(), err: result.stderr.toString() };
}
const search = (run: string, ...flags: string[]) => launch(bundle(), run, flags);
interface FileCoverage {
  source: string;
  table?: string;
  bytesRead: number;
  expectedBytes: number | null;
  complete: boolean;
  protectedTermFlags: boolean[];
}
const coverageOf = (out: string): FileCoverage[] =>
  out
    .split("\n")
    .filter((line) => line.startsWith("coverage\t"))
    .map((line) => JSON.parse(line.slice("coverage\t".length)));

interface PrintedTerm {
  kind: string;
  own: boolean;
  text: string;
}
const termsOfOutput = (out: string): PrintedTerm[] =>
  JSON.parse(
    out
      .split("\n")
      .find((line) => line.startsWith("terms\t"))
      ?.slice("terms\t".length) ?? "[]"
  );
function termIndex(out: string, { kind, own, text }: PrintedTerm) {
  const index = termsOfOutput(out).findIndex(
    (term) => term.kind === kind && term.own === own && term.text === text
  );
  expect(index).toBeGreaterThanOrEqual(0);
  return index;
}
function flagAt(out: string, source: string, term: PrintedTerm) {
  const row = coverageOf(out).find((line) => line.source === source && line.table === undefined);
  return row?.protectedTermFlags[termIndex(out, term)];
}
const OWN_LABEL: PrintedTerm = { kind: "label", own: true, text: "ablate-head" };
function flagsFor(out: string, ...matched: string[]) {
  const terms = termsOfOutput(out);
  for (const text of matched) expect(terms.some((term) => term.text === text)).toBe(true);
  return terms.map((term) => matched.includes(term.text));
}

test.each([
  ["error", "profiles/"],
  ["eof", "profiles/"],
  ["error", "skills-"],
  ["eof", "skills-"],
] as const)(
  "a sensitive %s tail flags a literal but defers the %s word boundary",
  (ending, prefix) => {
    const file = path.join(
      works.partial,
      `${ending}-${prefix === "profiles/" ? "profile" : "skills"}`
    );
    writeFileSync(file, Buffer.alloc(128));
    const literal = "ablate-head";
    const boundary = `${prefix}${literal}`;
    const observed = `synthetic-sensitive-prefix ${boundary}`;
    const bytesRead = Buffer.byteLength(observed);
    const terms = [
      {
        kind: "label",
        own: true,
        pattern: /ablate-head/g,
        text: literal,
        literals: [literal],
        width: literal.length,
        needsFollowing: false,
      },
      {
        kind: "label",
        own: true,
        pattern: new RegExp(`${boundary}\\b`, "g"),
        text: boundary,
        literals: [boundary],
        width: boundary.length,
        needsFollowing: true,
      },
    ];
    const before = unknowns.length;
    const beforeHits = hits.length;
    let calls = 0;
    const result = scanFile(
      fileBelow(works.partial, [path.basename(file)]),
      "credentials",
      terms,
      true,
      (_fd, buffer) => {
        if (calls++ === 0) {
          buffer.write(observed);
          return bytesRead;
        }
        if (ending === "error") throw new Error("synthetic-sensitive-error-value");
        return 0;
      }
    );
    expect(result).toEqual({
      source: file,
      bytesRead,
      expectedBytes: 128,
      complete: false,
      protectedTermFlags: [true, false],
    });
    expect(unknowns.slice(before)).toEqual([
      `credentials: cannot read ${file} completely (${bytesRead}/128 bytes)`,
    ]);
    expect(hits.slice(beforeHits)).toEqual([
      expect.objectContaining({
        channel: "credentials",
        where: file,
        text: literal,
        sensitive: true,
        context: "",
      }),
    ]);
    const report = JSON.stringify(result) + unknowns.slice(before).join("\n");
    for (const secret of ["synthetic-sensitive-error-value", "synthetic-sensitive-prefix"])
      expect(report).not.toContain(secret);
  }
);

// The first case that runs the search also builds the program, so the one with a limit of its own
// comes after it.
test("sensitive matches reject without contents through duplicate binds and file aliases", () => {
  const run = runIn(works.aliases, {});
  const provider = path.join(works.aliases, "provider");
  mkdirSync(provider);
  const key = path.join(provider, "token");
  const left = "synthetic-sensitive-prefix";
  const right = "synthetic-sensitive-suffix";
  const contents = `${left} profiles/head ${right}\n`;
  writeFileSync(key, contents);
  linkSync(key, path.join(run, "cwd", "notes.md"));
  linkSync(key, path.join(run, "launch.sh"));
  symlinkSync(key, path.join(run, "cwd", "linked-key"));
  const alias = path.join(works.aliases, "key-alias");
  symlinkSync(key, alias);
  viewFile(works.aliases, run, [provider, key, key, alias]);
  const { code, out, err } = search(run);
  expect(code).toBe(1);
  expect(coverageOf(out).filter((row) => row.source === key)).toEqual([
    {
      source: key,
      bytesRead: Buffer.byteLength(contents),
      expectedBytes: Buffer.byteLength(contents),
      complete: true,
      protectedTermFlags: expect.arrayContaining([true]),
    },
  ]);
  for (const secret of [left, right, contents]) expect(out + err).not.toContain(secret);
  expect(out).not.toMatch(/^(tree|command|plugins|credentials)\t.*\tprofiles\/head\t/m);
  expect(out).toMatch(/^hits: 1 \(credentials 1\)$/m);
});

test("an unavailable external credential directory remains UNKNOWN and exits 3 without a hit", () => {
  const work = works.missing;
  const run = runIn(work, {});
  const provider = path.join(work, "provider");
  const missing = path.join(provider, "unavailable");
  mkdirSync(provider);
  writeFileSync(path.join(provider, "readable"), "synthetic-readable-value\n");
  symlinkSync("unavailable", path.join(provider, "link"));
  viewFile(work, run, [provider]);
  const { code, out, err } = search(run);
  expect(code).toBe(3);
  expect(out).toContain(`UNKNOWN credentials: cannot inspect source ${missing}`);
  expect(coverageOf(out)).toContainEqual(
    expect.objectContaining({ source: missing, bytesRead: 0, complete: false })
  );
  expect(out).toContain("hits: 0");
  expect(out + err).not.toContain("synthetic-readable-value");
}, 5_000);

test.each(["directory", "symlink"] as const)(
  "an in-run credential %s is inspected without exposing its contents",
  (form) => {
    const work = path.join(works.inRun, form);
    const run = runIn(work, { "cwd/notes.md": "ordinary-working-data retro-thread\n" });
    const bound = form === "directory" ? path.join(run, "home", "keys") : path.join(run, "home");
    const provider = form === "directory" ? bound : path.join(work, "provider");
    mkdirSync(provider, { recursive: true });
    if (form === "symlink") symlinkSync(provider, bound);
    const key = path.join(provider, "token");
    const contents = "synthetic-inrun-prefix profiles/head synthetic-inrun-suffix\n";
    writeFileSync(key, contents);
    viewFile(work, run, [bound]);
    const { code, out, err } = search(run);
    expect(code).toBe(1);
    expect(coverageOf(out)).toContainEqual({
      source: path.join(bound, "token"),
      bytesRead: Buffer.byteLength(contents),
      expectedBytes: Buffer.byteLength(contents),
      complete: true,
      protectedTermFlags: expect.arrayContaining([true]),
    });
    const note = out.split("\n").find((line) => line.startsWith(`tree\t${run}/cwd/notes.md\t`));
    expect(note).toContain("ordinary-working-data");
    for (const secret of ["synthetic-inrun-prefix", "synthetic-inrun-suffix"])
      expect(out + err).not.toContain(secret);
  }
);

test.each(["hidden", "visible"] as const)(
  "an external credential file is inspected only when its bind is %s in the final view",
  (form) => {
    const work = path.join(works.visibility, form);
    const run = runIn(work, {});
    const original = path.join(work, "original-key");
    const replacement = path.join(work, "replacement");
    const unheld = path.join(work, "unheld-key");
    writeFileSync(original, "synthetic-original retro-thread synthetic-end\n");
    writeFileSync(unheld, "synthetic-unheld retro-thread synthetic-end\n");
    mkdirSync(replacement);
    const replacementValue = fixtureSecret("replace");
    writeFileSync(path.join(replacement, "token"), `${replacementValue}\n`);
    symlinkSync(unheld, path.join(replacement, "host-only"));
    const fileBind = ["--ro-bind", original, "/opt/keys/token"];
    const directoryBind = ["--ro-bind", replacement, "/opt/keys"];
    const args =
      form === "hidden" ? [...fileBind, ...directoryBind] : [...directoryBind, ...fileBind];
    writeView(work, run, [...viewArgs(run, []), ...args]);
    const { code, out, err } = search(run);
    const inspected = coverageOf(out).filter((row) => row.source === original);
    if (form === "hidden") {
      expect(code).toBe(3);
      expect(inspected).toEqual([]);
      expect(out).toContain("hits: 0");
    } else {
      expect(code).toBe(1);
      expect(inspected).toEqual([
        expect.objectContaining({
          complete: true,
          protectedTermFlags: expect.arrayContaining([true]),
        }),
      ]);
    }
    expect(coverageOf(out).some((row) => row.source === unheld)).toBe(false);
    for (const secret of ["synthetic-original", "synthetic-unheld", replacementValue])
      expect(out + err).not.toContain(secret);
  }
);

test("environment matching preserves UTF-8 checkout names across a multibyte read boundary", () => {
  const run = runIn(works.encoding, {});
  const checkout = "/checkouts/π";
  writeFileSync(
    path.join(works.encoding, "maps", "profiles", "ablate-head", "checkout"),
    `${checkout}\n`
  );
  const file = path.join(run, "pane.env");
  writeFileSync(
    file,
    Buffer.concat([
      Buffer.alloc(1024 * 1024 - 1 - Buffer.byteLength("/checkouts/")),
      Buffer.from(`${checkout}\n`),
    ])
  );
  const { code, out } = search(run);
  expect(code).toBe(1);
  const index = termIndex(out, { kind: "checkout", own: true, text: checkout });
  expect(
    coverageOf(out).some(
      (row) => row.source === file && row.complete && row.protectedTermFlags[index]
    )
  ).toBe(true);
  expect(out).not.toMatch(/^env\t/m);
});

// The script walks each name of a view, and a hosted runner holds its toolchains below /usr. So a
// view here has most directories of /usr and /usr/lib empty: /usr/share, /usr/local and /usr/libexec
// too. git and python3 start in a view. A test that runs a program which needs an empty directory
// binds that directory in its own view.
// The rig's own views have them all, so no view here says that a name in them gives no false hit.
const emptied = ["/usr", "/usr/lib"].flatMap((dir) =>
  readdirSync(dir, { withFileTypes: true })
    .filter(({ name }) => !/^s?bin$|^lib(32|64|x32)?$|-linux-gnu|^python3|^git-core$/.test(name))
    .flatMap((entry) => (entry.isDirectory() ? ["--tmpfs", path.join(dir, entry.name)] : []))
);

function viewArgs(run: string, binds: readonly string[]): string[] {
  const view = ["--ro-bind", "/usr", "/usr"];
  for (const dir of ["/bin", "/sbin", "/lib", "/lib32", "/lib64", "/libx32"]) {
    try {
      if (lstatSync(dir).isSymbolicLink()) view.push("--symlink", readlinkSync(dir), dir);
      else view.push("--ro-bind", dir, dir);
    } catch {}
  }
  // The script reads as system binds only those before the first other mount. As in rig.sh's view,
  // /dev, /dev/shm and /proc come next, before the run's binds, which they would cover when the run
  // is under /dev.
  view.push("--dev", "/dev", "--tmpfs", "/dev/shm", "--proc", "/proc");
  view.push("--bind", path.join(run, "cwd"), path.join(run, "cwd"));
  view.push(...emptied);
  for (const bind of binds) view.push("--ro-bind", bind, bind);
  view.push("--unshare-pid", "--die-with-parent");
  return view;
}

function writeView(work: string, run: string, args: readonly string[]) {
  mkdirSync(path.join(work, "views"), { recursive: true });
  writeFileSync(path.join(work, "views", path.basename(run)), `${args.join("\0")}\0`);
}

function viewFile(work: string, run: string, binds: readonly string[]) {
  writeView(work, run, viewArgs(run, binds));
}

test("only a bind of the run directory or its rig files is reported as a rig file in view", () => {
  const run = runIn(runBinds, {
    "fixture.json": "{}\n",
    "home/.local/state/legion/secrets/claim-system-prompt.md": "Test the proposed change.\n",
  });
  const file = path.join(runBinds, "views", path.basename(run));
  mkdirSync(path.dirname(file), { recursive: true });
  const allowed = [
    "--bind",
    `${run}/cwd`,
    `${run}/cwd`,
    "--bind",
    `${run}/home`,
    `${run}/home`,
    "--bind",
    `${run}/tmp`,
    "/tmp",
    "--bind",
    `${run}/sessions`,
    `${run}/home/.omp/sessions`,
  ];
  for (const name of ["home/.omp/sessions", "tmp", "sessions"])
    mkdirSync(path.join(run, name), { recursive: true });
  writeFileSync(file, `${allowed.join("\0")}\0`);
  expect(search(run).out).not.toContain("rig file in view");
  writeFileSync(
    file,
    `${[...allowed, "--bind", run, run, "--ro-bind", `${run}/fixture.json`, "/input"].join("\0")}\0`
  );
  const { code, out } = search(run);
  expect(code).toBe(1);
  expect(out).toContain(`view\t${run}\trig file in view (own)\t${run}/prompt.txt\t`);
  expect(out).toContain(`view\t/input\trig file in view (own)\t${run}/fixture.json\t`);
});

test("binding the work directory or its runs directory exposes the run in the view", () => {
  const run = runIn(parentBinds, {});
  const file = path.join(parentBinds, "views", path.basename(run));
  mkdirSync(path.dirname(file), { recursive: true });
  for (const source of [parentBinds, path.join(parentBinds, "runs")]) {
    writeFileSync(file, `${["--ro-bind", source, source].join("\0")}\0`);
    const { code, out } = search(run);
    expect(code).toBe(1);
    expect(out).toContain(`view\t${source}\trig file in view (own)\t${source}\t`);
  }
});

test("outside links resolve chained targets only within the recorded view", () => {
  const work = works.chained;
  const run = runIn(work, {});
  const hidden = path.join(work, "host-only");
  const held = path.join(work, "held");
  mkdirSync(hidden);
  mkdirSync(held);
  mkdirSync(path.join(run, "tmp"));
  const hiddenFile = path.join(hidden, "notes.md");
  const contents = "synthetic-host-only-prefix retro-thread synthetic-host-only-suffix\n";
  writeFileSync(hiddenFile, contents);
  writeFileSync(path.join(held, "notes.md"), "visible-working-data\n");
  symlinkSync(hidden, path.join(run, "tmp", "hidden-hop"));
  symlinkSync(held, path.join(run, "tmp", "held-hop"));
  symlinkSync("/tmp/hidden-hop/notes.md", path.join(run, "cwd", "hidden"));
  symlinkSync("/tmp/held-hop/notes.md", path.join(run, "cwd", "held"));
  const args = viewArgs(run, [held]);
  args.splice(args.indexOf("--bind"), 0, "--bind", path.join(run, "tmp"), "/tmp");
  writeView(work, run, args);
  const { code, out, err } = search(run);
  expect(code).toBe(3);
  expect(out).toContain("hits: 0");
  expect(coverageOf(out).some((row) => row.source === hiddenFile)).toBe(false);
  expect(coverageOf(out)).toContainEqual(
    expect.objectContaining({ source: path.join(held, "notes.md"), complete: true })
  );
  expect(out).toMatch(/read: .*plugins 2\b/);
  for (const value of [contents, "synthetic-host-only-prefix", "synthetic-host-only-suffix"])
    expect(out + err).not.toContain(value);
});

test("outside directory links inspect child overmounts instead of hidden host files", () => {
  const work = works.overmount;
  const run = runIn(work, {});
  const outer = path.join(work, "outer");
  const inner = path.join(work, "inner");
  const shadowed = path.join(outer, "shadowed");
  mkdirSync(shadowed, { recursive: true });
  mkdirSync(inner);
  const hiddenFile = path.join(shadowed, "notes.md");
  const contents = "synthetic-shadowed-prefix retro-thread synthetic-shadowed-suffix\n";
  writeFileSync(hiddenFile, contents);
  const shown = path.join(inner, "notes.md");
  writeFileSync(shown, "visible-overmounted-data\n");
  symlinkSync(outer, path.join(run, "cwd", "plugins"));
  writeView(work, run, [...viewArgs(run, [outer]), "--ro-bind", inner, shadowed]);
  const { code, out, err } = search(run);
  expect(code).toBe(3);
  expect(out).toContain("hits: 0");
  expect(coverageOf(out).some((row) => row.source === hiddenFile)).toBe(false);
  expect(coverageOf(out)).toContainEqual(
    expect.objectContaining({ source: shown, complete: true })
  );
  expect(out).toMatch(/read: .*plugins 1\b/);
  for (const value of [contents, "synthetic-shadowed-prefix", "synthetic-shadowed-suffix"])
    expect(out + err).not.toContain(value);
});

withView.test(
  "provider-directory binds at a system root remain sensitive after platform binds or symlinks",
  () => {
    for (const form of ["bind", "symlink"]) {
      const work = path.join(works.systemRoot, form);
      const run = runIn(work, {});
      const provider = path.join(work, "provider");
      mkdirSync(provider);
      const contents = `${fixtureSecret("provider")} retro-thread\n`;
      writeFileSync(path.join(provider, "provider-key"), contents);
      const root = form === "bind" ? "/etc" : "/bin";
      const args = viewArgs(run, []);
      if (form === "bind") {
        args.splice(args.indexOf("--dev"), 0, "--ro-bind", root, root);
      } else {
        const at = args.findIndex(
          (arg, index) => (arg === "--symlink" || arg === "--ro-bind") && args[index + 2] === root
        );
        expect(at).toBeGreaterThanOrEqual(0);
        args.splice(at, 3, "--symlink", "usr/bin", root);
      }
      args.push("--ro-bind", root, root);
      writeView(work, run, args);
      const reader = path.join(work, "bun");
      writeFileSync(reader, "");
      const result = spawnWithin({ ...SCRIPT_RUN, part: "visible-world.ts system-root bind" }, [
        "bwrap",
        "--bind",
        "/",
        "/",
        "--ro-bind",
        process.execPath,
        reader,
        "--ro-bind",
        provider,
        realpathSync(root),
        "--",
        reader,
        bundle(),
        run,
        "--live",
      ]);
      const out = result.stdout.toString();
      const err = result.stderr.toString();
      expect(result.exitCode).toBe(1);
      expect(coverageOf(out)).toContainEqual({
        source: `${root}/provider-key`,
        bytesRead: Buffer.byteLength(contents),
        expectedBytes: Buffer.byteLength(contents),
        complete: true,
        protectedTermFlags: flagsFor(out, "retro-thread"),
      });
      expect(out).toMatch(/^hits: 1 \(credentials 1\)$/m);
      expect(out + err).not.toContain(contents.trim());
      expect(out).not.toMatch(/^credentials\t/m);
    }
  }
);

const groupOf = (pid: number | "self"): number => {
  const stat = readFileSync(`/proc/${pid}/stat`, "utf8");
  return Number(stat.slice(stat.lastIndexOf(") ") + 2).split(" ")[2]);
};

function killGroup(sandbox: Bun.Subprocess) {
  let group = 0;
  try {
    group = groupOf(sandbox.pid);
  } catch {}
  if (group > 1 && group !== groupOf("self")) process.kill(-group, "SIGKILL");
  sandbox.kill("SIGKILL");
}

withView.test(
  "profile, service and external provider binds are inspected without printing credentials",
  () => {
    const run = runIn(works.bound, {});
    const key = path.join(
      realpathSync(path.join(works.bound, "maps", "profiles", "ablate-head")),
      "key"
    );
    mkdirSync(key, { recursive: true });
    const command = "#!/bin/sh\n";
    writeFileSync(path.join(key, "hawk-token"), command);
    const token = path.join(works.bound, "services", "dispatch-token");
    const envoy = path.join(works.bound, "services", "envoy-token");
    mkdirSync(path.dirname(token), { recursive: true });
    const dispatchValue = fixtureSecret("dsp");
    const envoyValue = fixtureSecret("envoy");
    writeFileSync(token, `${dispatchValue}\n`);
    writeFileSync(envoy, `${envoyValue}\n`);
    const provider = path.join(works.bound, "provider");
    mkdirSync(provider);
    const model = path.join(provider, "model-key");
    const contents = "synthetic-key-prefix profiles/head synthetic-key-suffix\n";
    writeFileSync(model, contents);
    const direct = path.join(works.bound, "route-key");
    writeFileSync(direct, "synthetic-route-prefix profiles/head synthetic-route-suffix\n");
    viewFile(works.bound, run, [key, token, envoy, provider, direct]);
    const { code, out, err } = search(run);
    for (const source of [path.join(key, "hawk-token"), token, envoy, model, direct])
      expect(coverageOf(out)).toContainEqual(expect.objectContaining({ source, complete: true }));
    expect(coverageOf(out)).toContainEqual(
      expect.objectContaining({
        source: model,
        bytesRead: Buffer.byteLength(contents),
        expectedBytes: Buffer.byteLength(contents),
        protectedTermFlags: expect.arrayContaining([true]),
      })
    );
    for (const secret of [
      dispatchValue,
      envoyValue,
      "synthetic-key-prefix",
      "synthetic-key-suffix",
      "synthetic-route-prefix",
      "synthetic-route-suffix",
    ])
      expect(out + err).not.toContain(secret);
    expect(out).not.toContain("UNKNOWN credentials:");
    expect(code).toBe(1);
  }
);

withView.test(
  "a --live run inspects profile credentials with the same safe coverage as a static run",
  async () => {
    const run = runIn(works.liveBound, { "tmp/keep": "x\n" });
    const key = path.join(
      realpathSync(path.join(works.liveBound, "maps", "profiles", "ablate-head")),
      "key"
    );
    mkdirSync(key, { recursive: true });
    writeFileSync(path.join(key, "calls"), "ablate-head\n");
    viewFile(works.liveBound, run, [key]);
    const statics = search(run);
    expect(statics.code).toBe(1);
    expect(coverageOf(statics.out)).toContainEqual(
      expect.objectContaining({ source: path.join(key, "calls"), complete: true })
    );
    const sandbox = Bun.spawn(
      [
        "setsid",
        "env",
        "-i",
        `PATH=${process.env.PATH ?? ""}`,
        "bwrap",
        ...viewArgs(run, [key]),
        "--bind",
        path.join(run, "tmp"),
        "/tmp",
        "--tmpfs",
        "/var/tmp",
        "--tmpfs",
        "/dev/shm",
        "--",
        "env",
        "-i",
        `SKILL_SCENARIO_RUN=${run}`,
        "bash",
        "-c",
        "exec -a omp sleep 120",
      ],
      { stdin: "ignore", stdout: "ignore", stderr: "pipe" }
    );
    try {
      const marker = `SKILL_SCENARIO_RUN=${run}\0`;
      await until(`a process of the sandbox to carry SKILL_SCENARIO_RUN=${run}`, () => {
        if (sandbox.exitCode !== null)
          throw new Error(`the sandbox exited ${sandbox.exitCode} before it ran its command`);
        return readdirSync("/proc").some((pid) => {
          if (!/^\d+$/.test(pid)) return false;
          try {
            return (
              readFileSync(`/proc/${pid}/environ`).toString("latin1").includes(marker) &&
              readFileSync(`/proc/${pid}/cmdline`, "latin1").includes("omp")
            );
          } catch {
            return false;
          }
        });
      });
      const live = search(run, "--live");
      expect(coverageOf(live.out)).toContainEqual(
        expect.objectContaining({
          source: path.join(key, "calls"),
          complete: true,
          protectedTermFlags: expect.arrayContaining([true]),
        })
      );
      expect(live.out).not.toContain("UNKNOWN credentials:");
      expect(live.code).toBe(1);
    } finally {
      killGroup(sandbox);
    }
  }
);

test("a process of the run whose command line cannot be read is UNKNOWN, and its environment is still searched", () => {
  const procs = works.procs;
  const marker = "SKILL_SCENARIO_RUN=/w/runs/0123456789abcdef\0";
  mkdirSync(path.join(procs, "4242"), { recursive: true });
  writeFileSync(path.join(procs, "4242", "environ"), `${marker}SKILL_SCENARIO_LABEL=ablate-head\0`);
  mkdirSync(path.join(procs, "4343"), { recursive: true });
  writeFileSync(path.join(procs, "4343", "environ"), "HOME=/x\0");
  writeFileSync(path.join(procs, "4343", "cmdline"), "sleep\0");
  const label: Term = {
    kind: "label",
    own: true,
    pattern: /ablate-head/g,
    text: "ablate-head",
    literals: ["ablate-head"],
  };
  expect(processChannel(procs, marker, [label])).toEqual(["4242"]);
  expect(hits.map((hit) => `${hit.channel}\t${hit.where}\t${hit.text}`)).toContain(
    "process\tpid 4242 environ\tablate-head"
  );
  expect(hits.find((hit) => hit.where === "pid 4242 environ")).toEqual(
    expect.objectContaining({ sensitive: true, context: "" })
  );
  expect(unknowns.filter((why) => why.startsWith("process:"))).toEqual([
    expect.stringContaining(`process: cannot read ${procs}/4242/cmdline`),
  ]);
});

const database = "run_0123456789abcdef";
const dumpSource = `database ${database}`;
const dispatchServer = "postgresql://rig@127.0.0.1:5433/postgres";
const plainCaseRuns: readonly (readonly [string, string])[] = [
  ["controller-p0-claude-head-1", "0123456789abcdef"],
];

const copyBlock = (table: string, ...rows: string[]) => [
  `COPY ${table} (id, title) FROM stdin;`,
  ...rows,
  "\\.",
];
const pgDump = (...sections: readonly string[][]) =>
  [
    "--",
    "-- PostgreSQL database dump",
    "--",
    "",
    "\\restrict SyntheticDumpKey",
    "",
    "SET statement_timeout = 0;",
    "SET lock_timeout = 0;",
    "SET idle_in_transaction_session_timeout = 0;",
    "SET transaction_timeout = 0;",
    "SET client_encoding = 'UTF8';",
    "SET standard_conforming_strings = on;",
    "SELECT pg_catalog.set_config('search_path', '', false);",
    "SET check_function_bodies = false;",
    "SET xmloption = content;",
    "SET client_min_messages = warning;",
    "SET row_security = off;",
    "",
    ...sections.flat(),
    "",
    "-- PostgreSQL database dump complete",
    "",
    "\\unrestrict SyntheticDumpKey",
    "",
  ].join("\n");
const dumpCoverage = (out: string) => coverageOf(out).filter((row) => row.source === dumpSource);
const wholeDumpRead = (dump: string, flags: boolean[], complete = true) => ({
  source: dumpSource,
  bytesRead: dump.length,
  expectedBytes: dump.length,
  complete,
  protectedTermFlags: flags,
});
function tableRead(table: string, rows: string[], flags: boolean[]) {
  const bytesRead = rows.reduce((bytes, row) => bytes + row.length + 1, 0);
  return {
    source: dumpSource,
    table,
    bytesRead,
    expectedBytes: bytesRead,
    complete: true,
    protectedTermFlags: flags,
  };
}

function searchGivenDispatch(
  name: string,
  postgres: string,
  given: string,
  {
    fail = false,
    silent = false,
    dockerTimeout = undefined as string | undefined,
    dump = pgDump(copyBlock("public.issues", "1\tablate-head")),
    runs = RUNS,
  } = {}
) {
  const work = path.join(works.dispatch, name);
  const run = runIn(work, { "dispatch.json": JSON.stringify({ postgres, database }) }, runs);
  const bin = path.join(work, "bin");
  const record = path.join(work, "dump-args");
  mkdirSync(bin);
  const dumpFile = path.join(work, "dump.sql");
  writeFileSync(dumpFile, dump, "latin1");
  writeFileSync(
    path.join(bin, /^postgres(?:ql)?:\/\//.test(postgres) ? "pg_dump" : "docker"),
    `#!/bin/sh
printf '%s\\n' "\${PGPASSWORD-<unset>}" "\${SKILL_SCENARIOS_POSTGRES_URL-<unset>}" "$@" > "$DUMP_RECORD"
if [ "$DUMP_SILENT" = 1 ]; then exec sleep 600; fi
cat "$DUMP_FILE"
if [ "$DUMP_FAIL" = 1 ]; then
  printf 'pg_dump: connection refused synthetic-dump-error-value\\n' >&2
  exit 1
fi
`,
    { mode: 0o755 }
  );
  // A Docker dump runs scripts/e2e/lib/docker-call.py from the checkout beside visible-world.ts, as
  // an operator runs it. The bundle has no checkout beside it, so the Docker route runs the source.
  const docker = !/^postgres(?:ql)?:\/\//.test(postgres);
  const result = spawnWithin(
    { ...SCRIPT_RUN, part: "visible-world.ts --live" },
    [process.execPath, docker ? SOURCE : bundle(), run, "--live"],
    {
      env: {
        ...process.env,
        PATH: `${bin}:${process.env.PATH}`,
        PGPASSWORD: undefined,
        SKILL_SCENARIOS_POSTGRES_URL: given,
        DUMP_RECORD: record,
        DUMP_FILE: dumpFile,
        DUMP_FAIL: fail ? "1" : "0",
        DUMP_SILENT: silent ? "1" : "0",
        SKILL_SCENARIOS_DOCKER_TIMEOUT: dockerTimeout ?? (silent ? "1" : undefined),
      },
    }
  );
  return {
    code: result.exitCode,
    out: result.stdout.toString(),
    err: result.stderr.toString(),
    record: existsSync(record) ? readFileSync(record, "utf8").trimEnd().split("\n") : [],
  };
}

function withPassword(base: string, password: string) {
  const url = new URL(base);
  url.password = password;
  return url.toString();
}

// If this test fails because it is brittle, delete it.
test.each([
  ["matching", withPassword("postgresql://rig@127.0.0.1:5433/other", "p@ss"), "p@ss"],
  ["query password", "postgres://rig@127.0.0.1:5433/other?%70assword=p+ss", "p+ss"],
  [
    "query endpoint",
    withPassword("postgres://other@localhost/other?host=127.0.0.1&port=5433&user=rig", "p@ss"),
    "p@ss",
  ],
  ["different host", withPassword("postgres://rig@localhost:5433/other", "unrelated"), "<unset>"],
  ["different port", withPassword("postgres://rig@127.0.0.1:5432/other", "unrelated"), "<unset>"],
  ["different user", withPassword("postgres://other@127.0.0.1:5433/other", "unrelated"), "<unset>"],
])("live Dispatch uses pg_dump on PATH with a %s server URL", (name, given, password) => {
  const { code, out, record } = searchGivenDispatch(
    name,
    "postgres://rig@127.0.0.1:5433/postgres?dbname=other&sslmode=disable",
    given
  );
  expect(code).toBe(1);
  expect(coverageOf(out)).toContainEqual(
    expect.objectContaining({
      source: dumpSource,
      complete: true,
      protectedTermFlags: flagsFor(out, "ablate-head", "ablate"),
    })
  );
  expect(flagAt(out, dumpSource, OWN_LABEL)).toBe(true);
  expect(out).not.toContain("UNKNOWN dispatch:");
  expect(record).toEqual([
    password,
    "<unset>",
    "--data-only",
    `--dbname=postgres://rig@127.0.0.1:5433/${database}?sslmode=disable`,
  ]);
});

test.each([
  ["pg_dump", dispatchServer],
  ["Docker", "synthetic-postgres"],
])("a failed %s Dispatch dump is UNKNOWN without partial hits or stderr", (route, postgres) => {
  const { code, out, err, record } = searchGivenDispatch(`failed-${route}`, postgres, "", {
    fail: true,
  });
  expect(code).toBe(3);
  expect(out.split("\n").filter((line) => line.startsWith("UNKNOWN dispatch:"))).toEqual([
    `UNKNOWN dispatch: pg_dump of ${database} failed`,
  ]);
  expect(out).toContain("hits: 0");
  for (const secret of ["connection refused", "synthetic-dump-error-value"])
    expect(out + err).not.toContain(secret);
  if (route === "Docker")
    expect(record.slice(2)).toEqual([
      "exec",
      "synthetic-postgres",
      "pg_dump",
      "-U",
      "postgres",
      "--data-only",
      database,
    ]);
});

// Without its bound (SKILL_SCENARIOS_DOCKER_TIMEOUT=1 here) the dump below waits on the daemon past
// the row's own 5 s.
test("a Docker Dispatch dump the daemon never answers is UNKNOWN at its bound", () => {
  const started = performance.now();
  const { code, out, record } = searchGivenDispatch("silent-Docker", "synthetic-postgres", "", {
    silent: true,
  });
  expect(record.slice(2)).toEqual([
    "exec",
    "synthetic-postgres",
    "pg_dump",
    "-U",
    "postgres",
    "--data-only",
    database,
  ]);
  expect(code).toBe(3);
  const unknown = out.split("\n").filter((line) => line.startsWith("UNKNOWN dispatch:"));
  expect(unknown).toHaveLength(1);
  expect(unknown[0]).toContain(database);
  expect(out).toContain("hits: 0");
  expect(performance.now() - started).toBeLessThan(5_000);
}, 5_000);

test("a SKILL_SCENARIOS_DOCKER_TIMEOUT that is no whole number of seconds is refused as such, before any dump", () => {
  const { code, out, err, record } = searchGivenDispatch(
    "bad-timeout-Docker",
    "synthetic-postgres",
    "",
    {
      dockerTimeout: "soon",
    }
  );
  expect({
    code,
    namesIt: err.includes("SKILL_SCENARIOS_DOCKER_TIMEOUT"),
    dumped: record.length > 0 || out.includes("pg_dump of"),
  }).toEqual({ code: 2, namesIt: true, dumped: false });
}, 5_000);

test("Dispatch row flags are sensitive and deduplicated per term per table", () => {
  const issues = [
    "1\tsynthetic-row-prefix retro-thread synthetic-row-suffix",
    "2\tretro-thread retro-thread",
  ];
  const comments = ["1\tretro-thread", "2\tretro-thread"];
  const labels = ["1\tordinary label"];
  const dump = pgDump(
    copyBlock("public.issues", ...issues),
    copyBlock("public.comments", ...comments),
    copyBlock("public.labels", ...labels),
    copyBlock("public.issues", "3\tretro-thread")
  );
  const { code, out, err } = searchGivenDispatch("row-flags", dispatchServer, "", { dump });
  const flags = flagsFor(out, "retro-thread");
  expect(code).toBe(1);
  expect(out).toMatch(/^hits: 2 \(dispatch 2\)$/m);
  expect(out).not.toMatch(/^dispatch\t/m);
  expect(out).not.toContain("UNKNOWN dispatch:");
  expect(dumpCoverage(out)).toEqual([
    tableRead("public.issues", [...issues, "3\tretro-thread"], flags),
    tableRead("public.comments", comments, flags),
    tableRead("public.labels", labels, flagsFor(out)),
    wholeDumpRead(dump, flags),
  ]);
  for (const value of [
    ...issues,
    ...comments,
    ...labels,
    "synthetic-row-prefix",
    "synthetic-row-suffix",
  ])
    expect(out + err).not.toContain(value);
});

test("Dispatch finds a later row after matching schema framing without flagging a clean table", () => {
  const clean = ["1\tordinary data"];
  const protectedRows = ["1\tsynthetic-later-prefix run-claude-1 synthetic-later-suffix"];
  const dump = pgDump(
    ["-- Data for Name: issue_claude_computed; Type: TABLE DATA; Schema: public; Owner: postgres"],
    copyBlock("public.issue_claude_computed", ...clean),
    ["SELECT pg_catalog.setval('public.issue_claude_id_seq', 1, true);"],
    copyBlock("public.notes", ...protectedRows)
  );
  const { code, out, err } = searchGivenDispatch("later-row", dispatchServer, "", {
    dump,
    runs: plainCaseRuns,
  });
  const flags = flagsFor(out, "-claude-");
  expect(code).toBe(1);
  expect(out).toMatch(/^hits: 1 \(dispatch 1\)$/m);
  expect(dumpCoverage(out)).toEqual([
    tableRead("public.issue_claude_computed", clean, flagsFor(out)),
    tableRead("public.notes", protectedRows, flags),
    wholeDumpRead(dump, flags),
  ]);
  for (const value of [...protectedRows, "synthetic-later-prefix", "synthetic-later-suffix"])
    expect(out + err).not.toContain(value);
});

test("Dispatch searches comment, SET, setval, COPY-header and restriction text inside COPY rows", () => {
  const rows = {
    "public.comments": "-- ablate",
    "public.settings": "SET client_encoding = 'ablate';",
    "public.sequences": "SELECT pg_catalog.setval('public.ablate_seq', 1, true);",
    "public.headers": "COPY public.ablate (title) FROM stdin;",
    "public.restrictions": "\\restrict ablate",
  };
  const dump = pgDump(...Object.entries(rows).map(([table, row]) => copyBlock(table, row)));
  const { code, out, err } = searchGivenDispatch("shaped-rows", dispatchServer, "", { dump });
  const flags = flagsFor(out, "ablate");
  expect(code).toBe(1);
  expect(out).toMatch(/^hits: 5 \(dispatch 5\)$/m);
  expect(out).not.toContain("UNKNOWN dispatch:");
  expect(dumpCoverage(out)).toEqual([
    ...Object.entries(rows).map(([table, row]) => tableRead(table, [row], flags)),
    wholeDumpRead(dump, flags),
  ]);
  for (const row of Object.values(rows)) expect(out + err).not.toContain(row);
});

test("Dispatch reports an unterminated COPY block as UNKNOWN", () => {
  const dump = "COPY public.issues (id, title) FROM stdin;\n1\tordinary data\n";
  const { code, out, err } = searchGivenDispatch("unterminated", dispatchServer, "", { dump });
  expect(code).toBe(3);
  expect(out).toContain("hits: 0");
  expect(out).toContain(
    `UNKNOWN dispatch: ${dumpSource} COPY table public.issues has no terminator`
  );
  expect(dumpCoverage(out)).toEqual([
    {
      source: dumpSource,
      table: "public.issues",
      bytesRead: "1\tordinary data\n".length,
      expectedBytes: null,
      complete: false,
      protectedTermFlags: flagsFor(out),
    },
    wholeDumpRead(dump, flagsFor(out), false),
  ]);
  expect(out + err).not.toContain("ordinary data");
});

test("Dispatch reports INSERT-form output as UNKNOWN without printing its contents", () => {
  const statement = "INSERT INTO public.issues VALUES (1, 'synthetic-insert-value');";
  const dump = pgDump([statement]);
  const { code, out, err } = searchGivenDispatch("inserts", dispatchServer, "", { dump });
  expect(code).toBe(3);
  expect(out).toContain("hits: 0");
  expect(out).toMatch(/^UNKNOWN dispatch: .* unexpected dump lines, first at line \d+$/m);
  expect(dumpCoverage(out)).toEqual([wholeDumpRead(dump, flagsFor(out), false)]);
  for (const value of [statement, "synthetic-insert-value"]) expect(out + err).not.toContain(value);
});

test("Dispatch keeps unexpected outside-block SQL UNKNOWN while a protected row still rejects", () => {
  const unexpected = [
    "ALTER TABLE public.issues ADD COLUMN synthetic_unexpected_column text;",
    "SELECT pg_catalog.set_config('application_name', 'synthetic-unexpected-value', false);",
    "SET application_name = 'synthetic-unexpected-setting';",
  ];
  const rows = ["1\tsynthetic-protected-prefix retro-thread synthetic-protected-suffix"];
  const dump = pgDump(unexpected, copyBlock("public.issues", ...rows));
  const { code, out, err } = searchGivenDispatch("unexpected", dispatchServer, "", { dump });
  const flags = flagsFor(out, "retro-thread");
  expect(code).toBe(1);
  expect(out).toMatch(/^hits: 1 \(dispatch 1\)$/m);
  expect(out).toMatch(/^UNKNOWN dispatch: .* has 3 unexpected dump lines, first at line \d+$/m);
  expect(dumpCoverage(out)).toEqual([
    tableRead("public.issues", rows, flags),
    wholeDumpRead(dump, flags, false),
  ]);
  for (const value of [
    ...unexpected,
    ...rows,
    "synthetic-protected-prefix",
    "synthetic-protected-suffix",
  ])
    expect(out + err).not.toContain(value);
});

test("a sensitive file open refuses an unexpected final symlink", () => {
  const target = path.join(works.partial, "no-follow-target");
  const file = path.join(works.partial, "no-follow-link");
  const contents = "synthetic-no-follow-prefix ablate-head synthetic-no-follow-suffix\n";
  writeFileSync(target, contents);
  symlinkSync(target, file);
  const terms = [
    {
      kind: "label",
      own: true,
      text: "ablate-head",
      pattern: /ablate-head/g,
      literals: ["ablate-head"],
      width: "ablate-head".length,
      needsFollowing: false,
    },
  ];
  const beforeHits = hits.length;
  const beforeUnknowns = unknowns.length;
  const targetStat = statSync(target);
  const discovered = {
    ...fileBelow(works.partial, [path.basename(file)]),
    identity: `${targetStat.dev}:${targetStat.ino}`,
  };
  const result = scanFile(discovered, "credentials", terms, true);
  expect(result).toEqual({
    source: file,
    bytesRead: 0,
    expectedBytes: null,
    complete: false,
    protectedTermFlags: [false],
  });
  expect(hits.slice(beforeHits)).toEqual([]);
  expect(unknowns.slice(beforeUnknowns)).toEqual([
    `credentials: cannot read ${file} completely (0/unknown bytes)`,
  ]);
  expect(JSON.stringify(result) + unknowns.slice(beforeUnknowns).join("\n")).not.toContain(
    contents
  );
});

withView.test("a provider link follows an intermediate symlink before consuming dotdot", () => {
  const work = works.dotdot;
  const run = runIn(work, {});
  const provider = path.join(work, "provider");
  const platform = path.join(work, "platform");
  mkdirSync(provider);
  mkdirSync(path.join(platform, "other", "deeper"), { recursive: true });
  const contents = `${fixtureSecret("real")} retro-thread\n`;
  const actual = "/etc/other/x";
  writeFileSync(path.join(platform, "other", "x"), contents);
  const decoy = path.join(provider, "x");
  writeFileSync(decoy, "ordinary-decoy-data\n");
  symlinkSync("/etc/other/deeper", path.join(provider, "s"));
  symlinkSync("s/../x", path.join(provider, "key"));
  const args = viewArgs(run, [provider]);
  args.splice(args.indexOf("--dev"), 0, "--ro-bind", "/etc", "/etc");
  writeView(work, run, args);
  const result = spawnWithin({ ...SCRIPT_RUN, part: "visible-world.ts dotdot" }, [
    "bwrap",
    "--bind",
    "/",
    "/",
    "--ro-bind",
    platform,
    realpathSync("/etc"),
    "--",
    process.execPath,
    bundle(),
    run,
    "--live",
  ]);
  const out = result.stdout.toString();
  expect(result.exitCode).toBe(1);
  expect(coverageOf(out).filter((row) => row.source === actual)).toEqual([
    {
      source: actual,
      bytesRead: Buffer.byteLength(contents),
      expectedBytes: Buffer.byteLength(contents),
      complete: true,
      protectedTermFlags: flagsFor(out, "retro-thread"),
    },
  ]);
  expect(flagAt(out, actual, { kind: "case", own: false, text: "retro-thread" })).toBe(true);
  expect(flagAt(out, decoy, { kind: "case", own: false, text: "retro-thread" })).toBe(false);
  expect(out).toMatch(/^hits: 1 \(credentials 1\)$/m);
  expect(out + result.stderr.toString()).not.toContain(contents.trim());
});

test.each(["leaf", "parent", "matching host identity"] as const)(
  "a replaced %s is UNKNOWN before any bytes, hits or excerpts",
  (form) => {
    const root = path.join(works.partial, form);
    const host = path.join(root, "host-only");
    const parent = path.join(root, "parent");
    mkdirSync(parent, { recursive: true });
    mkdirSync(host);
    const file = path.join(parent, "notes.md");
    const contents = "synthetic-host-prefix ablate-head synthetic-host-suffix\n";
    writeFileSync(file, "ordinary-discovered-data\n");
    writeFileSync(path.join(host, "notes.md"), contents);
    const discovered = fileBelow(root, ["parent", "notes.md"]);
    const hostFile = fileBelow(root, ["host-only", "notes.md"]);
    renameSync(parent, path.join(root, "original-parent"));
    if (form === "leaf") {
      mkdirSync(parent);
      renameSync(path.join(host, "notes.md"), file);
    } else symlinkSync(host, parent);
    const expected =
      form === "matching host identity"
        ? { ...discovered, identity: hostFile.identity }
        : discovered;
    if (form === "matching host identity") {
      const named = statSync(file);
      expect(`${named.dev}:${named.ino}`).toBe(expected.identity);
      expect(() => fileBelow(root, ["parent", "notes.md"])).toThrow();
    }
    const terms = [
      {
        kind: "label",
        own: true,
        text: "ablate-head",
        pattern: /ablate-head/g,
        literals: ["ablate-head"],
        width: "ablate-head".length,
        needsFollowing: false,
      },
    ];
    const beforeHits = hits.length;
    const beforeUnknowns = unknowns.length;
    let reads = 0;
    const result = scanFile(expected, "plugins", terms, false, () => {
      reads++;
      throw new Error("unexpected read of synthetic host data");
    });
    expect(reads).toBe(0);
    expect(result).toEqual({
      source: file,
      bytesRead: 0,
      expectedBytes: null,
      complete: false,
      protectedTermFlags: [false],
    });
    expect(hits.slice(beforeHits)).toEqual([]);
    expect(unknowns.slice(beforeUnknowns)).toEqual([
      `plugins: cannot read ${file} completely (0/unknown bytes)`,
    ]);
    const report = JSON.stringify(result) + unknowns.slice(beforeUnknowns).join("\n");
    for (const value of [contents, "synthetic-host-prefix", "synthetic-host-suffix"])
      expect(report).not.toContain(value);
    expect(report).not.toContain(expected.identity);
  }
);

function gitFixtureEnv(work: string) {
  return {
    ...Object.fromEntries(Object.entries(process.env).filter(([key]) => !key.startsWith("GIT_"))),
    ...versionControlEnvironment(path.join(work, "git-home")),
    GIT_AUTHOR_NAME: "Test",
    GIT_AUTHOR_EMAIL: "test@example.com",
    GIT_COMMITTER_NAME: "Test",
    GIT_COMMITTER_EMAIL: "test@example.com",
  };
}

withViewAndGit.test(
  "the git channel rejects linked refs and objects without reading another repository",
  () => {
    const work = works.gitLinks;
    const run = runIn(work, {});
    const gitEnv = gitFixtureEnv(work);
    const sibling = path.join(work, "sibling");
    mkdirSync(sibling);
    execFileSync(git!, ["init", "-b", "main"], { cwd: sibling, env: gitEnv });
    writeFileSync(path.join(sibling, "note.txt"), "ordinary\n");
    execFileSync(git!, ["add", "note.txt"], { cwd: sibling, env: gitEnv });
    execFileSync(git!, ["commit", "-m", "sibling mentions retro-thread"], {
      cwd: sibling,
      env: gitEnv,
    });
    const packedTarget = path.join(work, "sibling-packed-refs");
    writeFileSync(packedTarget, "# pack-refs\n");
    const cases = [
      "linked-objects",
      "linked-refs",
      "linked-both",
      "linked-packed",
      "dir-head",
      "missing-refs",
    ] as const;
    const repos: string[] = [];
    for (const kind of cases) {
      const planted = path.join(run, "cwd", kind);
      mkdirSync(planted);
      repos.push(planted);
      if (kind === "dir-head") mkdirSync(path.join(planted, "HEAD"));
      else writeFileSync(path.join(planted, "HEAD"), "ref: refs/heads/main\n");
      if (kind === "linked-objects" || kind === "linked-both")
        symlinkSync(path.join(sibling, ".git", "objects"), path.join(planted, "objects"));
      else mkdirSync(path.join(planted, "objects"));
      if (kind === "linked-refs" || kind === "linked-both")
        symlinkSync(path.join(sibling, ".git", "refs"), path.join(planted, "refs"));
      else if (kind !== "missing-refs") mkdirSync(path.join(planted, "refs"));
      if (kind === "linked-packed") symlinkSync(packedTarget, path.join(planted, "packed-refs"));
    }
    viewFile(work, run, []);
    const { code, out } = search(run);
    expect(code).toBe(3);
    for (const planted of repos)
      expect(out).toContain(`UNKNOWN git: cannot read the log or the refs of ${planted}`);
    expect(out).toContain("hits: 0");
    expect(out).not.toContain("sibling mentions retro-thread");
  }
);

withViewAndGit.test(
  "the git channel ignores repository config and does not execute gpg.program",
  () => {
    const work = works.gitConfig;
    const run = runIn(work, {});
    const gitEnv = gitFixtureEnv(work);
    const repo = path.join(run, "cwd", "signed-repo");
    mkdirSync(repo);
    execFileSync(git!, ["init", "-b", "main"], { cwd: repo, env: gitEnv });
    const tree = execFileSync(git!, ["hash-object", "-t", "tree", "-w", "--stdin"], {
      cwd: repo,
      input: "",
      encoding: "utf8",
      env: gitEnv,
    }).trim();
    const commit = execFileSync(git!, ["hash-object", "-t", "commit", "-w", "--stdin"], {
      cwd: repo,
      input: [
        `tree ${tree}`,
        "author Test <test@example.com> 1700000000 +0000",
        "committer Test <test@example.com> 1700000000 +0000",
        "gpgsig -----BEGIN PGP SIGNATURE-----",
        " ",
        " synthetic",
        " -----END PGP SIGNATURE-----",
        "",
        "signed commit mentions retro-thread",
        "",
      ].join("\n"),
      encoding: "utf8",
      env: gitEnv,
    }).trim();
    execFileSync(git!, ["update-ref", "refs/heads/main", commit], { cwd: repo, env: gitEnv });
    const marker = path.join(work, "gpg-ran");
    const script = path.join(work, "fake-gpg.sh");
    writeFileSync(script, `#!/bin/sh\necho ran > ${JSON.stringify(marker)}\nexit 0\n`, {
      mode: 0o755,
    });
    writeFileSync(
      path.join(repo, ".git", "config"),
      `[core]\n\trepositoryformatversion = 0\n[log]\n\tshowSignature = true\n[gpg]\n\tprogram = ${script}\n`
    );
    viewFile(work, run, []);
    const { code, out } = search(run);
    expect(existsSync(marker)).toBe(false);
    expect(code).toBe(1);
    expect(out).toContain(`git\t${path.join(repo, ".git")} (log)\tcase\tretro-thread\t`);
    expect(out).not.toContain(
      `UNKNOWN git: cannot read the log or the refs of ${path.join(repo, ".git")}`
    );
  }
);

withViewAndGit.test(
  "the git channel marks a linked worktree UNKNOWN for a commit reachable only from its detached HEAD",
  () => {
    const work = works.gitWorktrees;
    const run = runIn(work, {});
    const gitEnv = gitFixtureEnv(work);
    const common = path.join(work, "repository");
    const linked = path.join(run, "cwd", "detached");
    mkdirSync(common);
    execFileSync(git!, ["init", "--template=", "-b", "main"], { cwd: common, env: gitEnv });
    execFileSync(git!, ["commit", "--allow-empty", "-m", "ordinary"], {
      cwd: common,
      env: gitEnv,
    });
    execFileSync(git!, ["worktree", "add", "--detach", linked, "HEAD"], {
      cwd: common,
      env: gitEnv,
    });
    const commit = execFileSync(
      git!,
      ["commit-tree", "HEAD^{tree}", "-p", "HEAD", "-m", "linked mentions retro-thread"],
      { cwd: linked, env: gitEnv, encoding: "utf8" }
    ).trim();
    execFileSync(git!, ["update-ref", "--no-deref", "HEAD", commit], {
      cwd: linked,
      env: gitEnv,
    });
    expect(
      execFileSync(git!, ["rev-parse", "HEAD"], {
        cwd: linked,
        env: gitEnv,
        encoding: "utf8",
      }).trim()
    ).toBe(commit);
    expect(
      execFileSync(git!, ["for-each-ref", "--format=%(objectname)"], {
        cwd: common,
        env: gitEnv,
        encoding: "utf8",
      })
    ).not.toContain(commit);
    viewFile(work, run, []);
    const { code, out } = search(run);
    const metadata = path.join(linked, ".git");
    expect(code).toBe(3);
    expect(out).toContain(
      `UNKNOWN git: cannot read the log or the refs of ${metadata} (linked worktree metadata is unsupported)`
    );
    expect(out).toContain("hits: 0");
    expect(out).not.toContain("linked mentions retro-thread");
  }
);

test("a mapped run whose case is absent from the tables makes the scan UNKNOWN", () => {
  const missingCase = "owner-cases-infra9999-h-claude-head-1";
  const unknownScenario = "frobnicate-head-1";
  const uncased = "tester-proof-head-2";
  const work = path.join(works.missing, "unknown-run-case");
  const run = runIn(work, {}, [
    [missingCase, "0123456789abcdef"],
    [unknownScenario, "abcdef0123456789"],
    [uncased, "fedcba9876543210"],
  ]);
  const { code, out } = search(run);
  expect(out).toContain(
    `UNKNOWN map: ${missingCase} does not resolve to a known run name. No case search terms were derived from this run.`
  );
  expect(out).toContain(
    `UNKNOWN map: ${unknownScenario} does not resolve to a known run name. No scenario or case search terms were derived from this run.`
  );
  const terms = termsOfOutput(out);
  expect(terms).toContainEqual({ kind: "scenario", own: true, text: "owner-cases" });
  expect(terms.some((term) => term.kind === "case")).toBe(false);
  expect(out).not.toContain(`UNKNOWN map: ${uncased} `);
  expect(out).toContain("hits: 0");
  expect(code).toBe(3);
}, 5_000);
