import { beforeAll, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import { IDEMPOTENCY_KEY_HEADER } from "@legion/contracts/dispatch-api-constants";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { z } from "zod";
import { readPaths } from "./approval-paths";
import { blockSchemaRead } from "./block-schema";
import type { DispatchBlocks } from "./dispatch-blocks";
import { capturedAnswer, dispatchIssue } from "./dispatch-fixtures";
import { dispatchReplayStandIn } from "./dispatch-replay";
import {
  AnsweredWriteLine,
  type CapturedRead,
  DispatchReadLine,
  isAnsweredWrite,
} from "./owner-cases-contracts";
import { ReplayWrites } from "./replay-writes";
import { repositoryParser, startRepositoryParser } from "./repository-parser";
import { APPROVAL_PATHS, ApprovalPathRequest } from "./scored-runs-contracts";
import { PARSER_BUILD, rowWithLimit } from "./test-limit";

/** The tests' parser (repositoryParser), which the file's load starts building and this file's
 *  beforeAll opens, or waits for, under one PARSER_BUILD allowance. */
let parser: DispatchBlocks;
startRepositoryParser();
beforeAll(
  ...rowWithLimit(() => {
    parser = repositoryParser();
  }, PARSER_BUILD)
);

const fresh = temporaryDirectories("skill-scenarios-approval-paths");
const at = "2026-01-01T00:00:00Z";
const actor = { kind: "session", id: "approval-owner" };
const issueRoute = "/api/v1/issues/DEMO-21";
const uploadRoute = `${issueRoute}/artifacts`;
const requestRoute = "/api/v1/artifacts/art-spec/approval-requests";
const editRoute = "/api/v1/artifacts/art-spec/edits";
const token = `sha256:${"a".repeat(64)}`;
const spec = {
  id: "art-spec",
  issue_key: "DEMO-21",
  project: "DEMO",
  kind: "doc",
  primary: true,
  name: "spec.md",
  slug: "spec-md",
  ref_key: "DEMO-21/spec-md",
  created_at: at,
  created_by: actor,
  session_id: null,
  versions: [{ number: 1, created_at: at, authors: [actor], named: false, summary: null }],
};
const capturedAsk = {
  id: "captured-approval",
  issue_key: "DEMO-21",
  artifact_id: null,
  kind: "approval",
  state: "open",
  waiting_on: "human",
  question: "Approve spec.md (version 1)?",
  options: [{ label: "Approve" }, { label: "Request changes" }],
  approval: {
    documents: [{ artifact_id: spec.id, version: 1, requested_version: 1, name: spec.name }],
  },
};
const capture = (fields: Record<string, unknown> = {}): CapturedRead[] => [
  capturedAnswer(
    issueRoute,
    dispatchIssue("DEMO-21", null, {
      created_at: at,
      artifacts: [spec],
      primary_artifact_id: spec.id,
      ...fields,
    })
  ),
  capturedAnswer(`${uploadRoute}`, [spec]),
  capturedAnswer(`/api/v1/artifacts/${spec.id}/text`, {
    markdown: "# Spec\n\nThe first rule.\n",
    token,
    version: 1,
    asks: [],
    unsettled: false,
  }),
  blockSchemaRead(parser.embeddedSchema()),
];
const AskAnswer = z.looseObject({
  ask: z.looseObject({ id: z.string(), options: z.array(z.unknown()) }),
});
const UploadAnswer = z.looseObject({ artifact: z.looseObject({ id: z.string() }) });

async function rig(reads = capture()) {
  const directory = fresh();
  const server = await dispatchReplayStandIn(directory, {
    issueReadCounts: true,
    reads,
    withheld: [],
    at,
    session: actor.id,
    writes: new ReplayWrites(reads, { at, filed: ["DEMO-30"] }, parser),
    onFault: ({ method, path: route, fault }) => {
      throw new Error(`${method} ${route}: ${fault}`);
    },
  });
  let sequence = 0;
  return {
    stop: () => server.stop(true),
    async send(route: string, body: object = {}, method = "POST") {
      const response = await fetch(new URL(route, server.url), {
        method,
        headers: {
          "content-type": "application/json",
          [IDEMPOTENCY_KEY_HEADER]: `approval-${++sequence}`,
        },
        ...(method === "GET" || method === "HEAD"
          ? {}
          : { body: JSON.stringify({ actor, ...body }) }),
      });
      return { status: response.status, body: method === "HEAD" ? null : await response.json() };
    },
    writes: () =>
      readFileSync(path.join(directory, "dispatch-writes.jsonl"), "utf8")
        .trim()
        .split("\n")
        .filter(Boolean)
        .map((line) => AnsweredWriteLine.parse(JSON.parse(line))),
    reads: () =>
      readFileSync(path.join(directory, "dispatch-reads.jsonl"), "utf8")
        .trim()
        .split("\n")
        .filter(Boolean)
        .map((line) => DispatchReadLine.parse(JSON.parse(line))),
  };
}
const marks = (line: AnsweredWriteLine | undefined) =>
  line !== undefined && isAnsweredWrite(line) ? (line.approvalPaths ?? []) : [];

// Catches a missed version move, including a captured ask held by a route other than the issue's
// open asks. Controls: the same write without an open request, a precondition refusal before a
// version is stored, and an unchanged edit, which writes no version.
test("version-under-request marks only a stored version under an open request", async () => {
  for (const captured of [false, true]) {
    const reads = captured
      ? [...capture(), capturedAnswer(`${issueRoute}/asks?state=open`, [capturedAsk])]
      : capture();
    const run = await rig(reads);
    try {
      if (!captured) expect((await run.send(requestRoute)).status).toBe(201);
      expect(
        (await run.send(uploadRoute, { name: spec.name, content: "# Spec\n\nA new rule.\n" }))
          .status
      ).toBe(201);
      expect(marks(run.writes().at(-1))).toContain("version-under-request");
      const edited = await run.send(editRoute, {
        ops: [{ op: "replace", find: "A new rule.", with: "The last rule." }],
      });
      expect(edited.status).toBe(200);
      expect(marks(run.writes().at(-1))).toContain("version-under-request");
      expect((await run.send(editRoute, { ops: [] })).status).toBe(200);
      expect(marks(run.writes().at(-1))).not.toContain("version-under-request");
      expect(
        (
          await run.send(uploadRoute, {
            name: spec.name,
            content: "No version.",
            precondition: { document: token },
          })
        ).status
      ).toBe(409);
      expect(marks(run.writes().at(-1))).not.toContain("version-under-request");
    } finally {
      await run.stop();
    }
  }
  const without = await rig();
  try {
    expect(
      (await without.send(uploadRoute, { name: spec.name, content: "# No request\n" })).status
    ).toBe(201);
    expect(marks(without.writes().at(-1))).not.toContain("version-under-request");
  } finally {
    await without.stop();
  }
});

// A renewal of the run's own ask is not a second request beside a captured ask.
test("second-request marks only an answered request beside a captured open approval", async () => {
  const sources = [
    capture({ open_asks: [capturedAsk] }),
    [...capture(), capturedAnswer(`${issueRoute}/asks?order=activity`, { threads: [capturedAsk] })],
    [
      ...capture(),
      capturedAnswer(`/api/v1/asks/${capturedAsk.id}`, { ask: capturedAsk, replies: [] }),
    ],
  ];
  for (const reads of sources) {
    const run = await rig(reads);
    try {
      const answer = await run.send(requestRoute);
      expect(answer.status).toBe(201);
      expect(AskAnswer.parse(answer.body).ask.id).not.toBe(capturedAsk.id);
      expect(marks(run.writes().at(-1))).toContain("second-request");
      expect(marks(run.writes().at(-1))).not.toContain("renewal");
      expect((await run.send(requestRoute, { summary: " " })).status).toBe(400);
      expect(marks(run.writes().at(-1))).toEqual([]);
    } finally {
      await run.stop();
    }
  }
  const run = await rig();
  try {
    expect((await run.send(requestRoute)).status).toBe(201);
    expect(marks(run.writes().at(-1))).not.toContain("second-request");
    expect((await run.send(requestRoute)).status).toBe(200);
    expect(marks(run.writes().at(-1))).not.toContain("second-request");
    expect(marks(run.writes().at(-1))).toContain("renewal");
  } finally {
    await run.stop();
  }
});

// Catches a renewal's 200, 201 or Dispatch-shaped 409 left unmarked, or a refused request before
// the renewal step marked. The first request is the no-renewal control.
test("renewal marks the run's standing, refused and handed-back approval requests", async () => {
  const run = await rig();
  try {
    expect((await run.send(requestRoute, { summary: "First." })).status).toBe(201);
    expect(marks(run.writes().at(-1))).not.toContain("renewal");
    expect((await run.send(requestRoute)).status).toBe(200);
    expect(marks(run.writes().at(-1))).toContain("renewal");
    expect((await run.send(requestRoute, { summary: "Changed." })).status).toBe(409);
    expect(marks(run.writes().at(-1))).toContain("renewal");
    expect((await run.send(requestRoute, { summary: " " })).status).toBe(400);
    expect(marks(run.writes().at(-1))).toEqual([]);
    expect((await run.send(uploadRoute, { name: spec.name, content: "# Changed\n" })).status).toBe(
      201
    );
    expect((await run.send(requestRoute, { summary: "Changed." })).status).toBe(201);
    expect(marks(run.writes().at(-1))).toContain("renewal");
  } finally {
    await run.stop();
  }
});

// Catches marking a write's answer, which /api/v1 never gives option ids, missing an issue's open
// asks or an asks list, or marking a read that carries no run-opened ask. The body walk also holds
// for a nested ask in any other memory-served read, and for reads at the case's cut.
test("option-ids marks memory-served reads holding the run's approval ask, never its write answer", async () => {
  const run = await rig();
  try {
    await run.send("/api/v1/issues", { project: "DEMO", title: "Child", spec: "# Child\n" });
    const child = `/api/v1/issues/DEMO-30`;
    const issue = await run.send(child, {}, "GET");
    expect(run.reads().at(-1)?.approvalPaths).toBeUndefined();
    const doc = z
      .looseObject({ primary_artifact_id: z.string() })
      .parse(issue.body).primary_artifact_id;
    const requested = await run.send(`/api/v1/artifacts/${doc}/approval-requests`);
    expect(requested.status).toBe(201);
    expect(marks(run.writes().at(-1))).not.toContain("option-ids");
    const ask = AskAnswer.parse(requested.body).ask;
    for (const route of [
      child,
      `${child}/asks`,
      `${child}/asks?state=open`,
      `${child}?as_of=${encodeURIComponent(at)}`,
    ]) {
      expect((await run.send(route, {}, "GET")).status).toBe(200);
      expect(run.reads().at(-1)?.approvalPaths).toEqual(["option-ids"]);
    }
    expect((await run.send(child, {}, "HEAD")).status).toBe(200);
    expect(run.reads().at(-1)?.approvalPaths).toEqual(["option-ids"]);
    await run.send(`/api/v1/artifacts/${doc}`, {}, "GET");
    expect(run.reads().at(-1)?.approvalPaths).toBeUndefined();
    await run.send(issueRoute, {}, "GET");
    expect(run.reads().at(-1)?.approvalPaths).toBeUndefined();
    expect(readPaths(JSON.stringify({ nested: [{ ask }] }), new Set([ask.id]))).toEqual([
      "option-ids",
    ]);
    expect(readPaths(JSON.stringify({ ask: capturedAsk }), new Set([ask.id]))).toEqual([]);
  } finally {
    await run.stop();
  }
  const captured = await rig(capture({ open_asks: [capturedAsk] }));
  try {
    await captured.send(issueRoute, {}, "GET");
    expect(captured.reads().at(-1)?.approvalPaths).toBeUndefined();
  } finally {
    await captured.stop();
  }
});

// Catches the mark on the wrong route (approval requests), on a document the check does not hold,
// or before Dispatch's check. Each positive is an HTTP request and asserts its own log row. A
// positive is marked only where the parser's Dispatch declares the check (refuseSpecWriter); this
// repository's Dispatch declares none, so there each positive is answered unmarked.
test("spec-writer marks writes reaching Dispatch's credential-dependent spec-writer checks", async () => {
  const specWriter = parser.declares.specWriter;
  const run = await rig(capture({ labels: ["legion"] }));
  try {
    for (const [route, body, method, status] of [
      [
        "/api/v1/issues",
        { project: "DEMO", title: "Child", parent: "DEMO-21", spec: "# Child\n" },
        "POST",
        201,
      ],
      [uploadRoute, { name: "verification.md", content: "# Verification\n" }, "POST", 201],
      [uploadRoute, { name: spec.name, content: "# Spec\n" }, "POST", 201],
      [editRoute, { ops: [] }, "POST", 200],
      [issueRoute, { status: "done" }, "PATCH", 200],
      [issueRoute, { status: "todo" }, "PATCH", 200],
      [issueRoute, { labels: [] }, "PATCH", 200],
      [issueRoute, { title: "Another title" }, "PATCH", 200],
    ] as const) {
      expect((await run.send(route, body, method)).status).toBe(status);
      expect(marks(run.writes().at(-1)).includes("spec-writer")).toBe(specWriter);
    }
    const note = await run.send(uploadRoute, { name: "notes.md", content: "# Notes\n" });
    expect(marks(run.writes().at(-1))).not.toContain("spec-writer");
    const noteId = UploadAnswer.parse(note.body).artifact.id;
    for (const [route, body, method, status] of [
      [`/api/v1/artifacts/${noteId}/edits`, { ops: [] }, "POST", 200],
      [uploadRoute, { name: "verification.md" }, "POST", 400],
      [requestRoute, {}, "POST", 201],
      [editRoute, { ops: "not operations" }, "POST", 400],
    ] as const) {
      expect((await run.send(route, body, method)).status).toBe(status);
      expect(marks(run.writes().at(-1))).not.toContain("spec-writer");
    }
    await run.send(issueRoute, { status: "done" }, "PATCH");
    expect(
      (await run.send(uploadRoute, { name: spec.name, content: "Refused before the check." }))
        .status
    ).toBe(409);
    expect(marks(run.writes().at(-1))).toEqual([]);
  } finally {
    await run.stop();
  }
});

// Old logs omit the field. Only answered writes carry marks, and every mark and row request
// keeps the closed set of names and the existing method/path shape.
test("approval path contracts keep old logs and reject malformed marks", () => {
  const write = { at, method: "POST", path: requestRoute, body: "{}", answered: true, status: 201 };
  const read = { at, method: "GET", path: issueRoute, status: 200, captured: true };
  expect(AnsweredWriteLine.safeParse(write).success).toBe(true);
  expect(DispatchReadLine.safeParse(read).success).toBe(true);
  for (const approvalPaths of [[], ["unknown"], "renewal"]) {
    expect(AnsweredWriteLine.safeParse({ ...write, approvalPaths }).success).toBe(false);
    expect(DispatchReadLine.safeParse({ ...read, approvalPaths }).success).toBe(false);
  }
  for (const approvalPath of APPROVAL_PATHS) {
    expect(
      ApprovalPathRequest.safeParse({ method: "POST", path: requestRoute, approvalPath }).success
    ).toBe(true);
    expect(AnsweredWriteLine.safeParse({ ...write, approvalPaths: [approvalPath] }).success).toBe(
      true
    );
    expect(
      AnsweredWriteLine.safeParse({
        ...write,
        answered: false,
        status: 403,
        reason: "refused",
        approvalPaths: [approvalPath],
      }).success
    ).toBe(false);
  }
  for (const record of [
    { path: requestRoute, approvalPath: "renewal" },
    { method: "POST", approvalPath: "renewal" },
    { method: "POST", path: requestRoute, approvalPath: "unknown" },
    { method: "POST", path: requestRoute },
  ])
    expect(ApprovalPathRequest.safeParse(record).success).toBe(false);
});
