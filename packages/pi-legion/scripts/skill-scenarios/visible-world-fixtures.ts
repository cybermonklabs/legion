import { expect } from "bun:test";
import {
  accessSync,
  constants,
  lstatSync,
  mkdirSync,
  readdirSync,
  readlinkSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import path from "node:path";
import { hostGate } from "@legion/test-fixtures/host-gate";
import { hostTool } from "@legion/test-fixtures/host-tools";
import { spawnWithin } from "@legion/test-fixtures/row-clock";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { worldIssueKey } from "./rig-world";
import { SCRIPT_RUN } from "./test-limit";

export const runBinds = temporaryDirectory("visible-world-run-binds", { real: true });
export const parentBinds = temporaryDirectory("visible-world-parent-binds", { real: true });

export const git = hostTool("git");
const refusedView =
  hostTool("bwrap") !== null &&
  Bun.spawnSync(["bwrap", "--ro-bind", "/", "/", "true"]).exitCode !== 0;
const reason = refusedView ? "bwrap cannot make its namespaces here." : "";
export const withView = hostGate({ programs: ["bwrap"], reason });
export const withGit = hostGate({ programs: ["git", "python3"] });
export const withViewAndGit = hostGate({ programs: ["bwrap", "git", "python3"], reason });
// A rig whose TMPDIR is in memory has its runs under /dev/shm, inside a tree the view walk skips.
export const MEMORY = "/dev/shm";
let memoryReason = "";
try {
  accessSync(MEMORY, constants.W_OK | constants.X_OK);
} catch {
  memoryReason = `${MEMORY} is no directory this test can write.`;
}
export const withMemoryView = hostGate({
  programs: ["bwrap"],
  reason: [reason, memoryReason].filter(Boolean).join(" "),
});

export const asRoot = (process.getuid?.() ?? 0) === 0;

export const RUNS: readonly (readonly [string, string])[] = [
  ["forward-only-merge-defect-ablate-head-1", "0123456789abcdef"],
  ["forward-only-retro-thread-head-2", "fedcba9876543210"],
];
export function runIn(work: string, files: Record<string, string>, runs = RUNS) {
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
export const search = (run: string, ...flags: string[]) => {
  const result = spawnWithin({ ...SCRIPT_RUN, part: "visible-world.ts" }, [
    "bun",
    path.join(import.meta.dir, "visible-world.ts"),
    run,
    ...flags,
  ]);
  return { code: result.exitCode, out: result.stdout.toString(), err: result.stderr.toString() };
};

interface FileCoverage {
  source: string;
  table?: string;
  bytesRead: number;
  expectedBytes: number | null;
  complete: boolean;
  protectedTermFlags: boolean[];
}
export const coverageOf = (out: string): FileCoverage[] =>
  out
    .split("\n")
    .filter((line) => line.startsWith("coverage\t"))
    .map((line) => JSON.parse(line.slice("coverage\t".length)));

interface PrintedTerm {
  kind: string;
  own: boolean;
  text: string;
}
export const termsOfOutput = (out: string): PrintedTerm[] =>
  JSON.parse(
    out
      .split("\n")
      .find((line) => line.startsWith("terms\t"))
      ?.slice("terms\t".length) ?? "[]"
  );
export function termIndex(out: string, { kind, own, text }: PrintedTerm) {
  const index = termsOfOutput(out).findIndex(
    (term) => term.kind === kind && term.own === own && term.text === text
  );
  expect(index).toBeGreaterThanOrEqual(0);
  return index;
}
export function flagAt(out: string, source: string, term: PrintedTerm) {
  const row = coverageOf(out).find((line) => line.source === source && line.table === undefined);
  return row?.protectedTermFlags[termIndex(out, term)];
}
export const OWN_LABEL: PrintedTerm = { kind: "label", own: true, text: "ablate-head" };
export function flagsFor(out: string, ...matched: string[]) {
  const terms = termsOfOutput(out);
  for (const text of matched) expect(terms.some((term) => term.text === text)).toBe(true);
  return terms.map((term) => matched.includes(term.text));
}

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

export function viewArgs(run: string, binds: readonly string[]): string[] {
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

export function writeView(work: string, run: string, args: readonly string[]) {
  mkdirSync(path.join(work, "views"), { recursive: true });
  writeFileSync(path.join(work, "views", path.basename(run)), `${args.join("\0")}\0`);
}

export function viewFile(work: string, run: string, binds: readonly string[]) {
  writeView(work, run, viewArgs(run, binds));
}
