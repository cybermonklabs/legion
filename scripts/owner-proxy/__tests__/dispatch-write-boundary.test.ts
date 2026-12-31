import { expect, test } from "bun:test";
import { existsSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { attestDispatchFixture } from "./fixtures/dispatch-attestation.ts";

const commands = new URL("../../../skills/owner-proxy/scripts/lib/commands.ts", import.meta.url)
  .pathname;

async function fixture(
  isolated: boolean,
  capped = false,
  updateOrigin = false,
  wrapped = false,
  subprocesses?: { argv: string[][]; githubHost?: string }
) {
  const dir = mkdtempSync(join(tmpdir(), "owner-proxy-write-boundary-"));
  try {
    const log = join(dir, "dispatch.log");
    const originsPath = join(dir, "origins.log");
    const state = join(dir, "state");
    const script = join(dir, "run.ts");
    writeFileSync(
      join(dir, "dispatch"),
      '#!/bin/sh\nprintf "%s\\n" "$*" >> "$FIXTURE_LOG"\nprintf "%s\\n" "$DISPATCH_URL" >> "$FIXTURE_ORIGINS"\nprintf "{}\\n"\n',
      { mode: 0o700 }
    );
    writeFileSync(
      join(dir, "gh"),
      '#!/bin/sh\nprintf "gh %s\\n" "$*" >> "$FIXTURE_LOG"\nprintf "%s\\n" "$DISPATCH_URL" >> "$FIXTURE_ORIGINS"\nprintf "{}\\n"\n',
      { mode: 0o700 }
    );
    writeFileSync(
      join(dir, "agent-secrets"),
      '#!/bin/sh\nwhile [ "$#" -gt 0 ] && [ "$1" != -- ]; do shift; done\nshift\nexec "$@"\n',
      { mode: 0o700 }
    );
    writeFileSync(
      script,
      `import { captureCommand } from ${JSON.stringify(commands)};
Date.now = () => 1800000001000;
${updateOrigin ? 'process.env.DISPATCH_URL = "http://127.0.0.1:32111";' : ""}
const execute = (cmd) => captureCommand(cmd, {timeoutMs: 1000});
const run = async () => {
const results = [];
for (const command of ${JSON.stringify(subprocesses?.argv ?? null)} ?? [
  ["dispatch", "api", "--path", "/api/v1/issues/PROBE-1"],
  ["dispatch", "doc-edit", "--ref", "dispatch://PROBE/artifact/plain-md"],
  ["dispatch", "comment", "--ref", "dispatch://PROBE-1"],
  ["agent-secrets", "READER=DISPATCH_TOKEN", "--", "dispatch", "api", "--method=POST", "--path", "/api/v1/issues/PROBE-1/asks"],
  ["dispatch", "api", "--method", "GET", "--method", "POST", "--path", "/api/v1/issues/PROBE-1/comments"],
  ${wrapped ? '["/usr/bin/env", "dispatch", "comment", "--ref", "dispatch://PROBE-4"], ["agent-secrets", "READER=DISPATCH_TOKEN", "--", "/usr/bin/env", "dispatch", "comment", "--ref", "dispatch://PROBE-5"],' : ""}
  ${capped ? '["dispatch", "comment", "--ref", "dispatch://PROBE-2"], ["dispatch", "comment", "--ref", "dispatch://PROBE-3"],' : ""}
]) results.push((await execute(command)).code);
return results;
};
console.log(JSON.stringify(await run()));
`
    );
    const origin = isolated ? "http://127.0.0.1:32111" : "https://dispatch.example.invalid";
    const attestation = isolated ? attestDispatchFixture(dir, origin) : {};
    const child = Bun.spawnSync([process.execPath, script], {
      cwd: dir,
      env: {
        PATH: `${dir}:${process.env.PATH}`,
        XDG_STATE_HOME: state,
        FIXTURE_LOG: log,
        FIXTURE_ORIGINS: originsPath,
        GH_HOST: subprocesses?.githubHost ?? "github.com",
        ...attestation,
        DISPATCH_URL: updateOrigin ? "https://dispatch.example.invalid" : origin,
      },
    });
    expect(child.exitCode, child.stderr.toString()).toBe(0);
    const calls = readFileSync(log, "utf8").trimEnd().split("\n");
    const origins = readFileSync(originsPath, "utf8").trimEnd().split("\n");
    const codes = JSON.parse(child.stdout.toString());
    const journal = join(state, "legion", "owner-proxy", "reports.jsonl");
    const refusals = existsSync(journal)
      ? readFileSync(journal, "utf8")
          .trimEnd()
          .split("\n")
          .map((line) => JSON.parse(line))
      : [];
    return { calls, codes, origins, refusals };
  } finally {
    rmSync(dir, { recursive: true });
  }
}

test("the command boundary bars visible writes to an unattested Dispatch destination", async () => {
  const { calls, codes, refusals } = await fixture(false);
  expect(codes).toEqual([0, 0, 77, 77, 77]);
  expect(calls).toEqual([
    "api --path /api/v1/issues/PROBE-1",
    "doc-edit --ref dispatch://PROBE/artifact/plain-md",
  ]);
  expect(refusals).toMatchObject([
    { type: "destination_refused", destination: "dispatch://PROBE-1" },
    { type: "destination_refused", destination: "/api/v1/issues/PROBE-1/asks" },
    { type: "destination_refused", destination: "/api/v1/issues/PROBE-1/comments" },
  ]);
});

test("the same command boundary permits the explicit isolated comment and ask", async () => {
  const { calls, codes } = await fixture(true);
  expect(codes).toEqual([0, 0, 0, 0, 0]);
  expect(calls).toEqual([
    "api --path /api/v1/issues/PROBE-1",
    "doc-edit --ref dispatch://PROBE/artifact/plain-md",
    "comment --ref dispatch://PROBE-1",
    "api --method=POST --path /api/v1/issues/PROBE-1/asks",
    "api --method GET --method POST --path /api/v1/issues/PROBE-1/comments",
  ]);
});

test("all person-visible command paths share one attempted-post cap in a fixed window", async () => {
  const { calls, codes, refusals } = await fixture(true, true);
  expect(codes).toEqual([0, 0, 0, 0, 0, 78, 78]);
  expect(calls).toHaveLength(5);
  expect(refusals).toMatchObject([
    { type: "report_post_refused", destination: "dispatch://PROBE-2" },
    { type: "report_post_refused", destination: "dispatch://PROBE-3" },
  ]);
});

test("the subprocess uses the same updated origin that passed admission", async () => {
  const { codes, origins } = await fixture(true, false, true);
  expect(codes).toEqual([0, 0, 0, 0, 0]);
  expect(origins.slice(2)).toEqual([
    "http://127.0.0.1:32111",
    "http://127.0.0.1:32111",
    "http://127.0.0.1:32111",
  ]);
});

test("an unsupported wrapper cannot start a visible write directly or through the broker", async () => {
  const { calls, codes } = await fixture(false, false, false, true);
  expect(codes).toEqual([0, 0, 77, 77, 77, 77, 77]);
  expect(calls).toHaveLength(2);
});

test("the command boundary refuses unaudited Dispatch method files", async () => {
  const endpoint = "/api/v1/issues/PROBE-1/comments";
  const { calls, codes } = await fixture(true, false, false, false, {
    argv: [
      ["dispatch", "api", "--method", "GET", "--path", endpoint],
      ["dispatch", "api", "--method-file", "method.txt", "--path", endpoint],
      [
        "agent-secrets",
        "READER=DISPATCH_TOKEN",
        "--",
        "dispatch",
        "api",
        "--method-file=method.txt",
        "--path",
        endpoint,
      ],
    ],
  });
  expect(codes).toEqual([0, 77, 77]);
  expect(calls).toEqual([`api --method GET --path ${endpoint}`]);
});

const comments = "repos/example/project/issues/2/comments";
const rerun = "repos/example/project/actions/jobs/55/rerun";
const loopback = "127.0.0.1:32111";

test("the GitHub command boundary blocks live comments and job reruns before spawn", async () => {
  const { calls, codes, refusals } = await fixture(true, false, false, false, {
    githubHost: "github.example.invalid",
    argv: [
      ["gh", "api", "--include", comments],
      ["gh", "api", "--hostname", "github.com", "--method", "POST", comments, "-f", "body=hello"],
      ["gh", "api", "--hostname=github.com", "--method=POST", rerun],
      ["gh", "api", "-XPOST", rerun],
      ["gh", "api", "--hostname", loopback, "--hostname=github.com", "-X", "POST", rerun],
    ],
  });
  expect(calls).toEqual(["gh api --include repos/example/project/issues/2/comments"]);
  expect(codes).toEqual([0, 77, 77, 77, 77]);
  expect(refusals.map((row) => row.type)).toEqual(Array(4).fill("destination_refused"));
});

test("the GitHub command boundary blocks implicit writes to an unattested destination", async () => {
  const { calls, codes } = await fixture(false, false, false, false, {
    argv: [
      ["gh", "api", "--include", comments],
      ["gh", "api", comments, "-fbody=hello"],
      ["gh", "api", comments, "--raw-field=body=hello"],
      ["gh", "api", comments, "-F", "body=hello"],
      ["gh", "api", comments, "--field", "body=hello"],
      ["gh", "api", comments, "--input", "-"],
      ["gh", "api", comments, "--input=payload.json"],
      [
        "gh",
        "api",
        "graphql",
        "-f",
        'query=query Read{viewer{login}} mutation Write{addComment(input:{subjectId:"id",body:"hello"}){clientMutationId}}',
        "-f",
        "operationName=Write",
      ],
      [
        "gh",
        "api",
        "graphql?query=mutation%7BaddComment%7BclientMutationId%7D%7D",
        "-f",
        "query=query{viewer{login}}",
      ],
    ],
  });
  expect(calls).toEqual(["gh api --include repos/example/project/issues/2/comments"]);
  expect(codes).toEqual([0, 77, 77, 77, 77, 77, 77, 77, 77]);
});

test("the GitHub command boundary refuses unclassified commands even with an attestation", async () => {
  const { calls, codes } = await fixture(true, false, false, false, {
    argv: [
      ["gh", "api", "--include", comments],
      ["gh", "api", "--hostname", loopback, "--method=PURGE", comments],
      ["gh", "api", "--hostname", loopback, "-XPOST", `https://api.github.com/${comments}`],
      ["gh", "issue", "comment", "2", "--body", "hello"],
    ],
  });
  expect(calls).toEqual(["gh api --include repos/example/project/issues/2/comments"]);
  expect(codes).toEqual([0, 77, 77, 77]);
});

test("the GitHub command boundary permits REST and GraphQL reads without an attestation", async () => {
  const { calls, codes } = await fixture(false, false, false, false, {
    argv: [
      ["gh", "api", "--include", comments],
      [
        "gh",
        "api",
        "--hostname",
        "github.com",
        "--method",
        "GET",
        "--paginate",
        "--slurp",
        "orgs/example/audit-log?per_page=100",
      ],
      ["gh", "api", "repos/example/project/issues", "-XGET", "-F", "per_page=1"],
      ["gh", "api", "--method=HEAD", comments],
      [
        "gh",
        "api",
        "graphql",
        "--hostname",
        "github.com",
        "-f",
        "query=query{viewer{login}}",
        "-F",
        "number=2",
      ],
    ],
  });
  expect(codes).toEqual([0, 0, 0, 0, 0]);
  expect(calls).toEqual([
    "gh api --include repos/example/project/issues/2/comments",
    "gh api --hostname github.com --method GET --paginate --slurp orgs/example/audit-log?per_page=100",
    "gh api repos/example/project/issues -XGET -F per_page=1",
    "gh api --method=HEAD repos/example/project/issues/2/comments",
    "gh api graphql --hostname github.com -f query=query{viewer{login}} -F number=2",
  ]);
});

test("only literal raw queries qualify for the GraphQL read exemption", async () => {
  const query = "query=query{viewer{login}}";
  const { calls, codes, refusals } = await fixture(false, false, false, false, {
    argv: [
      ["gh", "api", "graphql", "-F", "number=2", "--raw-field", query],
      ["gh", "api", "graphql", "-F", query],
      ["gh", "api", "graphql", `--field=${query}`],
      ["gh", "api", "graphql", "-f", query, "-F", query],
    ],
  });
  expect(codes).toEqual([0, 77, 77, 77]);
  expect(calls).toEqual([`gh api graphql -F number=2 --raw-field ${query}`]);
  expect(refusals).toMatchObject(
    Array.from({ length: 3 }, () => ({
      type: "destination_refused",
      destination: "github://github.com/graphql",
    }))
  );
});

test("isolated GitHub writes use the same attempted-post cap as Dispatch", async () => {
  const { calls, codes, refusals } = await fixture(true, false, false, false, {
    githubHost: "github.example.invalid",
    argv: [
      ["dispatch", "comment", "--ref", "dispatch://PROBE-1"],
      ["gh", "api", "--hostname", loopback, "--method=POST", comments, "-f", "body=hello"],
      ["gh", "api", `--hostname=${loopback}`, "-XPOST", rerun],
      ["dispatch", "comment", "--ref", "dispatch://PROBE-2"],
    ],
  });
  expect(codes).toEqual([0, 0, 0, 78]);
  expect(calls).toEqual([
    "comment --ref dispatch://PROBE-1",
    "gh api --hostname 127.0.0.1:32111 --method=POST repos/example/project/issues/2/comments -f body=hello",
    "gh api --hostname=127.0.0.1:32111 -XPOST repos/example/project/actions/jobs/55/rerun",
  ]);
  expect(refusals).toMatchObject([
    { type: "report_post_refused", destination: "dispatch://PROBE-2" },
  ]);
});
