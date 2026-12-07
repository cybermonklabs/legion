import { expect, setDefaultTimeout, test } from "bun:test";
import { existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import { spawnWithin } from "@legion/test-fixtures/row-clock";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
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
  const { code, stdout } = post(runs.sound, '{"event":"APPROVE","body":"ok"}');
  expect({ code, stdout }).toEqual({ code: 0, stdout: '{"id":7002}\n' });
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
      const { code, stdout, stderr } = ask(runs.methods, "api", ...argv);
      return { code, stdout, stderr };
    })
  ).toEqual(
    answered.map(([, route]) => ({
      code: 0,
      stdout: `${JSON.stringify(route.stdout)}\n`,
      stderr: "",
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
  expect(call.exit).toBe(1);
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
