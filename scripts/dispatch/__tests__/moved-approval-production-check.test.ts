import { describe, expect, test } from "bun:test";
import {
  IDEMPOTENCY_ANSWER_NOT_KEPT,
  IDEMPOTENCY_KEY_COMMITTED,
} from "../../../packages/contracts/src/dispatch-api-constants.ts";
import { DispatchWriteLandedError } from "../../../packages/envoy-client/src/dispatch-http.ts";
import {
  type DispatchWrites,
  type ExpectedMove,
  judgeMoved,
  parseArguments,
  runCheck,
  WRITTEN,
} from "../moved-approval-production-check.ts";
import { UsageError } from "../production-check-runtime.ts";

const ASK = "6f1c0b4a-7d2e-4a19-9f55-2c3d8e4b17a0";
const KEY = "ACME-12";

/** The move the check looks for: the ask its request opened, the issue it made, and the
 *  Verification document it wrote, asked about at version 1 and standing at version 2. */
const EXPECTED: ExpectedMove = {
  askID: ASK,
  issueKey: KEY,
  name: "verification.md",
  requestedVersion: 1,
  version: 2,
};

function document(name: string, requested: number, version: number) {
  return {
    artifact_id: "f4d2b0c6-9a31-4f0e-8f2b-1d6c5a7e9043",
    name,
    requested_version: requested,
    version,
  };
}

/** The report as the server sends it: the spec the request was opened on, untouched, and the
 *  Verification document the write stored a new version of. */
function report(overrides: object = {}) {
  return {
    ask_id: ASK,
    issue: KEY,
    documents: [document("spec.md", 1, 1), document("verification.md", 1, 2)],
    ...overrides,
  };
}

/** `POST /api/v1/artifacts/{id}/edits` as it answers, with the report on its advice or without. */
function answer(moved?: object) {
  return {
    applied: 1,
    changed: true,
    lost_ops: null,
    token: "token",
    unchanged_ops: null,
    version: { number: 2 },
    ...(moved === undefined
      ? {}
      : { advice: { decision_blocks: 0, moved_approval_request: moved } }),
  };
}

describe("the report of a write that moved the request", () => {
  test("another request's ask and another issue are printed as other", () => {
    const foreign = report({ ask_id: "11111111-2222-3333-4444-555555555555", issue: "PRIV-9" });
    expect(judgeMoved(answer(foreign), EXPECTED)).toEqual({
      verdict: "fail",
      line: "moved ask=other issue=other documents=spec.md:1/1,verification.md:1/2 fail",
    });
  });

  test("a document the check did not upload is printed as other, never by name", () => {
    const foreign = report({ documents: [document("private-plan.md", 3, 4)] });
    const judgement = judgeMoved(answer(foreign), EXPECTED);
    expect(judgement).toEqual({
      verdict: "fail",
      line: `moved ask=${ASK} issue=${KEY} documents=other:3/4 fail`,
    });
    expect(judgement.line).not.toContain("private-plan.md");
  });
});

describe("parseArguments", () => {
  test("a value that is not a project key is refused without repeating it", () => {
    let caught: unknown;
    try {
      parseArguments(["--project", "acme-private-name"]);
    } catch (error) {
      caught = error;
    }
    expect(caught).toBeInstanceOf(UsageError);
    expect((caught as UsageError).message).not.toContain("acme-private-name");
  });

  test("an unknown option is refused without repeating it", () => {
    let caught: unknown;
    try {
      parseArguments(["--project", "ACME", "--secret-host-name"]);
    } catch (error) {
      caught = error;
    }
    expect(caught).toBeInstanceOf(UsageError);
    expect((caught as UsageError).message).not.toContain("secret-host-name");
  });
});

const SPEC_ID = "2b7f1d90-4c3a-4e58-9b21-7d0e6a5c4f83";
const VERIFICATION_ID = "c51a7e24-8f60-4b19-83d7-4e2a9c0b6d15";
const NOTES_ID = "9d3c6b08-2a74-4f51-b6e9-0c8f5a1d7243";

/** Every write of a run whose steps all pass, with the close the test hands it: the issue is
 *  made, its three documents are uploaded, the request is opened on the spec, the write of
 *  `verification.md` carries the report and the write of `notes.md` carries none. */
function writes(close: DispatchWrites["close"]): DispatchWrites {
  return {
    healthz: async () => ({ ok: true, commit: "0123abcd", schema_version: 88 }),
    createIssue: async () => ({ key: KEY, primary_artifact_id: SPEC_ID, created: true }),
    setStatus: async () => ({ status: "in_progress" }),
    upload: async (_key, name) => ({
      artifact: { id: name === "verification.md" ? VERIFICATION_ID : NOTES_ID },
      version: { number: 1 },
    }),
    requestApproval: async () => ({ ask: { id: ASK }, version: 1 }),
    edit: async (artifactID) => (artifactID === VERIFICATION_ID ? answer(report()) : answer()),
    close,
    listIssues: async () => [],
    readIssue: async () => ({ status: "in_progress" }),
    listArtifacts: async () => [],
    openAsks: async () => [],
    docEditCommand: async () => ({ code: 0, line: true }),
  };
}

/** What Dispatch throws for a write that landed before its answer was lost. */
function landed(method: string): DispatchWriteLandedError {
  return new DispatchWriteLandedError(
    IDEMPOTENCY_KEY_COMMITTED,
    409,
    method,
    "http://dispatch.test/api"
  );
}

describe("a write that landed with no answer to give", () => {
  // The project as the read backs find it: an earlier run's scratch issue, closed; another
  // issue; and this run's, the newest open issue holding the scratch title, still in triage.
  const issues = [
    { key: "ACME-3", title: WRITTEN.title, status: "done", created_at: "2026-11-17T10:00:00Z" },
    {
      key: "ACME-11",
      title: "Another issue",
      status: "triage",
      created_at: "2026-11-18T10:00:00Z",
    },
    { key: KEY, title: WRITTEN.title, status: "triage", created_at: "2026-11-18T09:00:00.123456Z" },
  ].map((issue) => ({ ...issue, primary_artifact_id: issue.key === KEY ? SPEC_ID : "other" }));

  test("is read back, and the run goes on from what it made", async () => {
    const closed: string[] = [];
    const statusRead: string[] = [];
    const run: DispatchWrites = {
      ...writes(async () => ({ status: "done" })),
      createIssue: async () => {
        throw landed("POST");
      },
      setStatus: async () => {
        throw new DispatchWriteLandedError(
          IDEMPOTENCY_ANSWER_NOT_KEPT,
          200,
          "PATCH",
          "http://dispatch.test/api"
        );
      },
      upload: async () => {
        throw landed("POST");
      },
      requestApproval: async () => {
        throw landed("POST");
      },
      close: async (key) => {
        closed.push(key);
        throw landed("PATCH");
      },
      listIssues: async () => issues,
      readIssue: async (key) => {
        statusRead.push(key);
        return { status: closed.length > 0 ? "done" : "in_progress" };
      },
      listArtifacts: async () => [
        { id: SPEC_ID, name: "spec.md", versions: [{ number: 1 }] },
        { id: VERIFICATION_ID, name: "verification.md", versions: [{ number: 1 }] },
        { id: NOTES_ID, name: "notes.md", versions: [{ number: 1 }] },
      ],
      openAsks: async () => [
        { id: "a-question", kind: "question", approval: null },
        { id: ASK, kind: "approval", approval: { artifact_id: SPEC_ID, requested_version: 1 } },
      ],
    };
    const out: string[] = [];
    const code = await runCheck(parseArguments(["--project", "ACME"]), run, (line) =>
      out.push(line)
    );
    expect(out.filter((line) => line.includes("landed"))).toEqual([
      "scratch landed: read back",
      "status landed: read back",
      "upload landed: read back",
      "upload landed: read back",
      "request landed: read back",
      "close landed: read back",
    ]);
    expect(out).toContain(`scratch issue=${KEY} documents=spec.md,verification.md,notes.md pass`);
    expect(out).toContain(`request ask=${ASK} include-verification=yes pass`);
    expect(out).toContain(`close issue=${KEY} status=done pass`);
    expect(closed).toEqual([KEY]);
    expect(statusRead).toEqual([KEY, KEY]);
    expect(out.at(-1)).toBe("all 3 assertions passed");
    expect(code).toBe(0);
  });

  test("is reported as landed, not as transport, when the read back finds nothing it made", async () => {
    const run: DispatchWrites = {
      ...writes(async () => ({ status: "done" })),
      createIssue: async () => {
        throw landed("POST");
      },
      listIssues: async () => issues.filter((issue) => issue.key !== KEY),
    };
    const out: string[] = [];
    const code = await runCheck(parseArguments(["--project", "ACME"]), run, (line) =>
      out.push(line)
    );
    expect(out).toContain("scratch unavailable: landed");
    expect(out.some((line) => line.startsWith("close "))).toBe(false);
    expect(code).toBe(2);
  });

  test("fails the status write when the read back finds the issue in another status", async () => {
    const closed: string[] = [];
    const run: DispatchWrites = {
      ...writes(async (key) => {
        closed.push(key);
        return { status: "done" };
      }),
      setStatus: async () => {
        throw landed("PATCH");
      },
      readIssue: async () => ({ status: "triage" }),
    };
    const out: string[] = [];
    const code = await runCheck(parseArguments(["--project", "ACME"]), run, (line) =>
      out.push(line)
    );
    expect(out).toContain("status landed: read back");
    expect(out).toContain(`status issue=${KEY} status=other fail`);
    expect(out.some((line) => line.startsWith("scratch issue="))).toBe(false);
    expect(out.some((line) => line.startsWith("request "))).toBe(false);
    expect(out).toContain(`close issue=${KEY} status=done pass`);
    expect(closed).toEqual([KEY]);
    expect(code).toBe(2);
  });
});
