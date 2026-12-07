import { expect, test } from "bun:test";
import { requestApproval } from "./approval-request";
import { blockSchemaRead } from "./block-schema";
import { DispatchBlocks } from "./dispatch-blocks";
import {
  capturedAnswer,
  dispatchIssue,
  repositoryParser,
  type Sent,
  send,
} from "./dispatch-fixtures";
import type { CapturedRead } from "./owner-cases-contracts";
import { parsedText } from "./replay-document-reads";
import { type HeldDocument, RunMemory } from "./replay-memory";
import { isJson, type Json } from "./replay-values";
import { ReplayWrites } from "./replay-writes";
import type { ParserDeclarations } from "./scored-runs-contracts";
import { Refused, refusal } from "./write-route";

const parser = repositoryParser();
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

function replay(capture = reads()): ReplayWrites {
  return new ReplayWrites(capture, { at, filed: ["DEMO-22"] }, parser);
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
    expect("approvalPaths" in answer.outcome && answer.outcome.approvalPaths).toEqual([
      "spec-writer",
    ]);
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

for (const role of ["plan", "verification", "decisions"] as const) {
  const roleDocument = {
    ...artifact,
    id: `held-${role}`,
    name: `${role}.md`,
    slug: `${role}-md`,
    ...(role === "verification" ? { role } : {}),
    primary: false,
  };
  for (const kind of ["file", "image"] as const) {
    test(`a ${kind} under a held ${role} document is refused before kind comparison`, async () => {
      const writes = replay(reads({ artifacts: [artifact, roleDocument] }));
      const answer = await send(
        writes,
        "POST",
        `${issuePath}/artifacts`,
        upload(true, roleDocument.name, undefined, kind)
      );
      refusedByDispatch(answer);
      expect("approvalPaths" in answer.outcome ? answer.outcome.approvalPaths : []).toEqual(
        role === "verification" ? ["spec-writer"] : []
      );
      expect(writes.memory.read(issuePath, new URLSearchParams())).toBeUndefined();
    });

    test(`a ${kind} under a new ${role} slug is refused without storing it`, async () => {
      const writes = replay();
      const answer = await send(
        writes,
        "POST",
        `${issuePath}/artifacts`,
        upload(true, roleDocument.name, undefined, kind)
      );
      refusedByDispatch(answer);
      expect("approvalPaths" in answer.outcome ? answer.outcome.approvalPaths : []).toEqual(
        role === "verification" ? ["spec-writer"] : []
      );
      expect(writes.memory.read(issuePath, new URLSearchParams())).toBeUndefined();
    });

    test(`a ${kind} whose minted ${role} slug has a suffix is stored`, async () => {
      const renamed = { ...roleDocument, name: `Renamed ${role}.md` };
      const answer = await send(
        replay(reads({ artifacts: [artifact, renamed] })),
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
    });
  }

  test(`a document under the ${role} name remains accepted, held or new`, async () => {
    for (const held of [false, true]) {
      const answer = await send(
        replay(held ? reads({ artifacts: [artifact, roleDocument] }) : reads()),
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
        role === "verification" ? ["spec-writer"] : []
      );
    }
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
  expect("approvalPaths" in answer.outcome && answer.outcome.approvalPaths).toEqual([
    "spec-writer",
  ]);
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
    "spec-writer",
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
test("an upload over a held document that carries no role repairs the role its slug gives, and only that", async () => {
  for (const [slug, role] of [
    ["plan-md", "plan"],
    ["decisions-md", "decisions"],
    ["notes-md", undefined],
  ] as const) {
    const held = { ...artifact, id: `held-${slug}`, primary: false, name: `${slug} (old)`, slug };
    const writes = replay(reads({ artifacts: [artifact, held] }));
    const answer = await send(writes, "POST", `${issuePath}/artifacts`, upload(false, slug));
    expect([answer.status, isJson(answer.body.artifact) && answer.body.artifact.id]).toEqual([
      201,
      held.id,
    ]);
    expect(isJson(answer.body.artifact) ? answer.body.artifact.role : "no artifact").toBe(role);
    const read = writes.memory.read(`/api/v1/artifacts/${held.id}`, new URLSearchParams());
    expect(JSON.parse(String(read?.body)).role).toBe(role);
  }
});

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
      });
    });
  }
}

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
