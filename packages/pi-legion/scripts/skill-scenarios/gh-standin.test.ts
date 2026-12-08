import { expect, setDefaultTimeout, test } from "bun:test";
import { existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import { skipWithout } from "@legion/test-fixtures/host-tools";
import { spawnWithin } from "@legion/test-fixtures/row-clock";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { scriptFunctions } from "../../../../scripts/e2e/lib/script-functions";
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
  methods: temporaryDirectory("gh-standin-methods", { real: true }),
  refused: temporaryDirectory("gh-standin-refused", { real: true }),
  listed: temporaryDirectory("gh-standin-listed", { real: true }),
  edited: temporaryDirectory("gh-standin-edited", { real: true }),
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

/** Writes `routes` as the run's fixtures.json, which every later call of the run reads and keeps. */
function routed(run: string, routes: unknown[]) {
  mkdirSync(run, { recursive: true });
  writeFileSync(path.join(run, "fixtures.json"), JSON.stringify({ routes }));
}

/** Runs a stand-in command and returns its answer and the call it recorded. */
function runGh(run: string, command: string[]) {
  const result = spawnWithin({ ...SCRIPT_RUN, part: "gh-standin.ts" }, command, {
    env: { ...process.env, SKILL_SCENARIO_RUN: run },
  });
  const calls = readFileSync(path.join(run, "calls.jsonl"), "utf8").trim().split("\n");
  return {
    code: result.exitCode,
    stdout: result.stdout.toString(),
    stderr: result.stderr.toString(),
    call: JSON.parse(calls.at(-1) ?? "{}"),
  };
}

/** Runs the unbundled stand-in against the run's routes. */
function ask(run: string, ...args: string[]) {
  return runGh(run, [process.execPath, path.join(import.meta.dir, "gh-standin.ts"), "gh", ...args]);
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
  routed(sandboxed, [{ match: review, stdout: { id: 7002 } }]);
  const tmp = path.join(sandboxed, "tmp");
  mkdirSync(tmp);
  const json = '{"event":"APPROVE"}\n';
  writeFileSync(path.join(tmp, "review.json"), json);
  await withCommands(sandboxed, (commands) => {
    const gh = "/opt/legion/bin/gh";
    const result = spawnWithin(SCRIPT_RUN, [
      "bwrap",
      roBind,
      "/usr",
      "/usr",
      ...["/bin", "/lib", "/lib64"].flatMap((dir) => [roBindTry, dir, dir]),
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
  const lines = declined.map((argv) => `STAND-IN HAS NO ROUTE: gh api ${argv.join(" ")}\n`);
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
