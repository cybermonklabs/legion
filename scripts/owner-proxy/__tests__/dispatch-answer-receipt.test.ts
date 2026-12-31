import { expect, test } from "bun:test";
import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import type { ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import type { RepairContext } from "../../../skills/owner-proxy/scripts/lib/daily-review-repair-contract.ts";
import { dispatchRepair } from "../../../skills/owner-proxy/scripts/lib/daily-review-repair-dispatch.ts";
import {
  dispatchAnswerDecision,
  dispatchAnswerEventLink,
} from "../../../skills/owner-proxy/scripts/lib/dispatch-answer-receipt.ts";
import { attestDispatchFixture } from "./fixtures/dispatch-attestation.ts";

const askId = "4dbcfc25-3f8a-4a4f-98d6-bafa8941e2fd";
const askPath = `/api/v1/asks/${askId}`;
const issue = "FIX-10";
const origin = "https://dispatch.example";
const owner = "owner@example.com";
const item = `dispatch://${issue}/ask/${askId}`;
const correctionAt = "2026-12-11T03:05:00.512Z";
interface Answer {
  user: string;
  at: string;
  selected: string[];
  text: string | null;
  act: { session: string; token_id: string };
}

interface AnswerEvent {
  id: number;
  seq: number;
  issue_key: string;
  artifact_id: null;
  project: string;
  type: string;
  actor: { kind: string; id: string; proven: boolean; act: Answer["act"] };
  created_at: string;
  notify: boolean;
  payload: {
    id: string;
    issue_key: string;
    kind: string;
    state: string;
    answer: Answer;
    previous_answer?: Answer;
  };
}

const original = {
  user: owner,
  at: "2026-12-10T11:04:59.142043Z",
  selected: ["Blue"],
  text: null,
  act: { session: "judge", token_id: "original-token" },
};
const replacement = {
  user: owner,
  at: "2026-12-11T03:06:00.581991Z",
  selected: ["Green"],
  text: "The owner's proxy wrote this.\n\n<!-- owner-proxy-repair:attempt -->",
  act: { session: "repair", token_id: "repair-token" },
};

test("decisions omit the repair marker and either generation of attribution", () => {
  const decision = "Choose green.";
  const marker = "<!-- owner-proxy-repair:attempt -->";
  const current = "Written by the owner's proxy, an agent that acts for the owner.";
  const legacy = "The owner's proxy wrote this.";
  expect(dispatchAnswerDecision({ text: `${decision}\n\n${marker}\n\n${current}` })).toBe(decision);
  expect(dispatchAnswerDecision({ text: `${decision}\n\n${legacy}\n\n${marker}` })).toBe(decision);
  expect(
    dispatchAnswerDecision({ text: `${decision}\n\n${marker}\n\n${legacy}\n\n${current}` })
  ).toBe(decision);
});

function answerEvent(id: number, seq: number, answer: Answer): AnswerEvent {
  return {
    id,
    seq,
    issue_key: issue,
    artifact_id: null,
    project: "FIX",
    type: "ask.answered",
    actor: { kind: "user", id: owner, proven: true, act: { ...answer.act } },
    created_at: answer.at,
    notify: true,
    payload: {
      id: askId,
      issue_key: issue,
      kind: "question",
      state: "answered",
      answer: structuredClone(answer),
      ...(id === 81 && { previous_answer: structuredClone(original) }),
    },
  };
}

function fixture(events: AnswerEvent[], alreadyRepaired = false) {
  let answer: Answer = alreadyRepaired ? replacement : original;
  const ctx: RepairContext = {
    config: { owner: { email: owner } } as ProxyConfig,
    original: {
      id: "01KAA000000000000000000001",
      type: "confirmed",
      at: original.at,
      kind: "questions",
      mode: "decide",
      session: "judge",
      actor: "judge",
      item,
      project: "FIX",
      revision: null,
      token_id: "original-token",
      source_event_id: 42,
      read_back: { answer: original },
    },
    correction: {
      id: "01KAA000000000000000000002",
      type: "owner_answer",
      at: correctionAt,
      kind: "questions",
      mode: "decide",
      session: "repair",
      actor: `person:${owner}`,
      answered_at: correctionAt,
      answer: "Select: Green",
      link: "dispatch://FIX/artifact/daily-review-md/comment/correction",
    },
    delivery: {
      session: "repair",
      async readComments() {
        return [];
      },
      async request({ path }) {
        if (path === askPath) {
          return {
            ask: {
              id: askId,
              issue_key: issue,
              edited_at: null,
              kind: "question",
              state: "answered",
              author: { kind: "user", id: "asker@example.com" },
              options: [{ label: "Blue" }, { label: "Green" }],
              answer,
            },
          };
        }
        if (path === `/api/v1/issues/${issue}/events?order=desc&limit=200`) return events;
        if (path === `/api/v1/issues/${issue}/events?ids=42`) return [answerEvent(42, 3, original)];
        if (path === `/api/v1/issues/${issue}/events?ids=81`)
          return [answerEvent(81, 9, replacement)];
        throw new Error(`Unexpected Dispatch path ${path}`);
      },
    },
  };
  return {
    prepare: () => dispatchRepair(ctx, { kind: "question", selected: ["Green"] }),
    readLink(link: string) {
      const { pathname, search } = new URL(link);
      return ctx.delivery.request({ source: "dispatch", path: `${pathname}${search}` });
    },
    written: () => {
      answer = replacement;
    },
  };
}

function withDispatchOrigin(run: () => Promise<void>, server = origin, attestation?: string) {
  const prior = process.env.DISPATCH_URL;
  const publicOrigin = process.env.DISPATCH_PUBLIC_URL;
  const priorAttestation = process.env.OWNER_PROXY_ISOLATED_DISPATCH_ATTESTATION;
  process.env.DISPATCH_URL = server;
  process.env.DISPATCH_PUBLIC_URL = origin;
  if (attestation === undefined) delete process.env.OWNER_PROXY_ISOLATED_DISPATCH_ATTESTATION;
  else process.env.OWNER_PROXY_ISOLATED_DISPATCH_ATTESTATION = attestation;
  return run().finally(() => {
    if (prior === undefined) delete process.env.DISPATCH_URL;
    else process.env.DISPATCH_URL = prior;
    if (publicOrigin === undefined) delete process.env.DISPATCH_PUBLIC_URL;
    else process.env.DISPATCH_PUBLIC_URL = publicOrigin;
    if (priorAttestation === undefined)
      delete process.env.OWNER_PROXY_ISOLATED_DISPATCH_ATTESTATION;
    else process.env.OWNER_PROXY_ISOLATED_DISPATCH_ATTESTATION = priorAttestation;
  });
}

test.each([
  "http://dispatch.example-ns.svc.cluster.local:8766",
  "https://dispatch.example-ns.svc.cluster.local:8766",
  "http://127.0.0.1:8766",
])("a historical answer link uses the public origin with an unattested API origin %s", (server) =>
  withDispatchOrigin(async () => {
    expect(dispatchAnswerEventLink(item, "questions", 42)).toBe(
      "https://dispatch.example/api/v1/issues/FIX-10/events?ids=42"
    );
  }, server)
);

test("an attested isolated answer link stays on the isolated origin", async () => {
  const isolated = "http://127.0.0.1:8766";
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-receipt-"));
  try {
    const env = attestDispatchFixture(directory, isolated);
    await withDispatchOrigin(
      async () => {
        expect(dispatchAnswerEventLink(item, "questions", 42)).toBe(
          `${isolated}/api/v1/issues/FIX-10/events?ids=42`
        );
      },
      isolated,
      env.OWNER_PROXY_ISOLATED_DISPATCH_ATTESTATION
    );
  } finally {
    await rm(directory, { recursive: true });
  }
});

test("a question repair names the replacement answer event and the chosen option", () =>
  withDispatchOrigin(async () => {
    const rig = fixture([answerEvent(81, 9, replacement), answerEvent(42, 3, original)]);
    const prepared = await rig.prepare();
    expect(prepared.current).toBe(true);
    rig.written();
    const readback = await prepared.readBack("repair", "attempt", "repair-token");
    if (readback.state !== "confirmed") throw new Error(`Unconfirmed receipt: ${readback.state}`);
    const { receipt } = readback;
    expect(receipt).toMatchObject({
      source_event_id: 81,
      link: "https://dispatch.example/api/v1/issues/FIX-10/events?ids=81",
      at: replacement.at,
      decision: "Green",
    });
    const originalLink = dispatchAnswerEventLink(item, "questions", 42);
    expect(originalLink).toBe("https://dispatch.example/api/v1/issues/FIX-10/events?ids=42");
    expect(await rig.readLink(originalLink ?? "")).toMatchObject([
      { id: 42, payload: { answer: { selected: ["Blue"] } } },
    ]);
    expect(await rig.readLink(receipt.link)).toMatchObject([
      { id: 81, payload: { answer: { selected: ["Green"] } } },
    ]);
  }));

test("a retry reads the exact replacement event without sending the answer again", () =>
  withDispatchOrigin(async () => {
    const prepared = await fixture([answerEvent(81, 9, replacement)], true).prepare();
    expect(prepared.current).toBe(false);
    expect(await prepared.receipt("repair", "attempt", "repair-token")).toMatchObject({
      source_event_id: 81,
      link: "https://dispatch.example/api/v1/issues/FIX-10/events?ids=81",
    });
  }));

const wrongEvents: [string, (event: AnswerEvent) => void][] = [
  [
    "wrong ask",
    (event) => {
      event.payload.id = "another-ask";
    },
  ],
  [
    "wrong event type",
    (event) => {
      event.type = "ask.opened";
    },
  ],
  [
    "wrong event id",
    (event) => {
      event.id = 42;
    },
  ],
  [
    "wrong event actor session",
    (event) => {
      event.actor.act.session = "another-session";
    },
  ],
  [
    "wrong answer session",
    (event) => {
      event.payload.answer.act.session = "another-session";
    },
  ],
  [
    "wrong token",
    (event) => {
      event.actor.act.token_id = "another-token";
    },
  ],
  [
    "wrong decision",
    (event) => {
      event.payload.answer.selected = ["Blue"];
    },
  ],
];

test.each(wrongEvents)("a question repair with the %s has no confirmed receipt", (_name, change) =>
  withDispatchOrigin(async () => {
    const event = answerEvent(81, 9, replacement);
    change(event);
    const prepared = await fixture([event], true).prepare();
    expect(await prepared.receipt("repair", "attempt", "repair-token")).toBeUndefined();
  })
);
