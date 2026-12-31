import { expect, test } from "bun:test";
import {
  dailyDraftBatchKey,
  dailyEditKey,
} from "../../../skills/owner-proxy/scripts/lib/learning-daily-batches.ts";
import { approvalFollowupKey } from "../../../skills/owner-proxy/scripts/lib/learning-daily-followups-native.ts";
import { specNotice } from "../../../skills/owner-proxy/scripts/lib/learning-daily-followups-notices.ts";
import { withDailyLearningFixture } from "./fixtures/t7-daily-learning-native.ts";

type Fixture = Parameters<Parameters<typeof withDailyLearningFixture>[0]>[0];
const day = "2026-12-30";
const owner = "owner@example.test";
const writer = "fixture-contract";
const target = { issue: "CASE-99", owner };
const batchKey = dailyDraftBatchKey(owner, day);
const edit = {
  artifact: "891ed017-ac56-4ae6-9b40-65f4da98dd6b",
  project: "CASE",
  document: "spec-service.md",
  slug: "spec-service-md",
  block: "d4176b19-2a0a-46d8-94cc-000000000000",
  old: "Restore after switching traffic.",
  text: "Restore before switching traffic.",
  source: "dispatch://CASE-24/comment/331ed017-ac56-4ae6-9b40-65f4da98dd6b",
  words: `owner-proxy:${"a".repeat(64)}`,
  version: 2,
  editKey: dailyEditKey(batchKey, 0),
};
const notice = specNotice(edit, target);
const { key, operation } = notice.write;
const page = `${notice.root}/events?after=0&order=asc&limit=100`;

async function seedNotice(fixture: Fixture, expired: boolean) {
  await fixture.update({ noticeIssue: target.issue });
  await fixture.record({
    type: "learning_day",
    state: "final",
    item: "dispatch://owner-proxy/daily-learning",
    arrived: `${day}T00:10:00.000Z`,
    mode: "shadow",
    revision: day,
    day,
    learning_owner: owner,
    learning_issue: "CASE-88",
    edits: [],
    draft_edits: [edit],
  });
  await fixture.record({
    type: "learning_edit",
    state: "applied",
    batch_key: batchKey,
    edit_key: edit.editKey,
    version: edit.version,
    block: edit.block,
  });
  await fixture.record({
    type: "learning_spec_followup",
    state: "already_approved",
    followup_key: approvalFollowupKey(edit),
  });
  await fixture.record({
    type: "learning_spec_notice_plan",
    edit_key: edit.editKey,
    complete: true,
    targets: [target],
  });
  await fixture.record({
    type: "learning_spec_followup",
    state: "sending",
    followup_key: key,
    write_operation: operation,
    session: writer,
    after_seq: 0,
    request_key: key,
    request_key_since: expired ? "2026-12-29T00:09:00.000Z" : `${day}T00:09:00.000Z`,
    message: notice.message,
  });
  return fixture.request(notice.route, { key, body: notice.payload(notice.message) });
}

async function noticePostKeys(fixture: Fixture) {
  return (await fixture.read()).requests
    ?.filter(({ argv }) => argv.includes(notice.route) && argv.includes("POST"))
    .map(({ argv }) => argv[argv.indexOf("--idempotency-key") + 1]);
}

async function resume(fixture: Fixture, session: string) {
  const result = await fixture.run(day, session);
  expect(result.exitCode, result.stderr).toBe(0);
  return JSON.parse(result.stdout);
}

for (const expired of [false, true]) {
  const age = expired ? "expired" : "retained";
  test(`a bodyless event naming the unproven writer blocks resend with the ${age} key`, async () => {
    await withDailyLearningFixture(async (fixture) => {
      expect((await seedNotice(fixture, expired)).status).toBe(201);
      const [posted] = (await fixture.read()).notices ?? [];
      if (!posted) throw new Error("The interrupted POST needs a stored notice");
      const incomplete = { ...posted, author: { kind: "session", id: writer } };
      Reflect.deleteProperty(incomplete, "body");
      await fixture.update({ notices: [incomplete], keysExpired: expired });

      const result = await resume(fixture, "recovery-writer");
      expect(await noticePostKeys(fixture)).toEqual([key]);
      expect(result).toMatchObject({ pending: 1 });
      const state = await fixture.read();
      expect(state.requests?.filter(({ argv }) => argv.includes(page))).toHaveLength(1);
      expect(state.notices).toHaveLength(1);
      const unknown = { state: "unknown", failure_key: key, write_operation: operation };
      expect((await fixture.rows()).filter(({ failure_key }) => failure_key === key)).toEqual([
        expect.objectContaining({ ...unknown, failure_type: "dispatch_write_unknown" }),
      ]);
      expect((await fixture.reports()).filter(({ failure_key }) => failure_key === key)).toEqual([
        expect.objectContaining({ ...unknown, type: "dispatch_write_unknown" }),
      ]);
    });
  });

  test(`a complete unrelated notice scan permits a resend with the ${age} key`, async () => {
    await withDailyLearningFixture(async (fixture) => {
      await fixture.update({ noticeFaults: ["in_flight"] });
      expect((await seedNotice(fixture, expired)).body).toEqual({ status: "in_flight" });
      const unrelated = {
        id: "331ed017-ac56-4ae6-9b40-000000000801",
        body: "The traffic switch has finished.",
        author: { kind: "session", id: writer, proven: true },
        issue_key: target.issue,
        artifact_id: null,
        created_at: `${day}T00:09:01.000001Z`,
      };
      await fixture.update({ notices: [unrelated], keysExpired: expired });

      expect(await resume(fixture, "resend-writer")).toMatchObject({ pending: 0 });
      const keys = await noticePostKeys(fixture);
      expect(keys).toHaveLength(2);
      const [original, resend] = keys ?? [];
      expect(original).toBe(key);
      expect(resend).toMatch(/^owner-proxy:[a-f0-9]{64}$/);
      expect(resend === original).toBe(!expired);
      expect((await fixture.read()).notices).toEqual([
        unrelated,
        expect.objectContaining({ body: notice.message }),
      ]);
      expect(await fixture.reports()).toEqual([]);
    });
  });
}
