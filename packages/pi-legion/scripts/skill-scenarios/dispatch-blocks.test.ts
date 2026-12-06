import { expect, test } from "bun:test";
import {
  chmodSync,
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  statSync,
  writeFileSync,
} from "node:fs";
import os from "node:os";
import path from "node:path";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import { spawnWithinAsync } from "@legion/test-fixtures/row-clock";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { z } from "zod";
import {
  buildDispatchBlocks,
  DispatchBlocks,
  docsGlueForm,
  ENVOY_MODULE,
  glueForm,
  keptDispatchBlocks,
  openDispatchBlocks,
} from "./dispatch-blocks";
import { repositoryParser } from "./dispatch-fixtures";
import { SCRIPT_RUN } from "./test-limit";

const fresh = temporaryDirectories("skill-scenarios-dispatch-blocks");

/** The tests' parser, built from this repository's envoy module or opened where a build is kept. */
const built = repositoryParser();

/** A module of Dispatch's name whose api package holds `declarations`, one Go file of them. */
function apiModule(...declarations: string[]): string {
  const module = fresh();
  writeFileSync(path.join(module, "go.mod"), "module github.com/sjawhar/envoy\n\ngo 1.27.3\n");
  const api = path.join(module, "internal", "dispatch", "api");
  mkdirSync(api, { recursive: true });
  writeFileSync(
    path.join(api, "handler_errors.go"),
    ["package api", "", 'import "net/http"', "", "type server struct{}", "", ...declarations].join(
      "\n"
    )
  );
  return module;
}

const WITH_REQUEST =
  "func (s *server) writeHandlerError(w http.ResponseWriter, r *http.Request, err error) {}";
const WITHOUT_REQUEST = "func (s *server) writeHandlerError(w http.ResponseWriter, err error) {}";

// Catches: a module dispatch-blocks.go does not build against answered with a parser anyway, or
// refused with an error that does not name the build's own and the forms of its glue and of its
// docs glue it built with, so a case whose commit cannot build the program would read as one
// another parser answered; or a parser, built or kept, that another commit stamped than the one it
// is opened for, or that names another glue's or docs glue's form than the one its module declares.
// The control is this repository's envoy module, which the tests build the program in and which
// declares writeHandlerError with the request and the four names DOCS_NAMES lists.
test("a module the program does not build against is a rig error naming the build's error", () => {
  const module = apiModule(WITH_REQUEST);
  const commit = "b".repeat(40);
  expect(() => buildDispatchBlocks(module, commit, path.join(fresh(), "dispatch-blocks"))).toThrow(
    new RegExp(
      `^dispatch-blocks\\.go does not build against ${module} at ${commit} with the glue's form writeHandlerError\\(w, r, err\\) and the docs glue's form SeedText's and ReplaceText's steps: .+`,
      "s"
    )
  );
  const head = Bun.spawnSync(["git", "rev-parse", "HEAD"], { cwd: ENVOY_MODULE });
  expect([built.commit, built.glue, built.docsGlue]).toEqual([
    head.stdout.toString().trim(),
    "writeHandlerError(w, r, err)",
    "SeedRendering and ReplacementRendering",
  ]);
}, 120_000);

// Catches: a glue's form chosen by anything but the declaration of writeHandlerError the module's
// api package holds, so a module that declares it without the request gets the call with the
// request, which it does not build with; a test file's declaration taken for the package's; or a
// module that declares it in neither form's way, or not at all, given a form anyway rather than
// refused naming what it declares.
test("the glue's form is the one whose call the module declares, and a module that declares neither is a rig error", () => {
  const commit = "c".repeat(40);
  expect(glueForm(apiModule(WITH_REQUEST), commit)).toBe("writeHandlerError(w, r, err)");
  expect(glueForm(apiModule(WITHOUT_REQUEST), commit)).toBe("writeHandlerError(w, err)");
  const testOnly = apiModule(WITHOUT_REQUEST);
  writeFileSync(
    path.join(testOnly, "internal", "dispatch", "api", "handler_errors_test.go"),
    `package api_test\n\n${WITH_REQUEST}\n`
  );
  expect(glueForm(testOnly, commit)).toBe("writeHandlerError(w, err)");
  const other =
    "func (s *server) writeHandlerError(w http.ResponseWriter, r *http.Request, err error, status int) {}";
  const otherModule = apiModule(other);
  expect(() => glueForm(otherModule, commit)).toThrow(
    `dispatch-blocks.go does not build against ${otherModule} at ${commit}: no one form of its glue (writeHandlerError(w, r, err), writeHandlerError(w, err)) calls writeHandlerError as ${path.join(otherModule, "internal", "dispatch", "api")} declares it: ${other}`
  );
  const none = apiModule();
  expect(() => glueForm(none, commit)).toThrow(/: it declares none$/);
});

/** The functions of Dispatch's docs package that the docs glue's form with renderings calls, the
 *  form for a module whose docs package declares them. */
const DOCS_NAMES = [
  "SeedRendering",
  "ReplacementRendering",
  "refuseCICheckText",
  "introducedCIChecks",
];

/** A module of Dispatch's name whose docs package declares each of `names`, a function each, in
 *  one Go file. */
function docsModule(...names: string[]): string {
  const module = fresh();
  const docs = path.join(module, "internal", "dispatch", "docs");
  mkdirSync(docs, { recursive: true });
  writeFileSync(
    path.join(docs, "mutation.go"),
    ["package docs", "", ...names.map((name) => `func ${name}() {}`), ""].join("\n")
  );
  return module;
}

// Catches: a docs glue's form chosen by anything but what the module's docs package declares of
// the four names DOCS_NAMES lists, so a module that declares none of them gets the form that calls
// them, which it does not build with, or a module that declares them all the form that leaves out
// the rule of a check block's own attributes; a test file's declaration taken for the package's; or
// a module that declares some of the four and not the others given a form anyway rather than
// refused naming its commit and what it declares.
test("the docs glue's form is the one whose names the module's docs package declares, and a module that declares some of them is a rig error", () => {
  const commit = "d".repeat(40);
  expect(docsGlueForm(docsModule(...DOCS_NAMES), commit)).toBe(
    "SeedRendering and ReplacementRendering"
  );
  expect(docsGlueForm(docsModule("SeedText", "ReplaceText"), commit)).toBe(
    "SeedText's and ReplaceText's steps"
  );
  expect(docsGlueForm(fresh(), commit)).toBe("SeedText's and ReplaceText's steps");
  const testOnly = docsModule("SeedText");
  writeFileSync(
    path.join(testOnly, "internal", "dispatch", "docs", "mutation_test.go"),
    ["package docs", "", ...DOCS_NAMES.map((name) => `func ${name}() {}`), ""].join("\n")
  );
  expect(docsGlueForm(testOnly, commit)).toBe("SeedText's and ReplaceText's steps");
  const some = docsModule("SeedRendering", "refuseCICheckText");
  expect(() => docsGlueForm(some, commit)).toThrow(
    `dispatch-blocks.go does not build against ${some} at ${commit}: no one form of its docs glue (SeedRendering and ReplacementRendering, SeedText's and ReplaceText's steps) matches what ${path.join(some, "internal", "dispatch", "docs")} declares of SeedRendering, ReplacementRendering, refuseCICheckText, introducedCIChecks: SeedRendering, refuseCICheckText, and not ReplacementRendering, introducedCIChecks`
  );
});

// Catches: two calls of one commit at once that each build the parser, as the --parallel workers
// of a test run, or two runs of a case, would without the lock; a call that opens a build before
// it is whole; or a waiting call that answers another parser than the one built. Each call here
// is a process of its own, whose build stands in for go's: it notes itself, waits, then writes a
// program that prints the commit and the glue's form, as `dispatch-blocks built` does.
test("two calls of one commit at once give one kept build, which both open", async () => {
  const directory = fresh();
  const builds = path.join(fresh(), "builds");
  writeFileSync(builds, "");
  const commit = "c".repeat(40);
  const script = [
    `import { appendFileSync, writeFileSync } from "node:fs";`,
    `import { keptDispatchBlocks } from ${JSON.stringify(path.join(import.meta.dir, "dispatch-blocks.ts"))};`,
    `const parser = keptDispatchBlocks(${JSON.stringify(directory)}, ${JSON.stringify(commit)}, (binary) => {`,
    `  appendFileSync(${JSON.stringify(builds)}, "built\\n");`,
    "  Bun.sleepSync(1000);",
    `  writeFileSync(binary, ${JSON.stringify(`#!/bin/sh\necho '${JSON.stringify({ commit, glue: "writeHandlerError(w, r, err)", docsGlue: "SeedRendering and ReplacementRendering" })}'\n`)}, { mode: 0o755 });`,
    "});",
    `console.error(JSON.stringify([parser.binary, parser.commit]));`,
  ].join("\n");
  const call = () =>
    spawnWithinAsync({ ...SCRIPT_RUN, part: "keptDispatchBlocks" }, [
      process.execPath,
      "-e",
      script,
    ]);
  const calls = await Promise.all([call(), call()]);
  expect(calls.map(({ exitCode }) => exitCode)).toEqual([0, 0]);
  const opened = calls.map(({ stderr }) => JSON.parse(stderr.trim().split("\n").at(-1) ?? ""));
  expect(opened[0]).toEqual(opened[1]);
  expect(opened[0]?.[1]).toBe(commit);
  expect(readFileSync(builds, "utf8")).toBe("built\n");
}, 60_000);

/** A build that stands in for go's: it notes itself in `builds` and writes a program that names
 *  `commit` and the glue's forms, as `dispatch-blocks built` does. */
function fakeBuild(builds: string[], commit: string) {
  return (binary: string) => {
    builds.push(binary);
    const built = {
      commit,
      glue: "writeHandlerError(w, r, err)",
      docsGlue: "SeedRendering and ReplacementRendering",
    };
    writeFileSync(binary, `#!/bin/sh\necho '${JSON.stringify(built)}'\n`, { mode: 0o755 });
  };
}

/** The directory `directory` keeps the build of `commit` in, `<commit>-<digest>`, as a first
 *  build there made it. */
function keptDirectory(directory: string, commit: string): string {
  const name = readdirSync(directory).find(
    (entry) => entry.startsWith(`${commit}-`) && !entry.endsWith(".lock")
  );
  if (name === undefined) throw new Error(`${directory} keeps no build of ${commit}`);
  return path.join(directory, name);
}

// Catches: a lock a call left when it died holding it (the run's bound reached during a cold
// build, an OOM kill) waited on by every later call of its commit for the whole wait and then a
// rig error, until removed by hand; or a lock whose holder still runs, or runs on another host
// whose processes this one cannot see, taken over, so two builds of one commit run at once. The
// dead holder is a process this test started and that has exited.
test("a kept build's lock whose holder is gone is taken over at once, and one a live or unseen holder holds is waited for", () => {
  const directory = fresh();
  const builds: string[] = [];
  const first = "a".repeat(40);
  keptDispatchBlocks(directory, first, fakeBuild(builds, first));
  const digest = path.basename(keptDirectory(directory, first)).slice(first.length + 1);
  const dead = Bun.spawnSync(["true"]).pid;
  const plant = (commit: string, holder: Record<string, unknown>) =>
    writeFileSync(path.join(directory, `${commit}-${digest}.lock`), JSON.stringify(holder));

  const gone = "b".repeat(40);
  plant(gone, { host: os.hostname(), pid: dead, token: "planted" });
  // Bounded below the build's own wait, so a lock left waited on fails here rather than holding
  // the test for that wait, which sleeps and so outlasts the test's own limit.
  const taken = (() => {
    try {
      return keptDispatchBlocks(directory, gone, fakeBuild(builds, gone), 10_000).commit;
    } catch (error) {
      return error instanceof Error ? error.message : String(error);
    }
  })();
  expect({
    taken,
    builds: builds.length,
    lock: existsSync(path.join(directory, `${gone}-${digest}.lock`)),
  }).toEqual({ taken: gone, builds: 2, lock: false });

  for (const [holder, holds] of [
    [
      { host: os.hostname(), pid: process.pid, token: "live" },
      `pid ${process.pid} on ${os.hostname()}, which still runs`,
    ],
    [
      { host: "elsewhere.invalid", pid: dead, token: "unseen" },
      `pid ${dead} on elsewhere.invalid, which is another host, whose processes this one cannot see`,
    ],
  ] as const) {
    const held = holder.token === "live" ? "c".repeat(40) : "e".repeat(40);
    plant(held, holder);
    expect(() => keptDispatchBlocks(directory, held, fakeBuild(builds, held), 1000)).toThrow(
      `waited 1 s for the build of ${path.join(directory, `${held}-${digest}`, "dispatch-blocks")}, which ${path.join(directory, `${held}-${digest}.lock`)} holds (${holds})`
    );
  }
  expect(builds.length).toBe(2);
}, 60_000);

// Catches: kept builds, which every later call runs, kept where another
// user can put a program of their own: a kept builds' directory left writable by others, or a
// kept build opened from a directory other users can write, or one other users can write.
test("the kept builds' directory is made 0700, and a kept build that another user can write, or whose directory they can write, is refused", () => {
  const directory = path.join(fresh(), "kept");
  mkdirSync(directory);
  chmodSync(directory, 0o777);
  const builds: string[] = [];
  const commit = "f".repeat(40);
  const build = fakeBuild(builds, commit);
  keptDispatchBlocks(directory, commit, build);
  expect((statSync(directory).mode & 0o777).toString(8)).toBe("700");
  const kept = keptDirectory(directory, commit);
  const binary = path.join(kept, "dispatch-blocks");
  chmodSync(kept, 0o777);
  expect(() => keptDispatchBlocks(directory, commit, build)).toThrow(
    `the directory of the kept build ${kept} can be written by other users (mode 777): no kept build another user could have put there is run`
  );
  chmodSync(kept, 0o755);
  chmodSync(binary, 0o775);
  expect(() => keptDispatchBlocks(directory, commit, build)).toThrow(
    `the kept build ${binary} can be written by other users (mode 775): no kept build another user could have put there is run`
  );
  chmodSync(binary, 0o755);
  expect(keptDispatchBlocks(directory, commit, build).commit).toBe(commit);
  expect(builds.length).toBe(1);
});

/** The parser build's explicit configuration allowlist; credentials are not build inputs. */
const GO_BUILD_NAMES = [
  "PATH",
  "HOME",
  "GOCACHE",
  "GOPATH",
  "GOMODCACHE",
  "GOFLAGS",
  "GOTMPDIR",
  "GOMAXPROCS",
  "GOPROXY",
  "GOSUMDB",
  "GONOSUMDB",
  "GOPRIVATE",
  "GOTOOLCHAIN",
  "CGO_ENABLED",
  "TMPDIR",
  "HTTP_PROXY",
  "HTTPS_PROXY",
  "NO_PROXY",
  "http_proxy",
  "https_proxy",
  "no_proxy",
  "SSL_CERT_FILE",
  "SSL_CERT_DIR",
  "GONOPROXY",
  "GOINSECURE",
  "GOENV",
  "GOWORK",
  "XDG_CACHE_HOME",
  "XDG_CONFIG_HOME",
  "GOMEMLIMIT",
  "GOGC",
  "CC",
  "CXX",
  "FC",
  "AR",
  "PKG_CONFIG",
  "CGO_CFLAGS",
  "CGO_CFLAGS_ALLOW",
  "CGO_CFLAGS_DISALLOW",
  "CGO_CPPFLAGS",
  "CGO_CPPFLAGS_ALLOW",
  "CGO_CPPFLAGS_DISALLOW",
  "CGO_CXXFLAGS",
  "CGO_CXXFLAGS_ALLOW",
  "CGO_CXXFLAGS_DISALLOW",
  "CGO_FFLAGS",
  "CGO_FFLAGS_ALLOW",
  "CGO_FFLAGS_DISALLOW",
  "CGO_LDFLAGS",
  "CGO_LDFLAGS_ALLOW",
  "CGO_LDFLAGS_DISALLOW",
  "GCCGO",
  "GCCGOTOOLDIR",
  "GO111MODULE",
  "GOARCH",
  "GOOS",
  "GOROOT",
  "GOCACHEPROG",
  "GODEBUG",
  "GOEXPERIMENT",
  "GOFIPS140",
  "GO_EXTLINK_ENABLED",
  "GOVCS",
  "GIT_ALLOW_PROTOCOL",
  "GO386",
  "GOAMD64",
  "GOARM",
  "GOARM64",
  "GOMIPS",
  "GOMIPS64",
  "GOPPC64",
  "GORISCV64",
  "GOWASM",
  "TMP",
  "TEMP",
  "APPDATA",
  "LOCALAPPDATA",
  "USERPROFILE",
  "SystemRoot",
];

// Catches a launcher credential reaching either child, or a named build input being dropped.
// Each stand-in notes its environment: the parser must see PATH alone, the build the allowlist.
test("the parser runs with PATH alone, and its build keeps only the configuration allowlist", () => {
  const restore = captureEnvironment([
    ...GO_BUILD_NAMES,
    "SKILL_SCENARIOS_PLANTED_TOKEN",
    "GOAUTH",
  ]);
  const directory = fresh();
  try {
    process.env.SKILL_SCENARIOS_PLANTED_TOKEN = "planted";
    process.env.GOAUTH = "planted-authentication";
    for (const name of GO_BUILD_NAMES) {
      if (name !== "PATH") process.env[name] = `planted-${name}`;
    }
    process.env.GOFLAGS = "-p=1";
    const names = path.join(directory, "names");
    const noting = `require("node:fs").appendFileSync(${JSON.stringify(names)}, JSON.stringify(Object.keys(process.env).sort()) + "\\n");`;
    const commit = "e".repeat(40);
    const program = path.join(directory, "dispatch-blocks");
    writeFileSync(
      program,
      [
        `#!${process.execPath}`,
        noting,
        `console.log(process.argv[2] === "built" ? ${JSON.stringify(JSON.stringify({ commit, glue: built.glue, docsGlue: built.docsGlue }))} : "{}");`,
        "",
      ].join("\n"),
      { mode: 0o755 }
    );
    const bin = path.join(directory, "bin");
    mkdirSync(bin);
    writeFileSync(
      path.join(bin, "go"),
      [`#!${process.execPath}`, noting, "process.exit(1);", ""].join("\n"),
      { mode: 0o755 }
    );
    expect(openDispatchBlocks(program).commit).toBe(commit);
    expect(new DispatchBlocks(program, commit, built.glue, built.docsGlue).embeddedSchema()).toBe(
      "{}\n"
    );
    process.env.PATH = `${bin}:${process.env.PATH}`;
    expect(() => buildDispatchBlocks(ENVOY_MODULE, commit, path.join(directory, "built"))).toThrow(
      /^dispatch-blocks\.go does not build against /
    );
    const seen = readFileSync(names, "utf8")
      .trim()
      .split("\n")
      .map((line) => z.array(z.string()).parse(JSON.parse(line)));
    expect(seen.slice(0, 2)).toEqual([["PATH"], ["PATH"]]);
    expect({
      count: seen.length,
      read: seen[2]?.filter((name) => !GO_BUILD_NAMES.includes(name)),
      kept: GO_BUILD_NAMES.filter((name) => seen[2]?.includes(name)),
    }).toEqual({ count: 3, read: [], kept: GO_BUILD_NAMES });
  } finally {
    restore();
  }
});
