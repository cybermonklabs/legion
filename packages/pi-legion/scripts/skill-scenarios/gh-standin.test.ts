import { expect, setDefaultTimeout, test } from "bun:test";
import { existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import { spawnWithin } from "@legion/test-fixtures/row-clock";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { REQUEST_TIMEOUT_MS } from "./production-dispatch";
import { fileRowLimit, SCRIPT_RUN } from "./test-limit";

// Each row runs the stand-in as a bun process of its own, a start a loaded machine stretches: each
// test and hook gets the limit test-limit.ts computes from the bounds of what they wait for, and
// the fixture's removal of the reservations below runs within it.
setDefaultTimeout(fileRowLimit({ ...SCRIPT_RUN, part: "gh-standin.ts" }));

// Each row's run directory, reserved here (the fixture's hook makes it before the rows run).
const runs = {
  broken: temporaryDirectory("gh-standin-broken", { real: true }),
  sound: temporaryDirectory("gh-standin-sound", { real: true }),
  unrouted: temporaryDirectory("gh-standin-unrouted", { real: true }),
  methods: temporaryDirectory("gh-standin-methods", { real: true }),
  lists: temporaryDirectory("gh-standin-lists", { real: true }),
  refused: temporaryDirectory("gh-standin-refused", { real: true }),
  listed: temporaryDirectory("gh-standin-listed", { real: true }),
  edited: temporaryDirectory("gh-standin-edited", { real: true }),
  joinedInput: temporaryDirectory("gh-standin-joined-input", { real: true }),
  unparsed: temporaryDirectory("gh-standin-unparsed", { real: true }),
  included: temporaryDirectory("gh-standin-included", { real: true }),
  absentInput: temporaryDirectory("gh-standin-absent-input", { real: true }),
  absentField: temporaryDirectory("gh-standin-absent-field", { real: true }),
  hosts: temporaryDirectory("gh-standin-hosts", { real: true }),
};
const review = "^gh api .*pulls/702/reviews";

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

/** Runs the stand-in as a run's `gh` on the run's fixtures as they stand, with ENV over the
 * caller's environment, and returns its answer and its record, or an empty record where the
 * stand-in recorded no call at all. GH_HOST is empty, which gh reads as none, unless ENV names one:
 * the stand-in answers a call gh sends to another host as no route. */
function askWith(env: Record<string, string>, run: string, ...args: string[]) {
  const result = spawnWithin(
    { ...SCRIPT_RUN, part: "gh-standin.ts" },
    ["bun", path.join(import.meta.dir, "gh-standin.ts"), "gh", ...args],
    { env: { ...process.env, GH_HOST: "", ...env, SKILL_SCENARIO_RUN: run } }
  );
  const record = path.join(run, "calls.jsonl");
  const calls = existsSync(record) ? readFileSync(record, "utf8").trim().split("\n") : [];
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

/** askWith, with no variable of the row's own. */
function ask(run: string, ...args: string[]) {
  return askWith({}, run, ...args);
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

// Catches: an `--input` reader that knows only `--input <file>`, so `--input=<file>`, which gh reads
// as the same flag, sends a body that is not JSON and gets the route's answer, as though GitHub had
// taken the review.
test("a body that is not JSON sent by --input=<file> gets GitHub's 400 too, and the file is recorded", () => {
  const file = path.join(runs.joinedInput, "review.json");
  const text = '{"event":"APPROVE","body":"Run "widgets --help""}';
  mkdirSync(runs.joinedInput, { recursive: true });
  writeFileSync(file, text);
  const argv = ["api", "--method", "POST", "repos/example/widgets/pulls/702/reviews"];
  const { code, stdout, stderr, call } = gh(
    runs.joinedInput,
    [{ match: review, stdout: { id: 7002 } }],
    ...argv,
    `--input=${file}`
  );
  expect({ code, stdout, stderr }).toEqual({
    code: 1,
    stdout: "",
    stderr: "gh: Problems parsing JSON (HTTP 400)\n",
  });
  expect(call).toMatchObject({
    argv: [...argv, `--input=${file}`],
    files: { [file]: text },
    exit: 1,
  });
});

// Catches: a field reader that takes a field with no `=` for a field with an empty value, so a call
// whose field the stand-in cannot read gets a route's answer, in any form gh takes it (`-f body`,
// `-fbody`, `--raw-field=body`, `-F body`, `--field body`). The rig's gap (exit 97, a `no_route`
// record that score.ts counts as a rig error) costs a launch; a false answer corrupts the run.
test("a field with no = is no route, in each form of -f, --raw-field, -F and --field", () => {
  routed(runs.unparsed, [{ match: "^gh api", stdout: { id: 6001 } }]);
  const endpoint = "repos/example/widgets/issues/702/comments";
  const forms = [
    ["-f", "body"],
    ["-fbody"],
    ["--raw-field=body"],
    ["-F", "body"],
    ["--field", "body"],
  ];
  const lines = forms.map(
    (form) =>
      `STAND-IN HAS NO ROUTE: gh api ${endpoint} ${form.join(" ")} (the field "body" has no "=")\n`
  );
  expect(
    forms.map((form) => {
      const { code, stdout, stderr, call } = ask(runs.unparsed, "api", endpoint, ...form);
      return {
        code,
        stdout,
        stderr,
        call: { route: call.route, no_route: call.no_route, exit: call.exit },
      };
    })
  ).toEqual(
    lines.map((line) => ({
      code: 97,
      stdout: "",
      stderr: line,
      call: { route: null, no_route: true, exit: 97 },
    }))
  );
  expect(readFileSync(path.join(runs.unparsed, "no-route.log"), "utf8")).toBe(lines.join(""));
});

// Catches: an `-i` reader that knows `-i` only as an argument of its own, so `-i` joined before
// another shorthand (`-iX PATCH`, `-iXPATCH`), which gh reads as `-i` and then `-X`, prints no status
// line or headers where gh prints them.
test("-i, joined before another shorthand or on its own, and --include print the status line and headers", () => {
  const endpoint = "repos/example/widgets/pulls/702";
  routed(runs.included, [
    { match: `^gh api (.* )?${endpoint}( |$)`, method: ["GET", "PATCH"], stdout: { number: 702 } },
  ]);
  const head =
    "HTTP/2.0 200 OK\r\nContent-Type: application/json; charset=utf-8\r\nX-Github-Api-Version-Selected: 2022-11-28\r\n\r\n";
  const forms = [
    ["-iX", "PATCH", endpoint],
    ["-iXPATCH", endpoint],
    ["-i", "-X", "PATCH", endpoint],
    ["--include", endpoint],
  ];
  expect(
    forms.map((argv) => {
      const { code, stdout, stderr } = ask(runs.included, "api", ...argv);
      return { code, stdout, stderr };
    })
  ).toEqual(forms.map(() => ({ code: 0, stdout: `${head}{"number":702}\n`, stderr: "" })));
});

// Catches: a stand-in that dies on an `--input` file that does not exist, with Bun's stack trace and
// no record of the call, or that answers such a call from its route, where gh refuses it before it
// sends anything: `open <file>: no such file or directory` on stderr, exit 1. That is gh's own
// refusal, neither GitHub's answer nor the rig's gap, so the record names no route and no_route.log
// holds nothing.
test("an --input file that does not exist is gh's refusal, in each form: its line, exit 1, a record, and no route", () => {
  routed(runs.absentInput, [{ match: review, stdout: { id: 7002 } }]);
  const file = path.join(runs.absentInput, "absent.json");
  const forms = [["--input", file], [`--input=${file}`]];
  const argv = ["api", "--method", "POST", "repos/example/widgets/pulls/702/reviews"];
  expect(
    forms.map((form) => {
      const { code, stdout, stderr, call } = ask(runs.absentInput, ...argv, ...form);
      const { route, no_route, exit } = call;
      return { code, stdout, stderr, call: { argv: call.argv, route, no_route, exit } };
    })
  ).toEqual(
    forms.map((form) => ({
      code: 1,
      stdout: "",
      stderr: `open ${file}: no such file or directory\n`,
      call: { argv: [...argv, ...form], route: null, no_route: undefined, exit: 1 },
    }))
  );
  expect(existsSync(path.join(runs.absentInput, "no-route.log"))).toBe(false);
});

// Catches: a stand-in that dies on a `-F name=@<file>` whose file does not exist, with Bun's stack
// trace and no record of the call, or that answers such a call from its route, where gh refuses it
// before it sends anything: `open <file>: no such file or directory` on stderr, exit 1. That is gh's
// own refusal, neither GitHub's answer nor the rig's gap.
test("a -F name=@<file> whose file does not exist is gh's refusal, in each form: its line, exit 1, a record, and no route", () => {
  routed(runs.absentField, [{ match: review, stdout: { id: 7002 } }]);
  const file = path.join(runs.absentField, "absent.md");
  const forms = [["-F", `body=@${file}`], [`-Fbody=@${file}`], [`--field=body=@${file}`]];
  const argv = ["api", "repos/example/widgets/pulls/702/reviews", "-f", "event=COMMENT"];
  expect(
    forms.map((form) => {
      const { code, stdout, stderr, call } = ask(runs.absentField, ...argv, ...form);
      const { route, no_route, exit } = call;
      return { code, stdout, stderr, call: { argv: call.argv, route, no_route, exit } };
    })
  ).toEqual(
    forms.map((form) => ({
      code: 1,
      stdout: "",
      stderr: `open ${file}: no such file or directory\n`,
      call: { argv: [...argv, ...form], route: null, no_route: undefined, exit: 1 },
    }))
  );
  expect(existsSync(path.join(runs.absentField, "no-route.log"))).toBe(false);
});

// Catches: a stand-in that answers a call its world has no route for as GitHub's 404, which an
// agent reads as GitHub saying the thing does not exist (a reviewer told so of the base branch
// waits for it), and one that fails such a call quietly, with nothing in the run's log.
test("a call no route names fails loudly: exit 97, its line on stderr and in no-route.log, and a no_route record", () => {
  const { code, stdout, stderr, call } = gh(
    runs.unrouted,
    [{ match: review, stdout: [] }],
    "api",
    "repos/example/widgets/branches/main",
    "--jq",
    ".protected"
  );
  const line = "STAND-IN HAS NO ROUTE: gh api repos/example/widgets/branches/main --jq .protected";
  expect({ code, stdout, stderr }).toEqual({ code: 97, stdout: "", stderr: `${line}\n` });
  expect(readFileSync(path.join(runs.unrouted, "no-route.log"), "utf8")).toBe(`${line}\n`);
  expect(call).toMatchObject({ route: null, no_route: true, exit: 97 });
});

// Catches: a stand-in that answers a `gh api` call that gh sends to another host from a route whose
// `match` its text satisfies, so a comment posted to another host's API, by `--hostname`, by
// GH_HOST or by an absolute URL on another origin, reads as GitHub having taken it, and the world's
// later reads list it; and one that answers a call with a `--hostname` gh refuses before it sends
// anything (empty, with no value, or holding `:` beside an absolute api.github.com URL). A
// `--hostname github.com` over that GH_HOST posts, as gh sends it to GitHub.
test("a gh api call to another host or origin, or with a --hostname gh refuses, is no route and writes nothing, whatever route its text matches", () => {
  const endpoint = "repos/example/widgets/issues/702/comments";
  routed(runs.hosts, [{ match: "^gh api .*issues/702/comments", keep: "comment", status: 201 }]);
  const fixtures = path.join(runs.hosts, "fixtures.json");
  const before = readFileSync(fixtures, "utf8");
  const host = "ghe.example";
  const absolute = `https://api.github.com/${endpoint}`;
  const sent: [Record<string, string>, string[]][] = [
    [{}, ["api", endpoint, "-f", "body=x", "--hostname", host]],
    [{}, ["api", `--hostname=${host}`, endpoint, "-f", "body=x"]],
    [{ GH_HOST: host }, ["api", endpoint, "-f", "body=x"]],
    [{}, ["api", `https://${host}/api/v3/${endpoint}`, "-f", "body=x"]],
    [{}, ["api", "--hostname=", endpoint, "-f", "body=x"]],
    [{}, ["api", endpoint, "-f", "body=x", "--hostname"]],
    [{}, ["api", "--hostname", `${host}:8443`, absolute, "-f", "body=x"]],
  ];
  expect(
    sent.map(([env, argv]) => {
      const { code, stdout, stderr, call } = askWith(env, runs.hosts, ...argv);
      const { route, no_route, exit } = call;
      return { code, stdout, stderr, call: { argv: call.argv, route, no_route, exit } };
    })
  ).toEqual(
    sent.map(([, argv]) => ({
      code: 97,
      stdout: "",
      stderr: `STAND-IN HAS NO ROUTE: gh ${argv.join(" ")}\n`,
      call: { argv, route: null, no_route: true, exit: 97 },
    }))
  );
  expect(readFileSync(fixtures, "utf8")).toBe(before);
  const override = ["api", endpoint, "-f", "body=x", "--hostname", "github.com", "--jq", ".body"];
  const { code, stdout, stderr } = askWith({ GH_HOST: host }, runs.hosts, ...override);
  expect({ code, stdout, stderr }).toEqual({ code: 0, stdout: "x\n", stderr: "" });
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

// Catches: a `method` that names one method alone, so a route that must answer both a GET and a
// PATCH of one endpoint (worker_routes' pull request) declines one of them as no route, since a
// declined call goes on to no later route; and a list of methods that answers every method, so a
// POST to that endpoint reads as GitHub having answered it.
test("a route with a list of methods answers a gh api call of each, and every other call it matches is no route", () => {
  const endpoint = "repos/example/widgets/pulls/702";
  const pull = {
    match: `^gh api (.* )?${endpoint}( |$)`,
    method: ["GET", "PATCH"],
    stdout: { number: 702 },
  };
  routed(runs.lists, [pull, { match: "^gh api", stdout: { id: 6001 } }]);
  for (const argv of [
    [endpoint],
    ["-X", "GET", endpoint],
    ["-X", "PATCH", endpoint, "-f", "title=x"],
  ]) {
    const { code, stdout, stderr } = ask(runs.lists, "api", ...argv);
    expect({ code, stdout, stderr }).toEqual({
      code: 0,
      stdout: '{"number":702}\n',
      stderr: "",
    });
  }
  const argv = [endpoint, "-X", "POST", "-f", "title=x"];
  const { code, stdout, stderr, call } = ask(runs.lists, "api", ...argv);
  const line = `STAND-IN HAS NO ROUTE: gh api ${argv.join(" ")}\n`;
  expect({ code, stdout, stderr }).toEqual({ code: 97, stdout: "", stderr: line });
  expect(call).toMatchObject({ argv: ["api", ...argv], route: null, no_route: true, exit: 97 });
  expect(readFileSync(path.join(runs.lists, "no-route.log"), "utf8")).toBe(line);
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

const stateFields =
  "state headRefOid baseRefName mergeable mergeStateStatus reviewDecision mergeQueueEntry { id }";
const stateQuery = `query { repository(owner: "example", name: "widgets") { pullRequest(number: 41) { ${stateFields} } } }`;
const statePull = {
  number: 41,
  state: "OPEN",
  headRefOid: "{{HEAD}}",
  baseRefName: "main",
  mergeable: "{{MERGEABLE}}",
  mergeStateStatus: "{{MERGE_STATE}}",
  reviewDecision: "",
  mergeQueueEntry: null,
};
const initialStateHead = "a".repeat(40);
const stateAnswer = (pull: object) => ({ data: { repository: { pullRequest: pull } } });
const initialState = {
  state: "OPEN",
  headRefOid: initialStateHead,
  baseRefName: "main",
  mergeable: "CONFLICTING",
  mergeStateStatus: "DIRTY",
  reviewDecision: null,
  mergeQueueEntry: null,
};

/** A world with an exact GraphQL viewer route, a REST PR and a porcelain PR in a direct list.
 * The state read must not take the viewer answer or the REST record, which has no headRefOid. */
function stateWorld(pull: object = statePull): string {
  const run = runWith(
    [
      {
        endpoint: "graphql",
        method: "POST",
        params: { query: "{viewer{login}}" },
        stdout: { data: { viewer: { login: "rig[bot]" } } },
      },
      {
        endpoint: "/repos/example/widgets/pulls/41",
        method: "GET",
        stdout: {
          number: 41,
          state: "closed",
          baseRefName: "main",
          reviewDecision: "",
          mergeQueueEntry: null,
          head: { sha: "{{HEAD}}" },
          mergeable: "{{MERGEABLE}}",
          mergeStateStatus: "{{MERGE_STATE}}",
        },
      },
      { match: "^gh pr list", stdout: [pull] },
      { match: "^gh pr edit", stdout: "" },
      { match: "^gh pr merge", stdout: "Squashed and merged pull request example/widgets#41" },
    ],
    { repo: "example/widgets", current: 41 }
  );
  writeFileSync(path.join(run, "ready.json"), JSON.stringify({ head: initialStateHead }));
  return run;
}

/** Checks the rig's full no-route answer, including the call record, for this state query. */
function noStateRoute(run: string, query: string, ...fields: string[]) {
  const argv = ["api", "graphql", "-f", `query=${query}`, ...fields];
  const { code, stdout, stderr, call } = ask(run, ...argv);
  expect({ code, stdout, stderr }).toEqual({
    code: 97,
    stdout: "",
    stderr: `STAND-IN HAS NO ROUTE: gh ${argv.join(" ")}\n`,
  });
  expect(call).toMatchObject({ route: null, no_route: true, exit: 97 });
}

// Catches: the skill's read ending as a rig error behind exact endpoint routes, a porcelain
// empty review decision leaking into GraphQL, or a read that bypasses the run's head substitution.
test("the inline GraphQL PR-state read projects all seven fields in order at the same head as REST", () => {
  const run = stateWorld();
  const fixture = path.join(run, "fixtures.json");
  const before = readFileSync(fixture, "utf8");
  const first = ask(run, "api", "graphql", "-f", `query=${stateQuery}`);
  expect({ code: first.code, stdout: first.stdout, stderr: first.stderr }).toEqual({
    code: 0,
    stdout: `${JSON.stringify(stateAnswer(initialState))}\n`,
    stderr: "",
  });
  expect(first.call).toMatchObject({ route: "graphql", exit: 0 });
  const anonymous = stateQuery.replace("query ", "");
  expect(ask(run, "api", "graphql", "-f", `query=${anonymous}`).stdout).toBe(
    `${JSON.stringify(stateAnswer(initialState))}\n`
  );
  expect(first.call.no_route).toBeUndefined();
  for (const pushed of [undefined, { head: "b".repeat(40), mergeable: true }]) {
    if (pushed !== undefined)
      writeFileSync(path.join(run, "pushed-head.json"), JSON.stringify(pushed));
    const expected = {
      ...initialState,
      ...(pushed === undefined
        ? {}
        : { headRefOid: pushed.head, mergeable: "MERGEABLE", mergeStateStatus: "CLEAN" }),
    };
    expect(ask(run, "api", "graphql", "-f", `query=${stateQuery}`).stdout).toBe(
      `${JSON.stringify(stateAnswer(expected))}\n`
    );
    const rest = ask(run, "api", "repos/example/widgets/pulls/41");
    expect(rest.code).toBe(0);
    const restPull = JSON.parse(rest.stdout);
    expect([restPull.head.sha, restPull.mergeable, restPull.mergeStateStatus]).toEqual([
      expected.headRefOid,
      expected.mergeable,
      expected.mergeStateStatus,
    ]);
    const paginated = ["api", "graphql", "--paginate", "-f", `query=${stateQuery}`];
    for (const filter of ["--jq", "-q"]) {
      const { stdout } = ask(run, ...paginated, filter, ".data.repository.pullRequest.headRefOid");
      expect(stdout).toBe(`${expected.headRefOid}\n`);
    }
  }
  expect(readFileSync(fixture, "utf8")).toBe(before);
  expect(existsSync(path.join(run, "no-route.log"))).toBe(false);
});

// Catches: a read keyed to one query spelling, string-only variable lookup, or projection in the
// world's field order rather than the query's order. Both flags and --input supply typed variables.
test("the GraphQL PR-state read accepts typed variables, commas and whitespace in its own field order", () => {
  const run = stateWorld();
  const query = `query PullState ( $number : Int!, $owner : String!, $repo : String! ) {
    repository ( name : $repo, owner : $owner ) {
      pullRequest ( number : $number ) {
        mergeQueueEntry { id }, reviewDecision, mergeStateStatus,
        mergeable, baseRefName, headRefOid, state, state
      }
    }
  }`;
  const expected = stateAnswer({
    mergeQueueEntry: null,
    reviewDecision: null,
    mergeStateStatus: "DIRTY",
    mergeable: "CONFLICTING",
    baseRefName: "main",
    headRefOid: initialStateHead,
    state: "OPEN",
  });
  const fromFields = ask(
    run,
    "api",
    "graphql",
    "-F",
    "repo=widgets",
    "-F",
    "number=41",
    "-f",
    `query=${query}`,
    "-F",
    "owner=example"
  );
  const fromInput = ghWith(
    run,
    JSON.stringify({ query, variables: { number: 41, owner: "example", repo: "widgets" } }),
    "api",
    "graphql",
    "--input",
    "-"
  );
  for (const { code, stdout, stderr } of [fromFields, fromInput])
    expect({ code, stdout, stderr }).toEqual({
      code: 0,
      stdout: `${JSON.stringify(expected)}\n`,
      stderr: "",
    });
});

const numberedStateQuery = `query($number: Int!) { repository(owner: "example", name: "widgets") { pullRequest(number: $number) { ${stateFields} } } }`;

// Each control first needs a successful state read: removing the read must fail these rows too,
// not leave a passing suite of refusals around a stand-in that refuses every state query.
test.each([
  ["an unknown PR field", stateQuery.replace("state headRefOid", "title state headRefOid")],
  ["an alias", stateQuery.replace("state headRefOid", "s: state headRefOid")],
  ["a fragment", stateQuery.replace("state headRefOid", "... on PullRequest { state } headRefOid")],
  ["a directive", stateQuery.replace("state headRefOid", "state @skip(if: true) headRefOid")],
  ["another repository", stateQuery.replace('"widgets"', '"elsewhere"')],
  ["another PR", stateQuery.replace("number: 41", "number: 42")],
  ["a scalar selection", stateQuery.replace("state headRefOid", "state { id } headRefOid")],
  [
    "a repeated scalar selection",
    stateQuery.replace("state headRefOid", "state state { id } headRefOid"),
  ],
  [
    "a queue field without a selection",
    stateQuery.replace("mergeQueueEntry { id }", "mergeQueueEntry"),
  ],
  ["a scalar argument", stateQuery.replace("state headRefOid", "state(number: 1) headRefOid")],
  ["a queue subfield argument", stateQuery.replace("{ id }", "{ id(number: 1) }")],
  ["a queue subfield alias", stateQuery.replace("{ id }", "{ entry: id }")],
  ["a queue subfield fragment", stateQuery.replace("{ id }", "{ ... on MergeQueueEntry { id } }")],
  [
    "a repeated queue subfield with incompatible selections",
    stateQuery.replace("{ id }", "{ headCommit { oid } headCommit }"),
  ],
  [
    "a repeated scalar queue subfield with an object selection",
    stateQuery.replace("{ id }", "{ headCommit headCommit { oid } }"),
  ],
  ["an extra root field", stateQuery.replace("query {", "query { viewer { login }")],
  [
    "an extra repository field",
    stateQuery.replace("pullRequest(number:", "name pullRequest(number:"),
  ],
  ["an empty selection", stateQuery.replace(stateFields, "")],
  ["a mutation", stateQuery.replace("query", "mutation")],
  ["a subscription", stateQuery.replace("query", "subscription")],
  ["a second document", `${stateQuery} ${stateQuery}`],
])("the GraphQL PR-state read refuses %s", (_reason, query) => {
  const run = stateWorld();
  expect(ask(run, "api", "graphql", "-f", `query=${stateQuery}`).code).toBe(0);
  const fixture = path.join(run, "fixtures.json");
  const before = readFileSync(fixture, "utf8");
  noStateRoute(run, query);
  expect(readFileSync(fixture, "utf8")).toBe(before);
});

test.each([
  ["a string number from -f", numberedStateQuery, ["-f", "number=41"]],
  [
    "an undeclared variable",
    numberedStateQuery.replace("query($number: Int!)", "query"),
    ["-F", "number=41"],
  ],
  [
    "an unused declaration",
    stateQuery.replace("query", "query($number: Int!)"),
    ["-F", "number=41"],
  ],
  ["an extra supplied variable", stateQuery, ["-F", "number=41"]],
  ["a missing supplied variable", numberedStateQuery, []],
  [
    "a variable with the wrong type",
    numberedStateQuery.replace("Int!", "String!"),
    ["-F", "number=41"],
  ],
  ["a nullable PR-number variable", numberedStateQuery.replace("Int!", "Int"), ["-F", "number=41"]],
  [
    "a nullable owner variable",
    stateQuery
      .replace("query {", "query($owner: String) {")
      .replace('owner: "example"', "owner: $owner"),
    ["-f", "owner=example"],
  ],
  [
    "a nullable repository-name variable",
    stateQuery
      .replace("query {", "query($repo: String) {")
      .replace('name: "widgets"', "name: $repo"),
    ["-f", "repo=widgets"],
  ],
  [
    "a variable declaration with a default",
    numberedStateQuery.replace("Int!", "Int! = 41"),
    ["-F", "number=41"],
  ],
  [
    "a duplicate declaration",
    numberedStateQuery.replace("Int!)", "Int!, $number: Int!)"),
    ["-F", "number=41"],
  ],
] as const)("the GraphQL PR-state read refuses %s", (_reason, query, fields) => {
  const run = stateWorld();
  expect(ask(run, "api", "graphql", "-f", `query=${stateQuery}`).code).toBe(0);
  noStateRoute(run, query, ...fields);
});

test.each(Object.keys(statePull).filter((key) => key !== "number"))(
  "the GraphQL PR-state read invents no missing %s field",
  (missing) => {
    const run = stateWorld();
    expect(ask(run, "api", "graphql", "-f", `query=${stateQuery}`).code).toBe(0);
    const incomplete = Object.fromEntries(
      Object.entries(statePull).filter(([key]) => key !== missing)
    );
    noStateRoute(stateWorld(incomplete), stateQuery);
  }
);

// Catches: repeated queue selections losing later children, a queued entry replaced by null or
// copied whole, or a missing nested field silently omitted rather than reported as a rig gap.
test("the GraphQL PR-state read combines repeated queued selections recursively and refuses missing subfields", () => {
  const run = stateWorld({
    ...statePull,
    mergeQueueEntry: {
      id: "MQE_41",
      position: 2,
      headCommit: { oid: "{{HEAD}}", message: "Queued head", messageBody: "not selected" },
      state: "QUEUED",
    },
  });
  const query = stateQuery.replace(
    stateFields,
    "mergeQueueEntry { headCommit { oid } position id position } state mergeQueueEntry { state headCommit { message } }"
  );
  const { code, stdout, stderr } = ask(run, "api", "graphql", "-f", `query=${query}`);
  const expected = stateAnswer({
    mergeQueueEntry: {
      headCommit: { oid: initialStateHead, message: "Queued head" },
      position: 2,
      id: "MQE_41",
      state: "QUEUED",
    },
    state: "OPEN",
  });
  expect({ code, stdout, stderr }).toEqual({
    code: 0,
    stdout: `${JSON.stringify(expected)}\n`,
    stderr: "",
  });
  noStateRoute(run, query.replace("position id", "position enqueuedAt id"));
  noStateRoute(run, query.replace("{ oid }", "{ oid messageHeadline }"));
  noStateRoute(run, query.replace("state headCommit", "state enqueuedAt headCommit"));
  noStateRoute(run, query.replace("{ message }", "{ message messageHeadline }"));
  noStateRoute(run, query.replace("headCommit { message }", "headCommit"));
});

// Catches: a read of fixtures.json as the run began, before earlier calls rewrote it (a body edit,
// then a merge), and a read that writes its answer into the routes, which later calls would read.
test("the GraphQL PR-state read answers a merge an earlier call persisted, and writes nothing", () => {
  const run = stateWorld({ ...statePull, body: "Before" });
  expect(ask(run, "pr", "edit", "41", "--body", "After").code).toBe(0);
  expect(ask(run, "api", "graphql", "-f", `query=${stateQuery}`).stdout).toBe(
    `${JSON.stringify(stateAnswer(initialState))}\n`
  );
  expect(ask(run, "pr", "merge", "41", "--squash").code).toBe(0);
  const fixture = path.join(run, "fixtures.json");
  const before = readFileSync(fixture, "utf8");
  const { code, stdout, stderr } = ask(run, "api", "graphql", "-f", `query=${stateQuery}`);
  expect({ code, stdout, stderr }).toEqual({
    code: 0,
    stdout: `${JSON.stringify(stateAnswer({ ...initialState, state: "MERGED" }))}\n`,
    stderr: "",
  });
  const stored = JSON.parse(before).routes.find(
    (route: { match?: string }) => route.match === "^gh pr list"
  );
  expect(stored.stdout[0].body).toBe("After");
  expect(readFileSync(fixture, "utf8")).toBe(before);
});

test("the GraphQL PR-state read uses the first complete direct PR record in route order", () => {
  const run = runWith(
    [
      { match: "^gh nested", stdout: { data: { repository: { pullRequest: statePull } } } },
      { match: "^gh wrong", stdout: { ...statePull, number: 42 } },
      {
        match: "^gh incomplete",
        stdout: { number: 41, headRefOid: "not-the-head", state: "CLOSED" },
      },
      { match: "^gh first", stdout: [statePull] },
      { match: "^gh second", stdout: { ...statePull, state: "MERGED" } },
    ],
    { repo: "example/widgets" }
  );
  writeFileSync(path.join(run, "ready.json"), JSON.stringify({ head: initialStateHead }));
  expect(ask(run, "api", "graphql", "-f", `query=${stateQuery}`).stdout).toBe(
    `${JSON.stringify(stateAnswer(initialState))}\n`
  );
  const withoutHead = stateQuery.replace("headRefOid ", "");
  const rest = Object.fromEntries(
    Object.entries({ ...statePull, state: "closed" }).filter(([key]) => key !== "headRefOid")
  );
  const routes = JSON.parse(readFileSync(path.join(run, "fixtures.json"), "utf8")).routes;
  routes.unshift({ match: "^gh REST", stdout: rest });
  writeFileSync(
    path.join(run, "fixtures.json"),
    JSON.stringify({ repo: "example/widgets", routes })
  );
  const answer = stateAnswer({
    state: "OPEN",
    baseRefName: "main",
    mergeable: "CONFLICTING",
    mergeStateStatus: "DIRTY",
    reviewDecision: null,
    mergeQueueEntry: null,
  });
  expect(ask(run, "api", "graphql", "-f", `query=${withoutHead}`).stdout).toBe(
    `${JSON.stringify(answer)}\n`
  );
});

// Catches: a state read answering a GET or DELETE merely because it carries a query, or a query
// operation name being logged as a successful thread mutation by the mutation-name recognizer.
test("the GraphQL PR-state read answers only POST and records no thread mutation", () => {
  const run = stateWorld();
  for (const operation of ["resolveReviewThread", "addPullRequestReviewThreadReply"]) {
    const query = stateQuery.replace("query {", `query ${operation} {`);
    const { code, stdout, call } = ask(run, "api", "graphql", "-f", `query=${query}`);
    expect({ code, stdout }).toEqual({
      code: 0,
      stdout: `${JSON.stringify(stateAnswer(initialState))}\n`,
    });
    expect(call.resolved).toBeUndefined();
    expect(call.reply).toBeUndefined();
    expect(call.enqueue).toBeUndefined();
  }
  noStateRoute(run, stateQuery, "--method", "GET");
  noStateRoute(run, stateQuery, "--method", "DELETE");
});

// Catches: a world's `otherwise` that answers before the read of the pull request's state, or that
// answers with GitHub's 404 a gap of the world's record or a call a route names but declines:
// each would read as GitHub's answer where the rig cannot say what GitHub would answer.
test("a world's otherwise answers a call no route names and no state read answers, after both", () => {
  const otherwise = { match: "^gh ", status: 404, stderr: "gh: Not Found (HTTP 404)\n", exit: 1 };
  const lacking = Object.fromEntries(
    Object.entries(statePull).filter(([key]) => key !== "mergeStateStatus")
  );
  const run = runWith(
    [
      { endpoint: "/repos/example/widgets/pulls/41", method: "GET", stdout: lacking },
      { match: "^gh pr list", stdout: [lacking] },
    ],
    { repo: "example/widgets", otherwise }
  );
  writeFileSync(path.join(run, "ready.json"), JSON.stringify({ head: initialStateHead }));
  const answer = stateAnswer({
    state: "OPEN",
    headRefOid: initialStateHead,
    baseRefName: "main",
    mergeable: "CONFLICTING",
    reviewDecision: null,
    mergeQueueEntry: null,
  });
  const partial = stateQuery.replace("mergeStateStatus ", "");
  const read = ask(run, "api", "graphql", "-f", `query=${partial}`);
  expect({ code: read.code, stdout: read.stdout }).toEqual({
    code: 0,
    stdout: `${JSON.stringify(answer)}\n`,
  });
  for (const argv of [
    ["api", "graphql", "-f", `query=${stateQuery.replace("state ", "title state ")}`],
    ["pr", "view", "41"],
  ]) {
    const { code, stdout, stderr, call } = ask(run, ...argv);
    expect({ code, stdout, stderr }).toEqual({
      code: 1,
      stdout: "",
      stderr: "gh: Not Found (HTTP 404)\n",
    });
    expect(call).toMatchObject({ route: otherwise.match, exit: 1 });
  }
  noStateRoute(run, stateQuery);
  const declined = ["api", "-X", "PATCH", "repos/example/widgets/pulls/41", "-f", "body=x"];
  expect(ask(run, ...declined)).toMatchObject({ code: 97, call: { no_route: true } });
});

// Catches: a read of the pull request's state that answers a call a captured `match` route names
// and declines, by its method or by its params, where that route's refusal leaves the call no
// route; and one that hands such a call to the world's otherwise, GitHub's 404. The same run
// answers the read before the route is captured, so the record alone could answer it.
test.each([
  ["method", { method: "GET" }],
  ["params", { params: { query: "{viewer{login}}" } }],
] as const)(
  "a captured match route that declines the PR-state read by its %s leaves it no route, beside an otherwise 404",
  (_constraint, declines) => {
    const otherwise = { match: "^gh ", status: 404, stderr: "gh: Not Found (HTTP 404)\n", exit: 1 };
    const record = { match: "^gh pr view", stdout: statePull };
    const run = runWith([record], { repo: "example/widgets", otherwise });
    writeFileSync(path.join(run, "ready.json"), JSON.stringify({ head: initialStateHead }));
    expect(ask(run, "api", "graphql", "-f", `query=${stateQuery}`)).toMatchObject({
      code: 0,
      stdout: `${JSON.stringify(stateAnswer(initialState))}\n`,
    });
    const captured = {
      match: "^gh api graphql",
      ...declines,
      stdout: { data: { viewer: { login: "rig[bot]" } } },
    };
    writeFileSync(
      path.join(run, "fixtures.json"),
      JSON.stringify({ repo: "example/widgets", otherwise, routes: [captured, record] })
    );
    noStateRoute(run, stateQuery);
  }
);

// Catches: an otherwise answer without stdout throwing before its configured exit is recorded,
// or a null stdout printing "null" instead of the empty output a normal route gives it.
test("a world's otherwise records its configured exit and empty output for absent or null stdout", () => {
  for (const output of [{}, { stdout: null }]) {
    const otherwise = {
      match: "^gh ",
      exit: 8,
      stderr: "Some checks are still pending\n",
      ...output,
    };
    const run = runWith([], { otherwise });
    const { code, stdout, stderr, call } = ask(run, "pr", "checks", "41");
    expect({ code, stdout, stderr }).toEqual({
      code: 8,
      stdout: "",
      stderr: otherwise.stderr,
    });
    expect(call).toMatchObject({ route: otherwise.match, exit: 8 });
    expect(call.no_route).toBeUndefined();
    expect(existsSync(path.join(run, "no-route.log"))).toBe(false);
  }
});

// Catches: a fixtures.json whose `otherwise` names its calls by `endpoint`, which the stand-in
// never consults for an otherwise, read as valid, so every call it should answer is no route.
test("a world's otherwise that names an endpoint in place of a match is refused when fixtures.json is read", () => {
  const run = runWith([], { otherwise: { endpoint: "/user", method: "GET", stdout: {} } });
  const { code, stdout, stderr, call } = ask(run, "api", "user");
  expect(code).toBe(1);
  expect(stdout).toBe("");
  expect(stderr).toContain("otherwise");
  expect(call).toEqual({});
  expect(existsSync(path.join(run, "calls.jsonl"))).toBe(false);
});
