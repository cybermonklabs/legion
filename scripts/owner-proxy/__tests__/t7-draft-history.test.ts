import { expect, test } from "bun:test";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import "../../../skills/owner-proxy/scripts/lib/learning-daily-entries.ts";
import {
  hasOwnerSpecApproval,
  ownerApprovedBeforeDraftEdit,
} from "../../../skills/owner-proxy/scripts/lib/learning-draft-history.ts";
import {
  guardedDraftReversal,
  keptDraftEditMatchesBaseline,
  landedDraftEditFields,
  readLandedDraftEdit,
} from "../../../skills/owner-proxy/scripts/lib/learning-draft-history-resolution.ts";

const artifact = "891ed017-ac56-4ae6-9b40-65f4da98dd6b";
const root = `/api/v1/artifacts/${artifact}`;
const owner = "owner@example.test";
type Person = { kind: string; id: string; proven?: boolean; act?: object };
const person = { kind: "user", id: owner, proven: true };
const writer = { kind: "session", id: "original-session", proven: true };
const key = `owner-proxy:${"a".repeat(64)}`;
const identity = { version: 3, key, sessions: [writer.id] };

function event(seq: number, type: string, actor: object, payload: object) {
  return {
    id: seq * 10,
    seq,
    type,
    actor,
    payload,
    artifact_id: artifact,
    issue_key: null,
    project: "CASE",
    notify: type === "comment.created",
    created_at: `2026-12-01T02:00:00.${String(seq).padStart(6, "0")}Z`,
  };
}

function historyFixture(active = true) {
  const reviews: object[] = [];
  const name = "spec-service.md";
  const events = [
    event(1, "artifact.created", writer, {
      artifact: {
        id: artifact,
        name,
        slug: "spec-service-md",
        ref_key: "spec-service-md",
        project: "CASE",
        issue_key: null,
        session_id: null,
        kind: "doc",
        primary: false,
        versions: [],
        created_by: writer,
        created_at: "2026-12-01T02:00:00.000001Z",
      },
    }),
  ];
  const advance = () => {
    events.push(
      event(events.length + 1, "artifact.version", writer, {
        artifact_id: artifact,
        name,
        version: {
          number: 2,
          named: false,
          summary: null,
          authors: [writer],
          created_at: "2026-12-01T02:00:00.000002Z",
        },
      })
    );
  };
  if (active) advance();
  const read = async (path: string) => {
    if (path === `${root}/reviews`) return reviews.slice();
    const match = new RegExp(`^${root}/events\\?after=(\\d+)&order=asc&limit=(\\d+)$`).exec(path);
    if (!match || Number(match[1]) > 2147483647 || Number(match[2]) < 1 || Number(match[2]) > 200)
      throw new Error(`Unexpected native read ${path}`);
    return events.filter(({ seq }) => seq > Number(match[1])).slice(0, Number(match[2]));
  };
  return {
    read,
    events,
    advance,
    approve(version: number, actor: Person = person, carriesVersion?: number | null) {
      const fields = {
        artifact_id: artifact,
        version,
        kind: "person",
        actor,
        reason: null,
        ask_id: null,
        ...(carriesVersion === undefined ? {} : { carries_version: carriesVersion }),
      };
      const published = event(events.length + 1, "artifact.approved", actor, { ...fields, name });
      reviews.unshift({
        ...fields,
        id: `431ed017-ac56-4ae6-9b40-${String(published.id).padStart(12, "0")}`,
        carries_version: carriesVersion ?? null,
        state: "approved",
        content_sha256: null,
        content_sha256_source: null,
        created_at: published.created_at,
      });
      events.push(published);
    },
    edit(actor = writer) {
      events.push(
        event(events.length + 1, "artifact.version", actor, {
          artifact_id: artifact,
          name,
          version: {
            number: 3,
            named: true,
            summary: key,
            authors: [actor],
            created_at: `2026-12-01T02:00:00.${String(events.length + 1).padStart(6, "0")}Z`,
          },
        })
      );
    },
  };
}

test("orders a native owner approval against the exact draft version", async () => {
  const race = historyFixture();
  expect(await hasOwnerSpecApproval(artifact, owner, race.read)).toBe(false);
  race.approve(2, person, null);
  race.edit();
  const history = await ownerApprovedBeforeDraftEdit(artifact, owner, identity, race.read);
  expect(history).toEqual({
    editEventId: 40,
    editSeq: 4,
    editSession: writer.id,
    approvalVersion: 2,
    approvalEventId: 30,
    approvalSeq: 3,
  });

  const added = "Wait for a replica restore before deleting it.";
  const block = "d4176b19-2a0a-46d8-94cc-000000000000";
  const fields = landedDraftEditFields(
    {
      artifact,
      project: "CASE",
      document: "spec-service.md",
      slug: "spec-service-md",
      block: null,
      old: null,
      text: added,
      source: "dispatch://CASE-24",
      words: key,
    },
    { version: 3, block },
    2,
    history
  );
  const journal = newEntry({
    type: "learning_edit",
    state: "landed_after_approval",
    kind: "proxy",
    session: writer.id,
    actor: `agent:${writer.id}`,
    batch_key: `owner-proxy:${"b".repeat(64)}`,
    edit_key: key,
    ...fields,
  });
  const landed = readLandedDraftEdit(journal);
  if (!landed) throw new Error("The native race was lost from the journal");
  const base = { version: 2, markdown: "Keep the last healthy replica.\n" };
  const candidate = { version: 3, markdown: `${base.markdown}\n${added}\n` };
  expect(keptDraftEditMatchesBaseline(landed, base, candidate)).toBe(true);
  expect(
    keptDraftEditMatchesBaseline(landed, { ...base, markdown: "Keep two replicas.\n" }, candidate)
  ).toBe(false);
  const current = {
    ...candidate,
    token: "current-native-token",
    deleteCount: 7,
    paragraphs: new Map([[block, added]]),
  };
  expect(guardedDraftReversal(landed, current)).toEqual({
    precondition: { document: "current-native-token" },
    delete_count: 7,
    ops: [{ op: "delete", block }],
  });
  expect(
    guardedDraftReversal(landed, {
      ...current,
      paragraphs: new Map([[block, "Keep both replicas."]]),
    })
  ).toBeUndefined();

  const later = historyFixture();
  later.edit();
  later.approve(3, person, null);
  expect(await hasOwnerSpecApproval(artifact, owner, later.read)).toBe(true);
  expect(await ownerApprovedBeforeDraftEdit(artifact, owner, identity, later.read)).toEqual({
    editEventId: 30,
    editSeq: 3,
    editSession: writer.id,
  });

  const stale = historyFixture(false);
  stale.approve(1, { kind: "user", id: owner });
  stale.advance();
  expect(await hasOwnerSpecApproval(artifact, owner, stale.read)).toBe(true);
  stale.approve(2, person, 1);
  stale.edit();
  expect(await ownerApprovedBeforeDraftEdit(artifact, owner, identity, stale.read)).toMatchObject({
    approvalVersion: 1,
    approvalEventId: 20,
  });

  const delegated = historyFixture();
  delegated.approve(
    2,
    {
      ...person,
      act: {
        session: "other-session",
        session_proven: true,
        token_id: artifact,
        scopes: ["approve"],
      },
    },
    null
  );
  delegated.edit();
  expect(await hasOwnerSpecApproval(artifact, owner, delegated.read)).toBe(false);
  expect(
    (await ownerApprovedBeforeDraftEdit(artifact, owner, identity, delegated.read)).approvalVersion
  ).toBeUndefined();

  const paged = historyFixture();
  for (let seq = 3; seq <= 101; seq++) {
    paged.events.push(event(seq, "comment.created", writer, { artifact_id: artifact }));
  }
  paged.approve(2, person, null);
  paged.edit();
  expect(await ownerApprovedBeforeDraftEdit(artifact, owner, identity, paged.read)).toMatchObject({
    approvalSeq: 102,
    editSeq: 103,
  });

  const incomplete = historyFixture();
  incomplete.approve(2, person, null);
  incomplete.edit();
  incomplete.events.splice(2, 1);
  await expect(
    ownerApprovedBeforeDraftEdit(artifact, owner, identity, incomplete.read)
  ).rejects.toThrow("history");
  await expect(
    ownerApprovedBeforeDraftEdit(artifact, owner, identity, historyFixture().read)
  ).rejects.toThrow("history");
  await expect(
    ownerApprovedBeforeDraftEdit(artifact, owner, { ...identity, version: 4 }, race.read)
  ).rejects.toThrow("the exact draft version event was missing");
  await expect(race.read(`${root}/events?after=0&order=desc&limit=100`)).rejects.toThrow();
  await expect(race.read(`${root}/events?after=0&order=asc&limit=201`)).rejects.toThrow();
  await expect(race.read(`${root}/reviews?as_of=2026-12-01T02%3A00%3A00Z`)).rejects.toThrow();
  await expect(hasOwnerSpecApproval(artifact, owner, async () => null)).rejects.toThrow("history");

  const foreign = historyFixture();
  foreign.edit({ ...writer, id: "recovery-session" });
  await expect(
    ownerApprovedBeforeDraftEdit(artifact, owner, identity, foreign.read)
  ).rejects.toThrow("history");
});
