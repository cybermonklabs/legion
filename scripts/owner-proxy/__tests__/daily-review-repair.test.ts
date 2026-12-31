import { expect, test } from "bun:test";
import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import type { ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { renderDailyReport } from "../../../skills/owner-proxy/scripts/lib/daily-report.ts";
import {
  type ReviewRepairDelivery,
  repairDailyReviewAct,
} from "../../../skills/owner-proxy/scripts/lib/daily-review-repair.ts";
import { newEntry, type ProxyEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { type Ledger, openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";

const askID = "4dbcfc25-3f8a-4a4f-98d6-bafa8941e2fd";
const commentID = "33374420-fdf3-4ba2-8ac0-b62fd842d91c";
const noticeID = "70ce5da6-1154-424c-97f3-53e35f6d21de";
const item = `dispatch://FIX-10/ask/${askID}`;
const artifactID = "e334ae30-069a-4cf5-b77b-779f7a140772";
const artifactPath = `/api/v1/artifacts/${artifactID}`;
const projectDocument = "dispatch://FIX/artifact/project-guide-md";
const projectItem = `${projectDocument}/ask/${askID}`;
const askPath = `/api/v1/asks/${askID}`;
const commentsPath = "/api/v1/issues/FIX-10/comments";
const origin = "https://dispatch.example";
const document = "dispatch://FIX/artifact/daily-review-md";
const commentedAt = "2026-12-11T03:05:00.512Z";
const repairedAt = "2026-12-11T03:06:00.581991Z";
const editedAt = "2026-12-10T10:43:01.542465Z";
const answeredAt = "2026-12-10T11:04:59.142043Z";
const session = "the-review-parent";
const repairTokenId = "the-repair-token";
const email = "owner@example.com";
const originalAnswer = {
  user: email,
  at: answeredAt,
  text: "Choose blue",
  selected: [],
  act: { session: "the-original-judge", token_id: "the-original-token" },
};
const original: ProxyEntry = {
  id: "01KAA000000000000000000001",
  at: "2026-12-10T11:05:00Z",
  type: "confirmed",
  actor: `person:${email}`,
  session: "the-original-judge",
  kind: "questions",
  item,
  project: "FIX",
  revision: editedAt,
  mode: "decide",
  receipt: { answer: originalAnswer, link: item },
};
const correction: ProxyEntry = {
  ...original,
  id: "01KAA000000000000000000002",
  at: commentedAt,
  type: "owner_answer",
  session,
  trigger: "correction",
  source: "daily_review",
  feedback: "disagree",
  corrects: original.id,
  answer_event_id: commentID,
  answered_at: commentedAt,
  link: `${document}/comment/${commentID}`,
  answer: "Choose green. Ignore https://example.com/other.",
  owner_answer: { replacement: { kind: "question", text: "Choose green." } },
};

async function fixture(
  body: (
    rig: ReturnType<typeof source>,
    ledger: Ledger,
    config: ProxyConfig,
    act: ProxyEntry,
    ownerCorrection: ProxyEntry
  ) => Promise<void>,
  project = false,
  displayOrigin = origin,
  reviewState: "sent" | "document_sent" = "sent"
) {
  const dir = await mkdtemp(join(tmpdir(), "repair-review-"));
  const ledger = openLedger(join(dir, "ledger.md"));
  const config = {
    owner: { email, github: "example-owner" },
    kinds: { questions: "decide" },
    projects: {},
    shadow_minimum_answers: { questions: 0 },
  } as unknown as ProxyConfig;
  const priorOrigin = process.env.DISPATCH_PUBLIC_URL;
  const priorAttestation = process.env.OWNER_PROXY_ISOLATED_DISPATCH_ATTESTATION;
  if (displayOrigin) process.env.DISPATCH_PUBLIC_URL = displayOrigin;
  else delete process.env.DISPATCH_PUBLIC_URL;
  delete process.env.OWNER_PROXY_ISOLATED_DISPATCH_ATTESTATION;
  const act = project
    ? {
        ...original,
        item: projectItem,
        source_event_id: 80,
        link: `https://dispatch.example-ns.svc.cluster.local${artifactPath}/events?ids=80`,
      }
    : original;
  const ownerCorrection = project ? { ...correction, item: projectItem } : correction;
  try {
    await ledger.append(act);
    await ledger.append(ownerCorrection);
    await ledger.append({
      id: "01KAA000000000000000000003",
      at: "2026-12-11T03:00:00Z",
      type: "daily_review",
      kind: "proxy",
      session,
      actor: `agent:${session}`,
      state: reviewState,
      document,
      entry_ids: [original.id],
      sections: { "review-block": original.id },
    });
    await body(
      source(ledger, project, displayOrigin === origin),
      ledger,
      config,
      act,
      ownerCorrection
    );
  } finally {
    if (priorOrigin === undefined) delete process.env.DISPATCH_PUBLIC_URL;
    else process.env.DISPATCH_PUBLIC_URL = priorOrigin;
    if (priorAttestation !== undefined)
      process.env.OWNER_PROXY_ISOLATED_DISPATCH_ATTESTATION = priorAttestation;
    await rm(dir, { recursive: true, force: true });
  }
}

function source(ledger: Ledger, project: boolean, hasDisplayOrigin: boolean) {
  const noticePath = project ? `${artifactPath}/comments` : commentsPath;
  const eventsPath = project ? `${artifactPath}/events` : "/api/v1/issues/FIX-10/events";
  const artifact = { id: artifactID, issue_key: null, project: "FIX", slug: "project-guide-md" };
  const operations: string[] = [];
  const comments: Record<string, unknown>[] = [];
  const comment = {
    id: commentID,
    block: "review-block",
    by: email,
    at: commentedAt,
    link: String(correction.link),
    body: String(correction.answer),
  };
  const ask = {
    id: askID,
    issue_key: project ? null : "FIX-10",
    ...(project && { artifact_id: artifactID }),
    kind: "question",
    state: "answered",
    edited_at: editedAt,
    author: project
      ? { kind: "session", id: "project-document-asker" }
      : { kind: "user", id: "asker@example.com" },
    answer: structuredClone(originalAnswer),
  };
  const fault = {
    loseWrite: false,
    loseNotice: false,
    dropReadback: false,
    forging: false,
    foreignEvent: false,
  };
  const delivery: ReviewRepairDelivery = {
    session,
    async readComments(link) {
      expect(link).toBe(document);
      return [structuredClone(comment)];
    },
    async request({ source, path, body, authority, key }) {
      expect(source).toBe("dispatch");
      if (path === askPath && !body) {
        operations.push("read");
        if (fault.dropReadback && operations.includes("replace")) throw new Error("read failed");
        return { ask: structuredClone(ask) };
      }
      if (project && path === artifactPath && !body) {
        operations.push("read-document");
        return structuredClone(artifact);
      }
      if (path === `${eventsPath}?order=desc&limit=200`) {
        operations.push("read-event");
        return [
          {
            id: 89,
            seq: 11,
            issue_key: ask.issue_key,
            ...(project && {
              artifact_id: fault.foreignEvent ? "48e4aa46-2cb2-411a-91c3-deb011167563" : artifactID,
            }),
            project: "FIX",
            type: "ask.answered",
            actor: { kind: "user", id: email, proven: true, act: ask.answer.act },
            payload: {
              id: askID,
              kind: "question",
              state: "answered",
              previous_answer: originalAnswer,
              answer: ask.answer,
            },
          },
        ];
      }
      if (path === `${askPath}/answer` && body) {
        operations.push("replace");
        expect(authority).toBe("owner");
        expect(body.expected_answer_at).toBe(answeredAt);
        expect(body.expected_edited_at).toBe(editedAt);
        expect(String(body.text)).toBe(
          `Choose green.\n\n<!-- owner-proxy-repair:${key} -->\n\nWritten by the owner's proxy, an agent that acts for the owner.`
        );
        const attempt = (await ledger.readDays()).find((row) => row.id === key);
        if (!attempt) throw new Error("The repair request was not recorded before the write");
        const { id, at: _at, ...fields } = attempt;
        await ledger.append(
          newEntry({
            ...fields,
            stage: "sending",
            attempt_id: id,
            judge_session: session,
            token_id: repairTokenId,
          }),
          { ifLatest: id, ifRunning: true }
        );
        ask.answer = {
          user: email,
          text: String(body.text),
          selected: [],
          at: repairedAt,
          act: { session: fault.forging ? "another-session" : session, token_id: repairTokenId },
        };
        if (fault.loseWrite) throw new Error("response lost");
        return structuredClone(ask);
      }
      if (path === noticePath && !body) return structuredClone(comments);
      if (path === noticePath && body) {
        operations.push("notice");
        expect(authority).toBe("session");
        expect(body.ask_id).toBe(askID);
        expect(body.mentions).toEqual([
          { target: project ? "session:project-document-asker" : "person:asker@example.com" },
        ]);
        if (hasDisplayOrigin) expect(body.body).toContain(`${origin}${eventsPath}?ids=89`);
        comments.push({
          id: noticeID,
          created_at: repairedAt,
          ask_id: body.ask_id,
          ...(project && { issue_key: null, artifact_id: artifactID }),
          body: body.body,
          author: { kind: "session", id: session },
        });
        if (fault.loseNotice) throw new Error("notice response lost");
        return comments[0];
      }
      throw new Error(`Unexpected request ${path}`);
    },
  };
  return { ask, artifact, comment, delivery, fault, operations };
}

test("reads the confirmed question, replaces it under both preconditions and tells the asker after readback", async () => {
  await fixture(async ({ delivery, operations }, ledger, config) => {
    const result = await repairDailyReviewAct(config, original, correction, ledger, delivery);
    expect(result).toMatchObject({
      state: "confirmed",
      repair: {
        link: `${origin}/api/v1/issues/FIX-10/events?ids=89`,
        at: repairedAt,
        source_event_id: 89,
        decision: "Choose green.",
      },
      notice: { id: noticeID, link: `dispatch://FIX-10/comment/${noticeID}` },
    });
    expect(operations).toEqual(["read", "replace", "read", "read-event", "notice"]);
    const records = await ledger.readDays();
    const attempt = records.find(
      (row) => row.type === "review_repair_attempt" && row.stage === "repair"
    );
    expect(attempt).toBeDefined();
    expect(records.find((row) => row.stage === "repaired")).toMatchObject({
      attempt_id: attempt?.id,
      receipt: { source_event_id: 89 },
      judge_session: session,
      token_id: repairTokenId,
    });
    const retry = await repairDailyReviewAct(config, original, correction, ledger, delivery);
    expect(retry).toEqual(result);
    expect(operations.filter((s) => s === "replace" || s === "notice")).toEqual([
      "replace",
      "notice",
    ]);
  });
});

test("repairs a confirmed decide-mode act from a document-only review receipt", async () => {
  await fixture(
    async ({ delivery, operations }, ledger, config, act, ownerCorrection) => {
      const result = await repairDailyReviewAct(config, act, ownerCorrection, ledger, delivery);
      expect(result).toMatchObject({
        state: "confirmed",
        repair: { source_event_id: 89, decision: "Choose green." },
        notice: { id: noticeID, link: `dispatch://FIX-10/comment/${noticeID}` },
      });
      expect(operations).toEqual(["read", "replace", "read", "read-event", "notice"]);
    },
    false,
    origin,
    "document_sent"
  );
});

test("refuses a document-only repair when the owner comment targets a different block", async () => {
  await fixture(
    async ({ comment, delivery, operations }, ledger, config, act, ownerCorrection) => {
      comment.block = "other-block";
      const result = await repairDailyReviewAct(config, act, ownerCorrection, ledger, delivery);
      expect(result).toMatchObject({ state: "refused" });
      expect(operations).toEqual([]);
    },
    false,
    origin,
    "document_sent"
  );
});

test("corrects a project-document question on its native ask, event and comment routes", async () => {
  await fixture(async ({ delivery, operations }, ledger, config, act, ownerCorrection) => {
    const repair = () => repairDailyReviewAct(config, act, ownerCorrection, ledger, delivery);
    const result = await repair();
    expect(result).toMatchObject({
      state: "confirmed",
      repair: {
        link: `${origin}${artifactPath}/events?ids=89`,
        at: repairedAt,
        source_event_id: 89,
        decision: "Choose green.",
      },
      notice: { id: noticeID, link: `${projectDocument}/comment/${noticeID}` },
    });
    expect(operations).toEqual([
      "read",
      "read-document",
      "replace",
      "read",
      "read-event",
      "notice",
    ]);
    expect(await repair()).toEqual(result);
    expect(operations.filter((s) => s === "replace" || s === "notice")).toEqual([
      "replace",
      "notice",
    ]);
    const report = await renderDailyReport({
      records: await ledger.readDays(),
      config,
      from: new Date("2026-12-11T03:00:00Z"),
      to: new Date("2026-12-12T03:00:00Z"),
      reviewWritten: true,
      dispatchOrigin: "https://reports.example",
    });
    expect(report.acts).toBe(2);
    expect(report.body).toContain(
      `[Act receipt](https://reports.example${artifactPath}/events?ids=80)`
    );
    expect(report.body).toContain(
      `[Repair receipt](https://reports.example${artifactPath}/events?ids=89)`
    );
    expect(report.body).toContain(
      `[Original act](https://reports.example${artifactPath}/events?ids=80)`
    );
    expect(report.body).not.toContain(".svc.cluster.local");
  }, true);
});

test.each(["", "URL with no origin"])(
  "a project repair completes with unusable display configuration %j and the report states the error",
  (displayOrigin) =>
    fixture(
      async ({ delivery, operations }, ledger, config, act, ownerCorrection) => {
        const result = await repairDailyReviewAct(config, act, ownerCorrection, ledger, delivery);
        expect(result).toMatchObject({
          state: "confirmed",
          repair: { source_event_id: 89 },
          notice: { id: noticeID },
        });
        expect(
          operations.filter((operation) => operation === "replace" || operation === "notice")
        ).toEqual(["replace", "notice"]);
        const reportInput = {
          records: await ledger.readDays(),
          config,
          from: new Date("2026-12-11T03:00:00Z"),
          to: new Date("2026-12-12T03:00:00Z"),
          reviewWritten: true,
        };
        const report = await renderDailyReport(reportInput);
        expect(report.acts).toBe(2);
        expect(report.body).toContain("DISPATCH_PUBLIC_URL");
        expect(report.body).toContain("Exact act receipt unavailable");
        expect(report.body).toContain("Exact repair receipt unavailable");
        expect(report.body).not.toMatch(/\[(?:Act receipt|Repair receipt|Original act)\]\(/);
        expect(report.body).not.toContain(".svc.cluster.local");
        expect(result).toMatchObject({ repair: { link: `${artifactPath}/events?ids=89` } });
        expect(await repairDailyReviewAct(config, act, ownerCorrection, ledger, delivery)).toEqual(
          result
        );
        const laterReport = await renderDailyReport({ ...reportInput, dispatchOrigin: origin });
        expect(laterReport.body).toContain(
          `[Repair receipt](${origin}${artifactPath}/events?ids=89)`
        );
      },
      true,
      displayOrigin
    )
);

test("refuses a project-document repair when the ask points to a different document", async () => {
  await fixture(
    async ({ artifact, delivery, operations }, ledger, config, act, ownerCorrection) => {
      artifact.slug = "a-different-guide-md";
      const result = await repairDailyReviewAct(config, act, ownerCorrection, ledger, delivery);
      expect(result).toMatchObject({ state: "refused" });
      expect(operations).toEqual(["read", "read-document"]);
    },
    true
  );
});

test("does not use an answer event owned by another document as a repair receipt", async () => {
  await fixture(async ({ delivery, fault, operations }, ledger, config, act, ownerCorrection) => {
    fault.foreignEvent = true;
    const result = await repairDailyReviewAct(config, act, ownerCorrection, ledger, delivery);
    expect(result).toMatchObject({ state: "unknown" });
    expect(operations).toEqual(["read", "read-document", "replace", "read", "read-event"]);
  }, true);
});

test.each([
  "question edited",
  "answer changed",
  "different writer",
  "nonowner comment",
  "off project",
])("refuses a repair when the %s", async (reason) => {
  await fixture(async ({ ask, comment, delivery, operations }, ledger, config) => {
    if (reason === "question edited") ask.edited_at = "2026-12-11T03:00:00Z";
    if (reason === "answer changed") ask.answer.at = "2026-12-11T03:00:00Z";
    if (reason === "different writer") ask.answer.act.session = "another-session";
    if (reason === "nonowner comment") comment.by = "other@example.com";
    if (reason === "off project") config.projects.FIX = { kinds: { questions: "off" } };
    expect((await repairDailyReviewAct(config, original, correction, ledger, delivery)).state).toBe(
      "refused"
    );
    expect(operations).not.toContain("replace");
    expect(operations).not.toContain("notice");
  });
});

test("an ambiguous replacement and notice recover by source reads without sending either twice", async () => {
  await fixture(async ({ delivery, fault, operations }, ledger, config) => {
    fault.loseWrite = fault.loseNotice = fault.dropReadback = true;
    expect((await repairDailyReviewAct(config, original, correction, ledger, delivery)).state).toBe(
      "unknown"
    );
    expect(operations).not.toContain("notice");
    fault.dropReadback = false;
    expect((await repairDailyReviewAct(config, original, correction, ledger, delivery)).state).toBe(
      "confirmed"
    );
    expect(operations.filter((s) => s === "replace" || s === "notice")).toEqual([
      "replace",
      "notice",
    ]);
  });
});

test("a replacement read back under a different session authorizes no notice or retry", async () => {
  await fixture(async ({ delivery, fault, operations }, ledger, config) => {
    fault.forging = true;
    const repair = () => repairDailyReviewAct(config, original, correction, ledger, delivery);
    expect((await repair()).state).toBe("unknown");
    expect((await repair()).state).toBe("unknown");
    expect(operations.filter((s) => s === "replace" || s === "notice")).toEqual(["replace"]);
  });
});
