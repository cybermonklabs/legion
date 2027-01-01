import { expect, test } from "bun:test";
import {
  type DispatchItem,
  describeDispatchItem,
  dispatchArgument,
  dispatchFacts,
} from "../../../skills/owner-proxy/scripts/lib/judge-packet.ts";

const project = "EXAMPLE";
const issue = `${project}-12`;
const askId = "843b4aec-2804-42a5-9459-c60603000001";
const otherAskId = "843b4aec-2804-42a5-9459-c60603000002";
const specId = "843b4aec-2804-42a5-9459-c60603000003";
const verificationId = "843b4aec-2804-42a5-9459-c60603000004";
const askPath = `/api/v1/asks/${askId}`;
const actor = { kind: "session", id: "review-session" };
const question = "Approve spec.md and verification.md? The author recommends the new queue.";
const opened = "2026-04-01T01:00:00Z";
const edited = "2026-04-01T02:00:00Z";
const earlierHandBack = "2026-04-01T03:00:00Z";
const handedBack = "2026-04-01T05:00:00.123456Z";
const later = "2026-04-01T07:00:00Z";
const spec = { artifact_id: specId, name: "spec.md", version: 2, requested_version: 2 };
const verification = {
  artifact_id: verificationId,
  name: "verification.md",
  version: 3,
  requested_version: 3,
};

function eventPage<T extends { seq: number }>(url: URL, events: T[]) {
  const before = Number(url.searchParams.get("before") ?? Infinity);
  const after = Number(url.searchParams.get("after") ?? 0);
  const limit = Number(url.searchParams.get("limit") ?? 200);
  const offset = Number(url.searchParams.get("offset") ?? 0);
  const sorted = events.filter((event) => event.seq > after && event.seq < before);
  const sort = url.searchParams.get("sort") ?? (before < Infinity ? "-seq" : "seq");
  if (sort === "-seq") sorted.reverse();
  return { items: sorted.slice(offset, offset + limit), total: sorted.length, limit, offset };
}

test.each([
  { state: "open", handOn: false },
  { state: "answered", handOn: false },
  { state: "open", handOn: true },
])(
  "a $state approval uses its last request and a microsecond cutoff after a hand-back, hand-on=$handOn",
  async ({ state, handOn }) => {
    const owner = { issue_key: issue, artifact_id: null };
    const ask = {
      ...owner,
      id: askId,
      kind: "approval",
      author: actor,
      question,
      state,
      created_at: opened,
      edited_at: edited,
      asked_of_at: handOn ? handedBack : null,
      approval: { ...spec, documents: [spec, verification] },
    };
    const requested = (
      seq: number,
      type: string,
      at: string,
      documents = [spec, verification],
      id = askId
    ) => ({
      ...owner,
      id: seq + 1000,
      project,
      seq,
      type,
      actor,
      notify: false,
      created_at: at,
      payload: {
        ...ask,
        id,
        state: type === "ask.answered" ? "answered" : "open",
        approval: { ...documents[0], documents },
      },
    });
    const events = [
      requested(1, "ask.opened", opened, [{ ...spec, version: 1, requested_version: 1 }]),
      requested(2, "ask.edited", edited, [spec, { ...verification, requested_version: 2 }]),
      requested(3, "ask.handed_back", earlierHandBack),
      requested(4, handOn ? "ask.asked_of" : "ask.handed_back", handedBack, [verification, spec]),
      requested(5, "ask.handed_back", later, [spec, verification], otherAskId),
      requested(6, "ask.edited", later, [spec, { ...verification, requested_version: 2 }]),
      requested(7, "ask.handed_back", later, [
        spec,
        { ...verification, version: 4, requested_version: 4 },
      ]),
      requested(8, "ask.handed_back", later, [spec]),
      requested(9, "ask.edited", later, [spec, { ...verification, version: 4 }]),
    ];
    if (state === "answered") events.push(requested(10, "ask.answered", later));
    const log = [
      ...events,
      ...Array.from({ length: 200 }, (_, index) => ({
        ...owner,
        id: index + 2000,
        project,
        seq: index + 11,
        type: "issue.updated",
        actor,
        notify: false,
        created_at: later,
        payload: {},
      })),
    ];
    const comments = [
      {
        id: "eligible",
        created_at: "2026-04-01T05:00:00.123455Z",
        author: { id: "owner" },
        body: "Use the existing queue.",
      },
      {
        id: "same-instant",
        created_at: handedBack,
        author: { id: "owner" },
        body: "The request was just handed back.",
      },
      {
        id: "subsequent",
        created_at: "2026-04-01T05:00:00.123457Z",
        author: { id: "owner" },
        body: "Change the queue.",
      },
    ];
    let commentsCut: string | undefined;
    const get = async (path: string, cut?: string) => {
      const url = new URL(path, "http://dispatch.test");
      if (url.pathname === `/api/v2/issues/${issue}/events`) return eventPage(url, log);
      if (path === askPath) return { ask };
      if (path === `/api/v1/issues/${issue}`)
        return {
          key: issue,
          title: cut && cut < handedBack ? "Approve the queue policy" : "Later issue title",
        };
      if (path === `/api/v1/issues/${issue}/comments`) {
        commentsCut = cut;
        return comments.filter((comment) => cut === undefined || comment.created_at <= cut);
      }
      if (cut === handedBack) {
        if (path === `/api/v1/artifacts/${specId}/versions/2`)
          return { number: 2, markdown: "The proposed queue policy." };
        if (path === `/api/v1/artifacts/${verificationId}/versions/3`)
          return { number: 3, markdown: "The verification for the queue policy." };
      }
      throw new Error(`Unexpected read ${path}`);
    };
    const work = await describeDispatchItem(`dispatch://${issue}/ask/${askId}`, get);
    const facts = await dispatchFacts(work, "owner", get);
    expect(facts.cannotRead).toBeUndefined();
    expect({ commentsCut, links: facts.evidence.map(({ link }) => link) }).toEqual({
      commentsCut: "2026-04-01T05:00:00.123455Z",
      links: [
        `dispatch://${issue}`,
        `dispatch://${issue}/artifact/${specId}@v2`,
        `dispatch://${issue}/artifact/${verificationId}@v3`,
        `dispatch://${issue}/comment/eligible`,
      ],
    });
    expect(facts.evidence[0]?.text).toContain("Approve the queue policy");
    expect(work.arrived).toBe(handedBack);
    expect(JSON.stringify(facts)).not.toContain("The author recommends the new queue.");
    expect(await dispatchArgument(work, get)).toBe(question);
  }
);

test("a project document uses its original request from a legacy single-document event", async () => {
  const owner = { issue_key: null, artifact_id: specId };
  const ask = {
    ...owner,
    id: askId,
    kind: "approval",
    author: actor,
    question: "Approve spec.md?",
    state: "open",
    created_at: opened,
    edited_at: null,
    asked_of_at: null,
    approval: { ...spec, documents: [spec] },
  };
  const event = {
    ...owner,
    id: 1001,
    project,
    seq: 1,
    type: "ask.opened",
    actor,
    notify: false,
    created_at: opened,
    payload: {
      ...ask,
      approval: { artifact_id: specId, name: "spec.md", version: 2 },
    },
  };
  const get = async (path: string, cut?: string, documentProject = project) => {
    const url = new URL(path, "http://dispatch.test");
    const documentPath = `/api/v1/artifacts/${specId}`;
    if (url.pathname === `/api/v2/artifacts/${specId}/events`) return eventPage(url, [event]);
    if (path === askPath) {
      return {
        ask:
          cut === opened
            ? {
                ...event.payload,
                approval: { ...event.payload.approval, requested_version: 0, documents: null },
              }
            : { ...ask, question: "Approve the current queue policy?", edited_at: edited },
      };
    }
    if (path === documentPath)
      return {
        id: specId,
        issue_key: null,
        project: documentProject,
        name: "spec.md",
        slug: "spec-md",
      };
    if (path === `${documentPath}/versions/2` && cut === opened)
      return { number: 2, markdown: "The project queue policy." };
    if (path === `${documentPath}/comments` && cut && Date.parse(cut) < Date.parse(opened))
      return [];
    throw new Error(`Unexpected read ${path}`);
  };
  const ref = `dispatch://${project}/artifact/spec-md/ask/${askId}`;
  const work = await describeDispatchItem(ref, get);
  expect(await dispatchFacts(work, "owner", get)).toEqual({
    subject: "Should every document in the approval request be approved? spec.md",
    evidence: [
      { link: `dispatch://${project}/artifact/${specId}@v2`, text: "The project queue policy." },
    ],
  });
  expect(await dispatchArgument(work, get)).toBe("Approve spec.md?");
  await expect(describeDispatchItem(ref, (path, cut) => get(path, cut, "OTHER"))).rejects.toThrow(
    "Dispatch returned an ask other than the requested item"
  );
});

test("the dated approval argument refuses missing or blank wording", async () => {
  const work: DispatchItem = {
    id: askId,
    issue,
    project,
    item: `dispatch://${issue}/ask/${askId}`,
    kind: "approvals",
    arrived: handedBack,
    revision: { documents: [{ artifact_id: specId, version: 2 }] },
    request_seq: 42,
    documents: [spec],
  };
  const get = (datedQuestion: string | undefined) => async (path: string, cut?: string) => {
    expect(path).toBe(askPath);
    expect(cut).toBe(handedBack);
    return {
      ask: {
        id: askId,
        issue_key: issue,
        created_at: opened,
        kind: "approval",
        approval: { documents: [spec] },
        ...(datedQuestion === undefined ? {} : { question: datedQuestion }),
      },
    };
  };
  await expect(dispatchArgument(work, get(question))).resolves.toBe(question);
  for (const missing of [undefined, " \t"]) {
    await expect(dispatchArgument(work, get(missing))).rejects.toThrow("has no readable wording");
  }
});
