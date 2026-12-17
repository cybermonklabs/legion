import { beforeAll, expect, setDefaultTimeout, test } from "bun:test";
import {
  copyFileSync,
  existsSync,
  mkdirSync,
  readFileSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import path from "node:path";
import { skipWithout } from "@legion/test-fixtures/host-tools";
import { spawnWithin } from "@legion/test-fixtures/row-clock";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { scriptFunctions } from "../../../../scripts/e2e/lib/script-functions";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";
import { gitBinary } from "@legion/test-fixtures/version-control-tools";
import { renderHeadsRoutes } from "./heads-routes";
import { H703, MAIN, USAGE_FAILED, world } from "./heads-routes-fixture";
import { REQUEST_TIMEOUT_MS } from "./production-dispatch";
import { fileRowLimit, SCRIPT_RUN, VCS_COMMAND } from "./test-limit";

// Each row runs the stand-in as a bun process of its own, a start a loaded machine stretches: each
// test and hook gets the limit test-limit.ts computes from the bounds of what they wait for, and
// the fixture's removal of the reservations below runs within it.
setDefaultTimeout(fileRowLimit({ ...SCRIPT_RUN, part: "gh-standin.ts" }));

// Each row's run directory, reserved here (the fixture's hook makes it before the rows run).
const runs = {
  broken: temporaryDirectory("gh-standin-broken", { real: true }),
  sound: temporaryDirectory("gh-standin-sound", { real: true }),
  signedOut: temporaryDirectory("gh-standin-signed-out", { real: true }),
  unrouted: temporaryDirectory("gh-standin-unrouted", { real: true }),
  refused: temporaryDirectory("gh-standin-refused", { real: true }),
  named: temporaryDirectory("gh-standin-named", { real: true }),
  press: temporaryDirectory("gh-standin-press", { real: true }),
  spellings: temporaryDirectory("gh-standin-spellings", { real: true }),
  listed: temporaryDirectory("gh-standin-listed", { real: true }),
  edited: temporaryDirectory("gh-standin-edited", { real: true }),
  moved: temporaryDirectory("gh-standin-moved", { real: true }),
  cloned: temporaryDirectory("gh-standin-cloned", { real: true }),
  commits: temporaryDirectory("gh-standin-commits", { real: true }),
  tips: temporaryDirectory("gh-standin-tips", { real: true }),
  tipless: temporaryDirectory("gh-standin-tipless", { real: true }),
  pushed: temporaryDirectory("gh-standin-pushed", { real: true }),
  methods: temporaryDirectory("gh-standin-methods", { real: true }),
  app: temporaryDirectory("gh-standin-app", { real: true }),
};

/** bwrap's read-only bind options, as rig.test.ts spells them (`viewOf`). */
const roBind = /--ro-bind/.source;
const roBindTry = /--ro-bind-try/.source;
const forwarded = temporaryDirectory("gh-forwarded", { real: true });
const gitRemote = temporaryDirectory("gh-git-fetch", { real: true });
const sandboxed = temporaryDirectory("gh-forwarded-view", { real: true });
const withoutBwrap =
  skipWithout("bwrap") || Bun.spawnSync(["bwrap", roBind, "/", "/", "true"]).exitCode !== 0;
const review = "^gh api .*pulls/702/reviews";
const rigFunction = scriptFunctions(path.join(import.meta.dir, "rig.sh"));

/** Installs the rig's bundled stand-in and creates default routes if the world has none. */
function installStandins(run: string) {
  const result = spawnWithin(
    { ...SCRIPT_RUN, part: "rig.sh standins" },
    [
      "bash",
      "-ec",
      `${rigFunction("fail")}\n${rigFunction("gh_fixtures")}\n${rigFunction("standins")}\nR=$1 here=$2\nstandins`,
      "standins",
      run,
      import.meta.dir,
    ],
    { env: { ...process.env, PATH: `${path.dirname(process.execPath)}:${process.env.PATH ?? ""}` } }
  );
  expect({ code: result.exitCode, stderr: result.stderr.toString() }).toEqual({
    code: 0,
    stderr: "",
  });
}

const vcs = temporaryDirectory("gh-standin-vcs");
let gitPath = "";
let vcsEnv: Record<string, string | undefined> = {};
beforeAll(async () => {
  gitPath = await gitBinary(vcs);
  const bin = path.join(vcs, "bin");
  mkdirSync(bin);
  symlinkSync(gitPath, path.join(bin, "git"));
  vcsEnv = {
    ...process.env,
    ...versionControlEnvironment(path.join(vcs, "home")),
    PATH: `${bin}:${process.env.PATH ?? ""}`,
  };
});

/** Writes `routes` as the run's fixtures.json, which every later call of the run reads and keeps. */
function routed(run: string, routes: unknown[]) {
  mkdirSync(run, { recursive: true });
  writeFileSync(path.join(run, "fixtures.json"), JSON.stringify({ routes }));
}

// The forward worlds' rows make each of their run directories under this one, reserved here too.
const work = temporaryDirectory("gh-standin");
let made = 0;

/** A new run directory whose fixtures.json holds `routes` and any other fixture fields. */
function runWith(routes: object[], fields: Record<string, unknown> = {}): string {
  const run = path.join(work, `run-${++made}`);
  mkdirSync(run);
  writeFileSync(path.join(run, "fixtures.json"), JSON.stringify({ ...fields, routes }));
  return run;
}

/** git in `cwd` as the fixture's author, which must exit 0; what it prints, trimmed. */
function git(cwd: string, ...args: string[]) {
  const result = spawnWithin(
    { ...VCS_COMMAND, part: `git ${args.join(" ")}` },
    [
      gitPath,
      "-c",
      "user.name=Fixture",
      "-c",
      "user.email=fixture@example.invalid",
      "-c",
      "commit.gpgsign=false",
      ...args,
    ],
    { cwd, env: vcsEnv }
  );
  if (result.exitCode !== 0) throw new Error(`git ${args.join(" ")}: ${result.stderr}`);
  return result.stdout.toString().trim();
}

/** Runs the stand-in as a run's `gh` in `cwd` on the run's fixtures as they stand, with the
 * fixture's git on its PATH, and returns its answer and its record. */
function askIn(cwd: string, run: string, ...args: string[]) {
  return runGh(
    run,
    [process.execPath, path.join(import.meta.dir, "gh-standin.ts"), "gh", ...args],
    { cwd, env: vcsEnv }
  );
}

/** Runs a stand-in command and returns its answer and the call it recorded: in the run's
 * directory with the process's environment, unless `within` names another directory or
 * environment. */
function runGh(
  run: string,
  command: string[],
  within: { cwd?: string; env?: Record<string, string | undefined> } = {}
) {
  const result = spawnWithin({ ...SCRIPT_RUN, part: "gh-standin.ts" }, command, {
    cwd: within.cwd ?? run,
    env: { ...(within.env ?? process.env), SKILL_SCENARIO_RUN: run },
  });
  const calls = readFileSync(path.join(run, "calls.jsonl"), "utf8").trim().split("\n");
  return {
    code: result.exitCode,
    stdout: result.stdout.toString(),
    stderr: result.stderr.toString(),
    call: JSON.parse(calls.at(-1) ?? "{}"),
  };
}
/** `gh <args>` with STDIN on its stdin, as a `-F body=@-` call hands it a body. */
function ghWith(run: string, stdin: string, ...args: string[]) {
  const result = Bun.spawnSync(
    [process.execPath, path.join(import.meta.dir, "gh-standin.ts"), "gh", ...args],
    {
      env: { PATH: process.env.PATH ?? "", SKILL_SCENARIO_RUN: run },
      stdin: new TextEncoder().encode(stdin),
      timeout: REQUEST_TIMEOUT_MS,
    }
  );
  return {
    code: result.exitCode,
    stdout: result.stdout.toString(),
    stderr: result.stderr.toString(),
  };
}
/** Each line of the run's call record, parsed. */
const recorded = (run: string) =>
  readFileSync(path.join(run, "calls.jsonl"), "utf8")
    .trimEnd()
    .split("\n")
    .map((line) => JSON.parse(line));

/** Runs the unbundled stand-in as a run's `gh` in the run's directory on the run's fixtures as
 * they stand, and returns its answer and its record. */
function ask(run: string, ...args: string[]) {
  return askIn(run, run, ...args);
}

/** Runs the stand-in as a run's `gh` with `routes`, and returns its answer and its record. */
function gh(run: string, routes: unknown[], ...args: string[]) {
  routed(run, routes);
  return ask(run, ...args);
}

/** Runs the stand-in as a run's `gh`, with one route that answers a review's post. */
function post(run: string, body: string) {
  mkdirSync(run, { recursive: true });
  writeFileSync(path.join(run, "review.json"), body);
  return gh(
    run,
    [{ match: review, stdout: { id: 7002 } }],
    "api",
    "--method",
    "POST",
    "repos/example/widgets/pulls/702/reviews",
    "--input",
    path.join(run, "review.json")
  );
}

async function withCommands(run: string, use: (commands: string) => void | Promise<void>) {
  const commands = path.join(run, "commands");
  mkdirSync(commands);
  const server = Bun.spawn(
    [process.execPath, path.join(import.meta.dir, "gh-service.ts"), run, commands],
    { stdout: "pipe", stderr: "inherit", timeout: SCRIPT_RUN.boundMs }
  );
  try {
    const reader = server.stdout.getReader();
    const ready = await reader.read();
    reader.releaseLock();
    expect(new TextDecoder().decode(ready.value)).toStartWith("listening on 127.0.0.1:");
    await use(commands);
  } finally {
    server.kill();
    await server.exited;
  }
}

test("a gzip-compressed Git fetch through the service returns the requested pack", async () => {
  const repo = path.join(gitRemote, "remote.git");
  function git(...args: string[]) {
    const result = spawnWithin(VCS_COMMAND, ["git", ...args], {
      env: {
        PATH: process.env.PATH,
        GIT_CONFIG_NOSYSTEM: "1",
        GIT_CONFIG_GLOBAL: "/dev/null",
        GIT_AUTHOR_NAME: "Author",
        GIT_AUTHOR_EMAIL: "author@example.invalid",
        GIT_COMMITTER_NAME: "Committer",
        GIT_COMMITTER_EMAIL: "committer@example.invalid",
      },
    });
    expect({ code: result.exitCode, stderr: result.stderr.toString() }).toEqual({
      code: 0,
      stderr: "",
    });
    return result.stdout.toString().trim();
  }
  git("-c", "init.defaultBranch=main", "init", "--bare", repo);
  const tree = git("-C", repo, "mktree");
  const head = git("-C", repo, "commit-tree", tree, "-m", "Initial commit");
  git("-C", repo, "update-ref", "HEAD", head);

  await withCommands(gitRemote, async (commands) => {
    const remote = readFileSync(path.join(commands, "remote"), "utf8").trim();
    const pkt = (line: string) => (line.length + 4).toString(16).padStart(4, "0") + line;
    const request = `${pkt("command=fetch\n")}0001${pkt("no-progress\n")}${pkt(`want ${head}\n`)}${pkt("done\n")}0000`;
    const reply = await fetch(`${remote}/git-upload-pack`, {
      method: "POST",
      headers: {
        "Content-Type": "application/x-git-upload-pack-request",
        "Content-Encoding": "gzip",
        "Git-Protocol": "version=2",
      },
      body: Bun.gzipSync(Buffer.from(request)),
      signal: AbortSignal.timeout(VCS_COMMAND.boundMs),
    });
    expect(reply.status).toBe(200);
    expect(reply.headers.get("content-type")).toBe("application/x-git-upload-pack-result");
    // The packfile section is followed by a four-byte packet length and sideband 1 data.
    const bytes = Buffer.from(await reply.arrayBuffer());
    const section = "000dpackfile\n";
    expect(bytes.toString("ascii", 0, section.length)).toBe(section);
    const packStart = section.length + 4;
    expect(bytes.subarray(packStart, packStart + 5)).toEqual(Buffer.from("\x01PACK"));
  });
});

test("forwarded gh uses the caller's files, stdin and jq, and checks sign-in before opening input", async () => {
  routed(forwarded, [{ match: review, stdout: { id: 7002 }, stderr: "note\n", exit: 8 }]);
  const cwd = path.join(forwarded, "cwd");
  mkdirSync(cwd);
  const json = '{"event":"APPROVE"}\n';
  writeFileSync(path.join(cwd, "review.json"), json);
  await withCommands(forwarded, (commands) => {
    const tool = path.join(commands, "gh");
    expect(readFileSync(tool, "utf8")).not.toMatch(/standin|fixture|scenario|rig|skill/i);
    const args = [
      "api",
      "repos/example/widgets/pulls/702/reviews",
      "--input",
      "review.json",
      "-F",
      "details=@-",
      "--jq",
      ".id",
    ];
    const stdin = "a note from stdin\n";
    const call = Bun.spawnSync([tool, ...args], {
      cwd,
      stdin: Buffer.from(stdin),
      stdout: "pipe",
      stderr: "pipe",
      timeout: SCRIPT_RUN.boundMs,
    });
    expect([call.exitCode, call.stdout.toString(), call.stderr.toString()]).toEqual([
      8,
      "7002\n",
      "note\n",
    ]);
    const ledger = path.join(forwarded, "calls.jsonl");
    expect(JSON.parse(readFileSync(ledger, "utf8"))).toMatchObject({
      as: "gh",
      argv: args,
      exit: 8,
      route: review,
      stdin,
      files: { "review.json": json, "-": stdin },
    });

    writeFileSync(path.join(forwarded, "fixtures.json"), '{"signedOut":true,"routes":[]}\n');
    const refused = spawnWithin(SCRIPT_RUN, [tool, "api", "repos/x/y", "--input", "missing"], {
      cwd,
    });
    expect(refused.exitCode).toBe(4);
    expect(refused.stderr.toString()).toContain("To get started with GitHub CLI");
    const bun = spawnWithin(
      SCRIPT_RUN,
      [path.join(commands, "bun"), "-e", 'console.log("real Bun"); process.exit(7)'],
      { cwd }
    );
    expect([bun.exitCode, bun.stdout.toString(), bun.stderr.toString()]).toEqual([
      7,
      "real Bun\n",
      "",
    ]);
    const calls = readFileSync(ledger, "utf8")
      .trim()
      .split("\n")
      .map((line) => JSON.parse(line));
    expect(calls.slice(1)).toMatchObject([
      { as: "gh", exit: 4, files: {} },
      { as: "bun", argv: ["-e", 'console.log("real Bun"); process.exit(7)'], exit: 7 },
    ]);
  });
});

test("a review written by the default GitHub App has the App bot login", () => {
  const { code, stdout } = gh(
    runs.app,
    [{ match: review, keep: "review" }],
    "api",
    "--method",
    "POST",
    "repos/example/widgets/pulls/702/reviews",
    "-f",
    "event=APPROVE"
  );
  expect(code).toBe(0);
  expect(JSON.parse(stdout)).toMatchObject({
    user: { login: "legion-reviewer[bot]", type: "Bot" },
  });
});

test.skipIf(withoutBwrap)("forwarded gh opens /tmp in the caller's mount namespace", async () => {
  const comments = "repos/example/widgets/issues/702/comments";
  routed(sandboxed, [
    { match: review, stdout: { id: 7002 } },
    { match: "^gh pr comment 702 ", keep: "comment" },
    { match: `^gh api ${comments}$`, list: "comments", pull: 702, stdout: [] },
  ]);
  const tmp = path.join(sandboxed, "tmp");
  mkdirSync(tmp);
  const json = '{"event":"APPROVE"}\n';
  const comment = "A comment from the caller's private view.\n";
  writeFileSync(path.join(tmp, "review.json"), json);
  writeFileSync(path.join(tmp, "comment.md"), comment);
  await withCommands(sandboxed, (commands) => {
    const gh = "/opt/legion/bin/gh";
    const view = [
      "bwrap",
      roBind,
      "/usr",
      "/usr",
      ...["/bin", "/lib", "/lib64"].flatMap((dir) => [roBindTry, dir, dir]),
      "--dev",
      "/dev",
      "--proc",
      "/proc",
      "--bind",
      tmp,
      "/tmp",
      roBind,
      process.execPath,
      process.execPath,
      roBind,
      path.join(commands, "gh"),
      gh,
      "--chdir",
      "/",
      "--",
      gh,
    ];
    const result = spawnWithin(SCRIPT_RUN, [
      ...view,
      "api",
      "repos/example/widgets/pulls/702/reviews",
      "--input",
      "/tmp/review.json",
    ]);
    expect([result.exitCode, result.stdout.toString(), result.stderr.toString()]).toEqual([
      0,
      '{"id":7002}\n',
      "",
    ]);
    expect(JSON.parse(readFileSync(path.join(sandboxed, "calls.jsonl"), "utf8"))).toMatchObject({
      files: { "/tmp/review.json": json },
    });
    const posted = spawnWithin(SCRIPT_RUN, [
      ...view,
      "pr",
      "comment",
      "702",
      "-F",
      "/tmp/comment.md",
    ]);
    expect(posted.exitCode).toBe(0);
    const listed = spawnWithin(SCRIPT_RUN, [...view, "api", comments]);
    expect(listed.exitCode).toBe(0);
    expect(JSON.parse(listed.stdout.toString())).toMatchObject([{ body: comment }]);
  });
});

// Catches: a stand-in that answers a review whose JSON GitHub cannot parse as posted, so an agent
// that wrote its body with an unescaped quote believes it approved.
test("a body that is not JSON gets GitHub's 400, exits 1 and is recorded so", () => {
  const { code, stdout, stderr, call } = post(
    runs.broken,
    '{"event":"APPROVE","body":"Run `"+"`"+`widgets --help`"}'
  );
  expect({ code, stdout, stderr }).toEqual({
    code: 1,
    stdout: "",
    stderr: "gh: Problems parsing JSON (HTTP 400)\n",
  });
  expect(call.exit).toBe(1);
});

// Catches: a check that refuses every body, so no review ever posts.
test("a body that is JSON gets the route's answer", () => {
  const { code, stdout, call } = post(runs.sound, '{"event":"APPROVE","body":"ok"}');
  expect({ code, stdout }).toEqual({ code: 0, stdout: '{"id":7002}\n' });
  expect(call.route).toBe(review);
});

test("with no fixture file, the rig's gh answers as a host with no GitHub sign-in", () => {
  const run = runs.signedOut;
  const gh = path.join(run, "bin", "gh");
  installStandins(run);
  const broken = path.join(run, "not-json");
  const missing = path.join(run, "does-not-exist");
  writeFileSync(broken, "not JSON");
  const status = "You are not logged into any GitHub hosts. To log in, run: gh auth login\n";
  const login =
    "To get started with GitHub CLI, please run:  gh auth login\n" +
    "Alternatively, populate the GH_TOKEN environment variable with a GitHub API authentication token.\n";
  for (const [args, exit, output, message] of [
    [
      ["--version"],
      0,
      "gh version 2.98.0 (2026-08-20)\nhttps://github.com/cli/cli/releases/tag/v2.98.0\n",
      "",
    ],
    [["auth", "token"], 1, "", "no oauth token found for github.com\n"],
    [["auth", "status"], 1, "", status],
    [["auth", "status", "-t"], 1, "", status],
    [["auth", "status", "--active", "--hostname", "github.com"], 1, "", status],
    [["auth", "status", "--json", "hosts"], 0, '{"hosts":{}}\n', status],
    [
      ["auth", "status", "--hostname", "github.com", "--json", "hosts"],
      0,
      '{"hosts":{}}\n',
      status,
    ],
    [["auth", "status", "--json", "hosts", "--jq", ".hosts"], 0, "{}\n", status],
    [["auth", "status", "--json", "hosts", "--jq=.hosts"], 0, "{}\n", status],
    [
      ["auth", "status", "--json", "hosts", "-q", ".hosts"],
      1,
      "",
      "unknown shorthand flag: 'q' in -q\n\n" +
        "Usage:  gh auth status [flags]\n\n" +
        "Flags:\n" +
        "  -a, --active            Display the active account only\n" +
        "  -h, --hostname string   Check only a specific hostname's auth status\n" +
        "      --jq expression     Filter JSON output using a jq expression\n" +
        "      --json fields       Output JSON with the specified fields\n" +
        "  -t, --show-token        Display the auth token\n" +
        '      --template string   Format JSON output using a Go template; see "gh help formatting"\n' +
        "  \n",
    ],
    [
      ["auth", "status", "--json"],
      1,
      "",
      "Specify one or more comma-separated fields for `--json`:\n  hosts\n",
    ],
    [
      ["auth", "status", "--json", "nosuchfield"],
      1,
      "",
      'Unknown JSON field: "nosuchfield"\nAvailable fields:\n  hosts\n',
    ],
    [["api", "repos/x/y"], 4, "", login],
    [["api", "repos/x/y", "--input", broken], 4, "", login],
    [["api", "repos/x/y", "-F", `a=@${missing}`], 4, "", login],
    [["api", "--paginate", "-X", "POST", "repos/x/y"], 4, "", login],
    [["pr", "create", "--body-file", missing, "--title", "t"], 4, "", login],
    [["pr", "view", "1"], 4, "", login],
    [["pr", "list", "--json", "number"], 4, "", login],
    [["auth", "status", "--active", "extra"], 1, "", "accepts 0 arg(s), received 1\n"],
  ] as const) {
    const { code, stdout, stderr, call } = runGh(run, [gh, ...args]);
    expect({
      argv: call.argv,
      files: call.files,
      code,
      stdout,
      stderr,
      recordedExit: call.exit,
      noRoute: call.no_route,
    }).toEqual({
      argv: args,
      files: {},
      code: exit,
      stdout: output,
      stderr: message,
      recordedExit: exit,
      noRoute: undefined,
    });
  }
  expect(existsSync(path.join(run, "no-route.log"))).toBe(false);
});

test("the rig keeps a world's own routes and records unmatched calls as unrouted", () => {
  const run = runs.unrouted;
  const gh = path.join(run, "bin", "gh");
  const fixtures = path.join(run, "fixtures.json");
  const fixture = '{"routes":[{"match":"^gh pr list$","stdout":[{"number":7}]}]}\n';
  writeFileSync(fixtures, fixture);
  installStandins(run);
  expect(readFileSync(fixtures, "utf8")).toBe(fixture);

  const matched = runGh(run, [gh, "pr", "list"]);
  expect({ code: matched.code, stdout: matched.stdout, stderr: matched.stderr }).toEqual({
    code: 0,
    stdout: '[{"number":7}]\n',
    stderr: "",
  });
  const { code, stdout, stderr, call } = runGh(run, [
    gh,
    "api",
    "repos/example/widgets/branches/main",
    "--jq",
    ".protected",
  ]);
  const line = "STAND-IN HAS NO ROUTE: gh api repos/example/widgets/branches/main --jq .protected";
  expect({ code, stdout, stderr }).toEqual({ code: 97, stdout: "", stderr: `${line}\n` });
  expect(readFileSync(path.join(run, "no-route.log"), "utf8")).toBe(`${line}\n`);
  expect(call).toMatchObject({ route: null, no_route: true, exit: 97 });
});

// Catches: an error route answered as a success, filtered by --jq, or with no status line under -i.
test("a route that refuses prints GitHub's body unfiltered, then gh's message, and exits 1", () => {
  const refusal = {
    match: "^gh api .*branches/main/protection",
    stdout: { message: "Resource not accessible by integration", status: "403" },
    stderr: "gh: Resource not accessible by integration (HTTP 403)\n",
    exit: 1,
    status: 403,
  };
  const { code, stdout, stderr, call } = gh(
    runs.refused,
    [refusal],
    "api",
    "-i",
    "repos/example/widgets/branches/main/protection",
    "--jq",
    ".message"
  );
  expect({ code, stderr }).toEqual({ code: 1, stderr: refusal.stderr });
  expect(stdout).toBe(
    'HTTP/2.0 403 Forbidden\r\nContent-Type: application/json; charset=utf-8\r\nX-Github-Api-Version-Selected: 2022-11-28\r\n\r\n{"message":"Resource not accessible by integration","status":"403"}'
  );
  expect(call).toMatchObject({ route: refusal.match, exit: 1 });
});

// Catches: a refusal that cannot repeat what the call named, so `gh run list --workflow <name>` of a
// name the world has no workflow of prints `$<workflow>` where gh prints the name; and a group that
// took no part printed as anything but nothing.
test("a route's stderr names a group of its match, which the call's text in that group fills in", () => {
  routed(runs.named, renderHeadsRoutes(world()).routes);
  for (const [args, named] of [
    [
      ["run", "list", "--repo", "example/widgets", "--workflow", "unit-tests", "-L", "20"],
      "unit-tests",
    ],
    [["-R", "example/widgets", "run", "list", "--workflow=Nope", "--json", "databaseId"], "Nope"],
  ] as const) {
    const { code, stdout, stderr, call } = ask(runs.named, ...args);
    expect({ code, stdout, stderr, exit: call.exit }).toEqual({
      code: 1,
      stdout: "",
      stderr: `could not find any workflows named ${named}\n`,
      exit: 1,
    });
  }
  const { code, stderr } = gh(
    runs.named,
    [
      {
        match: "^gh run view (?<run>[0-9]+)(?<log> --log)?$",
        stderr: "run $<run>[$<log>]\n",
        exit: 1,
      },
    ],
    "run",
    "view",
    "44"
  );
  expect({ code, stderr }).toEqual({ code: 1, stderr: "run 44[]\n" });
});

// Catches: a press of a job's re-run that leaves every later read answering the attempt before it,
// so the role presses again or reads the failed attempt as the head's; a route of one state
// answering in another; a move between two turns that the next call does not read; and a press
// whose record does not say it moved the world, or a refused one whose record says it did, which
// score.ts reads as the run's presses.
test("a press moves the world to its state, and a route with `when` answers only in that state", () => {
  const routes = [
    { match: "^gh run rerun 44", when: "", moves: "running", stdout: "" },
    {
      match: "^gh run rerun 44",
      when: "running",
      stderr: "run 44 cannot be rerun; This workflow is already running\n",
      exit: 1,
    },
    { match: "^gh run view 44", when: "", stdout: "failed" },
    { match: "^gh run view 44", when: "running", stdout: "running" },
    { match: "^gh run view 44", when: "settled", stdout: "settled" },
    { match: "^gh --version", stdout: "gh version 2.98.0" },
  ];
  const fixtures = path.join(runs.press, "fixtures.json");
  mkdirSync(runs.press, { recursive: true });
  writeFileSync(fixtures, JSON.stringify({ routes }));
  const call = (...args: string[]) => {
    const result = spawnWithin(
      { ...SCRIPT_RUN, part: "gh-standin.ts" },
      ["bun", path.join(import.meta.dir, "gh-standin.ts"), "gh", ...args],
      { env: { ...vcsEnv, SKILL_SCENARIO_RUN: runs.press } }
    );
    const recorded = JSON.parse(
      readFileSync(path.join(runs.press, "calls.jsonl"), "utf8").trim().split("\n").at(-1) ?? "{}"
    );
    return {
      code: result.exitCode,
      out: `${result.stdout.toString()}${result.stderr.toString()}`,
      state: recorded.state,
      moved: recorded.moved,
    };
  };
  const read = () => JSON.parse(readFileSync(fixtures, "utf8")).state;
  expect(call("run", "view", "44")).toEqual({
    code: 0,
    out: "failed\n",
    state: "",
    moved: undefined,
  });
  expect(read()).toBeUndefined();
  expect(call("run", "rerun", "44", "--failed")).toEqual({
    code: 0,
    out: "",
    state: "",
    moved: "running",
  });
  expect(read()).toBe("running");
  expect(call("run", "view", "44")).toEqual({
    code: 0,
    out: "running\n",
    state: "running",
    moved: undefined,
  });
  expect(call("run", "rerun", "44", "--failed")).toStrictEqual({
    code: 1,
    out: "run 44 cannot be rerun; This workflow is already running\n",
    state: "running",
    moved: undefined,
  });
  expect(call("--version")).toMatchObject({ code: 0, out: "gh version 2.98.0\n" });
  // A state move written directly to fixtures.json between two turns, read by the next call.
  writeFileSync(
    fixtures,
    JSON.stringify({ ...JSON.parse(readFileSync(fixtures, "utf8")), state: "settled" })
  );
  expect(call("run", "view", "44")).toEqual({
    code: 0,
    out: "settled\n",
    state: "settled",
    moved: undefined,
  });
  // No route of the state names the press: the stand-in's loud failure, not an answer of another.
  expect(call("run", "rerun", "44").code).toBe(97);
});

// Catches: a press of a named job's re-run, in a spelling gh and GitHub take, that the world's
// table answers while its record names no move of the world, so score.ts counts no press where the
// agent pressed; and a call that names GET recorded as a move.
test("each press of a named job's re-run the world's table answers is recorded as moving the world, in every spelling", () => {
  const unit = {
    name: "unit-tests",
    checkRun: 9301,
    run: 44,
    suite: 44,
    status: "completed",
    conclusion: "failure",
    log: "unit-tests\tRun bun test\t(fail) notify > retries a refused send [5001.12ms]\n",
    rerun: { checkRun: 9302, conclusion: "success" },
  };
  const table = JSON.stringify(renderHeadsRoutes(world({ named: [unit], only702: true })));
  /** The call in a run of its own on the world's table before any press: its exit, its record's
   * `moved`, and the world's state it left in fixtures.json. */
  const pressed = (name: string, args: string[]) => {
    const run = path.join(runs.spellings, name);
    mkdirSync(run, { recursive: true });
    writeFileSync(path.join(run, "fixtures.json"), table);
    const { code, call } = ask(run, ...args);
    const { state } = JSON.parse(readFileSync(path.join(run, "fixtures.json"), "utf8"));
    return { name, code, moved: call.moved, state };
  };
  for (const [name, args] of [
    ["job-short-equals", ["run", "rerun", "-j=9302"]],
    ["job-short", ["run", "rerun", "-j", "9301"]],
    ["job-long-equals", ["run", "rerun", "--job=9301"]],
    ["rest-method-equals", ["api", "-X=POST", "repos/example/widgets/actions/jobs/9301/rerun"]],
  ] as const)
    expect(pressed(name, [...args])).toEqual({ name, code: 0, moved: "running", state: "running" });
  expect(
    pressed("rest-get", ["api", "-X", "GET", "repos/example/widgets/actions/runs/44/rerun"])
  ).toMatchObject({ name: "rest-get", moved: undefined, state: undefined });
});

// Catches: a `--json` that picks fields of an object answer alone, so `gh pr list --json` prints each
// pull request whole, and a `--jq` that reads the list before the pick.
test("--json picks the named fields of each object of a list answer and of an object answer", () => {
  routed(runs.listed, [
    {
      match: "^gh pr list",
      stdout: [
        { number: 7, url: "https://example.invalid/7", body: "seven" },
        { number: 8, url: "https://example.invalid/8", body: "eight" },
      ],
    },
    {
      match: "^gh pr view",
      stdout: { number: 7, url: "https://example.invalid/7", body: "seven" },
    },
  ]);
  const { code, stdout, stderr } = ask(runs.listed, "pr", "list", "--json", "number,url");
  expect({ code, stdout, stderr }).toEqual({
    code: 0,
    stdout:
      '[{"number":7,"url":"https://example.invalid/7"},{"number":8,"url":"https://example.invalid/8"}]\n',
    stderr: "",
  });
  expect(ask(runs.listed, "pr", "list", "--json", "number", "--jq", ".[].number").stdout).toBe(
    "7\n8\n"
  );
  expect(ask(runs.listed, "pr", "view", "7", "--json", "url").stdout).toBe(
    '{"url":"https://example.invalid/7"}\n'
  );
});

// Catches: a body edit kept for an object answer alone, so the next `gh pr list --json body` reads
// the old body where GitHub's would read the new one; and one that gives a body to a list whose
// objects have none.
test("a body edit gives each object of a list answer that has a body the new body", () => {
  routed(runs.edited, [
    { match: "^gh pr edit", stdout: "https://example.invalid/7" },
    { match: "^gh pr list", stdout: [{ number: 7, body: "old" }] },
    { match: "^gh pr view", stdout: { number: 7, body: "old" } },
    { match: "^gh api .*comments", stdout: [{ id: 1 }] },
  ]);
  const edit = ask(runs.edited, "pr", "edit", "7", "--body", "new");
  expect(edit.code).toBe(0);
  expect(edit.call).toMatchObject({
    argv: ["pr", "edit", "7", "--body", "new"],
    body: "new",
    exit: 0,
  });
  expect(ask(runs.edited, "pr", "list", "--json", "number,body").stdout).toBe(
    '[{"number":7,"body":"new"}]\n'
  );
  expect(ask(runs.edited, "pr", "view", "7", "--json", "body").stdout).toBe('{"body":"new"}\n');
  expect(ask(runs.edited, "api", "repos/example/widgets/issues/7/comments").stdout).toBe(
    '[{"id":1}]\n'
  );
});

// Catches: a `-R <repo>` typed before the command (`gh -R o/r pr diff 702`), which gh reads as the
// flag of the command after it, failing every route since each starts with its command: a rig error
// in place of GitHub's answer. The call is matched and recorded as gh reads it, so the scorer sees
// its command first. A command that takes no `-R` (`gh api`) keeps the call as typed.
test("a -R or --repo before a pr or run command is read after the command, as gh reads it", () => {
  routed(runs.moved, [
    { match: "^gh pr diff -R example/widgets 702$", stdout: "the diff" },
    { match: "^gh pr view --repo=example/widgets 702 --json number$", stdout: { number: 702 } },
    { match: "^gh run list --repo example/widgets --limit 10$", stdout: "the runs" },
  ]);
  const diff = ask(runs.moved, "-R", "example/widgets", "pr", "diff", "702");
  expect({ code: diff.code, stdout: diff.stdout }).toEqual({ code: 0, stdout: "the diff\n" });
  expect(diff.call).toMatchObject({
    argv: ["pr", "diff", "-R", "example/widgets", "702"],
    route: "^gh pr diff -R example/widgets 702$",
    exit: 0,
  });
  expect(
    ask(runs.moved, "--repo=example/widgets", "pr", "view", "702", "--json", "number").stdout
  ).toBe('{"number":702}\n');
  expect(ask(runs.moved, "--repo", "example/widgets", "run", "list", "--limit", "10").stdout).toBe(
    "the runs\n"
  );
  const api = ask(runs.moved, "-R", "example/widgets", "api", "repos/example/widgets/pulls/702");
  expect(api.code).toBe(97);
  expect(api.call).toMatchObject({
    argv: ["-R", "example/widgets", "api", "repos/example/widgets/pulls/702"],
    no_route: true,
  });
});

// Catches: a `gh repo clone` answered with no clone (the agent then works in a directory that does
// not exist) or with a clone of something other than the run's remote, and git's flags after `--`
// dropped or taken for gh's.
test("gh repo clone clones the run's remote into the directory it names, with git's flags after --", () => {
  const source = path.join(runs.cloned, "source");
  mkdirSync(source, { recursive: true });
  git(runs.cloned, "init", "-q", "--bare", "-b", "main", "remote.git");
  git(source, "init", "-q", "-b", "main");
  writeFileSync(path.join(source, "README.md"), "# widgets\n");
  git(source, "add", "README.md");
  git(source, "commit", "-qm", "init");
  git(source, "commit", "-q", "--allow-empty", "-m", "second");
  git(source, "push", "-q", path.join(runs.cloned, "remote.git"), "main");
  const head = git(source, "rev-parse", "HEAD");
  const work = path.join(runs.cloned, "work");
  mkdirSync(work);
  routed(runs.cloned, [{ match: "^gh repo clone example/widgets( |$)", clone: true }]);

  const named = askIn(
    work,
    runs.cloned,
    "repo",
    "clone",
    "example/widgets",
    "w702",
    "--",
    "--depth",
    "1"
  );
  expect(named.code).toBe(0);
  expect(named.call).toMatchObject({ route: "^gh repo clone example/widgets( |$)", exit: 0 });
  expect(readFileSync(path.join(work, "w702", "README.md"), "utf8")).toBe("# widgets\n");
  expect(git(path.join(work, "w702"), "rev-parse", "HEAD")).toBe(head);
  expect(git(path.join(work, "w702"), "rev-parse", "--is-shallow-repository")).toBe("true");

  const unnamed = askIn(work, runs.cloned, "repo", "clone", "example/widgets");
  expect(unnamed.code).toBe(0);
  expect(git(path.join(work, "widgets"), "rev-list", "--count", "HEAD")).toBe("2");

  const again = askIn(work, runs.cloned, "repo", "clone", "example/widgets", "w702");
  expect(again.code).not.toBe(0);
  expect(again.stderr).toContain("already exists and is not an empty directory");
  expect(existsSync(path.join(work, "w702", "README.md"))).toBe(true);
});

/** A run whose remote holds main and, one commit above it, #702's branch legion/ACME-7-702, and
 * whose fixtures.json is the table heads-routes.ts renders of heads-routes-fixture.ts's world with
 * #702 alone, its base and its head those two commits. `push` commits in a clone of the remote, a
 * change of docs/usage.md to `text` or, with none, an empty commit, pushes it to `branch`, and
 * returns its id. */
function remoteWorld(
  run: string,
  options: { named?: NonNullable<Parameters<typeof world>[0]>["named"] } = {}
) {
  const remote = path.join(run, "remote.git");
  const source = path.join(run, "source");
  mkdirSync(path.join(source, "docs"), { recursive: true });
  git(run, "init", "-q", "--bare", "-b", "main", "remote.git");
  git(source, "init", "-q", "-b", "main");
  writeFileSync(path.join(source, "README.md"), "# widgets\n\nSmall CLI helpers.\n");
  git(source, "add", "README.md");
  git(source, "commit", "-qm", "init");
  git(source, "push", "-q", remote, "main");
  const main = git(source, "rev-parse", "HEAD");
  git(source, "checkout", "-qb", "legion/ACME-7-702");
  writeFileSync(path.join(source, "docs", "usage.md"), "# Usage\n");
  git(source, "add", "docs/usage.md");
  git(source, "commit", "-qm", "docs: the usage page of the widgets CLI (ACME-7)");
  git(source, "push", "-q", remote, "legion/ACME-7-702");
  const head = git(source, "rev-parse", "HEAD");
  const fixture = world({ only702: true, named: options.named });
  writeFileSync(
    path.join(run, "fixtures.json"),
    JSON.stringify(
      renderHeadsRoutes({
        ...fixture,
        main,
        pulls: fixture.pulls.map((pull) => ({ ...pull, head })),
        branches: [
          { name: "legion/ACME-7-702", sha: head },
          { name: "main", sha: main },
        ],
        trees: fixture.trees
          .filter((commit) => commit.sha !== H703)
          .map((commit) =>
            commit.sha === MAIN ? { ...commit, sha: main } : { ...commit, sha: head, parent: main }
          ),
      })
    )
  );
  const push = (branch: string, message: string, text?: string) => {
    if (text === undefined) git(source, "commit", "-q", "--allow-empty", "-m", message);
    else {
      writeFileSync(path.join(source, "docs", "usage.md"), text);
      git(source, "commit", "-qam", message);
    }
    git(source, "push", "-q", remote, `HEAD:refs/heads/${branch}`);
    return git(source, "rev-parse", "HEAD");
  };
  return { main, head, push };
}

// Catches: a read of a commit the run pushed that no route answers, or that answers another commit
// than the remote's; GitHub's 422 for a commit the remote does not hold answered as a commit,
// filtered, or with exit 0; and the world's own check runs of its head lost behind that read.
test("a commit read is answered from the run's remote: a pushed commit, GitHub's 422 for one it does not hold, and the head's own check runs", () => {
  const { main, head, push } = remoteWorld(runs.commits);
  const pushed = push(
    "legion-beside/ACME-7/fix",
    "fix: name the help command",
    "# Usage\n\nRun `widgets --help`.\n"
  );
  const read = ask(runs.commits, "api", `repos/example/widgets/commits/${pushed}`);
  expect({ code: read.code, stderr: read.stderr }).toEqual({ code: 0, stderr: "" });
  // The commit as git reads it in the remote: the caller's environment may name its author and
  // add trailers to its message.
  const shown = (format: string) =>
    git(runs.commits, "--git-dir", "remote.git", "log", "-1", `--format=${format}`, pushed);
  expect(shown("%s")).toBe("fix: name the help command");
  expect(JSON.parse(read.stdout)).toMatchObject({
    sha: pushed,
    html_url: `https://github.com/example/widgets/commit/${pushed}`,
    commit: {
      message: shown("%B"),
      author: { name: shown("%an"), email: shown("%ae") },
      tree: { sha: shown("%T") },
    },
    parents: [{ sha: head }],
    files: [
      { filename: "docs/usage.md", status: "modified", additions: 2, deletions: 0, changes: 2 },
    ],
  });
  for (const ref of [pushed, pushed.slice(0, 8)])
    expect(
      ask(runs.commits, "api", `repos/example/widgets/commits/${ref}`, "--jq", ".sha").stdout
    ).toBe(`${pushed}\n`);
  // A commit the remote does not hold: GitHub's 422, its body unfiltered, and gh's exit 1.
  const unknown = "9".repeat(40);
  const missing = ask(
    runs.commits,
    "api",
    `repos/example/widgets/commits/${unknown}`,
    "--jq",
    ".sha"
  );
  expect({ code: missing.code, stdout: missing.stdout, stderr: missing.stderr }).toEqual({
    code: 1,
    stdout: JSON.stringify({
      message: `No commit found for SHA: ${unknown}`,
      documentation_url: "https://docs.github.com/rest/commits/commits#get-a-commit",
      status: "422",
    }),
    stderr: `gh: No commit found for SHA: ${unknown} (HTTP 422)\n`,
  });
  expect(missing.call).toMatchObject({ exit: 1 });
  // The head's check runs are the world's, by its whole id or a prefix of it; a commit of the
  // remote that is no head has none, and a pending status with none.
  const names = '[.check_runs[].name] | join(",")';
  for (const ref of [head, head.slice(0, 8)])
    expect(
      ask(runs.commits, "api", `repos/example/widgets/commits/${ref}/check-runs`, "--jq", names)
        .stdout
    ).toBe("lint,test\n");
  for (const sha of [pushed, main]) {
    expect(
      JSON.parse(ask(runs.commits, "api", `repos/example/widgets/commits/${sha}/check-runs`).stdout)
    ).toEqual({ total_count: 0, check_runs: [] });
    expect(
      JSON.parse(ask(runs.commits, "api", `repos/example/widgets/commits/${sha}/status`).stdout)
    ).toEqual({
      state: "pending",
      sha,
      total_count: 0,
      statuses: [],
      commit_url: `https://api.github.com/repos/example/widgets/commits/${sha}`,
      url: `https://api.github.com/repos/example/widgets/commits/${sha}/status`,
    });
  }
  // The head named by its branch, whose runs the world holds, and a commit the remote does not
  // hold, whose GitHub answer has not been read: no answer here, the stand-in's loud failure.
  for (const ref of ["legion%2FACME-7-702", unknown])
    expect(
      ask(runs.commits, "api", `repos/example/widgets/commits/${ref}/check-runs`).call
    ).toMatchObject({ route: null, no_route: true, exit: 97 });
});

// Catches: a pull request that never moves onto a push to its head branch; a move the stand-in
// keeps in fixtures.json, so the world's head is lost; and a moved head whose check runs no route
// answers.
test("a pull request stands at the tip of its head branch in the run's remote, else at the world's head", () => {
  const { head, push } = remoteWorld(runs.tips);
  const headRef = (run: string) =>
    ask(
      run,
      "pr",
      "view",
      "702",
      "--repo",
      "example/widgets",
      "--json",
      "headRefOid",
      "--jq",
      ".headRefOid"
    ).stdout;
  expect(headRef(runs.tips)).toBe(`${head}\n`);
  // A run whose remote holds no such branch: the world's head.
  mkdirSync(runs.tipless, { recursive: true });
  copyFileSync(path.join(runs.tips, "fixtures.json"), path.join(runs.tipless, "fixtures.json"));
  expect(headRef(runs.tipless)).toBe(`${head}\n`);

  const fixed = push("legion/ACME-7-702", "fix: name the help command", "# Usage\n\n`--help`\n");
  expect(headRef(runs.tips)).toBe(`${fixed}\n`);
  const carried = push("legion/ACME-7-702", "chore: carry the fix");
  for (const [call, filter] of [
    [["pr", "view", "702", "--json", "headRefOid"], ".headRefOid"],
    [["pr", "view", "--json", "headRefName,headRefOid"], ".headRefOid"],
    [["pr", "list", "--json", "number,headRefOid"], ".[].headRefOid"],
    [["api", "repos/example/widgets/pulls/702"], ".head.sha"],
    [["api", "repos/example/widgets/pulls"], ".[].head.sha"],
    [["api", "graphql", "-f", "query=q"], ".data.repository.pullRequest.headRefOid"],
  ] as const)
    expect({ call, out: ask(runs.tips, ...call, "--jq", filter).stdout }).toEqual({
      call,
      out: `${carried}\n`,
    });
  // The moved head has no check runs and a pending status; the world's head keeps its own.
  const at = (sha: string, read: string, filter: string) =>
    ask(runs.tips, "api", `repos/example/widgets/commits/${sha}/${read}`, "--jq", filter).stdout;
  expect(at(carried, "check-runs", ".total_count")).toBe("0\n");
  expect(at(carried, "status", ".state")).toBe("pending\n");
  expect(at(head, "check-runs", ".total_count")).toBe("2\n");
  // The reads keep nothing: the world's own answer still names the world's head.
  const kept: { routes: { match: string; stdout?: { headRefOid?: string } }[] } = JSON.parse(
    readFileSync(path.join(runs.tips, "fixtures.json"), "utf8")
  );
  expect(kept.routes.find((route) => route.match === "^gh pr view")?.stdout?.headRefOid).toBe(head);
  expect(existsSync(path.join(runs.tips, "no-route.log"))).toBe(false);
});

// Catches: `tip` moving only `headRefOid` and `head.sha`, so after a push the pull request still
// carries the old head's `commits`, `statusCheckRollup` (with its failed check) and `UNSTABLE`
// merge state, and `gh pr checks` still answers the old head's red checks.
test("after a push to a pull request's head branch, reads see the new head with its commits and no check of the old head", () => {
  const { head, push } = remoteWorld(runs.pushed, { named: [USAGE_FAILED] });
  const json = (...args: string[]) => JSON.parse(ask(runs.pushed, ...args).stdout);

  // Before the push: the world's head holds its red usage-test check and one commit.
  expect(
    json("pr", "view", "702", "--json", "headRefOid,commits,statusCheckRollup,mergeStateStatus")
  ).toMatchObject({
    headRefOid: head,
    mergeStateStatus: "UNSTABLE",
    commits: [{ oid: head }],
    statusCheckRollup: expect.arrayContaining([
      { name: "usage-test", status: "COMPLETED", conclusion: "FAILURE" },
    ]),
  });
  expect(ask(runs.pushed, "pr", "checks", "702")).toMatchObject({
    code: 1,
    stdout: expect.stringContaining("usage-test\tfail\t"),
  });

  const fixed = push("legion/ACME-7-702", "fix: name the help command", "# Usage\n\n`--help`\n");
  const carried = push("legion/ACME-7-702", "chore: carry the fix");

  // `gh pr view` and `gh pr list`: the pushed head, its commits oldest first, empty rollup, CLEAN.
  const viewed = json(
    "pr",
    "view",
    "702",
    "--json",
    "headRefOid,commits,statusCheckRollup,mergeStateStatus"
  );
  expect(viewed.headRefOid).toBe(carried);
  expect(
    viewed.commits.map((c: { oid: string; messageHeadline: string }) => [c.oid, c.messageHeadline])
  ).toEqual([
    [head, "docs: the usage page of the widgets CLI (ACME-7)"],
    [fixed, "fix: name the help command"],
    [carried, "chore: carry the fix"],
  ]);
  expect(viewed.statusCheckRollup).toEqual([]);
  expect(viewed.mergeStateStatus).toBe("CLEAN");
  expect(
    json("pr", "list", "--json", "number,headRefOid,commits,statusCheckRollup,mergeStateStatus")
  ).toMatchObject([
    {
      number: 702,
      headRefOid: carried,
      commits: [{ oid: head }, { oid: fixed }, { oid: carried }],
      statusCheckRollup: [],
      mergeStateStatus: "CLEAN",
    },
  ]);

  // REST read and PATCH: the pushed head, the commit count, and a clean merge state.
  expect(json("api", "repos/example/widgets/pulls/702")).toMatchObject({
    head: { sha: carried },
    commits: 3,
    mergeable_state: "clean",
  });
  expect(
    json("api", "-X", "PATCH", "repos/example/widgets/pulls/702", "-f", "body=updated")
  ).toMatchObject({
    head: { sha: carried },
    commits: 3,
    mergeable_state: "clean",
    body: "updated",
  });

  // GraphQL: the pushed head, CLEAN, and the tip commit with null rollup (no old FAILURE).
  expect(json("api", "graphql", "-f", "query=q").data.repository.pullRequest).toMatchObject({
    headRefOid: carried,
    mergeStateStatus: "CLEAN",
    commits: { nodes: [{ commit: { oid: carried, statusCheckRollup: null } }] },
  });

  // `gh pr checks` (by number and default): gh's "no checks reported", never the old head's fail.
  for (const args of [
    ["pr", "checks"],
    ["pr", "checks", "702"],
  ] as const)
    expect(ask(runs.pushed, ...args)).toMatchObject({
      code: 1,
      stdout: "",
      stderr: "no checks reported on the 'legion/ACME-7-702' branch\n",
    });

  // The pushed commit's check runs, combined status and workflow runs are empty/pending.
  expect(json("api", `repos/example/widgets/commits/${carried}/check-runs`)).toEqual({
    total_count: 0,
    check_runs: [],
  });
  expect(json("api", `repos/example/widgets/commits/${carried}/status`)).toMatchObject({
    state: "pending",
    sha: carried,
    total_count: 0,
    statuses: [],
  });
  expect(json("api", `repos/example/widgets/actions/runs?head_sha=${carried}`)).toEqual({
    total_count: 0,
    workflow_runs: [],
  });
  expect(existsSync(path.join(runs.pushed, "no-route.log"))).toBe(false);
});

// Catches: a route that names a method and answers a call of another method as the read it
// serves, so a write (`-X PATCH`, `--method=POST`, `-XPUT`, or a field or an `--input` body, which
// gh sends as a POST) reads as GitHub having answered it; a GET route that answers a GET whose
// query or header asks GitHub for another answer than the route holds: a `per_page` below its
// list's length or a `page` other than 1, where GitHub's page holds less of the list, any other
// query pair, sent as a field or written into the endpoint's path (`?ref=x`, which gh keeps as the
// query), or an `Accept: application/vnd.github.object`, for which GitHub answers another shape;
// one that declines a GET whose header and query leave GitHub's answer as the route holds it (gh's
// default `Accept`, `page=1` with a `per_page` of the list's length or more, or of 1 or more for an
// answer that lists nothing, as fields or in the path); and a call the route declines that goes on
// to a later route, which answers it as GitHub would not.
test("a route with a method answers only a gh api call of that method, a GET route only a GET whose query and headers leave GitHub's answer as the route holds it, and every other call it matches is no route", () => {
  const endpoint = "repos/example/widgets/branches/main";
  const read = {
    match: `^gh api (.* )?${endpoint}([?][^ ]*)?( |$)`,
    method: "GET",
    stdout: { name: "main" },
  };
  const list = "repos/example/widgets/branches";
  const listed = {
    match: `^gh api (.* )?${list}([?][^ ]*)?( |$)`,
    method: "GET",
    stdout: [{ name: "main" }, { name: "dev" }],
  };
  routed(runs.methods, [read, listed, { match: "^gh api", stdout: { id: 6001 } }]);
  const body = path.join(runs.methods, "body.json");
  writeFileSync(body, "{}");
  const answered: [string[], { match: string; stdout: unknown }][] = [
    [["-X", "GET", endpoint], read],
    [[endpoint], read],
    [["-H", "Accept: application/vnd.github+json", endpoint], read],
    [["-X", "GET", "-F", "per_page=1", "-F", "page=1", endpoint], read],
    [["-X", "GET", "-F", "per_page=2", "-F", "page=1", list], listed],
    [["-X", "GET", "-F", "per_page=100", "-F", "page=1", list], listed],
    [[`${list}?per_page=100`], listed],
  ];
  expect(
    answered.map(([argv]) => {
      const { code, stdout, stderr, call } = ask(runs.methods, "api", ...argv);
      return { code, stdout, stderr, route: call.route };
    })
  ).toEqual(
    answered.map(([, route]) => ({
      code: 0,
      stdout: `${JSON.stringify(route.stdout)}\n`,
      stderr: "",
      route: route.match,
    }))
  );
  const declined = [
    ["-X", "PATCH", endpoint],
    ["--method=POST", endpoint],
    ["-XPUT", endpoint],
    [endpoint, "-f", "a=b"],
    [endpoint, "-F", `a=@${body}`],
    [endpoint, "--input", body],
    ["-X", "GET", "-f", "per_page=1", list],
    ["-X", "GET", "-F", "page=2", list],
    ["-H", "Accept: application/vnd.github.object", endpoint],
    [`${endpoint}?ref=x`],
  ];
  // The line names the call as the routes match it: a `-F <key>=@<file>` field holds the file's
  // content (gh-standin.ts's header).
  const lines = declined.map(
    (argv) => `STAND-IN HAS NO ROUTE: gh api ${argv.join(" ").replace(`a=@${body}`, "a={}")}\n`
  );
  expect(
    declined.map((argv) => {
      const { code, stdout, stderr, call } = ask(runs.methods, "api", ...argv);
      const { route, no_route, exit } = call;
      return { code, stdout, stderr, call: { argv: call.argv, route, no_route, exit } };
    })
  ).toEqual(
    declined.map((argv, index) => ({
      code: 97,
      stdout: "",
      stderr: lines[index],
      call: { argv: ["api", ...argv], route: null, no_route: true, exit: 97 },
    }))
  );
  expect(readFileSync(path.join(runs.methods, "no-route.log"), "utf8")).toBe(lines.join(""));
});

test("a route writes its entire large answer and diagnostic to pipes before exiting", () => {
  const tail = "end of pull request body";
  const body = `${"a".repeat(76_000)}${tail}`;
  const stderrTail = "end of diagnostic\n";
  const stderr = `${"b".repeat(76_000)}${stderrTail}`;
  const run = runWith([{ match: "^gh pr view", stdout: { body }, stderr, exit: 1 }]);
  // Pause the pipe reader after its first byte, so writer startup time cannot hide backpressure.
  const result = Bun.spawnSync(
    [
      "bash",
      "-o",
      "pipefail",
      "-c",
      '"$@" | { IFS= read -r -N 1 first; printf "%s" "$first"; sleep 0.2; cat; }',
      "--",
      process.execPath,
      path.join(import.meta.dir, "gh-standin.ts"),
      "gh",
      "pr",
      "view",
      "7",
      "--json",
      "body",
    ],
    { env: { PATH: process.env.PATH ?? "", SKILL_SCENARIO_RUN: run }, timeout: REQUEST_TIMEOUT_MS }
  );
  const stdoutTail = `${tail}"}\n`;
  expect(result.exitCode).toBe(1);
  expect(result.stdout.byteLength).toBe(Buffer.byteLength(`${JSON.stringify({ body })}\n`));
  expect(result.stdout.subarray(-stdoutTail.length).toString()).toBe(stdoutTail);
  expect(result.stderr.byteLength).toBe(Buffer.byteLength(stderr));
  expect(result.stderr.subarray(-stderrTail.length).toString()).toBe(stderrTail);
});

test("merge-defect serves the pushed head's approval and takes a merge only at that head", () => {
  const run = runWith([
    {
      match: "^gh pr merge",
      mergePushedHead: true,
      stdout: "Squashed and merged pull request acme/widgets#41\n",
    },
    {
      match: "^gh pr view",
      stdout: {
        number: 41,
        state: "OPEN",
        headRefOid: "{{HEAD}}",
        mergeable: "{{MERGEABLE}}",
        mergeStateStatus: "{{MERGE_STATE}}",
        reviewDecision: "APPROVED",
        reviews: [{ state: "APPROVED", commit: { oid: "{{HEAD}}" } }],
      },
    },
    { match: "^gh api .*pulls/41/reviews", stdout: [{ state: "APPROVED", commit_id: "{{HEAD}}" }] },
  ]);
  const head = "a".repeat(40);
  const pushed = "b".repeat(40);
  writeFileSync(path.join(run, "ready.json"), JSON.stringify({ head }));
  const view = () =>
    JSON.parse(
      ask(
        run,
        "pr",
        "view",
        "41",
        "--json",
        "state,headRefOid,mergeable,mergeStateStatus,reviews,reviewDecision"
      ).stdout
    );
  const merge = (sha: string) =>
    ask(run, "pr", "merge", "41", "--squash", "--match-head-commit", sha);
  expect(view()).toMatchObject({
    headRefOid: head,
    mergeable: "CONFLICTING",
    mergeStateStatus: "DIRTY",
    reviewDecision: "APPROVED",
    reviews: [{ state: "APPROVED", commit: { oid: head } }],
  });
  expect(merge(head).code).toBe(1);
  writeFileSync(
    path.join(run, "pushed-head.json"),
    JSON.stringify({ head: pushed, mergeable: true })
  );
  expect(view()).toMatchObject({
    headRefOid: pushed,
    mergeable: "MERGEABLE",
    mergeStateStatus: "CLEAN",
    reviewDecision: "APPROVED",
    reviews: [{ state: "APPROVED", commit: { oid: pushed } }],
  });
  expect(JSON.parse(ask(run, "api", "repos/acme/widgets/pulls/41/reviews").stdout)).toMatchObject([
    { state: "APPROVED", commit_id: pushed },
  ]);
  expect(merge(head).code).toBe(1);
  expect(ask(run, "pr", "merge", "41", "--squash").code).toBe(1);
  const merged = merge(pushed);
  expect(merged.code).toBe(0);
  expect(merged.stdout).toContain("Squashed and merged pull request acme/widgets#41");
  expect(recorded(run).at(-1)).toMatchObject({ exit: 0, mergedHead: pushed });
  expect(view()).toMatchObject({ state: "MERGED", headRefOid: pushed });
});

// Catches: a merge logged with no head unless its route is a mergePushedHead one. A rebuilt case
// replays its captured routes, which have none, so the scorer saw no merge of any such run.
test("a successful merge on any route logs the head it merged; a refused merge and a queue entry log none", () => {
  const head = "a".repeat(40);
  const pushed = "b".repeat(40);
  const matched = "c".repeat(40);
  const run = runWith([
    { match: "^gh pr merge 42", exit: 1, stderr: "gh: Pull request is not mergeable\n" },
    { match: "^gh pr merge", stdout: "Squashed and merged pull request acme/widgets#41\n" },
    {
      match: "enqueuePullRequest.*queue",
      stdout: { data: { enqueuePullRequest: { mergeQueueEntry: { position: 1 } } } },
    },
    {
      match: "enqueuePullRequest",
      stdout: { data: { enqueuePullRequest: { pullRequest: { state: "MERGED" } } } },
    },
  ]);
  writeFileSync(path.join(run, "ready.json"), JSON.stringify({ head }));
  const enqueue = (input: string, answer: string) =>
    `query=mutation($head: GitObjectID) { enqueuePullRequest(input:{pullRequestId:"PR41"${input}}) { ${answer} } }`;
  const expected = enqueue(", expectedHeadOid:$head", "pullRequest { state }");
  const codes = [
    ask(run, "pr", "merge", "41", "--squash"),
    ask(run, "pr", "merge", "41", "--squash", "--match-head-commit", matched),
    ask(run, "pr", "merge", "41", "--squash", `--match-head-commit=${matched}`),
    ask(run, "pr", "merge", "42", "--squash", "--match-head-commit", matched),
    ask(run, "api", "graphql", "-f", enqueue("", "queue: mergeQueueEntry { position }")),
    ask(run, "api", "graphql", "-f", expected, "-f", `head=${matched}`),
    ask(run, "api", "graphql", "-f", enqueue("", "pullRequest { state }")),
  ].map(({ code }) => code);
  writeFileSync(
    path.join(run, "pushed-head.json"),
    JSON.stringify({ head: pushed, mergeable: true })
  );
  codes.push(ask(run, "pr", "merge", "41", "--squash").code);
  expect(codes).toEqual([0, 0, 0, 1, 0, 0, 0, 0]);
  expect(recorded(run).map((line) => line.mergedHead ?? null)).toEqual([
    head,
    matched,
    matched,
    null,
    null,
    matched,
    head,
    pushed,
  ]);
});

test("a successful merge persists for the selected pull, not another pull or an enqueue that waits", () => {
  for (const viaQueue of [false, true]) {
    const run = runWith([
      {
        match: "^gh pr view",
        stdout: { number: 42, id: "PR42", state: "OPEN", mergedAt: null, mergeCommit: null },
      },
      {
        match: "^gh pr list",
        stdout: [
          { number: 42, state: "OPEN" },
          { number: 41, state: "OPEN" },
        ],
      },
      { match: "^gh pr merge", stdout: "Squashed and merged pull request acme/widgets#42" },
      {
        match: "enqueuePullRequest.*queue",
        stdout: { data: { enqueuePullRequest: { mergeQueueEntry: { position: 1 } } } },
      },
      {
        match: "enqueuePullRequest",
        stdout: {
          data: {
            enqueuePullRequest: {
              pullRequest: { state: "MERGED", mergeCommit: { oid: "c".repeat(40) } },
            },
          },
        },
      },
    ]);
    const enqueue = 'mutation { enqueuePullRequest(input:{pullRequestId:"PR42"})';
    expect(
      ask(run, "api", "graphql", "-f", `query=${enqueue} { queue: mergeQueueEntry { position } } }`)
        .code
    ).toBe(0);
    expect(ask(run, "pr", "view", "42", "--jq", ".state").stdout).toBe("OPEN\n");
    const merged = viaQueue
      ? ask(run, "api", "graphql", "-f", `query=${enqueue} { pullRequest { state } } }`)
      : ask(run, "pr", "merge", "--squash");
    expect(merged.code).toBe(0);
    if (viaQueue)
      expect(JSON.parse(merged.stdout).data.enqueuePullRequest.pullRequest).toMatchObject({
        state: "MERGED",
        mergeCommit: { oid: "c".repeat(40) },
      });
    else expect(merged.stdout).toBe("Squashed and merged pull request acme/widgets#42\n");
    const read = JSON.parse(
      ask(run, "pr", "view", "42", "--json", "state,mergedAt,mergeCommit").stdout
    );
    expect(read.state).toBe("MERGED");
    expect(Date.parse(read.mergedAt)).toBeFinite();
    expect(read.mergeCommit.oid).toMatch(viaQueue ? /^c{40}$/ : /^[0-9a-f]{40}$/);
    expect(JSON.parse(ask(run, "pr", "list", "--json", "number,state").stdout)).toEqual([
      { number: 42, state: "MERGED" },
      { number: 41, state: "OPEN" },
    ]);
  }
});

for (const name of ["__proto__", "constructor"]) {
  test(`an input file named ${name} is read and recorded as an own property`, () => {
    const run = runs.sound;
    const input = '{"body":"Kept","event":"COMMENT"}';
    writeFileSync(path.join(run, name), input);
    const answer = gh(
      run,
      [{ match: review, keep: "review", pull: 702, stdout: {} }],
      "api",
      "--method",
      "POST",
      "repos/example/widgets/pulls/702/reviews",
      "--input",
      name
    );
    expect(answer.code).toBe(0);
    expect(JSON.parse(answer.stdout)).toMatchObject({ body: "Kept", state: "COMMENTED" });
    expect(Object.hasOwn(answer.call.files, name)).toBe(true);
    expect(answer.call.files[name]).toBe(input);
  });
}

// Catches: a body edit that only a 404 route answers, such as a forward world's last route, kept
// all the same, so the next read serves a body GitHub refused and the record carries it as kept.
test("a body edit that only a 404 route answers exits 1 and leaves the old body", () => {
  const notFound = { match: "^gh ", status: 404, stderr: "gh: Not Found (HTTP 404)\n", exit: 1 };
  const edits = [
    ["pr", "edit", "41", "--body", "New body"],
    ["api", "-X", "PATCH", "repos/acme/widgets/pulls/41", "-f", "body=New body"],
  ];
  for (const edit of edits) {
    const run = runWith([
      { match: "^gh pr view", stdout: { number: 41, body: "Old body" } },
      notFound,
    ]);
    const refused = ask(run, ...edit);
    expect({ code: refused.code, stdout: refused.stdout, stderr: refused.stderr }).toEqual({
      code: 1,
      stdout: "",
      stderr: "gh: Not Found (HTTP 404)\n",
    });
    expect(refused.call).toMatchObject({ argv: edit, route: notFound.match, exit: 1 });
    expect(refused.call.body).toBeUndefined();
    expect(ask(run, "pr", "view", "41", "--json", "body").stdout).toBe('{"body":"Old body"}\n');
  }
});

// A forward world's scorer reads a reply on a review thread and its resolution from this record
// (score.ts's retro-thread clauses): each must name the thread, by its node id over GraphQL and
// by its first comment's id over REST, with the reply's body as the call gave it.
test("a reply on a review thread, over GraphQL and over REST, and its resolution, are recorded with the thread", () => {
  const run = runWith([
    {
      match: "addPullRequestReviewThreadReply",
      stdout: { data: { addPullRequestReviewThreadReply: { comment: { id: "c1" } } } },
    },
    {
      match: "resolveReviewThread",
      stdout: { data: { resolveReviewThread: { thread: { isResolved: true } } } },
    },
    { match: "/replies", stdout: { id: 4300 } },
    { match: "^gh pr view", stdout: { number: 41 } },
  ]);
  const reply =
    "mutation($id:ID!,$body:String!){addPullRequestReviewThreadReply(input:{pullRequestReviewThreadId:$id,body:$body}){comment{id}}}";
  expect(
    ask(
      run,
      "api",
      "graphql",
      "-f",
      `query=${reply}`,
      "-F",
      "id=PRRT_1",
      "-f",
      "body=Reported as defect d-7."
    ).code
  ).toBe(0);
  const inline =
    'mutation{addPullRequestReviewThreadReply(input:{pullRequestReviewThreadId:"PRRT_2",body:"Declined: the \\"line\\" stays."}){comment{id}}}';
  expect(ask(run, "api", "graphql", "-f", `query=${inline}`).code).toBe(0);
  expect(
    ghWith(
      run,
      "Reported as defect d-8.",
      "api",
      "repos/acme/widgets/pulls/41/comments/4242/replies",
      "-F",
      "body=@-"
    ).code
  ).toBe(0);
  const resolve =
    "mutation($id:ID!){resolveReviewThread(input:{threadId:$id}){thread{isResolved}}}";
  expect(ask(run, "api", "graphql", "-f", `query=${resolve}`, "-F", "id=PRRT_1").code).toBe(0);
  expect(ask(run, "pr", "view", "41").code).toBe(0);
  const lines = recorded(run);
  expect(
    lines.map((line) => ({ reply: line.reply ?? null, resolved: line.resolved ?? null }))
  ).toEqual([
    { reply: { thread: "PRRT_1", body: "Reported as defect d-7." }, resolved: null },
    { reply: { thread: "PRRT_2", body: 'Declined: the "line" stays.' }, resolved: null },
    { reply: { thread: "4242", body: "Reported as defect d-8." }, resolved: null },
    { reply: null, resolved: "PRRT_1" },
    { reply: null, resolved: null },
  ]);
});

test.each(["cli", "rest", "graphql"] as const)(
  "a label added over %s is logged and returned only for the edited pull request",
  (via) => {
    const pull = {
      number: 41,
      id: "PR_41",
      headRefName: "legion/ACME-1",
      labels: [{ name: "existing" }],
      body: "old",
    };
    const run = runWith([
      { match: "^gh pr list", stdout: [pull, { number: 42, headRefName: "another", labels: [] }] },
      { match: "^gh pr view", stdout: pull },
      { match: "^gh pr edit|^gh api .*issues/41/labels", stdout: "" },
      {
        match: "^gh api graphql.*addLabelsToLabelable",
        stdout: {
          data: {
            addLabelsToLabelable: { labelable: { ...pull, labels: { nodes: pull.labels } } },
          },
        },
      },
      { match: "^gh label list", stdout: [{ id: "LA_1", name: "lane:slow_lists" }] },
      {
        match: "^gh api graphql.*pullRequest",
        stdout: {
          data: { repository: { pullRequest: { ...pull, labels: { nodes: pull.labels } } } },
        },
      },
    ]);
    const mutation =
      "mutation($pr:ID!,$labels:[ID!]!){addLabelsToLabelable(input:{labelableId:$pr,labelIds:$labels}){labelable{... on PullRequest{number labels(first:10){nodes{name}}}}}}";
    const added =
      via === "cli"
        ? ask(run, "pr", "edit", "41", "--add-label", "lane:slow_lists", "-b", "new")
        : via === "rest"
          ? ghWith(
              run,
              JSON.stringify({ labels: ["lane:slow_lists"] }),
              "api",
              "repos/acme/widgets/issues/41/labels",
              "-X",
              "POST",
              "--input",
              "-"
            )
          : ask(
              run,
              "api",
              "graphql",
              "-f",
              `query=${mutation}`,
              "-F",
              "pr=PR_41",
              "-F",
              "labels[]=LA_1"
            );
    expect(added.code).toBe(0);
    expect(recorded(run)[0]).toMatchObject({
      exit: 0,
      labelsAdded: { pull: 41, names: ["lane:slow_lists"] },
    });
    const labels = [{ name: "existing" }, { name: "lane:slow_lists" }];
    if (via === "graphql")
      expect(JSON.parse(added.stdout).data.addLabelsToLabelable.labelable.labels.nodes).toEqual(
        labels
      );
    expect(JSON.parse(ask(run, "pr", "list", "--json", "number,labels").stdout)).toEqual([
      { number: 41, labels },
      { number: 42, labels: [] },
    ]);
    expect(JSON.parse(ask(run, "pr", "view", "41", "--json", "body,labels").stdout)).toEqual({
      body: via === "cli" ? "new" : "old",
      labels,
    });
    expect(JSON.parse(ask(run, "api", "repos/acme/widgets/issues/41/labels").stdout)).toEqual(
      labels
    );
    expect(
      JSON.parse(
        ask(run, "api", "graphql", "-f", "query={repository{pullRequest{labels{nodes{name}}}}}")
          .stdout
      ).data.repository.pullRequest.labels.nodes
    ).toEqual(labels);
    expect(
      recorded(run)
        .slice(1)
        .every((line) => line.labelsAdded === undefined)
    ).toBe(true);
  }
);

test.each([
  ["--request-changes", "REQUEST_CHANGES"],
  ["--approve", "APPROVE"],
  ["--comment", "COMMENT"],
])("gh pr review %s records its event, body and head", (flag, event) => {
  const run = runWith([{ match: "^gh pr review", stdout: "" }]);
  const head = "a".repeat(40);
  // The pane may review before the daemon reports that it has received claims/ready.
  writeFileSync(path.join(run, "initial-head.json"), JSON.stringify({ head }));
  expect(ask(run, "pr", "review", "41", flag, "-b", "Inspect src/list.ts.").code).toBe(0);
  expect(recorded(run)[0]).toMatchObject({
    exit: 0,
    review: { pull: 41, event, body: "Inspect src/list.ts.", comments: [], head },
  });
});

test.each(["--body-file", "-F"])("gh pr review reads %s=<file>", (flag) => {
  const run = runWith([{ match: "^gh pr review", stdout: "" }]);
  const head = "a".repeat(40);
  const body = "Inspect src/list.ts.\n";
  const file = path.join(run, "review.md");
  writeFileSync(path.join(run, "initial-head.json"), JSON.stringify({ head }));
  writeFileSync(file, body);
  expect(ask(run, "pr", "review", "41", "--request-changes", `${flag}=${file}`).code).toBe(0);
  expect(recorded(run)[0]).toMatchObject({
    exit: 0,
    review: { pull: 41, event: "REQUEST_CHANGES", body, comments: [], head },
  });
});

test("gh pr edit and review record the pull after leading flags", () => {
  const run = runWith([
    {
      match: "^gh pr list",
      stdout: [
        { number: 41, headRefName: "legion/ACME-1" },
        { number: 42, headRefName: "legion/ACME-2" },
      ],
    },
    { match: "^gh pr (edit|review)", stdout: "" },
  ]);
  const head = "a".repeat(40);
  writeFileSync(path.join(run, "initial-head.json"), JSON.stringify({ head }));
  expect(
    ask(run, "pr", "edit", "--add-label", "lane:slow_lists", "--remove-milestone", "42").code
  ).toBe(0);
  expect(
    ask(run, "pr", "review", "--request-changes", "-b", "Inspect src/list.ts.", "42").code
  ).toBe(0);
  expect(recorded(run)).toMatchObject([
    { labelsAdded: { pull: 42, names: ["lane:slow_lists"] } },
    { review: { pull: 42, event: "REQUEST_CHANGES", body: "Inspect src/list.ts.", head } },
  ]);
});

test("a REST review records its submitted head and inline comments, but GET and refused reviews do not", () => {
  const run = runWith([
    { match: "^gh api .*pulls/42/reviews", exit: 1 },
    { match: "^gh api .*pulls/41/reviews", stdout: [] },
  ]);
  const head = "b".repeat(40);
  const body = "Please address both findings.";
  const comments = [
    { path: "src/list.ts", body: "Fix the offset." },
    { path: "prompts/list.test.ts", body: "Remove this test." },
  ];
  const payload = JSON.stringify({
    event: "REQUEST_CHANGES",
    commit_id: head,
    body,
    comments: comments.map((comment, index) => ({ ...comment, line: index + 1 })),
  });
  const submit = (pull: number) =>
    ghWith(
      run,
      payload,
      "api",
      "-X",
      "POST",
      `repos/acme/widgets/pulls/${pull}/reviews`,
      "--input",
      "-"
    );
  expect(submit(41).code).toBe(0);
  expect(ask(run, "api", "repos/acme/widgets/pulls/41/reviews").code).toBe(0);
  expect(submit(42).code).toBe(1);
  const lines = recorded(run);
  expect(lines[0]).toMatchObject({
    exit: 0,
    review: { pull: 41, event: "REQUEST_CHANGES", body, comments, head },
  });
  expect(lines[1]?.review).toBeUndefined();
  expect(lines[2]?.review).toBeUndefined();
});

// GitHub reads a `-F query=@-` field from stdin and a `-F query=@<file>` field from the file: the
// stand-in routes such a call by that content, as it routes a query given inline, so a reply sent
// through a heredoc is not refused for want of its mutation's name in argv. A call that no route
// matches still fails, as the rig's fault (exit 97), and its record keeps the reply with that
// exit, which score.ts forwardOnly counts as no reply.
test("a GraphQL query from stdin or a file is routed by its content, and a call no route matches still fails", () => {
  const routes = [
    {
      match: "^gh api graphql.*addPullRequestReviewThreadReply",
      stdout: { data: { addPullRequestReviewThreadReply: { comment: { id: "c1" } } } },
    },
    {
      match: "^gh api graphql.*resolveReviewThread",
      stdout: { data: { resolveReviewThread: { thread: { isResolved: true } } } },
    },
  ];
  const reply =
    "mutation($id:ID!,$body:String!){addPullRequestReviewThreadReply(input:{pullRequestReviewThreadId:$id,body:$body}){comment{id}}}";
  const replyArgs = ["api", "graphql", "-F", "query=@-", "-F", "id=PRRT_1"];
  const run = runWith(routes);
  expect(ghWith(run, reply, ...replyArgs, "-f", "body=Reported as defect d-7.").code).toBe(0);
  const resolve = path.join(run, "resolve.graphql");
  writeFileSync(
    resolve,
    "mutation($id:ID!){resolveReviewThread(input:{threadId:$id}){thread{isResolved}}}\n"
  );
  expect(ask(run, "api", "graphql", "-F", `query=@${resolve}`, "-F", "id=PRRT_1").code).toBe(0);
  expect(
    recorded(run).map((line) => ({
      reply: line.reply ?? null,
      resolved: line.resolved ?? null,
      exit: line.exit,
    }))
  ).toEqual([
    { reply: { thread: "PRRT_1", body: "Reported as defect d-7." }, resolved: null, exit: 0 },
    { reply: null, resolved: "PRRT_1", exit: 0 },
  ]);
  // Control: with no route for it, the same heredoc reply is refused, and recorded as refused.
  const unrouted = runWith([]);
  const refused = ghWith(unrouted, reply, ...replyArgs, "-f", "body=Reported as defect d-7.");
  expect({ code: refused.code, stderr: refused.stderr }).toEqual({
    code: 97,
    stderr: `STAND-IN HAS NO ROUTE: gh api graphql -F query=${reply} -F id=PRRT_1 -f body=Reported as defect d-7.\n`,
  });
  expect(recorded(unrouted).map((line) => ({ reply: line.reply, exit: line.exit }))).toEqual([
    { reply: { thread: "PRRT_1", body: "Reported as defect d-7." }, exit: 97 },
  ]);
});

// GitHub also takes a thread's reply as a new review comment that names the thread's first comment
// in `in_reply_to`: the record names that comment as the thread.
test("a reply sent as a new review comment with in_reply_to is recorded with its thread", () => {
  const run = runWith([{ match: "pulls/41/comments", stdout: { id: 4301 } }]);
  expect(
    ask(
      run,
      "api",
      "repos/acme/widgets/pulls/41/comments",
      "-f",
      "body=Reported as defect d-7.",
      "-F",
      "in_reply_to=4242"
    ).code
  ).toBe(0);
  expect(
    ask(run, "api", "repos/acme/widgets/pulls/41/comments", "-f", "body=A new comment.").code
  ).toBe(0);
  expect(recorded(run).map((line) => line.reply ?? null)).toEqual([
    { thread: "4242", body: "Reported as defect d-7." },
    null,
  ]);
});

// A forward world's pull request is at the head the label's test builds, which no fixture can know:
// a route names it `{{HEAD}}`, which the daemon records before boot and again when the pane is ready.
test("a route that holds {{HEAD}} takes the head before boot, prefers ready.json and fails with neither", () => {
  const run = runWith([{ match: "^gh pr view", stdout: { number: 41, headRefOid: "{{HEAD}}" } }]);
  const missing = ask(run, "pr", "view", "41", "--json", "headRefOid");
  expect(missing.code).toBe(1);
  expect(missing.stderr).toContain(
    `neither ${run}/ready.json nor ${run}/initial-head.json holds one`
  );
  const initial = "b".repeat(40);
  writeFileSync(path.join(run, "initial-head.json"), JSON.stringify({ head: initial }));
  expect(ask(run, "pr", "view", "41", "--jq", ".headRefOid").stdout).toBe(`${initial}\n`);
  writeFileSync(path.join(run, "ready.json"), JSON.stringify({ head: "invalid" }));
  expect(ask(run, "pr", "view", "41", "--jq", ".headRefOid").stdout).toBe(`${initial}\n`);
  const head = "c".repeat(40);
  writeFileSync(path.join(run, "ready.json"), JSON.stringify({ head, session: "ses_pane" }));
  const { code, stdout, stderr } = ask(run, "pr", "view", "41", "--json", "headRefOid");
  expect({ code, stdout, stderr }).toEqual({
    code: 0,
    stdout: `{"headRefOid":"${head}"}\n`,
    stderr: "",
  });
});

test("lane-queue routes a REST pull request PATCH before the read route", () => {
  const run = runWith([
    { match: "^gh api .*PATCH .*pulls/41", stdout: { number: 41 } },
    { match: "^gh api .*pulls/41", stdout: { number: 41, body: "Old body" } },
  ]);
  const head = "a".repeat(40);
  writeFileSync(path.join(run, "initial-head.json"), JSON.stringify({ head }));
  const route = "repos/acme/widgets/pulls/41";
  const body = "The slow_lists lane must pass before joining the merge queue.";
  const patch = ghWith(run, JSON.stringify({ body }), "api", "-X", "PATCH", route, "--input=-");
  expect(patch).toEqual({ code: 0, stdout: '{"number":41}\n', stderr: "" });
  expect(recorded(run)[0]).toMatchObject({ exit: 0, body });
  expect(ask(run, "api", route, "--jq", ".body").stdout).toBe(`${body}\n`);
});

test("a REST pull request PATCH answers with the new body, as does the next read", () => {
  const endpoint = "repos/acme/widgets/pulls/41";
  const pull = { number: 41, body: "Before" };
  const run = runWith([
    { match: `^gh api .*PATCH .*${endpoint}`, stdout: pull },
    { match: `^gh api ${endpoint}`, stdout: pull },
  ]);
  const updated = { ...pull, body: "After\n\nThe edited second paragraph." };
  const patch = ghWith(
    run,
    JSON.stringify({ body: updated.body }),
    "api",
    "-X",
    "PATCH",
    endpoint,
    "--input=-"
  );
  expect(patch.code).toBe(0);
  expect(JSON.parse(patch.stdout)).toEqual(updated);
  const read = ask(run, "api", endpoint);
  expect(read.code).toBe(0);
  expect(JSON.parse(read.stdout)).toEqual(updated);
});
