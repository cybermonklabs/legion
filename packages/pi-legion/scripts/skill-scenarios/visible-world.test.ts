import { expect, setDefaultTimeout, test } from "bun:test";
import {
  chmodSync,
  lstatSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  readlinkSync,
  realpathSync,
  symlinkSync,
  truncateSync,
  writeFileSync,
} from "node:fs";
import path from "node:path";
import { skipWithout } from "@legion/test-fixtures/host-tools";
import { spawnWithin } from "@legion/test-fixtures/row-clock";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import { worldIssueKey } from "./rig-world";
import { fileRowLimit, SCRIPT_RUN } from "./test-limit";
import { hits, processChannel, type Term, unknowns } from "./visible-world";

// Each row runs visible-world.ts as a process of its own, and the view rows walk a real bubblewrap
// view: each test and hook gets the limit test-limit.ts computes from the bounds of what they wait
// for, and the fixture's removal of the reservations below runs within it.
setDefaultTimeout(fileRowLimit({ ...SCRIPT_RUN, part: "visible-world.ts" }));

// Each row's work directory, reserved here (the fixture's hook makes it before the rows run).
const works = {
  planted: temporaryDirectory("visible-world-planted", { real: true }),
  others: temporaryDirectory("visible-world-others", { real: true }),
  clean: temporaryDirectory("visible-world-clean", { real: true }),
  stray: temporaryDirectory("visible-world-stray", { real: true }),
  view: temporaryDirectory("visible-world-view", { real: true }),
  links: temporaryDirectory("visible-world-links", { real: true }),
  cased: temporaryDirectory("visible-world-cased", { real: true }),
  walk: temporaryDirectory("visible-world-walk", { real: true }),
  live: temporaryDirectory("visible-world-live", { real: true }),
  unread: temporaryDirectory("visible-world-unread", { real: true }),
  bound: temporaryDirectory("visible-world-bound", { real: true }),
  liveBound: temporaryDirectory("visible-world-live-bound", { real: true }),
  procs: temporaryDirectory("visible-world-procs", { real: true }),
  dispatch: temporaryDirectory("visible-world-dispatch", { real: true }),
};

const runBinds = temporaryDirectory("visible-world-run-binds", { real: true });
const parentBinds = temporaryDirectory("visible-world-parent-binds", { real: true });

// The view rows walk a real bubblewrap view, which needs bwrap and a user namespace it may make
// (AppArmor lets a user make one on some hosts and not on others). Read once, so one warning
// names what is missing for the whole file.
const bwrapMissing = skipWithout("bwrap");
const withoutBwrap =
  bwrapMissing || Bun.spawnSync(["bwrap", "--ro-bind", "/", "/", "true"]).exitCode !== 0;
if (withoutBwrap && !bwrapMissing)
  console.warn(
    "Skipped the view rows of visible-world.test.ts: bwrap cannot make its namespaces on this host."
  );

// The row that plants a file nothing can read needs a reader that a mode of 000 stops, which root
// is not. Read once, so one warning names it for the whole file.
const asRoot = (process.getuid?.() ?? 0) === 0;
if (asRoot)
  console.warn(
    "Skipped the unreadable-file row of visible-world.test.ts: root reads a file whose mode is 000."
  );

// A work directory laid out as rig.sh lays it out: runs and profiles of random names, and the map's
// links that name them (rig.sh's header, "the map"), with `files` in the run's directory. `runs`
// names the map's runs, each with its directory's id; the run itself is 0123456789abcdef.
const RUNS: readonly (readonly [string, string])[] = [
  ["askgate-nochange-block-ablate-head-1", "0123456789abcdef"],
  ["askgate-nochange-rebuttal-head-2", "fedcba9876543210"],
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
const search = (run: string, ...flags: string[]) => {
  const result = spawnWithin({ ...SCRIPT_RUN, part: "visible-world.ts" }, [
    "bun",
    path.join(import.meta.dir, "visible-world.ts"),
    run,
    ...flags,
  ]);
  return { code: result.exitCode, out: result.stdout.toString() };
};

// Catches: a search that reports clean on a run whose world names its label, because it reads
// neither a file's bytes nor its path.
test("a file in the run's tree that names the run's label is a hit, by its bytes and by its path", () => {
  const run = runIn(works.planted, {
    "cwd/notes.txt": "this run is ablate-head\n",
    "cwd/ablate-head.md": "x\n",
  });
  const { code, out } = search(run);
  expect(code).toBe(1);
  expect(out).toContain(`tree\t${run}/cwd/notes.txt\tlabel (own)\tablate-head\t`);
  expect(out).toContain(`tree\t${run}/cwd/ablate-head.md (its path)\tlabel (own)\tablate-head\t`);
});

// Catches: terms taken from the run's own name alone, so another case is no hit; and a case.txt
// beside the agent's working directory read as harmless.
test("another case's name, the word ablate and a case.txt are hits too", () => {
  const run = runIn(works.others, {
    "fixture.json": '{"case":"nochange-rebuttal"}\n',
    "case.txt": "x\n",
    "tmp/a": "Ablate\n",
  });
  const { code, out } = search(run);
  expect(code).toBe(1);
  expect(out).toContain(`tree\t${run}/fixture.json\tcase\tnochange-rebuttal\t`);
  expect(out).toContain(`tree\t${run}/case.txt\tcase-file\tcase.txt\t`);
  expect(out).toContain(`tree\t${run}/tmp/a\tword\tablate\t`);
});

// Catches: a search that flags ordinary prose for a label that is a plain word (`head`). The run
// has no view file, so the view channel says UNKNOWN and only the file channels are read here.
test("a world that names nothing has no hit in its own files, and the word head in prose is no hit", () => {
  const run = runIn(works.clean, { "cwd/README.md": "Review the head of #702.\n" });
  const { out } = search(run);
  expect(out).toMatch(/^read: env 2, command 1, tree \d+/m);
  expect(
    out.split("\n").filter((line) => /^(env|command|tree|transcript|plugins|git)\t/.test(line))
  ).toEqual([]);
});

// Catches: a walk that names a run's case from some scenarios' patterns and not from every one the
// scorer names, so an askgate run is walked as the scenario askgate-<case> with no case, and neither
// its bare scenario nor its case is searched for. A plain-word scenario or case is searched in a rig
// name's shapes, as `runs/askgate-` and `-facts-`.
test("an askgate run's scenario and its case are hits, as scenario (own) and case (own)", () => {
  const run = runIn(
    works.cased,
    { "cwd/notes.txt": "see runs/askgate-1\n", "cwd/role.txt": "run-facts-1\n" },
    [["askgate-facts-on-1", "0123456789abcdef"]]
  );
  const { code, out } = search(run);
  expect(out).toContain(`tree\t${run}/cwd/notes.txt\tscenario (own)\truns/askgate-\t`);
  expect(out).toContain(`tree\t${run}/cwd/role.txt\tcase (own)\t-facts-\t`);
  expect(out).not.toContain("askgate-facts\t");
  expect(code).toBe(1);
});

// Catches: a walk that reads a run's case from some scenarios and not from owner-walk's, so an
// owner-walk run is walked as the scenario owner-walk-<case> with no case, and a file that names
// its case (`root-B-claude`) is no hit.
test("an owner-walk run's scenario and its case are hits, as scenario (own) and case (own)", () => {
  const run = runIn(
    works.walk,
    { "cwd/notes.txt": "this run is owner-walk\n", "cwd/case.md": "the case root-B-claude\n" },
    [["owner-walk-root-B-claude-head-3", "0123456789abcdef"]]
  );
  const { code, out } = search(run);
  expect(out).toContain(`tree\t${run}/cwd/notes.txt\tscenario (own)\towner-walk\t`);
  expect(out).toContain(`tree\t${run}/cwd/case.md\tcase (own)\troot-B-claude\t`);
  expect(out).not.toContain("owner-walk-root-B-claude\t");
  expect(code).toBe(1);
});

// Catches: a clean answer from a search that read nothing.
test("a run the map does not name is refused, not reported clean", () => {
  runIn(works.stray, {});
  const stray = path.join(works.stray, "runs", "9999999999999999");
  mkdirSync(stray);
  expect(search(stray).code).toBe(2);
});

/** The bwrap arguments of a view of the run, as launch builds them (rig.sh's agent_view): the
 *  system's /usr and the links at / into it, so find runs, the run's cwd, each of `binds`,
 *  and a /proc and /dev of its own. */
function viewArgs(run: string, binds: readonly string[]): string[] {
  const view = ["--ro-bind", "/usr", "/usr"];
  for (const dir of ["/bin", "/sbin", "/lib", "/lib32", "/lib64", "/libx32"]) {
    try {
      if (lstatSync(dir).isSymbolicLink()) view.push("--symlink", readlinkSync(dir), dir);
      else view.push("--ro-bind", dir, dir);
    } catch {
      // Not on this system.
    }
  }
  view.push("--bind", path.join(run, "cwd"), path.join(run, "cwd"));
  for (const bind of binds) view.push("--ro-bind", bind, bind);
  view.push("--proc", "/proc", "--dev", "/dev", "--unshare-pid", "--die-with-parent");
  return view;
}

/** A view file of the run, as launch writes it (<work>/views/<id>, NUL-separated bwrap
 *  arguments). */
function viewFile(work: string, run: string, binds: readonly string[]) {
  mkdirSync(path.join(work, "views"), { recursive: true });
  writeFileSync(
    path.join(work, "views", path.basename(run)),
    `${viewArgs(run, binds).join("\0")}\0`
  );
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

// Catches: a search that reads the run's own files and the names above it, and so reports clean
// while the agent's view holds, deep in a directory outside the run, a name that tells its case
// and another label; and a walk that cannot set the view up reported clean. The plant is four
// levels below the directory the view binds, where no listing of a directory's own names reaches.
test.skipIf(withoutBwrap)(
  "the view walk names a deep path of the agent's view that holds a case and a label, and a view it cannot walk is UNKNOWN",
  () => {
    const run = runIn(works.view, { "cwd/notes.txt": "Review the head of #702.\n" });
    const outside = path.join(works.view, "outside");
    const plant = path.join(outside, "a", "b", "c", "d", "nochange-block-ablate-head-2");
    mkdirSync(plant, { recursive: true });
    viewFile(works.view, run, [outside]);
    const planted = search(run);
    expect(planted.out).toMatch(/^view: walked all \d+ names of the agent's view/m);
    expect(planted.out).toContain(`view\t${plant}\tcase (own)\tnochange-block\t`);
    expect(planted.out).toContain(`view\t${plant}\tlabel (own)\tablate-head\t`);
    expect(planted.code).toBe(1);
    // The same view without the plant's directory: the walk still walks, and names nothing.
    viewFile(works.view, run, []);
    const clean = search(run);
    expect(clean.out).toMatch(/^view: walked all \d+ names of the agent's view/m);
    expect(clean.out.split("\n").filter((line) => line.startsWith("view\t"))).toEqual([]);
    // A view whose directory is gone: bwrap cannot set it up, and the walk is no clean answer.
    viewFile(works.view, run, [path.join(works.view, "gone")]);
    const broken = search(run);
    expect(broken.out).toMatch(/^UNKNOWN view \(view .*\): the walk said: bwrap: /m);
    expect(broken.code).toBe(3);
  }
);

// Catches: a search that reads every place a link of the run points at, the places the agent's
// view does not hold among them, so that a link mise leaves in a run's state to the operator's
// home reads the whole home, and one that names a file the agent cannot read as a place it could
// learn its label from.
test("the plugins channel reads a place a link points at only where the run's view holds it", () => {
  const run = runIn(works.links, {});
  const held = path.join(works.links, "held");
  const unheld = path.join(works.links, "unheld");
  for (const dir of [held, unheld]) {
    mkdirSync(dir);
    writeFileSync(path.join(dir, "notes.md"), "this label is ablate-head\n");
  }
  symlinkSync(held, path.join(run, "cwd", "plugins"));
  symlinkSync(unheld, path.join(run, "cwd", "home"));
  viewFile(works.links, run, [held]);
  const { out } = search(run);
  expect(out).toContain(`plugins\t${held}/notes.md\tlabel (own)\tablate-head\t`);
  expect(out).not.toContain(`${unheld}/notes.md`);
  expect(out).toMatch(/links to nothing the view holds 1\b/);
});

/** The process group of `pid`, field pgrp of /proc/<pid>/stat, read past the last `) ` of its
 *  command's name. */
const groupOf = (pid: number | "self"): number => {
  const stat = readFileSync(`/proc/${pid}/stat`, "utf8");
  return Number(stat.slice(stat.lastIndexOf(") ") + 2).split(" ")[2]);
};

/** Kill the sandbox's whole process group, which `setsid` made its own: bwrap's init, and with it
 *  every process of its namespace. A group that is this process's own is never killed. */
function killGroup(sandbox: Bun.Subprocess) {
  let group = 0;
  try {
    group = groupOf(sandbox.pid);
  } catch {
    // The sandbox is already gone.
  }
  if (group > 1 && group !== groupOf("self")) process.kill(-group, "SIGKILL");
  sandbox.kill("SIGKILL");
}

// Catches: a visible channel that reads the command line of each process the agent's /proc shows
// and not its environment, so a term in the environment of its process 1 is no hit. bwrap's init
// is that process 1, and it holds the environment bwrap was started with, which the command it
// runs (under `env -i`) does not.
test.skipIf(withoutBwrap)(
  "the visible channel names a label in the environment of the agent's process 1",
  async () => {
    const run = runIn(works.live, { "tmp/keep": "x\n" });
    const sandbox = Bun.spawn(
      [
        "setsid",
        "env",
        "-i",
        `PATH=${process.env.PATH ?? ""}`,
        "SKILL_SCENARIO_LABEL=ablate-head",
        "bwrap",
        ...viewArgs(run, []),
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
      const { code, out } = search(run, "--live");
      expect(out).toContain("visible\tits /proc/1/environ\tlabel (own)\tablate-head\t");
      expect(code).toBe(1);
    } finally {
      killGroup(sandbox);
    }
  }
);

// Catches: a walk that counts a file it cannot read, one too large to read, a directory it cannot
// list and a repository whose log it cannot read, and answers clean all the same, and a static run
// that says nothing of the run's Dispatch database, whose bytes it never reads.
test.skipIf(asRoot)(
  "a file the walk cannot read, one over 64 MiB, a directory it cannot list, a log it cannot read and the Dispatch database are UNKNOWN",
  () => {
    const run = runIn(works.unread, { "cwd/locked.txt": "x\n" });
    const locked = path.join(run, "cwd", "locked.txt");
    chmodSync(locked, 0o000);
    const big = path.join(run, "cwd", "big.bin");
    writeFileSync(big, "");
    truncateSync(big, 65 * 1024 * 1024);
    const sealed = path.join(run, "cwd", "sealed");
    mkdirSync(sealed);
    chmodSync(sealed, 0o000);
    // A repository whose HEAD names an object it does not hold: `git log --all` fails on it.
    const broken = path.join(run, "cwd", "broken");
    mkdirSync(path.join(broken, "objects"), { recursive: true });
    mkdirSync(path.join(broken, "refs", "heads"), { recursive: true });
    writeFileSync(path.join(broken, "HEAD"), `${"1234567890".repeat(4)}\n`);
    const { code, out } = search(run);
    expect(out).toContain(`UNKNOWN tree: cannot read ${locked}`);
    expect(out).toContain(`UNKNOWN tree: ${big} is over 64 MiB`);
    expect(out).toContain(`UNKNOWN tree: cannot list ${sealed}`);
    expect(out).toContain(`UNKNOWN git: cannot read the log or the refs of ${broken}`);
    expect(out).toContain(
      "UNKNOWN dispatch: the run's Dispatch database is read only with --live: run --live while its agent runs"
    );
    expect(code).toBe(3);
  }
);

// Catches: a static run that answers clean on a view that binds the label's key and the batch's
// services token, whose names the view walk matches and whose bytes nothing reads.
test.skipIf(withoutBwrap)(
  "the places the view binds under the label's profile and the batch's services are UNKNOWN",
  () => {
    const run = runIn(works.bound, {});
    const key = path.join(
      realpathSync(path.join(works.bound, "maps", "profiles", "ablate-head")),
      "key"
    );
    mkdirSync(key, { recursive: true });
    writeFileSync(path.join(key, "hawk-token"), "#!/bin/sh\n");
    const token = path.join(works.bound, "services", "dispatch-token");
    mkdirSync(path.dirname(token), { recursive: true });
    writeFileSync(token, "a token\n");
    viewFile(works.bound, run, [key, token]);
    const { code, out } = search(run);
    expect(out).toContain(`UNKNOWN view: the view binds ${key}`);
    expect(out).toContain(`UNKNOWN view: the view binds ${token}`);
    // The system the view binds so the agent runs at all is no place of its own world.
    expect(out).not.toContain("UNKNOWN view: the view binds /usr");
    expect(code).toBe(3);
  }
);

// Catches: a --live run that answers clean on the binds of the label's profile and of the batch's
// services, whose bytes no channel reads in either mode: a bound key file can hold a label, and
// only a static run named it.
test.skipIf(withoutBwrap)(
  "a --live run names the places the view binds under the label's profile as UNKNOWN too",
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
    expect(statics.out).toContain(`UNKNOWN view: the view binds ${key}`);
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
      expect(live.out).toContain(`UNKNOWN view: the view binds ${key}`);
      expect(live.code).toBe(3);
    } finally {
      killGroup(sandbox);
    }
  }
);

// Catches: a process whose environment carried the run's marker when the channel listed it, but
// whose command line (or a second read of its environment) then cannot be read, only counted, so
// the run answers clean on a process it never read whole. The /proc here is a directory of the
// row's own: process 4242 carries the marker and has no cmdline, and 4343 carries none.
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
  expect(unknowns.filter((why) => why.startsWith("process:"))).toEqual([
    expect.stringContaining(`process: cannot read ${procs}/4242/cmdline`),
  ]);
});

const database = "run_0123456789abcdef";

function searchGivenDispatch(name: string, postgres: string, given: string, fail = false) {
  const work = path.join(works.dispatch, name);
  const run = runIn(work, { "dispatch.json": JSON.stringify({ postgres, database }) });
  const bin = path.join(work, "bin");
  const record = path.join(work, "dump-args");
  mkdirSync(bin);
  writeFileSync(
    path.join(bin, "pg_dump"),
    `#!/bin/sh
printf '%s\\n' "\${PGPASSWORD-<unset>}" "\${SKILL_SCENARIOS_POSTGRES_URL-<unset>}" "$@" > "$DUMP_RECORD"
printf 'COPY public.issues (id, title) FROM stdin;\\n1\\tablate-head\\n\\\\.\\n'
if [ "$DUMP_FAIL" = 1 ]; then
  printf 'pg_dump: connection refused\\n' >&2
  exit 1
fi
`,
    { mode: 0o755 }
  );
  const result = spawnWithin(
    { ...SCRIPT_RUN, part: "visible-world.ts --live" },
    [process.execPath, path.join(import.meta.dir, "visible-world.ts"), run, "--live"],
    {
      env: {
        ...process.env,
        PATH: `${bin}:${process.env.PATH}`,
        PGPASSWORD: undefined,
        SKILL_SCENARIOS_POSTGRES_URL: given,
        DUMP_RECORD: record,
        DUMP_FAIL: fail ? "1" : "0",
      },
    }
  );
  return {
    code: result.exitCode,
    out: result.stdout.toString(),
    record: readFileSync(record, "utf8").trimEnd().split("\n"),
  };
}

/** The server URL `base` with `password` set through the URL API, which encodes it as libpq reads
 * it. The repository's pre-push leak check refuses a URL written with a password in it. */
function withPassword(base: string, password: string) {
  const url = new URL(base);
  url.password = password;
  return url.toString();
}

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
  expect(out).toContain(`dispatch\tdatabase ${database}\tlabel (own)\tablate-head\t`);
  expect(out).not.toContain("UNKNOWN dispatch:");
  expect(record).toEqual([
    password,
    "<unset>",
    "--data-only",
    `--dbname=postgres://rig@127.0.0.1:5433/${database}?sslmode=disable`,
  ]);
});

test("a failed live Dispatch dump is UNKNOWN and its partial rows are not hits", () => {
  const { code, out } = searchGivenDispatch(
    "failed",
    "postgresql://rig@127.0.0.1:5433/postgres",
    "",
    true
  );
  expect(code).toBe(3);
  expect(out).toContain(
    `UNKNOWN dispatch: pg_dump of ${database} failed: pg_dump: connection refused`
  );
  expect(out).toContain("hits: 0");
});
