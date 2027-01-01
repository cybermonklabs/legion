import { expect, test } from "bun:test";
import { mkdtemp } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { loadConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import type { DispatchItem } from "../../../skills/owner-proxy/scripts/lib/dispatch-request.ts";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { holdDailyApprovals } from "../../../skills/owner-proxy/scripts/lib/learning-daily-approval-holds.ts";
import {
  dailyBatches,
  dailyDraftBatchKey,
  dailyEditKey,
} from "../../../skills/owner-proxy/scripts/lib/learning-daily-batches.ts";
import type { DailyEdit } from "../../../skills/owner-proxy/scripts/lib/learning-daily-documents.ts";
import type { AppliedSpecEdit } from "../../../skills/owner-proxy/scripts/lib/learning-daily-followups.ts";
import { approvalFollowupKey } from "../../../skills/owner-proxy/scripts/lib/learning-daily-followups-native.ts";
import { specNotice } from "../../../skills/owner-proxy/scripts/lib/learning-daily-followups-notices.ts";
import { isOwnLearningApproval } from "../../../skills/owner-proxy/scripts/lib/learning-daily-schedule.ts";
import { WakeState } from "../../../skills/owner-proxy/scripts/lib/wake-state.ts";
import { withDailyLearningFixture } from "./fixtures/t7-daily-learning-native.ts";

type Fixture = Parameters<Parameters<typeof withDailyLearningFixture>[0]>[0];
const owner = "owner@example.test";
const day = "2026-12-30";
const at = `${day}T00:10:00.000Z`;
const artifact = "891ed017-ac56-4ae6-9b40-65f4da98dd6b";
const otherArtifact = "891ed017-ac56-4ae6-9b40-65f4da98dd6c";
const block = "d4176b19-2a0a-46d8-94cc-000000000000";
const otherBlock = "d4176b19-2a0a-46d8-94cc-000000000001";
const spec = "dispatch://CASE/artifact/spec-service-md";
const paragraph = `${spec}#b-${block}`;
const root = `/api/v1/artifacts/${artifact}`;
const issueRoot = "/api/v1/issues/CASE-99";
const addedText = "Restore from backup before switching traffic.";
const oldText = "Restore from backup after switching traffic.";
const survivorText = "Keep a healthy replica until the traffic switch is complete.";
const first: DailyEdit = {
  artifact,
  project: "CASE",
  document: "spec-service.md",
  slug: "spec-service-md",
  block,
  old: oldText,
  text: addedText,
  source: "dispatch://CASE-24/comment/331ed017-ac56-4ae6-9b40-65f4da98dd6b",
  words: `owner-proxy:${"b".repeat(64)}`,
};
const survivor: DailyEdit = {
  ...first,
  artifact: otherArtifact,
  project: "OTHER",
  block: otherBlock,
  old: "Keep the last healthy replica.",
  text: survivorText,
};
const eventHead = (ref: string) => `${ref}/events?order=desc&limit=1`;
const eventPage = (ref: string, after: number) =>
  `${ref}/events?after=${after}&order=asc&limit=100`;
const references = (ref: string) => `/api/v1/references?to=${encodeURIComponent(ref)}`;

async function publications(fixture: Fixture, edit: DailyEdit = first) {
  const removal = edit.text === "";
  const edits = removal ? [edit] : [];
  const draftEdits = removal ? [survivor] : [edit, survivor];
  const batchKey = dailyDraftBatchKey(owner, day);
  await fixture.record({
    type: "learning_day",
    state: "final",
    item: "dispatch://owner-proxy/daily-learning",
    mode: "shadow",
    arrived: at,
    revision: day,
    day,
    learning_owner: owner,
    learning_issue: "CASE-88",
    edits,
    draft_edits: draftEdits,
  });
  async function applied(batch: string, index: number, change: DailyEdit) {
    if (!change.block) throw new Error("The seeded publication needs its block");
    const editKey = dailyEditKey(batch, index);
    await fixture.record({
      type: "learning_edit",
      state: "applied",
      batch_key: batch,
      edit_key: editKey,
      version: 2,
      block: change.block,
    });
    return { ...change, version: 2, block: change.block, editKey };
  }
  let result: AppliedSpecEdit;
  if (removal) {
    const [batch] =
      dailyBatches(
        { day, issue: "CASE-88", edits, drafts: draftEdits, sourceIds: [] },
        owner,
        []
      ) ?? [];
    if (!batch) throw new Error("The removal needs a batch");
    await fixture.record({ type: "learning_batch", state: "closed", batch_key: batch.write.key });
    result = await applied(batch.write.key, 0, edit);
  } else {
    result = await applied(batchKey, 0, edit);
  }
  await applied(batchKey, removal ? 0 : 1, survivor);
  await fixture.update({
    paragraphs: [addedText, survivorText],
    versions: [
      {
        number: 1,
        markdown: `${oldText}\n\nKeep the last healthy replica.\n`,
        paragraphIds: [block, otherBlock],
        created_at: "2026-12-29T21:00:00.000001Z",
      },
      {
        number: 2,
        markdown: `${addedText}\n\n${survivorText}\n`,
        paragraphIds: [block, otherBlock],
        created_at: `${day}T00:01:00.000000Z`,
      },
    ],
  });
  return result;
}

async function run(fixture: Fixture, session = "followup-reader") {
  const result = await fixture.run(day, session, at);
  expect(result.exitCode, result.stderr).toBe(0);
  return JSON.parse(result.stdout);
}

async function requests(fixture: Fixture, path: string, method = "GET") {
  return (
    (await fixture.read()).requests?.filter(({ argv }) => {
      if (argv[0] !== "dispatch" || argv[argv.indexOf("--path") + 1] !== path) return false;
      const suppliedMethod = argv.indexOf("--method");
      return (suppliedMethod < 0 ? "GET" : argv[suppliedMethod + 1]) === method;
    }) ?? []
  );
}

async function terminal(fixture: Fixture, path: string, item: string) {
  expect(await requests(fixture, path)).toHaveLength(1);
  expect((await fixture.read()).missingRead).toBeUndefined();
  expect((await fixture.rows()).filter(({ verdict }) => verdict === "cannot_judge")).toEqual([
    expect.objectContaining({ required_read: path, item }),
  ]);
  expect(await fixture.reports()).toEqual([
    expect.objectContaining({
      type: "report",
      failure: expect.objectContaining({ type: "cannot_judge", item }),
    }),
  ]);
}

async function survivorApproval(fixture: Fixture) {
  expect(
    await requests(fixture, `/api/v1/artifacts/${otherArtifact}/approval-requests`, "POST")
  ).toHaveLength(1);
  expect((await fixture.read()).approvalRequests).toContainEqual(
    expect.objectContaining({ ask: expect.objectContaining({ artifact_id: otherArtifact }) })
  );
}

const removed: DailyEdit = {
  ...first,
  text: "",
  baseVersion: 1,
  revert: `owner-proxy:${"a".repeat(64)}`,
};

test.each([
  ["current", first, paragraph, false],
  ["historical", removed, `${paragraph}@v1`, false],
  [
    "mismatched historical text",
    { ...removed, old: "Different saved wording." },
    `${paragraph}@v1`,
    true,
  ],
] as const)(
  "an unavailable %s backlink index leaves another Spec's approval and notice eligible",
  async (_name, edit, ref, mismatch) => {
    await withDailyLearningFixture(async (fixture) => {
      const path = references(ref);
      const applied = await publications(fixture, edit);
      await fixture.update({
        noticeIssue: "CASE-99",
        ...(mismatch ? {} : { missingRead: { path, once: true } }),
      });
      const result = await run(fixture);
      await terminal(fixture, path, ref);
      expect(result).toMatchObject({ pending: 0 });
      await survivorApproval(fixture);
      expect((await fixture.read()).notices).toEqual([
        expect.objectContaining({ body: expect.stringContaining(survivorText) }),
      ]);
      expect(
        (await fixture.rows()).filter(
          ({ type, edit_key }) =>
            type === "learning_spec_notice_plan" && edit_key === applied.editKey
        )
      ).toEqual([]);
      expect(await run(fixture, "followup-restart")).toMatchObject({ pending: 0 });
      await terminal(fixture, path, ref);
    });
  }
);

test("a complete empty backlink index settles with no failure", async () => {
  await withDailyLearningFixture(async (fixture) => {
    const applied = await publications(fixture);
    expect(await run(fixture)).toMatchObject({ pending: 0, failures: 0 });
    expect(await requests(fixture, references(paragraph))).toHaveLength(1);
    expect(
      (await fixture.rows()).filter(
        ({ type, edit_key }) => type === "learning_spec_notice_plan" && edit_key === applied.editKey
      )
    ).toEqual([expect.objectContaining({ complete: true, targets: [] })]);
    expect(await fixture.reports()).toEqual([]);
  });
});

test.each([
  ["current", first],
  ["historical", removed],
] as const)(
  "an unavailable issue owner on a %s backlink leaves the other citing issue eligible",
  async (_name, edit) => {
    await withDailyLearningFixture(async (fixture) => {
      await publications(fixture, edit);
      const path = "/api/v1/issues/CASE-97";
      await fixture.update({
        noticeBlock: block,
        noticeIssues: ["CASE-97", "CASE-99"],
        missingRead: { path, once: true },
      });
      const result = await run(fixture);
      await terminal(fixture, path, "dispatch://CASE-97");
      expect(result).toMatchObject({ pending: 0 });
      expect(await requests(fixture, `${path}/comments`, "POST")).toEqual([]);
      expect(await requests(fixture, `${issueRoot}/comments`, "POST")).toHaveLength(1);
      await survivorApproval(fixture);
      expect(await run(fixture, "followup-restart")).toMatchObject({ pending: 0 });
      await terminal(fixture, path, "dispatch://CASE-97");
    });
  }
);

test.each(["citing issue", "backlink index"] as const)(
  "a missing pre-removal %s settles without blocking the independent Spec",
  async (fault) => {
    await withDailyLearningFixture(async (fixture) => {
      const day = "2027-01-01";
      const startedAt = `${day}T00:11:00.000Z`;
      const issue = "CASE-88";
      const removes = fault === "citing issue";
      const plan = { day, issue, edits: [removed], drafts: [survivor], sourceIds: [] };
      const [batch] = dailyBatches(plan, owner, []) ?? [];
      if (!batch) throw new Error("The removal needs a batch");
      await fixture.record({
        type: "learning_day",
        state: "final",
        item: "dispatch://owner-proxy/daily-learning",
        mode: "shadow",
        arrived: startedAt,
        revision: day,
        day,
        learning_owner: owner,
        learning_issue: issue,
        edits: plan.edits,
        draft_edits: plan.drafts,
      });
      const draftKey = dailyDraftBatchKey(owner, day);
      await fixture.record({
        type: "learning_edit",
        state: "applied",
        batch_key: draftKey,
        edit_key: dailyEditKey(draftKey, 0),
        version: removes ? 2 : 1,
        block: otherBlock,
      });
      const opened = await fixture.request(`/api/v1/issues/${issue}/asks`, {
        key: batch.write.key,
        body: { question: batch.question, options: batch.options, asked_of: owner, multiple: true },
      });
      expect(opened.status).toBe(201);
      const ask = (await fixture.read()).asks[0];
      if (!ask) throw new Error("The removal needs an opened ask");
      const savedAsk = {
        type: "learning_batch",
        batch_key: batch.write.key,
        learning_issue: issue,
      };
      await fixture.record({ ...savedAsk, state: "asking", session: "fixture-contract" });
      await fixture.record({
        ...savedAsk,
        state: "open",
        ask_id: ask.id,
        ask_ref: `dispatch://${issue}/ask/${ask.id}`,
        opened_event_id: 341,
      });
      await fixture.answer(["Edit 1"], "Remove the paragraph.");
      const pinned = references(`${paragraph}@v1`);
      const path = removes ? "/api/v1/issues/CASE-97" : pinned;
      await fixture.update({
        paragraphs: [oldText, survivorText],
        noticeIssues: ["CASE-97", "CASE-99"],
        noticeBlock: removes ? block : otherBlock,
        missingRead: { path, once: true },
      });
      const result = await fixture.run(day, "remove-paragraph", startedAt);
      expect(result.exitCode, result.stderr).toBe(0);
      await terminal(fixture, path, removes ? "dispatch://CASE-97" : `${paragraph}@v1`);
      expect(await requests(fixture, pinned)).toHaveLength(1);
      expect(await requests(fixture, `${root}/edits`, "POST")).toHaveLength(removes ? 1 : 0);
      const state = await fixture.read();
      expect(state.edits).toEqual(removes ? [{ op: "delete", block }] : []);
      expect(state.paragraphs).toEqual(removes ? [survivorText] : [oldText, survivorText]);
      expect(await requests(fixture, `${issueRoot}/comments`, "POST")).toHaveLength(1);
      await survivorApproval(fixture);
      expect(JSON.parse(result.stdout)).toMatchObject({ pending: 0 });
    });
  }
);

test.each([
  ["approval metadata", root, spec, `${root}/approval-requests`],
  ["approval write position", eventHead(root), spec, `${root}/approval-requests`],
  ["notice write position", eventHead(issueRoot), "dispatch://CASE-99", `${issueRoot}/comments`],
] as const)(
  "an unavailable %s prevents its POST and leaves the other approval eligible",
  async (_name, path, item, post) => {
    await withDailyLearningFixture(async (fixture) => {
      await publications(fixture);
      await fixture.update({
        noticeIssue: "CASE-99",
        noticeBlock: block,
        missingRead: { path, once: true },
      });
      const result = await run(fixture);
      await terminal(fixture, path, item);
      expect(result).toMatchObject({ pending: 0 });
      await survivorApproval(fixture);
      expect(await run(fixture, "followup-restart")).toMatchObject({ pending: 0 });
      expect(await requests(fixture, post, "POST")).toEqual([]);
      await terminal(fixture, path, item);
    });
  }
);

const laterNoticePage = eventPage(issueRoot, 10099);

test.each([
  ["approval recovery head", true, false, eventHead(root)],
  ["approval recovery page", true, false, eventPage(root, 2)],
  ["notice recovery head", false, false, eventHead(issueRoot)],
  ["notice recovery page", false, false, eventPage(issueRoot, 0)],
  ["notice recovery later page", false, false, laterNoticePage],
  ["approval receipt head", true, true, eventHead(root)],
  ["approval receipt page", true, true, eventPage(root, 2)],
  ["notice receipt head", false, true, eventHead(issueRoot)],
  ["notice receipt page", false, true, eventPage(issueRoot, 0)],
] as const)(
  "an unavailable %s preserves the write and leaves the independent approval eligible",
  async (_name, approval, receipt, path) => {
    await withDailyLearningFixture(async (fixture) => {
      const edit = await publications(fixture);
      const notice = specNotice(edit, { issue: "CASE-99", owner });
      const target = approval ? spec : "dispatch://CASE-99";
      const route = approval ? `${root}/approval-requests` : `${issueRoot}/comments`;
      const key = approval ? approvalFollowupKey(edit) : notice.write.key;
      const message = approval
        ? `Restore before the traffic switch.\n\nOwner proxy request key: ${key}`
        : notice.message;
      const operation = approval ? "learning_daily_approval" : "learning_daily_notice";
      const fields = {
        type: "learning_spec_followup",
        followup_key: key,
        write_operation: operation,
        ...(approval && { artifact_id: artifact, approval_version: 2 }),
      };
      await fixture.update({ noticeIssue: "CASE-99", noticeBlock: block });
      await fixture.record({
        ...fields,
        session: "fixture-contract",
        state: "sending",
        message,
        after_seq: approval ? 2 : 0,
      });
      const seeded = await fixture.request(route, {
        key,
        body: approval ? { summary: message } : notice.payload(message),
      });
      expect(seeded.status).toBe(201);
      if (receipt)
        await fixture.record({
          ...fields,
          state: "receipt",
          receipt_id: null,
          opened_event_id: null,
        });
      if (path === laterNoticePage) {
        await fixture.update({
          events: Array.from({ length: 101 }, (_, index) => ({
            id: 10001 + index,
            at: `${day}T00:08:00.000000Z`,
            issue: "CASE-99",
            text: "Check the traffic switch.",
          })),
        });
      }
      await fixture.update({ missingRead: { path, once: true } });
      const result = await run(fixture);
      await terminal(fixture, path, target);
      if (path === laterNoticePage)
        expect(await requests(fixture, eventPage(issueRoot, 0))).toHaveLength(1);
      expect(result).toMatchObject({ pending: 0 });
      await survivorApproval(fixture);
      expect((await fixture.rows()).filter(({ failure_key }) => failure_key === key)).toEqual([
        expect.objectContaining({
          state: receipt ? "committed_unattributed" : "unknown",
          write_operation: operation,
        }),
      ]);
      expect(await run(fixture, "followup-restart")).toMatchObject({ pending: 0 });
      await terminal(fixture, path, target);
      expect(await requests(fixture, route, "POST")).toHaveLength(1);
      expect((await fixture.rows()).filter(({ followup_key }) => followup_key === key)).toEqual([
        expect.objectContaining({ state: "sending", after_seq: approval ? 2 : 0 }),
        ...(receipt ? [expect.objectContaining({ state: "receipt" })] : []),
      ]);
    });
  }
);

test.each([eventHead(root), eventPage(root, 2)])(
  "an approval remains held when %s returns 404",
  async (path) => {
    const dir = await mkdtemp(join(tmpdir(), "t7-approval-proof-fault-"));
    const configPath = join(dir, "proxy.yaml");
    await Bun.write(
      configPath,
      JSON.stringify({
        owner: { email: owner, github: "fixture-owner" },
        model: "example/model",
        ledger: "records.md",
        report_to: `file:${join(dir, "reports.jsonl")}`,
        kinds: {
          approvals: "shadow",
          questions: "off",
          code_owner_reviews: "off",
          deployments: "off",
        },
      })
    );
    const config = loadConfig(configPath);
    const oldStateHome = process.env.XDG_STATE_HOME;
    const spawn = Bun.spawn;
    const asked: string[] = [];
    const writer = "approval-writer";
    const failureAt = `${day}T00:12:00.000001Z`;
    const betweenAt = `${day}T00:12:00.000002Z`;
    const lastSendAt = `${day}T00:12:00.000003Z`;
    const hourLaterAt = `${day}T01:12:00.000003Z`;
    const withinMargin = `${day}T00:27:40.000003Z`;
    const laterAt = `${day}T00:27:40.000004Z`;
    const possible = `dispatch://CASE/artifact/${artifact}/ask/20000000-0000-4000-8000-000000000001`;
    const human = `dispatch://OTHER/artifact/${otherArtifact}/ask/20000000-0000-4000-8000-000000000002`;
    const between = `dispatch://CASE/artifact/${artifact}/ask/20000000-0000-4000-8000-000000000006`;
    const later = `dispatch://CASE/artifact/${artifact}/ask/20000000-0000-4000-8000-000000000005`;
    const lateOwn = `dispatch://CASE/artifact/${artifact}/ask/20000000-0000-4000-8000-000000000007`;
    const sameSpecHuman = `dispatch://CASE/artifact/${artifact}/ask/20000000-0000-4000-8000-000000000008`;
    const unknownWriter = `dispatch://CASE/artifact/${artifact}/ask/20000000-0000-4000-8000-000000000009`;
    const delegated = `dispatch://CASE/artifact/${artifact}/ask/20000000-0000-4000-8000-000000000010`;
    const otherSession = `dispatch://CASE/artifact/${artifact}/ask/20000000-0000-4000-8000-000000000011`;
    const missingAsk = `dispatch://CASE/artifact/${artifact}/ask/20000000-0000-4000-8000-000000000012`;
    const requester = { kind: "user", id: owner, proven: true };
    const handBacks = [
      {
        at: betweenAt,
        actor: { kind: "session", id: writer, proven: true },
        unreadable: true,
        held: true,
      },
      {
        at: hourLaterAt,
        createdAt: hourLaterAt,
        actor: requester,
        unreadable: true,
        held: false,
      },
      { at: withinMargin, held: true },
      { at: laterAt, held: false },
      { at: betweenAt, actor: requester, held: false },
      { at: laterAt, actor: requester, edited: true, held: true },
    ].map((entry, index) => ({
      ...entry,
      ref: `dispatch://CASE/artifact/${artifact}/ask/20000000-0000-4000-8000-${String(13 + index).padStart(12, "0")}`,
    }));
    const askReads: string[] = [];
    const nativeAsks = new Map<string, { created_at: string; author?: Record<string, unknown> }>([
      [possible, { created_at: at }],
      [between, { created_at: betweenAt }],
      [later, { created_at: laterAt }],
      [lateOwn, { created_at: laterAt, author: { kind: "session", id: writer, proven: true } }],
      [sameSpecHuman, { created_at: at, author: { kind: "user", id: owner, proven: true } }],
      [unknownWriter, { created_at: withinMargin }],
      [
        delegated,
        {
          created_at: laterAt,
          author: {
            kind: "user",
            id: owner,
            proven: true,
            act: { session: writer, session_proven: true },
          },
        },
      ],
      [
        otherSession,
        { created_at: at, author: { kind: "session", id: "different-writer", proven: true } },
      ],
      ...handBacks.map(
        ({ ref, createdAt }) => [ref, { created_at: createdAt ?? at, author: requester }] as const
      ),
    ]);
    const openingEvents = new Map(
      [lateOwn, sameSpecHuman, delegated, otherSession, ...handBacks.map(({ ref }) => ref)].map(
        (ref, index) => {
          const point = nativeAsks.get(ref);
          const handBack = handBacks.find((entry) => entry.ref === ref);
          const payload = {
            id: ref.slice(ref.lastIndexOf("/") + 1),
            kind: "approval",
            issue_key: null,
            artifact_id: artifact,
            ...point,
          };
          return [
            ref,
            {
              id: 970 + index,
              seq: 70 + index,
              type: handBack ? (handBack.edited ? "ask.edited" : "ask.handed_back") : "ask.opened",
              project: "CASE",
              issue_key: null,
              artifact_id: artifact,
              actor: handBack ? handBack.actor : point?.author,
              created_at: handBack?.at ?? point?.created_at,
              unreadable: handBack?.unreadable,
              payload,
            },
          ] as const;
        }
      )
    );
    const edit = { ...first, block, version: 2, editKey: `owner-proxy:${"c".repeat(64)}` };
    const reports: string[] = [];
    const record = (fields: Record<string, unknown>) =>
      newEntry({ session: writer, actor: `agent:${writer}`, ...fields });
    const found = (item: string, project: string, id: string, arrived = at) =>
      record({
        type: "found",
        kind: "approvals",
        item,
        arrived,
        project,
        mode: "shadow",
        revision: { documents: [{ artifact_id: id, version: 2 }] },
      });
    const state = new WakeState({
      now: new Date(at),
      config,
      records: [
        found(possible, "CASE", artifact),
        found(human, "OTHER", otherArtifact),
        found(sameSpecHuman, "CASE", artifact),
      ],
      sources: [
        {
          kind: "approvals",
          mode: () => "shadow",
          waiting: async () => ({ ok: true, count: 0, items: [] }),
          full: async () => ({ ok: true, count: 0, items: [] }),
        },
      ],
      async append(fields) {
        return record({ ...fields, at: failureAt });
      },
      async report(failure) {
        reports.push(`${failure.type}:${failure.item}`);
        return { ownerDelivered: true, pending: [], errors: [] };
      },
      alwaysAsk: [],
    });
    const sending = record({
      type: "learning_spec_followup",
      kind: "proxy",
      state: "sending",
      followup_key: approvalFollowupKey(edit),
      write_operation: "learning_daily_approval",
      artifact_id: artifact,
      at: `${day}T00:09:00.000Z`,
      approval_version: 2,
      after_seq: 2,
      message: addedText,
    });
    try {
      process.env.XDG_STATE_HOME = dir;
      Bun.spawn = ((options: string[] | { cmd: string[] }, flags?: unknown) => {
        if (Array.isArray(options)) {
          expect(options[0]).toBe("flock");
          return Reflect.apply(spawn, Bun, [options, flags]);
        }
        const read = options.cmd[3];
        expect(options.cmd).toEqual(["dispatch", "api", "--path", read]);
        if (read.startsWith("/api/v1/asks/")) {
          const id = read.slice("/api/v1/asks/".length);
          const ref = `dispatch://CASE/artifact/${artifact}/ask/${id}`;
          if (ref === missingAsk)
            return {
              stdout: new Response('{"code":"NOT_FOUND"}').body,
              stderr: new Response("dispatch: status: 404").body,
              exited: Promise.resolve(1),
              kill() {},
            };
          const native = nativeAsks.get(ref);
          expect(native).toBeDefined();
          const opening = openingEvents.get(ref);
          askReads.push(ref);
          return {
            stdout: new Response(
              JSON.stringify({
                ask: { id, kind: "approval", issue_key: null, artifact_id: artifact, ...native },
                ...(opening && {
                  approval_request_seq: opening.seq,
                  approval_requested_at: opening.created_at,
                }),
                replies: [],
              })
            ).body,
            stderr: new Response("").body,
            exited: Promise.resolve(0),
            kill() {},
          };
        }
        const opening = Array.from(openingEvents.values()).find(
          ({ seq }) => read === `${root}/events?after=${seq - 1}&order=asc&limit=1`
        );
        if (opening)
          return {
            stdout: new Response(JSON.stringify(opening.unreadable ? [] : [opening])).body,
            stderr: new Response("").body,
            exited: Promise.resolve(0),
            kill() {},
          };
        asked.push(read);
        const missing = read === path;
        if (!missing) expect(read).toBe(eventHead(root));
        return {
          stdout: new Response(missing ? '{"code":"NOT_FOUND"}' : '[{"id":900,"seq":90}]').body,
          stderr: new Response(missing ? "dispatch: status: 404" : "").body,
          exited: Promise.resolve(missing ? 1 : 0),
          kill() {},
        };
      }) as typeof Bun.spawn;
      await holdDailyApprovals([sending], () => [edit], state);
      expect(asked).toEqual(path === eventHead(root) ? [path] : [eventHead(root), path]);
      expect(state.ownerHolds.some((holds) => holds("approvals", possible))).toBe(true);
      expect(state.ownerHolds.some((holds) => holds("approvals", human))).toBe(false);
      expect(state.ownerHolds.some((holds) => holds("approvals", sameSpecHuman))).toBe(false);
      expect(state.records.filter(({ type }) => type === "verdict")).toEqual([
        expect.objectContaining({ verdict: "cannot_judge", item: spec, required_read: path }),
      ]);
      expect(reports).toEqual([`cannot_judge:${spec}`]);
      state.refresh([
        ...state.records,
        { ...found(possible, "CASE", artifact), revision_arrived: laterAt },
        found(between, "CASE", artifact, betweenAt),
        found(later, "CASE", artifact, laterAt),
        found(lateOwn, "CASE", artifact, laterAt),
        found(unknownWriter, "CASE", artifact, withinMargin),
        found(delegated, "CASE", artifact, laterAt),
        found(otherSession, "CASE", artifact),
        found(missingAsk, "CASE", artifact, laterAt),
        ...handBacks.map(({ ref, at }) => found(ref, "CASE", artifact, at)),
      ]);
      state.ownerHolds.length = 0;
      const lastSend = record({ ...sending, id: undefined, at: lastSendAt });
      await holdDailyApprovals([sending, lastSend], () => [edit], state);
      expect(asked).toEqual(path === eventHead(root) ? [path] : [eventHead(root), path]);
      expect(state.ownerHolds.some((holds) => holds("approvals", possible))).toBe(true);
      expect(state.ownerHolds.some((holds) => holds("approvals", human))).toBe(false);
      expect(state.ownerHolds.some((holds) => holds("approvals", between))).toBe(true);
      const isHeld = (ref: string) => state.ownerHolds.some((holds) => holds("approvals", ref));
      expect({
        lateOwn: isHeld(lateOwn),
        sameSpecHuman: isHeld(sameSpecHuman),
        unknownWriter: isHeld(unknownWriter),
        delegated: isHeld(delegated),
        otherSession: isHeld(otherSession),
        missingAsk: isHeld(missingAsk),
      }).toEqual({
        lateOwn: true,
        sameSpecHuman: false,
        unknownWriter: true,
        delegated: true,
        otherSession: false,
        missingAsk: true,
      });
      expect(handBacks.map(({ ref }) => isHeld(ref))).toEqual(handBacks.map(({ held }) => held));
      expect(askReads).toContain(lateOwn);
      expect(askReads).toContain(sameSpecHuman);
      expect(state.ownerHolds.some((holds) => holds("approvals", later))).toBe(false);
      expect(reports).toEqual([`cannot_judge:${spec}`]);
    } finally {
      Bun.spawn = spawn;
      if (oldStateHome === undefined) delete process.env.XDG_STATE_HOME;
      else process.env.XDG_STATE_HOME = oldStateHome;
    }
  }
);

const standaloneConfig = { owner: { email: owner, github: "fixture-owner" } };
const approvalWriter = "approval-writer";
const approvalId = "20000000-0000-4000-8000-000000000001";
const otherApprovalId = "20000000-0000-4000-8000-000000000002";
const wrongVersionId = "20000000-0000-4000-8000-000000000003";
const beforeSendId = "20000000-0000-4000-8000-000000000004";

function standaloneApproval(id: string, version = 2): DispatchItem {
  return {
    kind: "approvals",
    item: `${spec}/ask/${id}`,
    id,
    artifact: "spec-service-md",
    project: "CASE",
    arrived: at,
    revision: { documents: [{ artifact_id: artifact, version }] },
    documents: [{ artifact_id: artifact, name: "spec-service.md", version }],
  };
}

function approvalFollowup(fields: Record<string, unknown>) {
  return newEntry({
    kind: "proxy",
    actor: `agent:${approvalWriter}`,
    session: approvalWriter,
    type: "learning_spec_followup",
    followup_key: approvalFollowupKey({ artifact, version: 2 }),
    write_operation: "learning_daily_approval",
    artifact_id: artifact,
    approval_version: 2,
    ...fields,
  });
}

test("standalone daily approval ownership checks the validated receipt even after renewal", async () => {
  const rows = [
    approvalFollowup({ state: "receipt", receipt_id: approvalId, opened_event_id: 906 }),
    approvalFollowup({
      state: "receipt",
      receipt_id: otherApprovalId,
      opened_event_id: 904,
      artifact_id: otherArtifact,
    }),
  ];
  expect(
    await isOwnLearningApproval(standaloneConfig, rows, standaloneApproval(approvalId, 3))
  ).toBe(true);
  expect(
    await isOwnLearningApproval(standaloneConfig, rows, standaloneApproval(otherApprovalId))
  ).toBe(false);
});

test("standalone daily approval ownership proves an unreceipted send with its native event", async () => {
  const writer = { kind: "session", id: approvalWriter, proven: true };
  const person = { kind: "person", id: owner, proven: true };
  function event(id: string, seq: number, actor = writer, version = 2) {
    return {
      id: 900 + seq,
      seq,
      type: "ask.opened",
      project: "CASE",
      artifact_id: artifact,
      issue_key: null,
      actor,
      payload: {
        id,
        kind: "approval",
        author: actor,
        artifact_id: artifact,
        issue_key: null,
        approval: { documents: [{ artifact_id: artifact, version, requested_version: version }] },
      },
    };
  }
  const beforeSend = event(beforeSendId, 3);
  const independent = event(otherApprovalId, 4, person);
  const wrongVersion = event(wrongVersionId, 5, writer, 3);
  const own = event(approvalId, 6);
  const events = [beforeSend, independent, wrongVersion, own];
  const rows = [
    approvalFollowup({
      state: "sending",
      message: addedText,
      after_seq: 2,
      session: "previous-writer",
    }),
    approvalFollowup({ state: "sending", message: addedText, after_seq: 4 }),
  ];
  const spawn = Bun.spawn;
  let unavailable = false;
  try {
    Bun.spawn = ((options: { cmd: string[] }) => {
      const path = options.cmd[3];
      expect(options.cmd).toEqual(["dispatch", "api", "--path", path]);
      expect([eventHead(root), eventPage(root, 2)]).toContain(path);
      const missing = unavailable && path === eventPage(root, 2);
      return {
        stdout: new Response(
          JSON.stringify(
            missing ? { code: "NOT_FOUND" } : path === eventHead(root) ? [own] : events
          )
        ).body,
        stderr: new Response(missing ? "dispatch: status: 404" : "").body,
        exited: Promise.resolve(missing ? 1 : 0),
        kill() {},
      };
    }) as typeof Bun.spawn;
    expect(
      await isOwnLearningApproval(standaloneConfig, rows, standaloneApproval(approvalId))
    ).toBe(true);
    expect(
      await isOwnLearningApproval(standaloneConfig, rows, standaloneApproval(otherApprovalId))
    ).toBe(false);
    expect(
      await isOwnLearningApproval(standaloneConfig, rows, standaloneApproval(wrongVersionId, 3))
    ).toBe(false);
    expect(
      await isOwnLearningApproval(standaloneConfig, rows, standaloneApproval(beforeSendId))
    ).toBe(false);
    unavailable = true;
    await expect(
      isOwnLearningApproval(standaloneConfig, rows, standaloneApproval(approvalId))
    ).rejects.toThrow();
  } finally {
    Bun.spawn = spawn;
  }
});
