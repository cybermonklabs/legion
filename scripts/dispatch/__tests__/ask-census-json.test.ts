import { afterEach, describe, expect, test } from "bun:test";
import { writeFile } from "node:fs/promises";
import { join } from "node:path";
import {
  temporaryDirectories,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories";
import type { Actor } from "../../../packages/contracts/src/dispatch-api";
import type { CensusAsk, CensusReport } from "../ask-census.ts";
import {
  approvalAsk,
  blockAsk,
  edited,
  handedBack,
  opened,
  recordedAt,
} from "./approval-events.ts";
import { censusChildEnvironment } from "./census-child-environment.ts";

const script = join(import.meta.dir, "..", "ask-census.ts");
const makeDirectory = temporaryDirectories("ask-census-json");
const childHome = temporaryDirectory("ask-census-json-home");
const servers: Array<{ stop: (force?: boolean) => void }> = [];

afterEach(() => {
  for (const server of servers.splice(0)) server.stop(true);
});

const from = recordedAt(0);
const to = recordedAt(60);
const EXCLUDED_SESSION = "session-old-plugin";
const CODES_CSV = "# ask-id,code\nquestion-b,design\n";

function sessionAuthor(id: string, machine: string, title: string): Actor {
  return { kind: "session", id, origin: { machine, session_title: title } };
}

function questionAsk(id: string, createdAt: string, author: Actor): CensusAsk {
  return {
    id,
    created_at: createdAt,
    kind: "question",
    block_id: null,
    question: `Which way for ${id}?`,
    author,
  };
}

const reader = sessionAuthor("session-reader", "devbox", "Implement a change");

const issueOneAsks: CensusAsk[] = [
  approvalAsk(2, 2),
  blockAsk("q1"),
  questionAsk("question-a", recordedAt(5), sessionAuthor("session-writer", "agent-box", "Spec")),
];
const issueOneEvents = [opened(1, 1), edited(2, 2, 1, { version: 1 }), handedBack(3, 2)];
const issueTwoAsks: CensusAsk[] = [
  questionAsk("question-b", recordedAt(7), reader),
  questionAsk("question-old", recordedAt(8), sessionAuthor(EXCLUDED_SESSION, "devbox", "Old")),
  questionAsk("question-before", "2026-10-01T09:30:00.000Z", reader),
];

const listedProjects = () =>
  Response.json({ items: [{ key: "TEST" }], total: 1, limit: 200, offset: 0 });

function stubDispatch(projectList: () => Response): string {
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch(request) {
      const url = new URL(request.url);
      if (url.pathname === "/api/v2/projects") return projectList();
      if (url.pathname === "/api/v2/issues") {
        if (url.searchParams.get("project") !== "TEST") {
          return Response.json({ items: [], next: null });
        }
        return Response.json(
          url.searchParams.has("page_token")
            ? { items: [{ key: "TEST-2" }], next: null }
            : { items: [{ key: "TEST-1" }], next: `${url.pathname}${url.search}&page_token=2` }
        );
      }
      if (url.pathname === "/api/v1/issues/TEST-1/asks") return Response.json(issueOneAsks);
      if (url.pathname === "/api/v1/issues/TEST-2/asks") return Response.json(issueTwoAsks);
      if (url.pathname === "/api/v1/issues/TEST-1/events") {
        return Response.json(url.searchParams.get("after") === "0" ? issueOneEvents : []);
      }
      return new Response("not found", { status: 404 });
    },
  });
  servers.push(server);
  return `http://127.0.0.1:${server.port}`;
}

async function spawnCensus(
  args: readonly string[],
  environment: Record<string, string> = {}
): Promise<{ stdout: string; stderr: string; exitCode: number }> {
  const census = Bun.spawn([process.execPath, script, ...args], {
    env: censusChildEnvironment(childHome, environment),
    stdout: "pipe",
    stderr: "pipe",
  });
  const [stdout, stderr, exitCode] = await Promise.all([
    new Response(census.stdout).text(),
    new Response(census.stderr).text(),
    census.exited,
  ]);
  return { stdout, stderr, exitCode };
}

async function census(
  flags: readonly string[],
  projectList: () => Response = listedProjects
): Promise<{
  stdout: string;
  stderr: string;
  exitCode: number;
}> {
  const url = stubDispatch(projectList);
  const codesPath = join(makeDirectory(), "codes.csv");
  await writeFile(codesPath, CODES_CSV);
  return spawnCensus(
    [
      "--from",
      from,
      "--to",
      to,
      "--project",
      "TEST",
      "--exclude-session",
      EXCLUDED_SESSION,
      "--codes",
      codesPath,
      ...flags,
    ],
    { DISPATCH_URL: url, DISPATCH_TOKEN: "token" }
  );
}

function printedRow(index: number, row: object): string[] {
  return [String(index), ...Object.values(row).map(String)];
}

describe("ask census output", () => {
  test("reports the asks in the requested window and excludes the named session", async () => {
    const json = await census(["--json"]);
    expect(json.stderr).toBe("");
    expect(json.exitCode).toBe(0);
    const report: CensusReport = JSON.parse(json.stdout);

    expect(report).toMatchObject({
      totals: { asks: 4, decisionBlocks: 1, standaloneQuestions: 2, approvalRequests: 1 },
      issues: [
        {
          issue: "TEST-1",
          asks: 3,
          decisionBlocks: 1,
          standaloneQuestions: 1,
          approvalRequests: 1,
        },
        {
          issue: "TEST-2",
          asks: 1,
          decisionBlocks: 0,
          standaloneQuestions: 1,
          approvalRequests: 0,
        },
      ],
      approvalRounds: [
        {
          issue: "TEST-1",
          artifactId: "artifact-1",
          inboxRows: 1,
          arrivals: 2,
          humanTurns: 0,
          exceedsHumanTurnBudget: true,
        },
      ],
      standaloneQuestions: [
        { issue: "TEST-1", ask: "question-a", code: "", question: "Which way for question-a?" },
        {
          issue: "TEST-2",
          ask: "question-b",
          code: "design",
          question: "Which way for question-b?",
        },
      ],
      codingTotals: { "to-do": 0, design: 1, "may-I-proceed": 0, operations: 0, uncoded: 1 },
      droppedAsks: 1,
      sessions: [
        {
          sessionId: "session-a",
          machine: "unknown",
          title: "unknown",
          firstAsk: recordedAt(1),
          lastAsk: recordedAt(1),
          asks: 2,
        },
        {
          sessionId: "session-reader",
          machine: "devbox",
          title: "Implement a change",
          firstAsk: recordedAt(7),
          lastAsk: recordedAt(7),
          asks: 1,
        },
        {
          sessionId: "session-writer",
          machine: "agent-box",
          title: "Spec",
          firstAsk: recordedAt(5),
          lastAsk: recordedAt(5),
          asks: 1,
        },
      ],
    });
  });

  test("prints the census as tables without --json", async () => {
    const text = await census([]);
    expect(text.exitCode).toBe(0);
    const printed = text.stdout
      .split("\n")
      .filter((line) => line.startsWith("│"))
      .map((line) =>
        line
          .slice(1, -1)
          .split("│")
          .map((cell) => cell.trim())
      );
    expect(printed).toContainEqual(
      printedRow(0, { asks: 4, decisionBlocks: 1, standaloneQuestions: 2, approvalRequests: 1 })
    );
    expect(printed).toContainEqual(
      printedRow(1, {
        issue: "TEST-2",
        asks: 1,
        decisionBlocks: 0,
        standaloneQuestions: 1,
        approvalRequests: 0,
      })
    );
    expect(printed).toContainEqual(
      printedRow(0, { "to-do": 0, design: 1, "may-I-proceed": 0, operations: 0, uncoded: 1 })
    );
    expect(text.stdout).toContain("Excluded asks from old-plugin sessions: 1");
  });

  test.each([
    ["a project that Dispatch does not list", ["--project", "HIDDEN"], listedProjects, "HIDDEN"],
    [
      "a list of projects that is refused",
      [],
      () => Response.json({ code: "RESTRICTED_MEMBER" }, { status: 403 }),
      "RESTRICTED_MEMBER",
    ],
  ] as const)("prints no census for %s", async (_case, flags, projectList, named) => {
    const refused = await census([...flags, "--json"], projectList);

    expect(refused.stderr).toContain(named);
    expect(refused.exitCode).toBe(1);
    expect(refused.stdout).toBe("");
  });

  test("refuses a value for --json, and keeps every other flag's refusal", async () => {
    const refusals: Array<[readonly string[], string]> = [
      [[], "--from and --to are required"],
      [["--from", to, "--to", from, "--project", "TEST"], "--from must be before --to"],
      [["--from", from, "--to", to], "--project is required: name each project to read"],
      [["--from", from, "--to", to, "--project", ""], "--project requires a project key"],
      [
        ["--from", from, "--to", to, "--project", "TEST", "--exclude-session", ""],
        "--exclude-session requires a session id",
      ],
      [
        ["--from", from, "--to", to, "--project", "TEST", "--codes", ""],
        "--codes requires a file path",
      ],
      [
        ["--from", from, "--to", to, "--project", "TEST", "--json=true"],
        "Option '--json' does not take an argument",
      ],
      [
        ["--from", from, "--to", to, "--project", "TEST", "--json", "true"],
        "Unexpected argument 'true'",
      ],
    ];

    const answered = await Promise.all(
      refusals.map(async ([args, refusal]) => ({ refusal, refused: await spawnCensus(args) }))
    );
    for (const { refusal, refused } of answered) {
      expect(refused.stderr).toContain(refusal);
      expect(refused.exitCode).toBe(1);
      expect(refused.stdout).toBe("");
    }
  });
});
