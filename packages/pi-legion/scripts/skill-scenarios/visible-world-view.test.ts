import { beforeEach, expect, setDefaultTimeout, test } from "bun:test";
import {
  chmodSync,
  mkdirSync,
  mkdtempSync,
  readdirSync,
  readFileSync,
  realpathSync,
  rmSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import path from "node:path";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { fileLimit, spawnWithin } from "@legion/test-fixtures/row-clock";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import { SCRIPT_RUN } from "./test-limit";
import { hits, processChannel, type Term, unknowns } from "./visible-world";
import {
  asRoot,
  coverageOf,
  flagAt,
  flagsFor,
  MEMORY,
  OWN_LABEL,
  runIn,
  search,
  viewArgs,
  viewFile,
  withMemoryView,
  withView,
  writeView,
} from "./visible-world-fixtures";

fileLimit(60_000);
setDefaultTimeout(60_000);
beforeEach(() => useRowGuard(60_000));

const works = {
  view: temporaryDirectory("visible-world-view", { real: true }),
  links: temporaryDirectory("visible-world-links", { real: true }),
  live: temporaryDirectory("visible-world-live", { real: true }),
  unread: temporaryDirectory("visible-world-unread", { real: true }),
  bound: temporaryDirectory("visible-world-bound", { real: true }),
  liveBound: temporaryDirectory("visible-world-live-bound", { real: true }),
  procs: temporaryDirectory("visible-world-procs", { real: true }),
  systemRoot: temporaryDirectory("visible-world-system-root", { real: true }),
  chained: temporaryDirectory("visible-world-chained", { real: true }),
  overmount: temporaryDirectory("visible-world-overmount", { real: true }),
};

const runBinds = temporaryDirectory("visible-world-run-binds", { real: true });
const parentBinds = temporaryDirectory("visible-world-parent-binds", { real: true });

if (asRoot)
  console.warn(
    "Skipped the unreadable-file row of visible-world-view.test.ts: root reads a file whose mode is 000."
  );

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

withView.test(
  "the view walk names a deep path of the agent's view that holds a case and a label, and a view it cannot walk is UNKNOWN",
  () => {
    const run = runIn(works.view, { "cwd/notes.txt": "Review the head of #702.\n" });
    const outside = path.join(works.view, "outside");
    const plant = path.join(outside, "a", "b", "c", "d", "merge-defect-ablate-head-2");
    mkdirSync(plant, { recursive: true });
    const sealed = path.join(outside, "sealed");
    mkdirSync(sealed);
    chmodSync(sealed, 0o000);
    const inUsr = "/usr/share/outside";
    writeView(works.view, run, [...viewArgs(run, [outside]), "--ro-bind", outside, inUsr]);
    const planted = search(run);
    expect(planted.out).toMatch(/^view: walked all \d+ names of the agent's view/m);
    for (const seen of [plant, plant.replace(outside, inUsr)]) {
      expect(planted.out).toContain(`view\t${seen}\tcase (own)\tmerge-defect\t`);
      expect(planted.out).toContain(`view\t${seen}\tlabel (own)\tablate-head\t`);
    }
    expect(planted.code).toBe(1);
    viewFile(works.view, run, []);
    const clean = search(run);
    expect(clean.out).toMatch(/^view: walked all \d+ names of the agent's view/m);
    expect(clean.out.split("\n").filter((line) => line.startsWith("view\t"))).toEqual([]);
    viewFile(works.view, run, [path.join(works.view, "gone")]);
    const broken = search(run);
    expect(broken.out).toMatch(/^UNKNOWN view \(view .*\): the walk said: bwrap: /m);
    expect(broken.code).toBe(3);
  }
);

withMemoryView.test(
  "a run root under /dev/shm is walked, with a bind beside it, though the walk skips the rest of /dev",
  () => {
    const work = realpathSync(mkdtempSync(path.join(MEMORY, "visible-world-memory-")));
    try {
      const run = runIn(work, { "cwd/notes.txt": "Review the head of #702.\n" });
      const beside = path.join(work, "beside");
      const plant = path.join(beside, "a", "merge-defect-ablate-head-2");
      mkdirSync(plant, { recursive: true });
      viewFile(work, run, [beside]);
      const { code, out } = search(run);
      expect(out).toMatch(/^view: walked all \d+ names of the agent's view/m);
      expect(out).toContain(`view\t${plant}\tcase (own)\tmerge-defect\t`);
      expect(code).toBe(1);
    } finally {
      rmSync(work, { recursive: true, force: true });
    }
  }
);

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
  expect(coverageOf(out)).toContainEqual(
    expect.objectContaining({
      source: `${held}/notes.md`,
      complete: true,
      protectedTermFlags: flagsFor(out, "ablate-head", "ablate"),
    })
  );
  expect(flagAt(out, `${held}/notes.md`, OWN_LABEL)).toBe(true);
  expect(out).not.toContain(`${unheld}/notes.md`);
  expect(out).toMatch(/links to nothing the view holds 1\b/);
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
        path.join(import.meta.dir, "visible-world.ts"),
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
      expect(coverageOf(out)).toContainEqual(
        expect.objectContaining({
          source: "its /proc/1/environ",
          complete: true,
          protectedTermFlags: flagsFor(out, "ablate-head", "ablate"),
        })
      );
      expect(flagAt(out, "its /proc/1/environ", OWN_LABEL)).toBe(true);
      expect(code).toBe(1);
    } finally {
      killGroup(sandbox);
    }
  }
);

test.skipIf(asRoot)(
  "a file the walk cannot read, a directory it cannot list, a log it cannot read and the Dispatch database are UNKNOWN",
  () => {
    const run = runIn(works.unread, { "cwd/locked.txt": "x\n" });
    const locked = path.join(run, "cwd", "locked.txt");
    chmodSync(locked, 0o000);
    const sealed = path.join(run, "cwd", "sealed");
    mkdirSync(sealed);
    chmodSync(sealed, 0o000);
    const broken = path.join(run, "cwd", "broken");
    mkdirSync(path.join(broken, "objects"), { recursive: true });
    mkdirSync(path.join(broken, "refs", "heads"), { recursive: true });
    writeFileSync(path.join(broken, "HEAD"), `${"1234567890".repeat(4)}\n`);
    const { code, out } = search(run);
    expect(out).toContain(`UNKNOWN tree: cannot read ${locked}`);
    expect(out).toContain(`UNKNOWN tree: cannot list ${sealed}`);
    expect(out).toContain(`UNKNOWN git: cannot read the log or the refs of ${broken}`);
    expect(out).toContain(
      "UNKNOWN dispatch: the run's Dispatch database is read only with --live: run --live while its agent runs"
    );
    expect(code).toBe(3);
  }
);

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
