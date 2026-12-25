import { expect, test } from "bun:test";
import { readdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import {
  documentReadRoutes,
  documentRoute,
  judge,
  notDocumentReadRoutes,
  omitDiffsFeeds,
  omitsDiffs,
  parseRecord,
  type RecordLine,
  report,
  routeMatches,
} from "./daemon-inputs";

const scratch = temporaryDirectories("daemon-inputs");
const counter = join(import.meta.dir, "daemon-inputs.ts");
const routeDirectory = join(
  import.meta.dir,
  "..",
  "..",
  "packages",
  "envoy",
  "internal",
  "dispatch",
  "api"
);

function request(fields: Partial<RecordLine>): RecordLine {
  return {
    at: "2026-12-25T10:00:00Z",
    side: "dispatch",
    client: "daemon",
    method: "GET",
    host: "127.0.0.1:4100",
    path: "/api/v1/whoami",
    status: 200,
    ...fields,
  };
}

const github = (fields: Partial<RecordLine>) =>
  request({ side: "github", host: "api.github.com", ...fields });

const booted = [request({}), github({ path: "/repos/o/r/pulls/3" })];

function count(record: string, ...flags: string[]) {
  const dir = scratch();
  const file = join(dir, "record.jsonl");
  writeFileSync(file, record);
  const run = Bun.spawnSync([
    process.execPath,
    counter,
    "count",
    "--record",
    file,
    "--out",
    join(dir, "out"),
    ...flags,
  ]);
  return {
    run,
    stdout: run.stdout.toString(),
    verdict: () => JSON.parse(readFileSync(join(dir, "out", "verdict.json"), "utf8")),
  };
}

test("an empty record prints UNKNOWN, not 0, and exits non-zero", () => {
  const { run, stdout } = count("");
  expect(run.stderr.toString()).toBe("");
  expect(run.exitCode).toBe(1);
  expect(stdout.split("\n").slice(0, 4)).toEqual([
    "daemon inputs: UNKNOWN",
    "  why: the record holds no request: the recorder saw nothing, so neither count stands",
    "  Dispatch document reads: UNKNOWN",
    "  engine GitHub reads: UNKNOWN",
  ]);
});

test("a record file that is not there reads as a record with no request", () => {
  const dir = scratch();
  const run = Bun.spawnSync([
    process.execPath,
    counter,
    "count",
    "--record",
    join(dir, "absent.jsonl"),
    "--out",
    join(dir, "out"),
  ]);
  expect(run.exitCode).toBe(1);
  expect(run.stdout.toString()).toStartWith(
    `daemon inputs: UNKNOWN\n  why: no record file is at ${join(dir, "absent.jsonl")}\n`
  );
});

test("the counter counts the daemon's document reads and engine GitHub reads, and leaves out the runtime's and other processes'", () => {
  const lines = [
    ...booted,
    request({ path: "/api/v1/artifacts/plan-1/versions/2" }),
    request({ path: "/api/v1/issues/SN1-1/artifacts/plan-md/text", status: 404 }),
    request({ method: "POST", path: "/api/v1/artifacts/plan-1/versions" }),
    request({ path: "/api/v1/issues/SN1-1" }),
    request({ client: "other", path: "/api/v1/artifacts/plan-1/versions/1" }),
    github({ path: "/repos/o/r" }),
    github({ method: "POST", path: "/app/installations/9/access_tokens", status: 201 }),
    github({ path: "/o/r.git/info/refs" }),
    github({ method: "POST", path: "/o/r.git/git-upload-pack" }),
    github({ path: "/repos/o/r/pulls/3" }),
    github({ method: "POST", path: "/graphql" }),
    github({ client: "other", method: "CONNECT", path: "" }),
    request({
      side: "other",
      client: "other",
      method: "CONNECT",
      host: "secrets.example",
      path: "",
    }),
  ];
  const verdict = judge(lines);
  expect(verdict.why).toEqual([]);
  expect(verdict.verdict).toBe("COUNTED");
  expect(verdict.documentReads).toBe(2);
  expect(verdict.documents.map((line) => line.route)).toEqual([
    "/api/v1/artifacts/{id}/versions/{number}",
    "/api/v1/issues/{key}/artifacts/{slug}/text",
  ]);
  expect(verdict.githubReads).toBe(3);
  expect(verdict.github).toEqual([
    { method: "GET", path: "/repos/o/r/pulls/3", count: 2, statuses: [200] },
    { method: "POST", path: "/graphql", count: 1, statuses: [200] },
  ]);
  expect(verdict.runtime).toEqual([
    { why: "GET /repos/{owner}/{repo}", count: 1 },
    { why: "Git smart-HTTP git-upload-pack", count: 1 },
    { why: "Git smart-HTTP info/refs", count: 1 },
    { why: "installation token creation", count: 1 },
  ]);
  expect(verdict.others).toEqual([
    { side: "dispatch", count: 1 },
    { side: "github", count: 1 },
    { side: "other", count: 1 },
  ]);
});

test("a record with no request of the daemon's own reads UNKNOWN for that side", () => {
  const verdict = judge([
    request({ client: "other", path: "/api/v1/artifacts/plan-1/versions/1" }),
    github({ path: "/repos/o/r/pulls/3" }),
  ]);
  expect(verdict.verdict).toBe("UNKNOWN");
  expect(verdict.documentReads).toBeNull();
  expect(verdict.githubReads).toBe(1);
  expect(verdict.why).toEqual([
    "the recorder saw no Dispatch request of the daemon's process, so its document reads are unseen",
  ]);
});

test("a request whose process went unnamed, or a GitHub connection the daemon would not let the recorder read, makes the count UNKNOWN", () => {
  const unnamed = judge([
    ...booted,
    request({ client: "unknown", path: "/api/v1/artifacts/a/text" }),
  ]);
  expect(unnamed.verdict).toBe("UNKNOWN");
  expect(unnamed.documentReads).toBeNull();
  expect(unnamed.why).toEqual(["the recorder could not name the process of 1 Dispatch requests"]);
  const unread = judge([...booted, github({ method: "CONNECT", path: "", status: 0 })]);
  expect(unread.verdict).toBe("UNKNOWN");
  expect(unread.documentReads).toBe(0);
  expect(unread.githubReads).toBeNull();
  expect(unread.why).toEqual([
    "the daemon's process refused the recorder's certificate on 1 GitHub connections, so what went over them is unread",
  ]);
});

test("a daemon Dispatch GET on a route in neither list makes the document count UNKNOWN", () => {
  const unlisted = request({ path: "/api/v1/unlisted-route" });
  const verdict = judge([...booted, unlisted]);
  expect(verdict.verdict).toBe("UNKNOWN");
  expect(verdict.documentReads).toBeNull();
  expect(verdict.githubReads).toBe(1);
  expect(verdict.unclassified).toEqual([unlisted]);
  expect(verdict.why).toEqual([
    "the daemon's process made 1 Dispatch GET requests on a route in neither documentReadRoutes nor notDocumentReadRoutes, so whether they read a document is unknown",
  ]);
  expect(report(verdict)).toContain(
    "\n  unclassified Dispatch read: GET /api/v1/unlisted-route (200) at 2026-12-25T10:00:00Z"
  );
  const listed = judge([
    ...booted,
    request({ path: "/api/v1/issues/SN1-1/results" }),
    request({ path: "/api/v2/issues/SN1-1/workflow" }),
    request({ method: "POST", path: "/api/v1/unlisted-route" }),
    request({ client: "other", path: "/api/v1/unlisted-route" }),
  ]);
  expect(listed.why).toEqual([]);
  expect(listed.verdict).toBe("COUNTED");
  expect(listed.documentReads).toBe(0);
  expect(listed.unclassified).toEqual([]);
});

test("the controls pass only when each planted read counts exactly once", () => {
  const control = {
    document: "/api/v1/artifacts/daemon-inputs-control/versions/1",
    github: "/repos/o/r/pulls/1",
  };
  const plantedDocument = request({ path: control.document, status: 404 });
  const plantedGitHub = github({ path: control.github, status: 404 });
  const counted = judge([...booted, plantedDocument, plantedGitHub], control);
  expect(counted.why).toEqual([]);
  expect(counted.control).toEqual({ document: 1, github: 1 });
  const missed = judge([...booted, plantedGitHub], control);
  expect(missed.verdict).toBe("UNKNOWN");
  expect(missed.why).toEqual([
    `the control's planted plan-document read GET ${control.document} counted 0, not 1`,
  ]);
  const twice = judge([...booted, plantedDocument, plantedGitHub, plantedGitHub], control);
  expect(twice.verdict).toBe("UNKNOWN");
  expect(twice.why).toEqual([
    `the control's planted GitHub read GET ${control.github} counted 2, not 1`,
  ]);
  const otherProcess = judge(
    [...booted, { ...plantedDocument, client: "other" }, plantedGitHub],
    control
  );
  expect(otherProcess.why).toEqual([
    `the control's planted plan-document read GET ${control.document} counted 0, not 1`,
  ]);
});

test("the command line counts the controls and keeps its verdict", () => {
  const record = [
    ...booted,
    request({ path: "/api/v1/artifacts/planted/versions/1", status: 404 }),
    github({ path: "/repos/o/r/pulls/1", status: 404 }),
  ]
    .map((line) => JSON.stringify(line))
    .join("\n");
  const { run, stdout, verdict } = count(
    `${record}\n`,
    "--control-document",
    "/api/v1/artifacts/planted/versions/1",
    "--control-github",
    "/repos/o/r/pulls/1"
  );
  expect(run.stderr.toString()).toBe("");
  expect(run.exitCode).toBe(0);
  expect(stdout).toStartWith(
    "daemon inputs: COUNTED\n  Dispatch document reads: 1\n  engine GitHub reads: 2\n"
  );
  expect(verdict()).toMatchObject({
    verdict: "COUNTED",
    documentReads: 1,
    githubReads: 2,
    control: { document: 1, github: 1 },
  });
});

test("a line that is no request record makes the record UNKNOWN", () => {
  const { lines, unreadable } = parseRecord(
    `${JSON.stringify(booted[0])}\n{"side":\n${JSON.stringify(booted[1])}\n`
  );
  expect(lines).toEqual(booted);
  expect(unreadable).toEqual([2]);
  const verdict = judge(lines, undefined, unreadable);
  expect(verdict.verdict).toBe("UNKNOWN");
  expect(verdict.documentReads).toBeNull();
  expect(verdict.why).toEqual(["line 2 of the record is no request record"]);
});

test("a route matches the paths Go's router gives it", () => {
  expect(
    routeMatches("/api/v1/artifacts/{id}/versions/{number}", "/api/v1/artifacts/plan-1/versions/2")
  ).toBe(true);
  expect(
    routeMatches("/api/v1/artifacts/{id}/versions/{number}", "/api/v1/artifacts/plan-1/versions")
  ).toBe(false);
  expect(
    routeMatches(
      "/api/v1/artifacts/{id}/versions/{number}",
      "/api/v1/artifacts/plan-1/versions/2/reviews"
    )
  ).toBe(false);
  expect(routeMatches("/api/v1/artifacts/{id}", "/api/v1/artifacts/")).toBe(false);
  expect(
    routeMatches(
      "/api/v1/issues/{key}/artifacts/{slug}/text",
      "/api/v1/issues/SN1-1/artifacts/plan%2Dmd/text"
    )
  ).toBe(true);
  expect(routeMatches("/api/v1/artifacts/{id}/text", "/api/v1/%61rtifacts/a/text")).toBe(true);
  expect(routeMatches("/files/{rest...}", "/files/a/b")).toBe(true);
});

type Route = { method: string; path: string };

function declaredRoutes(): Route[] {
  const routes: Route[] = [];
  for (const file of readdirSync(routeDirectory).sort()) {
    if (!file.startsWith("route_") || !file.endsWith(".go") || file.endsWith("_test.go")) continue;
    const named = /^route_(.+)\+([a-z]+)\.go$/.exec(file);
    if (named === null) throw new Error(`${file} is no route_<path>+<method>.go`);
    const segments: string[] = [];
    let segment = "";
    let depth = 0;
    for (const ch of named[1]) {
      if (ch === "{") depth += 1;
      if (ch === "}") depth -= 1;
      if (ch === "_" && depth === 0) {
        segments.push(segment);
        segment = "";
      } else segment += ch;
    }
    segments.push(segment);
    const path = `/${segments.map((part) => (part === "~test" ? "_test" : part)).join("/")}`;
    const method = named[2].toUpperCase();
    const source = readFileSync(join(routeDirectory, file), "utf8");
    const declared = /Method:\s*http\.Method([A-Za-z]+)/.exec(source);
    if (declared === null || declared[1].toUpperCase() !== method)
      throw new Error(`${file} declares the method ${declared?.[1] ?? "nothing"}, not ${method}`);
    const literal = /Pattern:\s*"([^"]*)"/.exec(source);
    const row = source.includes("declareRow(");
    if (literal !== null && (row ? `/api/v2${literal[1]}` : literal[1]) !== path)
      throw new Error(`${file} declares the pattern ${literal[1]}, which its name does not encode`);
    routes.push({ method, path });
    if (row && !/Versions:\s*onlyV2\b/.test(source))
      routes.push({ method, path: `/api/v1${path.slice("/api/v2".length)}` });
  }
  return routes;
}

const watchedWords =
  /artifact|document|version|block|review|approv|text|plan|spec|check|result|decision|gate/;

// The input here is the file tools/egress-recorder writes and its own Go test pins, so a field the
// recorder renames and the counter does not fails in one of the two.
test("an event feed read without omit_diffs is a document read, and with it is not", () => {
  const recorded = join(import.meta.dir, "..", "..", "tools", "egress-recorder", "testdata", "record.jsonl");
  const { lines, unreadable } = parseRecord(readFileSync(recorded, "utf8"));
  expect(unreadable).toEqual([]);
  expect(omitDiffsFeeds.length).toBeGreaterThan(0);
  for (const feed of omitDiffsFeeds) {
    const path = feed.replace("{key}", "LEGION-208");
    const read = lines.filter((line) => line.path === path);
    expect(read.length).toBe(2);
    const asked = read.filter((line) => omitsDiffs(line));
    expect(asked.length).toBe(1);
    expect(documentRoute(asked[0]!)).toBeUndefined();
    const unasked = read.filter((line) => !omitsDiffs(line));
    expect(unasked.length).toBe(1);
    expect(documentRoute(unasked[0]!)).toBe(feed);
  }
});

test("every GET route of Dispatch under a document path or named for a document's parts is classified", () => {
  const routes = declaredRoutes();
  expect(routes.length).toBeGreaterThan(400);
  const gets = new Set(routes.filter((route) => route.method === "GET").map((route) => route.path));
  const documents = new Set(documentReadRoutes);
  const classified = new Set([...documentReadRoutes, ...Object.keys(notDocumentReadRoutes)]);
  const underDocuments = [...gets].filter((path) => path.split("/").includes("artifacts"));
  expect(underDocuments.length).toBeGreaterThan(40);
  expect(underDocuments.filter((path) => !documents.has(path))).toEqual([]);
  expect([...gets].filter((path) => watchedWords.test(path) && !classified.has(path))).toEqual([]);
  expect([...classified].filter((path) => !gets.has(path))).toEqual([]);
  expect(documentReadRoutes.filter((path) => path in notDocumentReadRoutes)).toEqual([]);
});
