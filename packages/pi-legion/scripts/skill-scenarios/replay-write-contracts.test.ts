import { expect, test } from "bun:test";
import path from "node:path";
import {
  MARKDOWN_DOCUMENT_MAX_BYTES,
  MARKDOWN_DOCUMENT_TOO_LARGE,
} from "@legion/contracts/dispatch-api-constants";
import {
  temporaryDirectories,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories";
import { requestApproval } from "./approval-request";
import { blockSchemaRead } from "./block-schema";
import { buildDispatchBlocks, DispatchBlocks, ENVOY_MODULE } from "./dispatch-blocks";
import { DOCUMENT_TEXT_GLUE, selectParserBuild } from "./dispatch-blocks-glue";
import {
  capturedAnswer,
  dispatchIssue,
  type Sent,
  send,
  servedParser,
  storedText,
  storedTextFor,
} from "./dispatch-fixtures";
import type { CapturedRead } from "./owner-cases-contracts";
import { parsedText } from "./replay-document-reads";
import { type HeldDocument, RunMemory } from "./replay-memory";
import { hex, isJson, type Json, tokenOf } from "./replay-values";
import { ReplayWrites } from "./replay-writes";
import { repositoryParser } from "./repository-parser";
import type { ApprovalPath, ParserDeclarations } from "./scored-runs-contracts";
import { PARSER_BUILD, rowWithLimit } from "./test-limit";
import { Refused, refusal } from "./write-route";

const parser = repositoryParser();
// This served build still includes decisions-md in model.RoleDocumentSlugs and refuses files
// there through api.fileUnderRoleNameRefusal; the repository build has only plan and verification.
// Each era row opens its build under its own guard; a filtered run selecting none of those rows
// neither fetches nor builds the served commit.
const current = async () => parser;
const historical = async () =>
  servedParser("36267ca7f326fe9dc622d65c27a76e24c028df27", servedDirectory);
const fresh = temporaryDirectories("skill-scenarios-upload-refusals");
const servedDirectory = temporaryDirectory("skill-scenarios-upload-refusals-served");
const schema = blockSchemaRead(parser.embeddedSchema());
const at = "2026-01-01T00:00:00Z";
const actor = { kind: "session", id: "owner" };
const key = "DEMO-21";
const issuePath = `/api/v1/issues/${key}`;
const artifact = {
  id: "spec-21",
  issue_key: key,
  project: "DEMO",
  name: "spec.md",
  slug: "spec",
  kind: "doc",
  primary: true,
  versions: [{ number: 1, named: false, summary: null }],
};

function reads(fields: Json = {}, extra: readonly CapturedRead[] = []): CapturedRead[] {
  return [
    schema,
    capturedAnswer(
      issuePath,
      dispatchIssue(key, null, {
        created_at: at,
        title: "Before",
        status: "todo",
        primary_artifact_id: artifact.id,
        artifacts: [artifact],
        external_links: [{ url: "https://example.com/kept", kind: "url" }],
        ...fields,
      })
    ),
    capturedAnswer(`/api/v1/artifacts/${artifact.id}/text`, {
      markdown: "The rule.\n",
      token: `sha256:${"a".repeat(64)}`,
      version: 1,
    }),
    ...extra,
  ];
}

/** The marks a write that reaches Dispatch's spec-writer check carries: spec-writer where `build`
 *  declares that check (refuseSpecWriter), none where it declares none, as this repository's
 *  Dispatch does. */
function specWriterMark(build: DispatchBlocks = parser): ApprovalPath[] {
  return build.declares.specWriter ? ["spec-writer"] : [];
}

function replay(capture = reads(), build = parser): ReplayWrites {
  const matched =
    build === parser
      ? capture
      : [
          blockSchemaRead(build.embeddedSchema()),
          ...capture.filter(({ path: route }) => route !== schema.path),
        ];
  return new ReplayWrites(matched, { at, filed: ["DEMO-22"] }, build);
}

function upload(
  form: boolean,
  name: string,
  summary?: string,
  kind: "doc" | "file" | "image" = "doc"
): Json | FormData {
  if (!form)
    return {
      name,
      content: "The uploaded rule.\n",
      ...(summary === undefined ? {} : { summary }),
      actor,
    };
  const body = new FormData();
  body.set("name", name);
  if (summary !== undefined) body.set("summary", summary);
  body.set("actor", JSON.stringify(actor));
  body.set(
    "file",
    new Blob(
      [
        kind === "image"
          ? new Uint8Array([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a])
          : "The uploaded rule.\n",
      ],
      {
        type:
          kind === "doc"
            ? "text/markdown"
            : kind === "image"
              ? "image/png"
              : "application/octet-stream",
      }
    ),
    kind === "doc" ? "proof.md" : kind === "image" ? "proof.png" : "proof.bin"
  );
  return body;
}

/** Catches a role-name refusal worded by the stand-in rather than made by Dispatch's own code:
 *  `answer` is 400 ARTIFACT_ROLE_NAME, and the write names that very refusal as the one
 *  Dispatch's code made (`dispatchRefusal`, through the parser's fileUnderRoleNameRefusal). */
function refusedByDispatch(answer: Sent): void {
  expect([answer.status, answer.body.code]).toEqual([400, "ARTIFACT_ROLE_NAME"]);
  expect(answer.dispatchRefusal).toEqual({
    status: 400,
    code: "ARTIFACT_ROLE_NAME",
    error: String(answer.body.error),
  });
}

// api/artifacts.go jsonUploadInput and multipartArtifactUpload trim with strings.TrimSpace.
for (const form of [false, true]) {
  for (const [summary, stored] of [
    ["  ", null],
    [" v2 ", "v2"],
    ["\u0085v2\u0085", "v2"],
    ["v2", "v2"],
    [undefined, null],
  ] as const) {
    test(`an ${form ? "multipart" : "inline"} upload trims summary ${JSON.stringify(summary)}`, async () => {
      const writes = replay();
      const answer = await send(
        writes,
        "POST",
        `${issuePath}/artifacts`,
        upload(form, " proof.md ", summary)
      );
      expect(answer.status).toBe(201);
      expect(answer.body.version).toMatchObject({ summary: stored, named: stored !== null });
      expect(answer.body.artifact).toMatchObject({ name: "proof.md" });
      const id = isJson(answer.body.artifact) ? String(answer.body.artifact.id) : "";
      const held = writes.memory.read(`/api/v1/artifacts/${id}`, new URLSearchParams());
      expect(held).toBeDefined();
      expect(JSON.parse(String(held?.body)).versions).toMatchObject([
        { summary: stored, named: stored !== null },
      ]);
    });
  }
  for (const name of ["", "  ", "\u0085"]) {
    test(`an ${form ? "multipart" : "inline"} upload refuses blank name ${JSON.stringify(name)} before a precondition`, async () => {
      const writes = replay();
      const input = upload(form, name);
      if (input instanceof FormData) input.set("precondition", "{}");
      else input.precondition = {};
      const answer = await send(writes, "POST", `${issuePath}/artifacts`, input);
      expect([answer.status, answer.body]).toEqual([
        400,
        { code: "INVALID_ARTIFACT", error: "artifact name is required" },
      ]);
      expect(writes.memory.read(issuePath, new URLSearchParams())).toBeUndefined();
    });
  }
}

test("a filing and an update store Go-trimmed titles", async () => {
  const writes = replay();
  const filed = await send(writes, "POST", "/api/v1/issues", {
    project: "DEMO",
    title: "\u0085 A title \u0085",
    actor,
  });
  expect([filed.status, filed.body.title]).toEqual([201, "A title"]);
  const patched = await send(writes, "PATCH", issuePath, {
    title: "\u0085 A revision \u0085",
    actor,
  });
  expect([patched.status, patched.body.title]).toEqual([200, "A revision"]);
  for (const [method, path] of [
    ["POST", "/api/v1/issues"],
    ["PATCH", issuePath],
  ]) {
    const blank = await send(replay(), method ?? "", path ?? "", {
      project: "DEMO",
      title: "\u0085",
      actor,
    });
    expect(blank.status).toBe(400);
    expect(blank.body.code).toBe("INVALID_ISSUE");
  }
});

test("a comment keeps its nonblank body and Go whitespace decides whether messages are blank", async () => {
  const writes = replay();
  const comment = await send(writes, "POST", `${issuePath}/comments`, { body: "  Text.  ", actor });
  expect([comment.status, comment.body.body]).toEqual([201, "  Text.  "]);
  const refused = await send(writes, "POST", `${issuePath}/messages`, { body: "\u0085", actor });
  expect([refused.status, refused.body]).toEqual([
    400,
    { code: "INVALID_MESSAGE", error: "message body is required" },
  ]);
  const kept = await send(writes, "POST", `${issuePath}/messages`, { body: "\ufeff", actor });
  expect([kept.status, kept.body.body]).toEqual([201, "\ufeff"]);
});

for (const body of ["", "  "]) {
  test(`a blank message ${JSON.stringify(body)} has Dispatch's refusal words`, async () => {
    const answer = await send(replay(), "POST", `${issuePath}/messages`, { body, actor });
    expect([answer.status, answer.body]).toEqual([
      400,
      { code: "INVALID_MESSAGE", error: "message body is required" },
    ]);
  });
}

test("an anchor trims its artifact and tests its mark with Go whitespace", async () => {
  const anchored = await send(replay(), "POST", `${issuePath}/comments`, {
    body: "Text.",
    anchor: { artifact: "\u0085spec\u0085", quote: "The rule." },
    actor,
  });
  expect(anchored.status).toBe(201);
  expect(anchored.body.anchor).toMatchObject({ artifact_id: artifact.id });
  const mark = await send(replay(), "POST", `${issuePath}/comments`, {
    body: "Text.",
    anchor: { artifact: "spec", mark_id: "\u0085" },
    actor,
  });
  expect([mark.status, mark.body]).toEqual([
    400,
    { code: "INVALID_ANCHOR", error: "anchor mark_id must not be empty" },
  ]);
});

const closed = { status: "done", closed_at: at };
// api/issue_patch.go writeIssue: these fields are forbidden even beside a reopening status.
for (const input of [
  { title: "After" },
  { labels: [] },
  { labels_add: [] },
  { priority: null },
  { assignee: null },
  { route: "" },
  { parent: null },
  { blocked_by: [] },
  { status: "todo", needs: [] },
  { advances: [] },
  { repo: null },
  { due_date: null },
  { external_links: [{ url: "https://example.com/new", kind: "url" }] },
  { status: "done" },
  {},
]) {
  test(`a closed issue refuses update ${JSON.stringify(input)} without storing state`, async () => {
    const writes = replay(reads(closed));
    const answer = await send(writes, "PATCH", issuePath, { ...input, actor });
    expect([answer.status, answer.body]).toEqual([
      409,
      { code: "ISSUE_CLOSED", error: "issue is closed" },
    ]);
    expect(writes.memory.read(issuePath, new URLSearchParams())).toBeUndefined();
    expect("approvalPaths" in answer.outcome).toBeFalse();
  });
}

test("a reopen cannot carry a forbidden field, while an open issue takes that field", async () => {
  const input = { status: "todo", title: "After", actor };
  const refused = await send(replay(reads(closed)), "PATCH", issuePath, input);
  expect(refused.status).toBe(409);
  const accepted = await send(replay(), "PATCH", issuePath, input);
  expect([accepted.status, accepted.body.title]).toEqual([200, "After"]);
});

for (const input of [
  { status: " todo " },
  { components: { mode: "none", reason: "No architectural work." } },
  { components: null },
  { external_links: [] },
  { external_links: [{ url: "https://example.com/kept", kind: "replacement" }] },
  { status: "todo", components: { mode: "inherit" }, external_links: [] },
]) {
  test(`a closed issue takes the permitted update ${JSON.stringify(input)}`, async () => {
    const answer = await send(replay(reads(closed)), "PATCH", issuePath, { ...input, actor });
    expect(answer.status).toBe(200);
    if ("status" in input)
      expect([answer.body.status, answer.body.closed_at]).toEqual(["todo", null]);
    expect("approvalPaths" in answer.outcome ? answer.outcome.approvalPaths : []).toEqual(
      specWriterMark()
    );
  });
}

test("a blank title and invalid or blank status are refused before the closed-owner gate", async () => {
  const title = await send(replay(reads(closed)), "PATCH", issuePath, { title: "\u0085", actor });
  expect([title.status, title.body.code]).toEqual([400, "INVALID_ISSUE"]);
  for (const [status, code, error] of [
    ["not-a-status", "INVALID_STATUS", "status is not in the Legion lifecycle"],
    ["  ", "INVALID_ISSUE", "status must not be blank"],
  ] as const) {
    const answer = await send(replay(reads(closed)), "PATCH", issuePath, { status, actor });
    expect([answer.status, answer.body]).toEqual([400, { code, error }]);
  }
});

// A late refusal at the last read before storing must leave the issue read with the capture.
class LateRefusalMemory extends RunMemory {
  override hasOpenApprovalRequest(documents: readonly HeldDocument[]): boolean {
    super.hasOpenApprovalRequest(documents);
    throw refusal(409, "APPROVAL_WAITS_ON_HUMAN", "a late approval refusal");
  }
}

test("an approval refusal after reading asks leaves no issue state", () => {
  const memory = new LateRefusalMemory(reads(), { at }, parser);
  try {
    requestApproval(memory, artifact.id, { actor }, new Set());
    throw new Error("the injected refusal was not reached");
  } catch (error) {
    expect(error).toBeInstanceOf(Refused);
    if (!(error instanceof Refused)) throw error;
    expect(error.answer.status).toBe(409);
  }
  expect(memory.read(issuePath, new URLSearchParams())).toBeUndefined();
});

test("advice read by a refused write leaves no issue state", async () => {
  const writes = replay(reads(closed));
  const known = writes.memory.known.bind(writes.memory);
  writes.memory.known = (issue, what) => {
    const held = known(issue, what);
    expect(writes.memory.advice(issue)).toMatchObject({
      advice: { session_writes_since_human: 0, your_open_asks: [] },
    });
    return held;
  };
  const answer = await send(writes, "POST", `/api/v1/artifacts/${artifact.id}/approval-requests`, {
    actor,
  });
  expect([answer.status, answer.body.code]).toEqual([409, "ISSUE_CLOSED"]);
  expect(writes.memory.read(issuePath, new URLSearchParams())).toBeUndefined();
});

for (const form of [false, true]) {
  test(`an ${form ? "multipart" : "inline"} upload looks its issue up once`, async () => {
    const writes = replay();
    const known = writes.memory.known.bind(writes.memory);
    let lookups = 0;
    writes.memory.known = (issue, what) => {
      lookups++;
      return known(issue, what);
    };
    expect(
      (await send(writes, "POST", `${issuePath}/artifacts`, upload(form, "proof.md"))).status
    ).toBe(201);
    expect(lookups).toBe(1);
  });
}

function eventRead(
  type: string,
  payload: Json,
  path = `${issuePath}/events?before=100&limit=50`
): CapturedRead {
  return capturedAnswer(path, [{ id: 99, type, issue_key: key, payload }]);
}

for (const type of ["ask.opened", "ask.answered", "ask.edited", "ask.resolved"]) {
  test(`a captured ${type} payload makes an issue ask known`, async () => {
    const capture = reads({}, [
      eventRead(type, { id: "ask-event", issue_key: key, artifact_id: null }),
    ]);
    const answer = await send(replay(capture), "POST", `${issuePath}/comments`, {
      body: "Reply.",
      ask_id: "ask-event",
      actor,
    });
    expect([answer.status, answer.body.ask_id]).toEqual([201, "ask-event"]);
    const absent = await send(replay(), "POST", `${issuePath}/comments`, {
      body: "Reply.",
      ask_id: "ask-event",
      actor,
    });
    expect(absent.status).toBe(404);
  });
}

for (const type of ["comment.created", "comment.edited", "suggestion.created"]) {
  test(`a captured ${type} payload makes its comment known`, async () => {
    const capture = reads({}, [eventRead(type, { id: "comment-event", issue_key: key })]);
    const answer = await send(replay(capture), "POST", `${issuePath}/comments`, {
      body: "Reply.",
      reply_to: "comment-event",
      actor,
    });
    expect([answer.status, answer.body.reply_to]).toEqual([201, "comment-event"]);
  });
}

test("an artifact.created payload supplies document, replacement and anchor lookups", async () => {
  const capture = reads({ artifacts: [] }, [eventRead("artifact.created", { artifact })]);
  const approval = await send(
    replay(capture),
    "POST",
    `/api/v1/artifacts/${artifact.id}/approval-requests`,
    { actor }
  );
  expect([approval.status, approval.body.artifact_id]).toEqual([201, artifact.id]);
  const edited = await send(replay(capture), "POST", `/api/v1/artifacts/${artifact.id}/edits`, {
    ops: [],
    actor,
  });
  expect(edited.status).toBe(200);
  const uploaded = await send(
    replay(capture),
    "POST",
    `${issuePath}/artifacts`,
    upload(false, "spec.md")
  );
  expect(uploaded.status).toBe(201);
  expect(uploaded.body.artifact).toMatchObject({ id: artifact.id });
  const anchored = await send(replay(capture), "POST", `${issuePath}/comments`, {
    body: "Reply.",
    anchor: { artifact: "spec", quote: "The rule." },
    actor,
  });
  expect(anchored.status).toBe(201);
});

test("captured artifact identity events retain the newest complete row across pages", async () => {
  const original = { ...artifact, primary: false, name: "proof.md", slug: "proof-md" };
  const renamed = { ...original, name: "renamed.md" };
  const capture = reads({ artifacts: [] }, [
    capturedAnswer(`${issuePath}/events?before=10`, [
      { id: 2, type: "artifact.renamed", payload: { artifact: renamed } },
    ]),
    capturedAnswer(`${issuePath}/events?before=2`, [
      { id: 1, type: "artifact.created", payload: { artifact: original } },
    ]),
  ]);
  const writes = replay(capture);
  expect(writes.memory.documentNamed(key, "renamed.md")?.artifact.name).toBe("renamed.md");
  const answer = await send(writes, "POST", `/api/v1/artifacts/${artifact.id}/approval-requests`, {
    actor,
  });
  expect([answer.status, answer.body.artifact_id]).toEqual([201, artifact.id]);
});

test("a captured artifact removal does not revive an earlier creation", async () => {
  const capture = reads({ artifacts: [] }, [
    capturedAnswer(`${issuePath}/events?before=10`, [
      { id: 2, type: "artifact.removed", payload: { artifact } },
      { id: 1, type: "artifact.created", payload: { artifact } },
    ]),
  ]);
  const answer = await send(
    replay(capture),
    "POST",
    `/api/v1/artifacts/${artifact.id}/approval-requests`,
    { actor }
  );
  expect([answer.status, answer.body.code]).toEqual([404, "REBUILD_NOT_CAPTURED"]);
});

test("a captured artifact restore after its removal brings the document back", async () => {
  const capture = reads({ artifacts: [] }, [
    capturedAnswer(`${issuePath}/events?before=10`, [
      { id: 3, type: "artifact.restored", payload: { artifact } },
      { id: 2, type: "artifact.removed", payload: { artifact } },
      { id: 1, type: "artifact.created", payload: { artifact } },
    ]),
  ]);
  const answer = await send(
    replay(capture),
    "POST",
    `/api/v1/artifacts/${artifact.id}/approval-requests`,
    { actor }
  );
  expect([answer.status, answer.body.artifact_id]).toEqual([201, artifact.id]);
});

test("events do not invent ownership, issue-level asks or a partial document", async () => {
  for (const payload of [
    { id: "ask-event", issue_key: "DEMO-99", artifact_id: null },
    { id: "ask-event", issue_key: key, artifact_id: artifact.id },
    { ask_id: "ask-event" },
  ]) {
    const answer = await send(
      replay(reads({}, [eventRead("ask.opened", payload)])),
      "POST",
      `${issuePath}/comments`,
      { body: "Reply.", ask_id: "ask-event", actor }
    );
    expect(answer.status).toBe(404);
  }
  const comment = await send(
    replay(
      reads({}, [eventRead("comment.created", { id: "comment-event", issue_key: "DEMO-99" })])
    ),
    "POST",
    `${issuePath}/comments`,
    { body: "Reply.", reply_to: "comment-event", actor }
  );
  expect(comment.status).toBe(404);
  const partial = await send(
    replay(
      reads({ artifacts: [] }, [
        eventRead("artifact.version", {
          artifact_id: artifact.id,
          name: artifact.name,
          version: { number: 1 },
        }),
      ])
    ),
    "POST",
    `/api/v1/artifacts/${artifact.id}/approval-requests`,
    { actor }
  );
  expect(partial.status).toBe(404);
});

/** The issue's plan document as a capture lists it, which plays the plan by its slug. */
const planDocument = { ...artifact, id: "plan", primary: false, name: "plan.md", slug: "plan-md" };

for (const [role, build] of [
  ["plan", current],
  ["verification", current],
  ["decisions", historical],
] as const) {
  const roleDocument = {
    ...artifact,
    id: `held-${role}`,
    name: `${role}.md`,
    slug: `${role}-md`,
    ...(role === "verification" ? { role } : {}),
    primary: false,
  };
  for (const kind of ["file", "image"] as const) {
    test(
      `a ${kind} under a held ${role} document is refused before kind comparison`,
      ...rowWithLimit(async () => {
        const writes = replay(reads({ artifacts: [artifact, roleDocument] }), await build());
        const answer = await send(
          writes,
          "POST",
          `${issuePath}/artifacts`,
          upload(true, roleDocument.name, undefined, kind)
        );
        refusedByDispatch(answer);
        expect("approvalPaths" in answer.outcome ? answer.outcome.approvalPaths : []).toEqual(
          role === "verification" ? specWriterMark(await build()) : []
        );
        expect(writes.memory.read(issuePath, new URLSearchParams())).toBeUndefined();
      }, PARSER_BUILD)
    );

    test(
      `a ${kind} under a new ${role} slug is refused without storing it`,
      ...rowWithLimit(async () => {
        const writes = replay(reads(), await build());
        const answer = await send(
          writes,
          "POST",
          `${issuePath}/artifacts`,
          upload(true, roleDocument.name, undefined, kind)
        );
        refusedByDispatch(answer);
        expect("approvalPaths" in answer.outcome ? answer.outcome.approvalPaths : []).toEqual(
          role === "verification" ? specWriterMark(await build()) : []
        );
        expect(writes.memory.read(issuePath, new URLSearchParams())).toBeUndefined();
      }, PARSER_BUILD)
    );

    test(
      `a ${kind} whose minted ${role} slug has a suffix is stored`,
      ...rowWithLimit(async () => {
        const renamed = { ...roleDocument, name: `Renamed ${role}.md` };
        const answer = await send(
          replay(reads({ artifacts: [artifact, renamed] }), await build()),
          "POST",
          `${issuePath}/artifacts`,
          upload(true, roleDocument.name, undefined, kind)
        );
        expect(answer.status).toBe(201);
        expect(answer.body.artifact).toMatchObject({
          name: roleDocument.name,
          slug: `${roleDocument.slug}-2`,
          kind,
        });
        expect(isJson(answer.body.artifact) && answer.body.artifact.id).not.toBe(roleDocument.id);
        expect(isJson(answer.body.artifact) && answer.body.artifact.role).toBeUndefined();
        expect("approvalPaths" in answer.outcome).toBeFalse();
      }, PARSER_BUILD)
    );
  }

  test(
    `a document under the ${role} name remains accepted, held or new`,
    ...rowWithLimit(async () => {
      for (const held of [false, true]) {
        const answer = await send(
          replay(held ? reads({ artifacts: [artifact, roleDocument] }) : reads(), await build()),
          "POST",
          `${issuePath}/artifacts`,
          upload(false, roleDocument.name)
        );
        expect(answer.status).toBe(201);
        expect(answer.body.artifact).toMatchObject({
          name: roleDocument.name,
          slug: roleDocument.slug,
          kind: "doc",
        });
        expect(answer.body.version).toMatchObject({ number: held ? 2 : 1 });
        expect("approvalPaths" in answer.outcome ? answer.outcome.approvalPaths : []).toEqual(
          role === "verification" ? specWriterMark(await build()) : []
        );
      }
    }, PARSER_BUILD)
  );
}

// At the current served head decisions-md is an ordinary document slug. Kind comparison still
// protects a held document, while a new file or image at that slug is allowed and has no role.
for (const kind of ["file", "image"] as const) {
  test(`a current ${kind} at decisions-md is not a role upload`, async () => {
    const held = {
      ...artifact,
      id: "held-decisions",
      name: "decisions.md",
      slug: "decisions-md",
      primary: false,
    };
    const existing = replay(reads({ artifacts: [artifact, held] }));
    const refused = await send(
      existing,
      "POST",
      `${issuePath}/artifacts`,
      upload(true, held.name, undefined, kind)
    );
    expect([refused.status, refused.body.code]).toEqual([400, "ARTIFACT_KIND_MISMATCH"]);
    expect(existing.memory.read(issuePath, new URLSearchParams())).toBeUndefined();
    const writes = replay();
    const created = await send(
      writes,
      "POST",
      `${issuePath}/artifacts`,
      upload(true, held.name, undefined, kind)
    );
    expect(created.status).toBe(201);
    expect(created.body.artifact).toMatchObject({ name: held.name, slug: held.slug, kind });
    expect(isJson(created.body.artifact) && created.body.artifact.role).toBeUndefined();
    expect("approvalPaths" in created.outcome).toBeFalse();
  });
}

for (const held of ["none", "name", "slug"] as const) {
  test(`an exact slug wins over a different artifact's name with ${held} held`, async () => {
    const byName = {
      ...artifact,
      id: "by-name",
      name: "plan-md",
      slug: "notes",
      kind: "file",
      primary: false,
    };
    const bySlug = {
      ...artifact,
      id: "by-slug",
      name: "Renamed plan.md",
      slug: "plan-md",
      role: "plan",
      primary: false,
    };
    const writes = replay(reads({ artifacts: [artifact, byName, bySlug] }));
    if (held !== "none") {
      const primed = await send(
        writes,
        "POST",
        `${issuePath}/artifacts`,
        upload(
          true,
          held === "name" ? byName.slug : bySlug.name,
          undefined,
          held === "name" ? "file" : "doc"
        )
      );
      expect(primed.status).toBe(201);
      expect(primed.body.artifact).toMatchObject({ id: held === "name" ? byName.id : bySlug.id });
    }
    const before = writes.memory.advice(key);
    const answer = await send(
      writes,
      "POST",
      `${issuePath}/artifacts`,
      upload(true, "plan-md", undefined, "file")
    );
    refusedByDispatch(answer);
    expect(writes.memory.advice(key)).toEqual(before);
  });
}

test("a file-role refusal follows the role the document plays, not its display name", async () => {
  const named = {
    ...artifact,
    id: "quoted-role",
    name: "proof\u0085copy.bin",
    slug: "verification-md",
    role: "verification",
    primary: false,
  };
  const answer = await send(
    replay(reads({ artifacts: [artifact, named] })),
    "POST",
    `${issuePath}/artifacts`,
    upload(true, named.name, undefined, "file")
  );
  refusedByDispatch(answer);
  expect(answer.dispatchRefusal?.error).toContain(
    "names the issue's verification document (verification-md)"
  );
});

test("a new file-role refusal precedes the missing-document-token refusal", async () => {
  const input = upload(true, "verification.md", undefined, "file");
  if (!(input instanceof FormData)) throw new Error("the fixture is not multipart");
  input.set("precondition", JSON.stringify({ document: `sha256:${"a".repeat(64)}` }));
  const answer = await send(replay(), "POST", `${issuePath}/artifacts`, input);
  refusedByDispatch(answer);
  expect("approvalPaths" in answer.outcome ? answer.outcome.approvalPaths : []).toEqual(
    specWriterMark()
  );
});

test("approval path marks recognize open approval asks captured only in events", async () => {
  const ask = {
    id: "approval-in-events",
    issue_key: key,
    artifact_id: null,
    kind: "approval",
    state: "open",
    approval: {
      documents: [
        { artifact_id: artifact.id, name: artifact.name, version: 1, requested_version: 1 },
      ],
    },
  };
  const capture = reads({}, [eventRead("ask.opened", ask)]);
  const answer = await send(
    replay(capture),
    "POST",
    `/api/v1/artifacts/${artifact.id}/approval-requests`,
    { actor }
  );
  expect(answer.status).toBe(201);
  expect("approvalPaths" in answer.outcome && answer.outcome.approvalPaths).toEqual([
    "second-request",
  ]);
  const uploaded = await send(
    replay(capture),
    "POST",
    `${issuePath}/artifacts`,
    upload(false, artifact.name)
  );
  expect(uploaded.status).toBe(201);
  expect("approvalPaths" in uploaded.outcome && uploaded.outcome.approvalPaths).toEqual([
    "version-under-request",
    ...specWriterMark(),
  ]);
  for (const newer of [
    capturedAnswer(`${issuePath}/events?before=200`, [
      { id: 100, type: "ask.answered", payload: { ...ask, state: "answered" } },
    ]),
    capturedAnswer(`/api/v1/asks/${ask.id}`, { ask: { ...ask, state: "answered" } }),
  ]) {
    const settled = await send(
      replay(reads({}, [eventRead("ask.opened", ask), newer])),
      "POST",
      `/api/v1/artifacts/${artifact.id}/approval-requests`,
      { actor }
    );
    expect(settled.status).toBe(201);
    expect("approvalPaths" in settled.outcome).toBeFalse();
  }
});

test("captured comment events count once on their known block references", () => {
  const text = parsedText(replay().memory.knownDocument(artifact.id));
  const block = text?.blocks[0];
  if (text === undefined || block === undefined) throw new Error("the fixture has no parsed block");
  const comment = {
    id: "anchored-event-comment",
    issue_key: key,
    anchor: { artifact_id: artifact.id, block_id: block.id },
  };
  for (const duplicate of [false, true]) {
    const capture = reads({}, [
      capturedAnswer(`/api/v1/artifacts/${artifact.id}/text?blocks=true`, {
        markdown: text.markdown,
        blocks: text.blocks,
      }),
      eventRead("comment.created", comment),
      ...(duplicate
        ? [capturedAnswer(`/api/v1/comments/${comment.id}`, { comment, replies: [] })]
        : []),
    ]);
    const served = replay(capture).memory.capturedBlocks(
      `/api/v1/artifacts/${artifact.id}/blocks`,
      new URLSearchParams()
    );
    expect(served).toBeDefined();
    expect(JSON.parse(String(served?.body))).toContainEqual(
      expect.objectContaining({
        id: block.id,
        references: expect.objectContaining({ comments: 1 }),
      })
    );
  }
});

test("a blank role-name upload is refused before its missing-document token", async () => {
  const writes = replay();
  const answer = await send(writes, "POST", `${issuePath}/artifacts`, {
    name: "plan.md",
    precondition: { document: `sha256:${"a".repeat(64)}` },
    actor,
  });
  expect([answer.status, answer.body.code]).toEqual([400, "ARTIFACT_ROLE_NAME"]);
  expect(writes.memory.read(issuePath, new URLSearchParams())).toBeUndefined();
});

/** The tests' parser handed `declares` in place of this repository's api and model declarations: a
 *  fixture of a declaration, through which a row tests the choice the stand-in makes by it, and no
 *  served commit's build. */
function declaring(declares: Partial<ParserDeclarations>): DispatchBlocks {
  return new DispatchBlocks(parser.binary, parser.commit, parser.glue, parser.docsGlue, {
    ...parser.declares,
    ...declares,
  });
}

/** Expects `writes` to hold the captured document unchanged and no write of its issue. */
function unchanged(writes: ReplayWrites): void {
  expect(writes.memory.document(artifact.id)).toMatchObject({
    markdown: "The rule.\n",
    token: `sha256:${"a".repeat(64)}`,
    versions: [{ number: 1 }],
  });
  expect(writes.memory.read(issuePath, new URLSearchParams())).toBeUndefined();
}

// These are declaration fixtures over the repository's modern native reader, not historical
// readers: no fixture shows an old reader's own refusal or omission of the field.
for (const form of [false, true]) {
  const encoding = form ? "multipart" : "inline";
  test(`the ${encoding} upload-precondition fixture ignores stale and invalid fields only when undeclared`, async () => {
    const current = `sha256:${"a".repeat(64)}`;
    const cases = [
      { value: { document: `sha256:${"b".repeat(64)}` }, status: 409, code: "PRECONDITION_FAILED" },
      { value: {}, status: 400, code: "INVALID_PRECONDITION" },
      { value: { document: "" }, status: 400, code: "INVALID_PRECONDITION" },
      { value: { blocks: [] }, status: 400, code: "INVALID_PRECONDITION" },
    ];
    for (const takes of [false, true]) {
      for (const { value, status, code } of cases) {
        const writes = new ReplayWrites(reads(), { at }, declaring({ uploadPrecondition: takes }));
        const input = upload(form, artifact.name);
        if (input instanceof FormData) input.set("precondition", JSON.stringify(value));
        else input.precondition = value;
        const answer = await send(writes, "POST", `${issuePath}/artifacts`, input);
        expect([answer.status, answer.body.code]).toEqual(
          takes ? [status, code] : [201, undefined]
        );
        const held = writes.memory.document(artifact.id);
        expect(held).toMatchObject({
          markdown: takes ? "The rule.\n" : "The uploaded rule.\n",
          versions: takes ? [{ number: 1 }] : [{ number: 1 }, { number: 2 }],
        });
        if (takes) {
          expect(held?.token).toBe(current);
          expect(writes.memory.read(issuePath, new URLSearchParams())).toBeUndefined();
        } else {
          expect(answer.body.version).toMatchObject({ number: 2 });
          expect(held?.token).not.toBe(current);
        }
      }
    }
  });

  test(`the guarded ${encoding} upload fixture accepts missing and current tokens but refuses reuse after replacement`, async () => {
    const writes = new ReplayWrites(reads(), { at }, declaring({ uploadPrecondition: true }));
    const first = await send(writes, "POST", `${issuePath}/artifacts`, upload(form, artifact.name));
    expect(first.status).toBe(201);
    expect(first.body.version).toMatchObject({ number: 2 });
    const current = writes.memory.document(artifact.id)?.token;
    expect(current).toBeString();
    const input = upload(form, artifact.name);
    if (input instanceof FormData) {
      input.set("precondition", JSON.stringify({ document: current }));
      input.set("file", new Blob(["A guarded revision.\n"], { type: "text/markdown" }), "proof.md");
    } else {
      input.precondition = { document: current };
      input.content = "A guarded revision.\n";
    }
    const second = await send(writes, "POST", `${issuePath}/artifacts`, input);
    expect(second.status).toBe(201);
    expect(second.body.version).toMatchObject({ number: 3 });
    const before = structuredClone(writes.memory.document(artifact.id));
    expect(before?.token).not.toBe(current);
    const stale = await send(writes, "POST", `${issuePath}/artifacts`, input);
    expect([stale.status, stale.body.code]).toEqual([409, "PRECONDITION_FAILED"]);
    expect(stale.body.current).toMatchObject({ document: before?.token, version: 3 });
    expect(writes.memory.document(artifact.id)).toEqual(before);
  });
}

// A declaration fixture varies how the replay reads a precondition, not the repository's modern
// native reader, which reads a queried precondition as JSON whatever the fixture declares.
test("a multipart precondition query is ignored only when undeclared and other query fields remain bounded", async () => {
  for (const takes of [false, true]) {
    const writes = new ReplayWrites(reads(), { at }, declaring({ uploadPrecondition: takes }));
    const input = upload(true, artifact.name);
    if (!(input instanceof FormData)) throw new Error("the fixture is not multipart");
    const stale = JSON.stringify({ document: `sha256:${"b".repeat(64)}` });
    input.set("precondition", stale);
    const route = `${issuePath}/artifacts?precondition=${encodeURIComponent(stale)}`;
    const answer = await send(writes, "POST", route, input);
    expect([answer.status, answer.answered, answer.body.code]).toEqual(
      takes ? [403, false, "REBUILD_WRITE_RECORDED"] : [201, true, undefined]
    );
    expect(writes.memory.document(artifact.id)?.markdown).toBe(
      takes ? "The rule.\n" : "The uploaded rule.\n"
    );
    for (const name of ["name", "summary", "actor"]) {
      const writes = new ReplayWrites(reads(), { at }, declaring({ uploadPrecondition: takes }));
      const answer = await send(
        writes,
        "POST",
        `${issuePath}/artifacts?${name}=ignored`,
        upload(true, artifact.name)
      );
      expect([answer.status, answer.answered, answer.body.code]).toEqual([
        403,
        false,
        "REBUILD_WRITE_RECORDED",
      ]);
      unchanged(writes);
    }
  }
});

test("native JSON validation precedes upload-precondition normalization even when the field is undeclared", async () => {
  for (const takes of [false, true]) {
    const writes = new ReplayWrites(reads(), { at }, declaring({ uploadPrecondition: takes }));
    const answer = await send(writes, "POST", `${issuePath}/artifacts`, {
      name: 17,
      content: "The uploaded rule.\n",
      precondition: {},
      actor,
    });
    expect([answer.status, answer.body.code, answer.body.error]).toEqual([
      400,
      "INVALID_JSON",
      "invalid JSON body",
    ]);
    expect(answer.dispatchRefusal).toEqual({
      status: 400,
      code: "INVALID_JSON",
      error: "invalid JSON body",
    });
    unchanged(writes);
  }
});

for (const field of ["actor", "precondition"] as const) {
  test(`the native multipart reader refuses malformed ${field} before storing a version`, async () => {
    for (const raw of ["{", " \t", "{} {}", "17", "[]", '""']) {
      const writes = replay();
      const input = upload(true, artifact.name);
      if (!(input instanceof FormData)) throw new Error("the fixture is not multipart");
      input.set(field, raw);
      const answer = await send(writes, "POST", `${issuePath}/artifacts`, input);
      expect([answer.status, answer.body.code]).toEqual([400, "INVALID_JSON"]);
      expect(answer.dispatchRefusal).toEqual({
        status: 400,
        code: "INVALID_JSON",
        error: String(answer.body.error),
      });
      unchanged(writes);
      input.set(
        field,
        JSON.stringify(field === "actor" ? actor : { document: `sha256:${"a".repeat(64)}` })
      );
      const corrected = await send(writes, "POST", `${issuePath}/artifacts`, input);
      expect(corrected.status).toBe(201);
      expect(corrected.body.version).toMatchObject({ number: 2 });
      expect(writes.memory.document(artifact.id)?.markdown).toBe("The uploaded rule.\n");
    }
  });
}

test("a multipart null precondition is an empty native value, not a missing JSON pointer", async () => {
  const writes = replay();
  const input = upload(true, artifact.name);
  if (!(input instanceof FormData)) throw new Error("the fixture is not multipart");
  input.set("precondition", "null");
  const refused = await send(writes, "POST", `${issuePath}/artifacts`, input);
  expect([refused.status, refused.body.code]).toEqual([400, "INVALID_PRECONDITION"]);
  unchanged(writes);
  const missing = await send(writes, "POST", `${issuePath}/artifacts`, {
    name: artifact.name,
    content: "A JSON null pointer is unchecked.\n",
    precondition: null,
    actor,
  });
  expect(missing.status).toBe(201);
  expect(missing.body.version).toMatchObject({ number: 2 });
  expect(writes.memory.document(artifact.id)?.markdown).toBe("A JSON null pointer is unchecked.\n");
});

test("multipart fields use Go's decoded member names and duplicate-member order", async () => {
  const current = `sha256:${"a".repeat(64)}`;
  const stale = `sha256:${"b".repeat(64)}`;
  for (const [raw, status] of [
    [JSON.stringify({ DOCUMENT: current }), 201],
    [`{"document":"${stale}","DOCUMENT":"${current}"}`, 201],
    [`{"DOCUMENT":"${current}","document":"${stale}"}`, 409],
    [JSON.stringify({ document: current, blocks: [] }), 201],
  ] as const) {
    const writes = replay();
    const input = upload(true, artifact.name);
    if (!(input instanceof FormData)) throw new Error("the fixture is not multipart");
    input.set("precondition", raw);
    input.set("actor", '{"KIND":"session","ID":"native-owner"}');
    const answer = await send(writes, "POST", `${issuePath}/artifacts`, input);
    expect([answer.status, answer.body.code]).toEqual(
      status === 201 ? [201, undefined] : [409, "PRECONDITION_FAILED"]
    );
    if (status === 201) {
      expect(answer.body.version).toMatchObject({
        number: 2,
        authors: [{ kind: "session", id: "native-owner" }],
      });
      expect(writes.memory.document(artifact.id)?.markdown).toBe("The uploaded rule.\n");
    } else {
      unchanged(writes);
    }
  }
});

test("inline uploads use Go's case-folded fields and duplicate precondition member order", async () => {
  const current = `sha256:${"a".repeat(64)}`;
  const stale = `sha256:${"b".repeat(64)}`;
  const prefix = JSON.stringify({
    NAME: artifact.name,
    CONTENT: "The uploaded rule.\n",
    SUMMARY: " native summary ",
    ACTOR: { KIND: "session", ID: "native-inline" },
  }).slice(0, -1);
  for (const [members, status] of [
    [`"Precondition":{"Document":"${current}"}`, 201],
    [`"Precondition":{"Document":"${stale}"}`, 409],
    [`"precondition":{"document":"${stale}"},"PRECONDITION":{"DOCUMENT":"${current}"}`, 201],
    [`"precondition":{"document":"${current}"},"PRECONDITION":{"DOCUMENT":"${stale}"}`, 409],
    [`"precondition":{"document":"${stale}"},"precondition":{"Document":"${current}"}`, 201],
    [`"precondition":{"Document":"${stale}","DOCUMENT":"${current}"}`, 201],
    [`"precondition":{"DOCUMENT":"${current}","document":"${stale}"}`, 409],
    [`"precondition":{"Document":"${current}","blocks":[]}`, 201],
    [`"precondition":{"document":"${stale}"},"Precondition":null`, 201],
  ] as const) {
    const writes = replay();
    const input = new TextEncoder().encode(`${prefix},${members}}`);
    const answer = await send(writes, "POST", `${issuePath}/artifacts`, input);
    expect([answer.status, answer.body.code]).toEqual(
      status === 201 ? [201, undefined] : [409, "PRECONDITION_FAILED"]
    );
    if (status === 201) {
      expect(answer.body.artifact).toMatchObject({ id: artifact.id, name: artifact.name });
      expect(answer.body.version).toMatchObject({
        number: 2,
        summary: "native summary",
        named: true,
        authors: [{ kind: "session", id: "native-inline" }],
      });
      expect(writes.memory.document(artifact.id)?.markdown).toBe("The uploaded rule.\n");
    } else {
      expect(answer.body.current).toMatchObject({ document: current, version: 1 });
      unchanged(writes);
    }
  }
});

const BOUNDARY = "skill-scenarios-upload";
const MULTIPART = `multipart/form-data; boundary=${BOUNDARY}`;

/** A multipart upload of `file` named `name` as a client writes it under MULTIPART, its file part
 *  declaring `type` as given, which a Blob would lower-case, each of its characters one byte
 *  (Latin-1), so a type can hold a byte that is not UTF-8. */
function multipartBytes(type: string, file: Uint8Array | string, name = artifact.name): Uint8Array {
  const field = (header: string) =>
    `--${BOUNDARY}\r\nContent-Disposition: form-data; ${header}\r\n\r\n`;
  return Buffer.concat([
    Buffer.from(`${field('name="name"')}${name}\r\n`),
    Buffer.from(`${field('name="actor"')}${JSON.stringify(actor)}\r\n`),
    Buffer.from(field(`name="file"; filename="upload"\r\nContent-Type: ${type}`), "latin1"),
    typeof file === "string" ? Buffer.from(file) : file,
    Buffer.from(`\r\n--${BOUNDARY}--\r\n`),
  ]);
}

// Dispatch's artifactKind reads the type Go's mime.ParseMediaType parses, and a picture from its
// bytes alone: neither a prefix of the declared type nor a short signature decides.
test("a multipart upload is stored as Dispatch's artifactKind reads its parsed type and bytes", async () => {
  const writes = replay();
  const markdown = multipartBytes("Text/Markdown; Charset=UTF-8", "The uploaded rule.\n");
  const kept = await send(writes, "POST", `${issuePath}/artifacts`, markdown, MULTIPART);
  expect([kept.status, kept.body.code]).toEqual([201, undefined]);
  expect(kept.body.version).toMatchObject({ number: 2 });
  expect(writes.memory.document(artifact.id)?.markdown).toBe("The uploaded rule.\n");
  const notes = new TextEncoder().encode("Notes.\n");
  const png = new Uint8Array([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0, 0, 0, 0x0d]);
  const pngPrefix = new Uint8Array([0x89, 0x50, 0x4e, 0x47, 0x20, 0x6e, 0x6f, 0x74]);
  for (const [name, type, bytes, kind, mime] of [
    ["notes.txt", "text/markdown-notes", notes, "file", "text/markdown-notes"],
    ["chart.bin", "text/plain", png, "image", "image/png"],
    ["prefix.bin", "application/octet-stream", pngPrefix, "file", "application/octet-stream"],
  ] as const) {
    const writes = replay();
    const input = multipartBytes(type, bytes, name);
    const answer = await send(writes, "POST", `${issuePath}/artifacts`, input, MULTIPART);
    expect([answer.status, answer.body.code]).toEqual([201, undefined]);
    expect(answer.body.artifact).toMatchObject({ name, kind });
    expect(answer.body.version).toMatchObject({
      number: 1,
      mime,
      sha256: hex(bytes),
      size: bytes.byteLength,
    });
  }
});

test("a multipart file type Go does not parse is refused after the name and stores nothing", async () => {
  for (const [name, error] of [
    [artifact.name, "invalid artifact content type"],
    ["", "artifact name is required"],
  ] as const) {
    const writes = replay();
    const input = multipartBytes("text/markdown; charset", "The uploaded rule.\n", name);
    const answer = await send(writes, "POST", `${issuePath}/artifacts`, input, MULTIPART);
    expect([answer.status, answer.body]).toEqual([400, { code: "INVALID_ARTIFACT", error }]);
    unchanged(writes);
  }
});

test("an upload is read as Go's mime.ParseMediaType reads the request's type", async () => {
  const route = `${issuePath}/artifacts`;
  const caseFolded = `Multipart/Form-Data; boundary=${BOUNDARY}`;
  const form = multipartBytes("text/markdown", "The uploaded rule.\n");
  const writes = replay();
  const read = await send(writes, "POST", route, form, caseFolded);
  expect([read.status, read.body.code]).toEqual([201, undefined]);
  expect(writes.memory.document(artifact.id)?.markdown).toBe("The uploaded rule.\n");
  const json = "Application/JSON; charset=utf-8";
  const inline = await send(replay(), "POST", route, upload(false, "x.md"), json);
  expect([inline.status, inline.body.code]).toEqual([201, undefined]);
  const queried = replay();
  const bounded = await send(queried, "POST", `${route}?name=q.md`, form, caseFolded);
  expect([bounded.status, bounded.answered, bounded.body.code]).toEqual([
    403,
    false,
    "REBUILD_WRITE_RECORDED",
  ]);
  unchanged(queried);
  for (const [type, input, error] of [
    [`${MULTIPART}; charset`, form, "invalid artifact input type"],
    ["", form, "invalid artifact input type"],
    ["text/plain", upload(false, artifact.name), "artifact input must be JSON or multipart"],
  ] as const) {
    for (const query of ["", "?name=q.md"]) {
      const writes = replay();
      const answer = await send(writes, "POST", `${route}${query}`, input, type);
      expect([answer.status, answer.body.code, answer.body.error]).toEqual([
        400,
        "ARTIFACT_INPUT",
        error,
      ]);
      expect(answer.dispatchRefusal).toEqual({ status: 400, code: "ARTIFACT_INPUT", error });
      unchanged(writes);
    }
  }
});

test("an inline or multipart Markdown upload hands its parser each leading U+FEFF of its text", async () => {
  const markdown = "\uFEFF\uFEFF# Rule\n\nThe uploaded rule.\n";
  const stored = storedText(markdown);
  // Dispatch's parser drops one U+FEFF a whole text starts with, a byte order mark, as the
  // browser's parser does, and reads a second as text: the same text behind one mark is stored
  // otherwise, so an upload that dropped a mark before the parser read it would store that text.
  expect(storedText(markdown.slice(1)).markdown).not.toBe(stored.markdown);
  const name = "bom.md";
  for (const [input, type] of [
    [{ name, content: markdown, actor }, undefined],
    [multipartBytes("text/markdown", markdown, name), MULTIPART],
  ] as const) {
    const writes = replay();
    const answer = await send(writes, "POST", `${issuePath}/artifacts`, input, type);
    expect([answer.status, answer.body.code]).toEqual([201, undefined]);
    const id = isJson(answer.body.artifact) ? String(answer.body.artifact.id) : "";
    expect(answer.storedText).toEqual(storedTextFor({ artifact: id, issue: key, name }, markdown));
    const held = writes.memory.document(id);
    if (held === undefined) throw new Error("the upload holds no document");
    expect([held.markdown, held.token]).toEqual([stored.markdown, tokenOf(stored.markdown)]);
    expect(parsedText(held)?.blocks.map(({ id: _id, ...block }) => block)).toEqual(
      stored.blocks.map(({ id: _id, ...block }) => block)
    );
  }
});

// Both document-text forms answer the real handler's refusal, not an unanswered write. Building
// the undeclared form against this checkout exercises its handler call independently of the
// declared form; the same inputs must leave the document unchanged through either path.
test(
  "both document-text forms answer Dispatch's refusal, store nothing, and then accept a valid upload",
  ...rowWithLimit(async () => {
    const selection = selectParserBuild(ENVOY_MODULE, parser.commit);
    const throughHandler = buildDispatchBlocks(
      ENVOY_MODULE,
      parser.commit,
      path.join(fresh(), "dispatch-blocks"),
      {
        ...selection,
        forms: {
          ...selection.forms,
          documentTextGlue: DOCUMENT_TEXT_GLUE.forms.undeclared.source,
        },
      }
    );
    const long = {
      name: artifact.name,
      content: "a".repeat(MARKDOWN_DOCUMENT_MAX_BYTES + 1),
      actor,
    };
    for (const [input, type, status, code, error] of [
      [
        multipartBytes("text/markdown", Buffer.from("The \xff rule.\n", "latin1")),
        MULTIPART,
        400,
        "INVALID_UTF8",
        "file holds a byte that is not UTF-8 (0xFF) at character 5, which Dispatch cannot store",
      ],
      [
        multipartBytes("text/markdown", Buffer.from("The \u0000 rule.\n", "latin1")),
        MULTIPART,
        400,
        "NUL_CHARACTER",
        "file holds a NUL character (U+0000) at character 5, which Dispatch cannot store",
      ],
      [long, undefined, 413, "CAP_EXCEEDED", MARKDOWN_DOCUMENT_TOO_LARGE],
      [
        multipartBytes("text/markdown", long.content),
        MULTIPART,
        413,
        "CAP_EXCEEDED",
        MARKDOWN_DOCUMENT_TOO_LARGE,
      ],
    ] as const) {
      for (const built of [parser, throughHandler]) {
        const writes = new ReplayWrites(reads(), { at }, built);
        const refused = await send(writes, "POST", `${issuePath}/artifacts`, input, type);
        expect([refused.status, refused.body]).toEqual([status, { code, error }]);
        expect(refused.dispatchRefusal).toEqual({ status, code, error });
        unchanged(writes);
        const valid = multipartBytes("text/markdown", "The uploaded rule.\n");
        const stored = await send(writes, "POST", `${issuePath}/artifacts`, valid, MULTIPART);
        expect([stored.status, stored.body.code]).toEqual([201, undefined]);
        expect(stored.body.version).toMatchObject({ number: 2 });
        expect(writes.memory.document(artifact.id)?.markdown).toBe("The uploaded rule.\n");
      }
    }
  }, PARSER_BUILD)
);

// Catches: a file whose declared type holds a byte that is not UTF-8 stored beside that type, or
// refused in the stand-in's own words rather than by Dispatch's own unstorableText of its
// Content-Type, which the route asks of every upload it stores as no markdown document.
test("a file whose declared type Dispatch cannot store as text is refused by Dispatch's own refusal and stores nothing", async () => {
  const writes = replay();
  const type = 'application/octet-stream; name="caf\xe9"';
  const input = multipartBytes(type, "Notes.\n", "notes.bin");
  const answer = await send(writes, "POST", `${issuePath}/artifacts`, input, MULTIPART);
  const error =
    "file Content-Type holds a byte that is not UTF-8 (0xE9) at character 36, which Dispatch cannot store";
  expect([answer.status, answer.body]).toEqual([400, { code: "INVALID_UTF8", error }]);
  expect(answer.dispatchRefusal).toEqual({ status: 400, code: "INVALID_UTF8", error });
  unchanged(writes);
});

// Dispatch's blob bound, files.MaxObjectSize: the route's readers stop past it and a megabyte of
// fields, and the route refuses content past it after its check of the name.
const BLOB_BYTES = 25 << 20;

// Catches: an upload past Dispatch's blob bound stored, or refused in the stand-in's own words
// rather than by Dispatch's errUploadTooLarge, whether the reader stops at the route's body bound
// (a JSON body past it) or the content read whole is past the bound (a file just over it); or a
// refusal that leaves anything stored.
test("an upload past Dispatch's blob bound is refused by Dispatch's own refusal and stores nothing", async () => {
  for (const [input, type] of [
    [multipartBytes("application/octet-stream", new Uint8Array(BLOB_BYTES + 1)), MULTIPART],
    [{ name: artifact.name, content: "a".repeat(BLOB_BYTES + (2 << 20)), actor }, undefined],
  ] as const) {
    const writes = replay();
    const refused = await send(writes, "POST", `${issuePath}/artifacts`, input, type);
    expect([refused.status, refused.body.code]).toEqual([413, "CAP_EXCEEDED"]);
    expect(refused.dispatchRefusal).toEqual({
      status: 413,
      code: "CAP_EXCEEDED",
      error: String(refused.body.error),
    });
    unchanged(writes);
    const valid = multipartBytes("text/markdown", "The uploaded rule.\n");
    const stored = await send(writes, "POST", `${issuePath}/artifacts`, valid, MULTIPART);
    expect([stored.status, stored.body.version]).toMatchObject([201, { number: 2 }]);
  }
});

for (const [fileRefusal, specWriter] of [
  [false, false],
  [false, true],
  [true, true],
]) {
  test(`uploads and spec-writer marks follow the declarations handed to the parser ${fileRefusal}/${specWriter}`, async () => {
    const declared = declaring({ fileUnderRoleNameRefusal: fileRefusal, specWriter });
    const roleDocument = planDocument;
    for (const held of [false, true]) {
      const writes = new ReplayWrites(
        reads({ artifacts: held ? [artifact, roleDocument] : [artifact] }),
        { at },
        declared
      );
      const answer = await send(
        writes,
        "POST",
        `${issuePath}/artifacts`,
        upload(true, "plan.md", undefined, "file")
      );
      expect([answer.status, answer.body.code]).toEqual(
        fileRefusal
          ? [400, "ARTIFACT_ROLE_NAME"]
          : held
            ? [400, "ARTIFACT_KIND_MISMATCH"]
            : [201, undefined]
      );
      expect(answer.dispatchRefusal?.code).toBe(
        fileRefusal ? "ARTIFACT_ROLE_NAME" : held ? "ARTIFACT_KIND_MISMATCH" : undefined
      );
      if (!fileRefusal && !held) {
        expect(answer.body.artifact).toMatchObject({ kind: "file", slug: "plan-md" });
        expect(isJson(answer.body.artifact) && answer.body.artifact.role).toBeUndefined();
        expect(writes.memory.known(key, "test").plan_artifact_id).toBe(
          isJson(answer.body.artifact) ? answer.body.artifact.id : "no artifact"
        );
      }
    }
    const writes = new ReplayWrites(reads(), { at, filed: ["DEMO-22"] }, declared);
    for (const [method, route, input] of [
      ["POST", "/api/v1/issues", { project: "DEMO", title: "Child", parent: key, actor }],
      ["PATCH", issuePath, { title: "After", actor }],
      ["POST", `${issuePath}/artifacts`, upload(false, "verification.md")],
      ["POST", `${issuePath}/artifacts`, upload(false, artifact.name)],
      ["POST", `/api/v1/artifacts/${artifact.id}/edits`, { ops: [], actor }],
    ] as const) {
      const answer = await send(writes, method, route, input);
      expect(answer.status).toBeGreaterThanOrEqual(200);
      expect(answer.status).toBeLessThan(300);
      expect("approvalPaths" in answer.outcome ? answer.outcome.approvalPaths : []).toEqual(
        specWriter ? ["spec-writer"] : []
      );
    }
  });
}

/** A file an earlier upload stored at the slug of the issue's `role` document, as a capture
 *  lists it: no role of its own, and one version. */
function roleFile(role: "plan" | "verification") {
  return {
    ...artifact,
    id: `${role}-file`,
    primary: false,
    name: `${role}.md`,
    slug: `${role}-md`,
    kind: "file",
    versions: [
      {
        number: 1,
        named: false,
        summary: null,
        mime: "application/octet-stream",
        sha256: "b".repeat(64),
        size: 5,
        token: `sha256:${"b".repeat(64)}`,
      },
    ],
  };
}

/** `memory`'s read of artifact `id`, as the run's reads serve it. */
function artifactRead(memory: RunMemory, id: unknown) {
  const read = memory.read(`/api/v1/artifacts/${id}`, new URLSearchParams());
  return JSON.parse(String(read?.body));
}

/** The versions `memory`'s read of artifact `id` lists. */
function versionsRead(memory: RunMemory, id: unknown) {
  return artifactRead(memory, id).versions;
}

// Catches: a Markdown upload over a held file at a role's slug refused where the parser declares
// Dispatch's conversion (storeArtifact), or converted where it does not; or a conversion that
// leaves out what Dispatch sets: the artifact's kind `doc`, its role, its next version beside the
// file's, the uploaded text as its live text, and the issue's member naming its role's document.
// Each declaration is the other's control.
for (const role of ["plan", "verification"] as const) {
  test(`a Markdown upload over a held ${role} file converts it only where the parser declares the conversion`, async () => {
    const file = roleFile(role);
    for (const converts of [true, false]) {
      const writes = new ReplayWrites(
        reads({ artifacts: [artifact, file] }),
        { at },
        declaring({ roleFileConversion: converts })
      );
      const answer = await send(writes, "POST", `${issuePath}/artifacts`, upload(false, file.name));
      if (!converts) {
        expect([answer.status, answer.dispatchRefusal?.code]).toEqual([
          400,
          "ARTIFACT_KIND_MISMATCH",
        ]);
        expect(writes.memory.read(issuePath, new URLSearchParams())).toBeUndefined();
        continue;
      }
      expect([answer.status, answer.dispatchRefusal]).toEqual([201, undefined]);
      expect(answer.body.artifact).toMatchObject({
        id: file.id,
        kind: "doc",
        role,
        slug: file.slug,
      });
      expect(answer.body.version).toMatchObject({ number: 2, named: false });
      expect(isJson(answer.body.artifact) && answer.body.artifact.versions).toEqual(file.versions);
      const text = writes.memory.read(`/api/v1/artifacts/${file.id}/text`, new URLSearchParams());
      expect(JSON.parse(String(text?.body)).markdown).toContain("The uploaded rule.");
      const versions = versionsRead(writes.memory, file.id);
      expect(versions).toHaveLength(2);
      expect(versions[0]).toMatchObject({ number: 1, mime: "application/octet-stream" });
      expect(versions.map((version: Json) => version.token)).toEqual([undefined, undefined]);
      expect(writes.memory.known(key, "test")[`${role}_artifact_id`]).toBe(file.id);
    }
  });
}

// The fixture {fileUnderRoleNameRefusal: false, roleFileConversion: true}, which no served commit
// declares, isolates the conversion choice from the earlier role-name refusal. Under that
// fixture, every other change of kind stays ARTIFACT_KIND_MISMATCH. The control is the nonblank
// Markdown conversion above; this row does not claim these are the served commits' answers.
test("the conversion fixture refuses every other change of kind", async () => {
  const notes = { ...roleFile("plan"), id: "notes-file", name: "notes.bin", slug: "notes-bin" };
  const blank = { name: "plan.md", actor };
  for (const [held, input] of [
    [notes, upload(false, notes.name)],
    [roleFile("plan"), blank],
    [planDocument, upload(true, "plan.md", undefined, "file")],
    [roleFile("plan"), upload(true, "plan.md", undefined, "image")],
  ] as const) {
    const writes = new ReplayWrites(
      reads({ artifacts: [artifact, held] }),
      { at },
      declaring({ fileUnderRoleNameRefusal: false, roleFileConversion: true })
    );
    const answer = await send(writes, "POST", `${issuePath}/artifacts`, input);
    expect([answer.status, answer.dispatchRefusal?.code]).toEqual([400, "ARTIFACT_KIND_MISMATCH"]);
    expect(writes.memory.read(issuePath, new URLSearchParams())).toBeUndefined();
  }
});

/** A name with a control character, whose Go quoting (`%q`) differs from JSON's. */
const CONTROL_NAME = "plan\u0001.md";

/** Asserts that `answer` quotes CONTROL_NAME as Go's `%q` does, and not as JSON does. */
function quotesTheNameAsGo(answer: Sent): void {
  expect(String(answer.body.error)).toContain('"plan\\x01.md"');
  expect(String(answer.body.error)).not.toContain(JSON.stringify(CONTROL_NAME));
}

// Catches: an upload refusal that quotes its name as JSON does (`"plan\u0001.md"`) where Dispatch
// quotes it as Go's `%q` does (`"plan\x01.md"`): the blank create at a role slug and the blank
// write under a held name, which Dispatch's own functions make in the parser (`dispatchRefusal`),
// and the missing-token refusals of a new upload and of a conversion and the file precondition's
// refusal, which the stand-in words. A quote JSON's way fails the negated assertion.
test("each upload refusal quotes a name with a control character as Go does", async () => {
  const writes = replay();
  const token = { document: `sha256:${"0".repeat(64)}` };
  const route = `${issuePath}/artifacts`;
  const blankCreate = await send(writes, "POST", route, { name: CONTROL_NAME, actor });
  expect([blankCreate.status, blankCreate.dispatchRefusal?.code]).toEqual([
    400,
    "ARTIFACT_ROLE_NAME",
  ]);
  quotesTheNameAsGo(blankCreate);
  const noToken = await send(writes, "POST", route, {
    ...upload(false, CONTROL_NAME),
    precondition: token,
  });
  expect([noToken.status, noToken.body.code]).toEqual([409, "PRECONDITION_FAILED"]);
  quotesTheNameAsGo(noToken);
  expect((await send(writes, "POST", route, upload(false, CONTROL_NAME))).status).toBe(201);
  const blankWrite = await send(writes, "POST", route, { name: CONTROL_NAME, actor });
  expect([blankWrite.status, blankWrite.dispatchRefusal?.code]).toEqual([400, "ARTIFACT_INPUT"]);
  quotesTheNameAsGo(blankWrite);

  const files = new ReplayWrites(
    reads(),
    { at },
    declaring({ fileUnderRoleNameRefusal: false, roleFileConversion: true })
  );
  expect(
    (await send(files, "POST", route, upload(true, CONTROL_NAME, undefined, "file"))).status
  ).toBe(201);
  const stale = upload(true, CONTROL_NAME, undefined, "file");
  if (!(stale instanceof FormData)) throw new Error("the fixture is not multipart");
  stale.set("precondition", JSON.stringify(token));
  const fileBase = await send(files, "POST", route, stale);
  expect([fileBase.status, fileBase.body.code]).toEqual([409, "PRECONDITION_FAILED"]);
  quotesTheNameAsGo(fileBase);
  const converted = await send(files, "POST", route, {
    ...upload(false, CONTROL_NAME),
    precondition: token,
  });
  expect([converted.status, converted.body.code]).toEqual([409, "PRECONDITION_FAILED"]);
  quotesTheNameAsGo(converted);
});

// Catches: a new file stored at a role's slug, where the parser declares no role-name refusal,
// left unnamed by the stand-in's issue read, which Dispatch's names it by whatever its kind
// (documentRolePredicate: no role, an issue's slug of the role's), or named under another role's
// member. The control: a new file at a slug no role plays is the issue's document of no role.
test("a new file at a role slug is the issue's document of that role, and one at another slug is none", async () => {
  for (const [name, member] of [
    ["plan.md", "plan_artifact_id"],
    ["verification.md", "verification_artifact_id"],
    ["notes.bin", undefined],
  ] as const) {
    const writes = new ReplayWrites(
      reads(),
      { at },
      declaring({ fileUnderRoleNameRefusal: false })
    );
    const answer = await send(
      writes,
      "POST",
      `${issuePath}/artifacts`,
      upload(true, name, undefined, "file")
    );
    expect(answer.status).toBe(201);
    const id = isJson(answer.body.artifact) ? answer.body.artifact.id : "no artifact";
    const issue = writes.memory.known(key, "test");
    expect([issue.plan_artifact_id, issue.verification_artifact_id]).toEqual([
      member === "plan_artifact_id" ? id : undefined,
      member === "verification_artifact_id" ? id : undefined,
    ]);
  }
});

// Catches: an upload over a held document that carries no role answered and held without the
// role Dispatch's storeArtifact repairs it with under its next version (its own documentRole of
// the document's kind and slug), or a role given to one at a slug no role plays. The control: a
// held document at a slug no role plays keeps none.
for (const [era, build, decisionsRole] of [
  ["current", current, undefined],
  ["historical", historical, "decisions"],
] as const) {
  test(
    `a ${era} upload repairs only the roles its served slug contract gives`,
    ...rowWithLimit(async () => {
      for (const [slug, role] of [
        ["plan-md", "plan"],
        ["verification-md", "verification"],
        ["decisions-md", decisionsRole],
        ["notes-md", undefined],
      ] as const) {
        const held = {
          ...artifact,
          id: `held-${slug}`,
          primary: false,
          name: `${slug} (old)`,
          slug,
        };
        const writes = replay(reads({ artifacts: [artifact, held] }), await build());
        const answer = await send(writes, "POST", `${issuePath}/artifacts`, upload(false, slug));
        expect([answer.status, isJson(answer.body.artifact) && answer.body.artifact.id]).toEqual([
          201,
          held.id,
        ]);
        expect(isJson(answer.body.artifact) ? answer.body.artifact.role : "no artifact").toBe(role);
        const read = writes.memory.read(`/api/v1/artifacts/${held.id}`, new URLSearchParams());
        expect(JSON.parse(String(read?.body)).role).toBe(role);
      }
    }, PARSER_BUILD)
  );
}

// Each declaration's other value is its control. The fixture varies only the kind-precondition
// refusal; it is not a served commit's build. The refusal must precede the token's shape, the
// artifact lookup, the role-name refusal, and the writer mark, and must store nothing.
for (const kind of ["file", "image"] as const) {
  for (const state of ["new", "matching", "stale", "malformed", "role"] as const) {
    test(`the file-precondition fixture orders a ${kind} upload's ${state} refusal`, async () => {
      for (const refuses of [true, false]) {
        const name = state === "role" ? "verification.md" : "proof.bin";
        const held = { ...roleFile("plan"), name, slug: "proof-bin", kind };
        const writes = new ReplayWrites(
          reads({
            artifacts: state === "matching" || state === "stale" ? [artifact, held] : [artifact],
          }),
          { at },
          declaring({ filePreconditionRefusal: refuses })
        );
        const input = upload(true, name, undefined, kind);
        if (!(input instanceof FormData)) throw new Error("the fixture is not multipart");
        const preconditions: Record<typeof state, Json> = {
          new: { document: "stale" },
          matching: { document: held.versions[0]?.token },
          stale: { document: "stale" },
          malformed: { blocks: [{ id: "fixture", token: "fixture" }] },
          role: { document: "stale" },
        };
        input.set("precondition", JSON.stringify(preconditions[state]));
        const answer = await send(writes, "POST", `${issuePath}/artifacts`, input);
        if (refuses) {
          const refused = writes.memory.parser().filePrecondition();
          expect([answer.status, answer.body, answer.dispatchRefusal]).toEqual([
            refused.status,
            refused.body,
            { status: refused.status, ...refused.body },
          ]);
          expect("approvalPaths" in answer.outcome).toBeFalse();
          expect(writes.memory.read(issuePath, new URLSearchParams())).toBeUndefined();
        } else {
          const answers: Record<typeof state, [number, string | undefined]> = {
            new: [409, "PRECONDITION_FAILED"],
            matching: [201, undefined],
            stale: [409, "PRECONDITION_FAILED"],
            malformed: [400, "INVALID_PRECONDITION"],
            role: [400, "ARTIFACT_ROLE_NAME"],
          };
          expect([answer.status, answer.body.code]).toEqual(answers[state]);
        }
      }
    });
  }

  test(`the file-precondition fixture accepts a ${kind} upload naming no precondition`, async () => {
    const writes = new ReplayWrites(reads(), { at }, declaring({ filePreconditionRefusal: true }));
    expect(
      (
        await send(
          writes,
          "POST",
          `${issuePath}/artifacts`,
          upload(true, "proof.bin", undefined, kind)
        )
      ).status
    ).toBe(201);
  });
}

// A create lists its first version; a replacement answers with the versions it read, and the
// version it wrote separately. Later reads list both. The create is the replacement's control.
for (const kind of ["doc", "file", "image"] as const) {
  test(`a ${kind} upload answers with the versions it read, and later reads include the write`, async () => {
    const writes = replay();
    const route = `${issuePath}/artifacts`;
    const first = await send(writes, "POST", route, upload(true, "proof.bin", undefined, kind));
    expect(first.status).toBe(201);
    if (!isJson(first.body.artifact)) throw new Error("the fixture made no artifact");
    expect(first.body.artifact.versions).toEqual([first.body.version]);
    const second = await send(writes, "POST", route, upload(true, "proof.bin", undefined, kind));
    expect(second.status).toBe(201);
    expect(isJson(second.body.artifact) && second.body.artifact.versions).toEqual([
      first.body.version,
    ]);
    expect(second.body.version).toMatchObject({ number: 2 });
    expect(versionsRead(writes.memory, first.body.artifact.id)).toEqual([
      first.body.version,
      second.body.version,
    ]);
  });
}

// These upload fixtures serialize the row the handler holds, not a hydrated artifact read.
// Later reads are the controls: they must still carry the document's approval.
for (const form of [false, true]) {
  const encoding = form ? "multipart" : "inline";
  test(`a new ${encoding} document upload fixture omits approval only from its write answer`, async () => {
    const writes = replay();
    const answer = await send(writes, "POST", `${issuePath}/artifacts`, upload(form, "proof.md"));
    expect(answer.status).toBe(201);
    if (!isJson(answer.body.artifact)) throw new Error("the fixture made no artifact");
    expect("approval" in answer.body.artifact).toBe(false);
    expect(artifactRead(writes.memory, answer.body.artifact.id).approval).toEqual({
      state: "draft",
      latest_version: 1,
      carries_version: null,
    });
  });

  test(`a replacement ${encoding} upload fixture omits held approval only from its write answer`, async () => {
    const approved = {
      ...artifact,
      approval: { state: "approved", approved_version: 1, latest_version: 1 },
    };
    const writes = replay(reads({ artifacts: [approved] }));
    const answer = await send(
      writes,
      "POST",
      `${issuePath}/artifacts`,
      upload(form, artifact.name)
    );
    expect(answer.status).toBe(201);
    if (!isJson(answer.body.artifact)) throw new Error("the fixture made no artifact");
    expect("approval" in answer.body.artifact).toBe(false);
    expect(answer.body.artifact.versions).toEqual(artifact.versions);
    expect(artifactRead(writes.memory, artifact.id).approval).toEqual({
      state: "stale",
      approved_version: 1,
      latest_version: 2,
      carries_version: null,
    });
  });

  for (const kind of ["file", "image"]) {
    test(`a ${kind} conversion ${encoding} upload fixture omits approval only from its write answer`, async () => {
      const file = { ...roleFile("plan"), kind };
      const writes = new ReplayWrites(
        reads({ artifacts: [artifact, file] }),
        { at },
        declaring({ roleFileConversion: true })
      );
      const answer = await send(writes, "POST", `${issuePath}/artifacts`, upload(form, file.name));
      expect(answer.status).toBe(201);
      if (!isJson(answer.body.artifact)) throw new Error("the fixture made no artifact");
      expect("approval" in answer.body.artifact).toBe(false);
      expect(answer.body.artifact.versions).toEqual(file.versions);
      expect(artifactRead(writes.memory, file.id).approval).toEqual({
        state: "draft",
        latest_version: 2,
        carries_version: null,
      });
    });
  }
}

// Approval answers built by the replay take their keys from the served model, including after
// the request is stored. The repository build supplies the declaring-field control.
test(
  "approval requests and artifact reads omit carry versions when the served model declares none",
  ...rowWithLimit(async () => {
    for (const [build, carries] of [
      [await historical(), false],
      [parser, true],
    ] as const) {
      expect(build.declares.approvalCarriesVersion).toBe(carries);
      const writes = replay(reads(), build);
      const route = `/api/v1/artifacts/${artifact.id}/approval-requests`;
      for (const status of [201, 200]) {
        const answer = await send(writes, "POST", route, { actor });
        expect(answer.status).toBe(status);
        expect(isJson(answer.body.approval)).toBeTrue();
        if (!isJson(answer.body.approval)) throw new Error("the request answered no approval");
        expect(answer.body.approval).toMatchObject({ state: "awaiting", latest_version: 1 });
        expect("carries_version" in answer.body.approval).toBe(carries);
        if (carries) expect(answer.body.approval.carries_version).toBeNull();
        const held = artifactRead(writes.memory, artifact.id).approval;
        expect(held).toMatchObject({ state: "awaiting", latest_version: 1 });
        expect("carries_version" in held).toBe(carries);
        if (carries) expect(held.carries_version).toBeNull();
      }
      const approved = {
        ...artifact,
        approval: { state: "approved", version: 1, by: actor, at },
      };
      const settled = replay(reads({ artifacts: [approved] }), build);
      const answer = await send(settled, "POST", route, { actor });
      expect([answer.status, answer.body.ask]).toEqual([200, null]);
      expect(isJson(answer.body.approval)).toBeTrue();
      if (!isJson(answer.body.approval)) throw new Error("the request answered no approval");
      expect(answer.body.approval).toMatchObject(approved.approval);
      expect("carries_version" in answer.body.approval).toBe(carries);
      const held = artifactRead(settled.memory, artifact.id).approval;
      expect(held).toMatchObject(approved.approval);
      expect("carries_version" in held).toBe(carries);
      const uploaded = await send(
        writes,
        "POST",
        `${issuePath}/artifacts`,
        upload(false, "draft.md")
      );
      expect(uploaded.status).toBe(201);
      if (!isJson(uploaded.body.artifact)) throw new Error("the fixture made no artifact");
      const draft = artifactRead(writes.memory, uploaded.body.artifact.id).approval;
      expect(draft).toMatchObject({ state: "draft", latest_version: 1 });
      expect("carries_version" in draft).toBe(carries);
    }
  }, PARSER_BUILD)
);

test("a replay-built approval keeps the held carry version only where its model declares it", () => {
  const approval = { state: "approved", version: 1, carries_version: 2 };
  for (const carries of [false, true]) {
    const memory = replay(reads(), declaring({ approvalCarriesVersion: carries })).memory;
    const answer = memory.answeredApproval(approval, 3);
    expect(answer).toEqual({
      state: "approved",
      version: 1,
      latest_version: 3,
      ...(carries ? { carries_version: 2 } : {}),
    });
    expect(approval).toEqual({ state: "approved", version: 1, carries_version: 2 });
  }
});

// documentRole has no primary test. The primary spec has no role because its slug is `spec`, not
// because it is primary. These direct fixtures keep that distinction observable.
test("newDocument asks the parser for its role without testing primary", () => {
  const memory = replay().memory;
  for (const primary of [false, true]) {
    for (const kind of ["doc", "file", "image"]) {
      for (const slug of ["spec", "plan-md", "verification-md", "decisions-md", "notes-md"]) {
        const doc = memory.newDocument(key, "DEMO", "fixture", slug, kind, actor, primary);
        expect(doc.artifact.role).toBe(memory.parser().documentRole(key, kind, slug));
      }
    }
  }
});

// The two field declarations are fixtures and each is the other's control. Only a file or image
// version may carry a token, and only a model.Version that declares it can answer that member.
for (const kind of ["doc", "file", "image"] as const) {
  test(`the file-version field fixture controls a ${kind} upload's token`, async () => {
    for (const tokens of [false, true]) {
      const writes = new ReplayWrites(reads(), { at }, declaring({ fileVersionTokens: tokens }));
      const answer = await send(
        writes,
        "POST",
        `${issuePath}/artifacts`,
        upload(true, "proof.bin", undefined, kind)
      );
      expect(answer.status).toBe(201);
      if (!isJson(answer.body.version) || !isJson(answer.body.artifact))
        throw new Error("the fixture made no version");
      expect("token" in answer.body.version).toBe(tokens && kind !== "doc");
      expect(answer.body.artifact.versions).toEqual([answer.body.version]);
      expect(versionsRead(writes.memory, answer.body.artifact.id)).toEqual([answer.body.version]);
    }
  });
}

test("routes count each accepted write once across every storing operation", async () => {
  const writes = replay();
  const filed = await send(writes, "POST", "/api/v1/issues", {
    project: "DEMO",
    title: "Count writes",
    actor,
  });
  const child = String(filed.body.key);
  const route = `/api/v1/issues/${child}`;
  const id = String(filed.body.primary_artifact_id);
  expect(filed.body.advice).toMatchObject({ session_writes_since_human: 1 });
  let count = 1;
  for (const [method, target, input] of [
    ["PATCH", route, { title: "After", actor }],
    ["POST", `${route}/artifacts`, upload(false, "notes.md")],
    ["POST", `/api/v1/artifacts/${id}/edits`, { ops: [], actor }],
    ["POST", `${route}/comments`, { body: "Comment", actor }],
    ["POST", `${route}/messages`, { body: "Message", actor }],
    ["POST", `/api/v1/artifacts/${id}/approval-requests`, { actor }],
  ] as const) {
    const answer = await send(writes, method, target, input);
    expect(answer.status).toBeGreaterThanOrEqual(200);
    expect(answer.status).toBeLessThan(300);
    count++;
    expect(writes.memory.advice(child)).toMatchObject({
      advice: { session_writes_since_human: count },
    });
    if (answer.body.advice !== undefined)
      expect(answer.body.advice).toMatchObject({ session_writes_since_human: count });
  }
});

for (const name of ["__proto__", "constructor"]) {
  test(`a file named ${name} has no document role`, async () => {
    const answer = await send(
      replay(),
      "POST",
      `${issuePath}/artifacts`,
      upload(true, name, undefined, "file")
    );
    expect(answer.status).toBe(201);
    expect(isJson(answer.body.artifact) && answer.body.artifact.role).toBeUndefined();
  });

  test(`an upload and edit at inherited name ${name} have no document role`, async () => {
    const writes = replay();
    const answer = await send(writes, "POST", `${issuePath}/artifacts`, upload(false, name));
    expect(answer.status).toBe(201);
    expect(isJson(answer.body.artifact) && answer.body.artifact.role).toBeUndefined();
    const id = isJson(answer.body.artifact) ? String(answer.body.artifact.id) : "";
    const edited = await send(writes, "POST", `/api/v1/artifacts/${id}/edits`, {
      ops: [],
      actor,
    });
    expect(edited.status).toBe(200);
    expect("approvalPaths" in edited.outcome).toBeFalse();
    const mismatch = await send(
      writes,
      "POST",
      `${issuePath}/artifacts`,
      upload(true, name, undefined, "file")
    );
    expect([mismatch.status, mismatch.body.code]).toEqual([400, "ARTIFACT_KIND_MISMATCH"]);
  });

  test(`an edit checks the token of a block named ${name}`, async () => {
    const live = parsedText(replay().memory.knownDocument(artifact.id));
    const block = live?.blocks[0];
    if (live === undefined || block === undefined) throw new Error("the fixture has no block");
    const writes = replay(
      reads({}, [
        capturedAnswer(`/api/v1/artifacts/${artifact.id}/text?blocks=true`, {
          markdown: live.markdown,
          blocks: [{ ...block, id: name }],
        }),
      ])
    );
    const held = writes.memory.capturedBlocks(
      `/api/v1/artifacts/${artifact.id}/blocks`,
      new URLSearchParams()
    );
    const listed = JSON.parse(String(held?.body));
    const answer = await send(writes, "POST", `/api/v1/artifacts/${artifact.id}/edits`, {
      ops: [{ op: "replace", find: "The rule.", with: "The new rule." }],
      precondition: { blocks: [{ id: name, token: listed[0].token }] },
      actor,
    });
    expect(answer.status).toBe(200);
  });
}
