import { expect, test } from "bun:test";
import { createHash, randomUUID } from "node:crypto";
import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { DAILY_REVIEW_PROMPT } from "../../../skills/owner-proxy/scripts/lib/daily-review-evidence.ts";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { parseModelReply } from "../../../skills/owner-proxy/scripts/lib/json.ts";
import {
  parseVerdict,
  readRevisionJudgement,
} from "../../../skills/owner-proxy/scripts/lib/judge-model.ts";
import { finalJudgeEntry } from "../../../skills/owner-proxy/scripts/lib/judge-records.ts";
import {
  judgeInStages,
  REVISION_PROMPT,
} from "../../../skills/owner-proxy/scripts/lib/judge-stages.ts";
import * as judgement from "../../../skills/owner-proxy/scripts/lib/judge-verdict.ts";
import { readWork } from "../../../skills/owner-proxy/scripts/lib/judge-work.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import { privateJudgeEnvironment } from "./fixtures/private-judge-environment.ts";

const evidence = [
  { link: "dispatch://TEST-1/spec@v2", quote: "Apply to the second project only." },
];
const before = {
  verdict: "act" as const,
  act_text: "Approve the change.\n\nWritten by the owner's proxy.",
  evidence,
};
const after = {
  verdict: "act" as const,
  action: "request_changes",
  act_text: "Limit the change to one project.",
  evidence,
};
const hold = { verdict: "hold" as const, hold_reason: "owner-only-setting", evidence };

const verifiedFact = { supported: true, novel: true, explains_revision: true };
async function unexpectedVerification(): Promise<never> {
  throw new Error("The proposal should be refused before semantic verification");
}

test("the first prompt ranks approved Spec lines above architecture precedent", async () => {
  const skill = await Bun.file(
    new URL("../../../skills/owner-proxy/SKILL.md", import.meta.url)
  ).text();
  const expected = [
    "Use and cite a decision in force when it conflicts with an approved Spec line or fallback guidance.",
    "Where an approved Spec line and an ARCHITECTURE.md precedent differ, use and cite the approved Spec line.",
    "Use the configured principles and the repository's root and component ARCHITECTURE.md files as guidance only if the project has no approved Spec.",
    "Where the project has an approved Spec, use ARCHITECTURE.md excerpts from decision support as precedent and cite the ones you rely on.",
  ];
  expect(judgement.FIRST_PROMPT).toContain(expected.join("\n"));
  expect(skill.replaceAll("`", "")).toContain(expected.map((line) => `   ${line}`).join("\n"));
});

test("the first prompt includes the full daily review instructions", () => {
  expect(judgement.FIRST_PROMPT).toContain(DAILY_REVIEW_PROMPT);
});

test("the revision prompt asks revised acts to retain their daily review", () => {
  expect(REVISION_PROMPT).toContain("When revising an act, preserve its review field.");
});

test("a GitHub item with an external packet uses the same staged judge work", () => {
  const input = {
    kind: "code_owner_reviews" as const,
    item: "https://github.com/example/repo/pull/42",
    project: "TEST",
    entry_id: null,
    arrived: "2026-01-01T00:00:00.000Z",
    free_at: null,
    revision: "0123456789abcdef0123456789abcdef01234567",
    mode: "shadow" as const,
    packetDir: "/fixture/packets",
  };
  expect(readWork(input)).toEqual(input);
});

test("argument transport opens only after the original verdict is fixed and read back", async () => {
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-judge-"));
  try {
    const path = join(directory, "ledger.md");
    const fields = {
      kind: "questions",
      item: "dispatch://TEST-1/ask/item",
      revision: null,
      mode: "shadow",
      session: "test-session",
      actor: "test-session",
    };
    const ledger = openLedger(path);
    const result = await judgeInStages({
      initial: async () => before,
      persistBefore: async (verdict, hash, at) => {
        expect(verdict).toEqual(before);
        await ledger.append(
          newEntry({
            ...fields,
            type: "verdict_before",
            verdict_before: verdict,
            verdict_before_hash: hash,
            verdict_before_at: at,
          }),
          { ifLatest: null }
        );
      },
      readArgument: async () => {
        const [saved] = await openLedger(path).readDays();
        expect(saved?.type).toBe("verdict_before");
        expect(saved?.verdict_before_hash).toBe(
          createHash("sha256").update(JSON.stringify(before)).digest("hex")
        );
        return "The second project is an organization-wide setting.";
      },
      final: async (argument) => ({
        verdict: after,
        new_fact: "The change applies to the entire organization.",
        new_fact_span: argument,
      }),
      verifyNewFact: async ({ fact, span }) => {
        expect(fact).toBe("The change applies to the entire organization.");
        expect(span).toBe("The second project is an organization-wide setting.");
        return { ...verifiedFact, span };
      },
      now: () => new Date("2026-01-01T00:02:00Z"),
    });
    expect(result.verdict).toEqual(after);
    expect(result.verdict_before).toEqual(before);
    expect(result.verdict_before_at).toBe("2026-01-01T00:02:00.000Z");
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

test("an ambiguous first-verdict write leaves the judgment incomplete and hides the argument", async () => {
  let argumentReads = 0;
  await expect(
    judgeInStages({
      initial: async () => before,
      persistBefore: async () => {
        throw new Error("write unconfirmed");
      },
      readArgument: async () => {
        argumentReads++;
        return "sealed";
      },
      final: async () => ({ verdict: after }),
      verifyNewFact: unexpectedVerification,
    })
  ).rejects.toThrow("write unconfirmed");
  expect(argumentReads).toBe(0);
});

test("a cited span absent from the late evidence cannot change the verdict", async () => {
  const result = await judgeInStages({
    initial: async () => before,
    persistBefore: async () => {},
    readArgument: async () => "The second project opted in.",
    final: async () => ({
      verdict: after,
      new_fact: "The second project opted in.",
      new_fact_span: "Both projects opted in.",
    }),
    verifyNewFact: unexpectedVerification,
  });
  expect(result.verdict).toEqual(before);
});

test("a quoted fact already present in the first reads cannot change a verdict", async () => {
  const fact = 'The owner wrote "the second project opted in".';
  const result = await judgeInStages({
    initial: async () => before,
    initialReads: () => JSON.stringify({ facts: [{ text: fact }] }),
    persistBefore: async () => {},
    readArgument: async () => fact,
    final: async () => ({
      verdict: after,
      new_fact: "The second project opted in.",
      new_fact_span: fact,
    }),
    verifyNewFact: unexpectedVerification,
  });
  expect(result.verdict).toEqual(before);
});

test("a wider citation cannot make a verbatim first-packet fact new", async () => {
  const fact = 'The owner wrote "the second project opted in".';
  const argument = `I recommend changing the verdict. ${fact}`;
  const result = await judgeInStages({
    initial: async () => before,
    initialReads: () => JSON.stringify({ facts: [{ text: fact }] }),
    persistBefore: async () => {},
    readArgument: async () => argument,
    final: async () => ({ verdict: after, new_fact: fact, new_fact_span: argument }),
    verifyNewFact: unexpectedVerification,
  });
  expect(result.verdict).toEqual(before);
  expect(result).not.toHaveProperty("new_fact");
});

test.each([
  {
    first: "The procedure takes 30 minutes.",
    span: "The procedure lasts half an hour.",
    fact: "The procedure runs for thirty minutes.",
    verified: { supported: true, novel: false, explains_revision: true },
  },
  {
    first: "The procedure takes 30 minutes.",
    span: "The report uses Markdown.",
    fact: "The procedure requires administrator access.",
    verified: { supported: false, novel: true, explains_revision: true },
  },
  {
    first: "The procedure takes 30 minutes.",
    span: "The next test report uses Markdown.",
    fact: "The next test report will use Markdown.",
    verified: { supported: true, novel: true, explains_revision: false },
  },
])(
  "keeps the first verdict without relevant new evidence: $fact",
  async ({ first, span, fact, verified }) => {
    const result = await judgeInStages({
      initial: async () => before,
      initialReads: () => first,
      persistBefore: async () => {},
      readArgument: async () => span,
      final: async () => ({ verdict: after, new_fact: fact, new_fact_span: span }),
      verifyNewFact: async (proposal) => {
        expect(proposal).toMatchObject({ fact, span, before, after });
        expect(proposal.firstReads).toContain(first);
        return { ...verified, span };
      },
    });
    expect(result.verdict).toEqual(before);
    expect(result).not.toHaveProperty("new_fact");
  }
);

test("a late judgement proposing no revision skips fact verification", async () => {
  let verificationCalls = 0;
  const result = await judgeInStages({
    initial: async () => before,
    persistBefore: async () => {},
    readArgument: async () => "The queue has spare capacity.",
    final: async () => ({ verdict: before }),
    verifyNewFact: async () => {
      verificationCalls++;
      return null;
    },
  });
  expect(result.verdict).toEqual(before);
  expect(verificationCalls).toBe(0);
});

const revisionExcerpt = "Only an organization owner may change the setting.";
const refusal = "Synthetic verifier refusal";
test.each([
  {
    name: "a refusal",
    reply: () => {
      throw new Error(refusal);
    },
    reason: /verif.*(complete|unavailable)/i,
  },
  {
    name: "unparseable JSON",
    reply: () => parseModelReply('{"span":'),
    reason: /verif.*(unreadable|malformed|invalid JSON)/i,
  },
  {
    name: "a reply without an object",
    reply: () => "I verified the fact.",
    reason: /verif.*(unreadable|malformed|object)/i,
  },
  {
    name: "a missing assessment",
    reply: () => ({ span: revisionExcerpt, supported: false, novel: true }),
    reason: /verif.*(boolean|assessment)/i,
  },
  {
    name: "a non-boolean assessment",
    reply: () => ({ ...verifiedFact, span: revisionExcerpt, supported: "false" }),
    reason: /verif.*(boolean|assessment)/i,
  },
  {
    name: "a missing excerpt",
    reply: () => verifiedFact,
    reason: /verif.*(excerpt|span)/i,
  },
  {
    name: "a different excerpt",
    reply: () => ({ ...verifiedFact, span: "An unrelated excerpt from the first reads." }),
    reason: /verif.*(excerpt|span)/i,
  },
])("rejects an incomplete verification after $name", async ({ reply, reason }) => {
  let proposals = 0;
  let persistedHash = "";
  const result = judgeInStages({
    initial: async () => before,
    persistBefore: async (_verdict, hash) => {
      persistedHash = hash;
    },
    readArgument: async () => revisionExcerpt,
    final: async () => ({
      verdict: after,
      new_fact: "Only organization owners can change the setting.",
      new_fact_span: revisionExcerpt,
    }),
    verifyNewFact: async () => {
      proposals++;
      return reply();
    },
    now: () => new Date("2026-01-01T00:02:00Z"),
  });
  await expect(result).rejects.toThrow(reason);
  expect(proposals).toBe(1);
  expect(persistedHash).toMatch(/^[\da-f]{64}$/);
});

test.each([
  { name: "missing", fields: {} },
  { name: "blank", fields: { hold_reason: "  " } },
  { name: "malformed", fields: { hold_reason: ["outside-account"] } },
])("rejects a late hold with a $name reason", async ({ fields }) => {
  const item = "dispatch://TEST-1/ask/item";
  const quote = "The queue has spare capacity.";
  let persistedHash = "";
  const result = judgeInStages({
    initial: async () => before,
    persistBefore: async (_verdict, hash) => {
      persistedHash = hash;
    },
    readArgument: async () => quote,
    final: async (argument) =>
      readRevisionJudgement(
        async () => ({ verdict: "hold", evidence: [{ link: item, quote }], ...fields }),
        [],
        { argument, item }
      ),
    verifyNewFact: unexpectedVerification,
    now: () => new Date("2026-01-01T00:02:00Z"),
  });
  await expect(result).rejects.toThrow(/hold.*(entry|category)/i);
  expect(persistedHash).toMatch(/^[\da-f]{64}$/);
});

test("a quoted late hold keeps the model's category spelling", async () => {
  const item = "dispatch://TEST-1/ask/item";
  const quote = "The proposed step opens an outside account.";
  const reply = {
    verdict: "hold",
    hold_reason: "outside account",
    evidence: [{ link: "https://example.test/unrelated", quote }],
  };
  const late = await readRevisionJudgement(async () => reply, [], { argument: quote, item });
  expect(late.verdict).toEqual({
    verdict: "hold",
    hold_reason: "outside-account",
    evidence: [{ link: item, quote }],
  });
});

const expectedAttribution = "Written by the owner's proxy, an agent that acts for the owner.";

test.each([
  {
    name: "inline legacy disclosure",
    input: "Keep the queue. The owner's proxy wrote this.",
    expected: `Keep the queue.\n\n${expectedAttribution}`,
  },
  {
    name: "legacy disclosure on the last line",
    input: "Keep the queue.\n\nThe owner's proxy wrote this.",
    expected: `Keep the queue.\n\n${expectedAttribution}`,
  },
  {
    name: "standalone disclosure",
    input: `Keep the queue.\n${expectedAttribution}`,
    expected: `Keep the queue.\n\n${expectedAttribution}`,
  },
  {
    name: "missing disclosure",
    input: "Keep the queue.",
    expected: `Keep the queue.\n\n${expectedAttribution}`,
  },
  {
    name: "repeated disclosures and a trailing END line",
    input: `${expectedAttribution}\nThe owner's proxy wrote this.\nKeep the queue.\nEND\n \t`,
    expected: `Keep the queue.\nEND\n\n${expectedAttribution}`,
  },
])("the first and late act parsers format $name", ({ input, expected }) => {
  const raw = { verdict: "act", action: "answer", act_text: input, evidence };
  expect(parseVerdict(raw, [])).toMatchObject({ act_text: expected });
  expect(
    judgement.parseLateVerdict(raw, [], { argument: "Keep the queue?", item: "dispatch://TEST-1" })
  ).toMatchObject({ act_text: expected });
});

test.each([
  {
    name: "the current final line",
    body: "Proceed.\n\nWritten by the owner's proxy, an agent that acts for the owner.",
    isProxy: true,
  },
  {
    name: "the exact current final line followed by LF",
    body: `Proceed.\n\n${expectedAttribution}\n`,
    isProxy: true,
  },
  {
    name: "the exact current final line followed by CRLF",
    body: `Proceed.\r\n\r\n${expectedAttribution}\r\n`,
    isProxy: true,
  },
  {
    name: "a final line with an added space before LF",
    body: `Proceed.\n\n${expectedAttribution} \n`,
    isProxy: false,
  },
  {
    name: "a final line with a prefix before LF",
    body: `Proceed.\n\n> ${expectedAttribution}\n`,
    isProxy: false,
  },
  {
    name: "an exact disclosure followed by another line",
    body: `Proceed.\n\n${expectedAttribution}\nAdditional text.\n`,
    isProxy: false,
  },
  {
    name: "the historical attribution and act footer",
    body: "Proceed.\n\nThe owner's proxy wrote this.\n\nOwner proxy act 01KD9J2GFY9H0C8E9RX35QBGR8 (judge SMOKE-297).",
    isProxy: true,
  },
  {
    name: "the historical attribution and act footer followed by CRLF",
    body: "Proceed.\r\n\r\nThe owner's proxy wrote this.\r\n\r\nOwner proxy act 01KD9J2GFY9H0C8E9RX35QBGR8 (judge SMOKE-297).\r\n",
    isProxy: true,
  },
  {
    name: "a historical footer with an invalid identifier",
    body: "Proceed.\n\nThe owner's proxy wrote this.\n\nOwner proxy act 81KD9J2GFY9H0C8E9RX35QBGR8 (judge SMOKE-297).",
    isProxy: false,
  },
  {
    name: "a quotation of the current line inside a sentence",
    body: "The disclosure says: Written by the owner's proxy, an agent that acts for the owner.",
    isProxy: false,
  },
])("the attribution reader classifies $name", ({ body, isProxy }) => {
  expect(judgement.hasProxyAttribution(body)).toBe(isProxy);
});

test("act parsers preserve valid daily review evidence and omit malformed review", () => {
  const review = {
    reason: "lesson",
    situation: "The request extends the queue policy.",
    asker: "The service maintainer",
    uncertainty: "The cited correction may only apply to one service.",
    impact: 4,
    confidence: 0.6,
    owner_words: evidence,
  };
  const raw = { ...after, review };
  const late = { argument: "The queue is shared.", item: "dispatch://TEST-1" };
  expect(parseVerdict(raw, [])).toHaveProperty("review", review);
  expect(judgement.parseLateVerdict(raw, [], late)).toHaveProperty("review", review);
  const malformed = { ...raw, review: { ...review, confidence: 2 } };
  expect(parseVerdict(malformed, [])).not.toHaveProperty("review");
  expect(judgement.parseLateVerdict(malformed, [], late)).not.toHaveProperty("review");
});

test("an accepted late act cannot drop the first verdict's daily review", async () => {
  const review = {
    reason: "lesson" as const,
    situation: "The request extends the queue policy.",
    asker: "The service maintainer",
    uncertainty: "The cited correction may only apply to one service.",
    impact: 4,
    confidence: 0.6,
    owner_words: evidence,
  };
  const span = "The second project opted out after the original request.";
  const result = await judgeInStages({
    initial: async () => ({ ...before, review }),
    persistBefore: async () => {},
    readArgument: async () => span,
    final: async () => ({
      verdict: after,
      new_fact: "The second project no longer consents.",
      new_fact_span: span,
    }),
    verifyNewFact: async () => ({ ...verifiedFact, span }),
  });
  expect(result.verdict_before).toEqual({ ...before, review });
  expect(result.verdict).toEqual({ ...after, review });
  expect(result.new_fact_span).toBe(span);
});

test.each([
  { name: "sampled", sampled: true, rate: 0, current: true },
  { name: "not sampled", sampled: false, rate: 1, current: true },
  { name: "undrawn", sampled: true, rate: 1, current: false },
])("a verdict uses the durable draw when the revision is $name", ({ sampled, rate, current }) => {
  const at = "2026-01-01T00:00:00.000Z";
  const item = "dispatch://TEST-1/ask/843b4aec-2804-42a5-9459-c60603000001";
  const artifact_id = "843b4aec-2804-42a5-9459-c60603000003";
  const revision = (version: number) => ({ documents: [{ artifact_id, version }] });
  const work = readWork({
    item,
    kind: "approvals",
    project: "TEST",
    revision: revision(2),
    arrived: at,
    entry_id: null,
    free_at: null,
    mode: "shadow",
  });
  const seed = newEntry({
    type: "found",
    kind: work.kind,
    item,
    revision: revision(current ? 2 : 1),
    mode: work.mode,
    session: "fixture",
    actor: "fixture",
    at,
  });
  const fields = {
    job: {
      work,
      started: at,
      session: "fixture",
      configPath: "/fixture/config",
      ledger: "/fixture/ledger",
      checkout: "/fixture",
      standalone: true,
    },
    config: { model: "fixture/model", sample: rate },
    mode: "shadow" as const,
    result: {
      verdict: after,
      verdict_before: before,
      verdict_before_at: at,
      verdict_before_hash: createHash("sha256").update(JSON.stringify(before)).digest("hex"),
    },
    seal: {},
    guidanceReceipt: { missing_architecture: "example/service" },
    finished: at,
    cost: 0,
    records: [{ ...seed, type: "sample_draw", sampled, rate: 0.5 }],
  };
  const entry = finalJudgeEntry(fields);
  if (current) expect(entry).toHaveProperty("sample", sampled);
  else expect(entry).not.toHaveProperty("sample");
  expect(entry).not.toHaveProperty("sample_draw");
  expect(entry.missing_architecture).toBe("example/service");
  expect(entry.due).toBe("2026-01-01T01:00:00.000Z");
});

test.each([
  { name: "a blank action", field: { action: "  " } },
  { name: "an object in new_fact", field: { new_fact: { text: "Evidence" } } },
  { name: "a number in new_fact_span", field: { new_fact_span: 7 } },
])("rejects a late act with $name", async ({ field }) => {
  await expect(
    readRevisionJudgement(async () => ({ ...after, ...field }), [], {
      argument: "Limit the change to one project.",
      item: "dispatch://TEST-1/ask/item",
    })
  ).rejects.toThrow("The late judgement response was unreadable or incomplete");
});

test.each([
  { name: "an unknown action", fields: { action: "merge" } },
  { name: "an approval on a question", fields: { action: "approve" } },
  {
    name: "text that consists of the legacy disclosure",
    fields: { act_text: "The owner's proxy wrote this." },
  },
  {
    name: "text that consists of the current and legacy disclosures",
    fields: { act_text: `${expectedAttribution}\nThe owner's proxy wrote this.` },
  },
])("refuses $name in either judgement stage", async ({ fields }) => {
  const reply = { ...after, action: "answer", ...fields };
  const request = { kind: "questions" as const };
  expect(() => parseVerdict(reply, [], request)).toThrow();
  await expect(
    readRevisionJudgement(async () => reply, [], {
      ...request,
      argument: "Keep the queue?",
      item: "dispatch://TEST-1/ask/item",
    })
  ).rejects.toThrow("The late judgement response was unreadable or incomplete");
});

const optionReply = { ...after, action: "answer" };
const optionArgument = {
  kind: "questions" as const,
  argument: "The description mentions Switch. The offered labels are Keep and Pause.",
  item: "dispatch://TEST-1/ask/item",
  option_labels: ["Keep", "Pause"],
};
const multipleOptionArgument = { ...optionArgument, multiple: true };

test.each([
  { name: "blank", selected: [" "] },
  { name: "duplicate", selected: ["Keep", "Keep"] },
  { name: "unoffered", selected: ["Switch"] },
])("refuses $name selected labels", async ({ selected }) => {
  await expect(
    readRevisionJudgement(async () => ({ ...optionReply, selected }), [], optionArgument)
  ).rejects.toThrow("The late judgement response was unreadable or incomplete");
});

test.each([
  {
    name: "an empty selection",
    selected: [],
    late: optionArgument,
    message: /^Select at least one label for the sealed question$/,
  },
  {
    name: "an empty selection when multiple labels are allowed",
    selected: [],
    late: multipleOptionArgument,
    message: /^Select at least one label for the sealed question$/,
  },
  {
    name: "two offered labels when multiple is omitted",
    selected: ["Keep", "Pause"],
    late: optionArgument,
    message: /^Select only one label for a choose-one question$/,
  },
  {
    name: "two offered labels on a choose-one question",
    selected: ["Keep", "Pause"],
    late: { ...optionArgument, multiple: false },
    message: /^Select only one label for a choose-one question$/,
  },
])("refuses $name without a final judgement", async ({ selected, late, message }) => {
  const reply = { ...optionReply, selected };
  expect(() => judgement.parseLateVerdict(reply, [], late)).toThrow(message);
  await expect(
    judgeInStages({
      initial: async () => parseVerdict(optionReply, [], { kind: "questions" }),
      persistBefore: async () => {},
      readArgument: async () => late.argument,
      final: async (argument) =>
        readRevisionJudgement(async () => reply, [], { ...late, argument }),
      verifyNewFact: unexpectedVerification,
    })
  ).rejects.toThrow(/^The late judgement response was unreadable or incomplete$/);
});

test("accepts two distinct offered labels when multiple labels are allowed", () => {
  expect(
    judgement.parseLateVerdict(
      { ...optionReply, selected: ["Keep", "Pause"] },
      [],
      multipleOptionArgument
    )
  ).toMatchObject({ verdict: "act", action: "answer", selected: ["Keep", "Pause"] });
});

test("only the late reply can select an exact offered label", async () => {
  const chosen = { ...optionReply, selected: ["Keep"] };
  expect(() => parseVerdict(chosen, [], { kind: "questions" })).toThrow(
    /^Select only distinct labels offered by the sealed question$/
  );
  expect(() => parseVerdict({ ...optionReply, selected: [] }, [], { kind: "questions" })).toThrow(
    /^Select only distinct labels offered by the sealed question$/
  );
  expect(
    (await readRevisionJudgement(async () => chosen, [], optionArgument)).verdict
  ).toMatchObject({ verdict: "act", selected: ["Keep"] });
  const freeText = judgement.parseLateVerdict(optionReply, [], optionArgument);
  expect(freeText).toMatchObject({ verdict: "act", action: "answer" });
  expect(freeText).not.toHaveProperty("selected");
  const { option_labels: _, ...legacyPacket } = optionArgument;
  expect(
    (await readRevisionJudgement(async () => optionReply, [], legacyPacket)).verdict
  ).toMatchObject({ verdict: "act", action: "answer" });
});

test("the verdict parser refuses model uncertainty as a reason to wait for the owner", () => {
  expect(() =>
    parseVerdict(
      { verdict: "cannot_judge", cannot_judge_reason: "I am not confident", evidence: [] },
      []
    )
  ).toThrow("A cannot-judge verdict needs an established unreadable fact or deployment rule gap");
});

test("the verdict parser accepts only the established unreadable fact or rule gap", () => {
  const fact = "The required deployment preview could not be read";
  const unreadable = { verdict: "cannot_judge" as const, cannot_judge_reason: fact, evidence: [] };
  const noClause = {
    verdict: "cannot_judge" as const,
    cannot_judge_reason: "rule with no clause",
    evidence: [],
  };
  expect(parseVerdict(unreadable, [], { unreadableFact: fact })).toEqual(unreadable);
  expect(parseVerdict(noClause, [], { deploymentRuleHasNoClause: true })).toEqual(noClause);
  expect(() => parseVerdict(noClause, [], { unreadableFact: fact })).toThrow();
  expect(() => parseVerdict(unreadable, [])).toThrow();
});

test("the internal deployment selection reaches the fixed rule before strict verdict parsing", () => {
  const signal = {
    verdict: "cannot_judge",
    cannot_judge_reason: "apply deployment rule",
    evidence: [],
  };
  const noClause = {
    verdict: "cannot_judge" as const,
    cannot_judge_reason: "rule with no clause",
    evidence: [],
  };
  expect(() => parseVerdict(signal, [])).toThrow(/established unreadable fact/);
  expect(judgement.routeDeploymentRule(signal, () => noClause)).toEqual(noClause);
  expect(judgement.routeDeploymentRule(noClause, () => noClause)).toBeUndefined();
  expect(() =>
    judgement.routeDeploymentRule({ ...signal, evidence: ["not a quotation"] }, () => noClause)
  ).toThrow(/link and a quotation/);
});

test("an argument cannot remove a mandatory hold", async () => {
  const result = await judgeInStages({
    initial: async () => hold,
    persistBefore: async () => {},
    readArgument: async () => "The second project opted in.",
    final: async (argument) => ({ verdict: before, new_fact: argument, new_fact_span: argument }),
    verifyNewFact: unexpectedVerification,
  });
  expect(result.verdict).toEqual(hold);
});

test("a resumed judge uses the already fixed verdict", async () => {
  const resume = {
    verdict: before,
    hash: createHash("sha256").update(JSON.stringify(before)).digest("hex"),
    at: "2026-01-01T00:02:00.000Z",
  };
  const result = await judgeInStages({
    initial: async () => {
      throw new Error("the first verdict was already fixed");
    },
    persistBefore: async () => {
      throw new Error("the first verdict was already recorded");
    },
    readArgument: async () => "The second project is an organization-wide setting.",
    final: async (argument) => ({ verdict: after, new_fact: argument, new_fact_span: argument }),
    verifyNewFact: async ({ span }) => ({ ...verifiedFact, span }),
    resume,
  });
  expect(result.verdict).toEqual(after);
  expect(result.verdict_before_hash).toBe(resume.hash);
  expect(result.verdict_before_at).toBe(resume.at);
});

test("the judge's process owns the lock until it dies", async () => {
  const root = await mkdtemp(join(tmpdir(), "owner-proxy-judge-lock-"));
  try {
    const session = randomUUID();
    const judgeProcess = join(
      import.meta.dir,
      "../../../skills/owner-proxy/scripts/lib/judge-process.ts"
    );
    const child = Bun.spawn(
      [
        process.execPath,
        "-e",
        `
        import { mkdir, readdir, readlink, realpath } from "node:fs/promises";
        import { join } from "node:path";
        import { judgeDirectory, launchJudge } from ${JSON.stringify(judgeProcess)};
        const session = ${JSON.stringify(session)};
        const dir = judgeDirectory(session);
        const lock = join(dir, "process.lock");
        await mkdir(dir, { recursive: true, mode: 0o700 });
        const fifo = Bun.spawnSync(["mkfifo", join(dir, "job.json")]);
        if (fifo.exitCode !== 0) throw new Error("Could not block the judge's first read");
        const spawn = Bun.spawn;
        const commands = [];
        Bun.spawn = (...args) => {
          commands.push(args[0]);
          return spawn(...args);
        };
        const probe = ["flock", "-n", lock, "true"];
        const judge = await launchJudge(session, false);
        let held;
        let workerHasLock;
        try {
          held = await spawn(probe).exited;
          const descriptors = "/proc/" + judge.pid + "/fd";
          const names = await readdir(descriptors).catch((error) => {
            if (error.code !== "ENOENT") throw error;
            return [];
          });
          const targets = await Promise.all(names.map((name) =>
            readlink(join(descriptors, name)).catch((error) => {
              if (error.code !== "ENOENT") throw error;
            })
          ));
          workerHasLock = targets.includes(await realpath(lock));
        } finally {
          try {
            process.kill(judge.pid, "SIGKILL");
          } catch (error) {
            if (error.code !== "ESRCH") throw error;
          }
          await judge.completion;
        }
        console.log(JSON.stringify({
          commands,
          held,
          released: await spawn(probe).exited,
          session: judge.session,
          workerHasLock,
        }));
      `,
      ],
      { env: privateJudgeEnvironment(root), stderr: "pipe", stdout: "pipe" }
    );
    const [code, stdout, stderr] = await Promise.all([
      child.exited,
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
    ]);
    expect({ code, stderr }).toEqual({ code: 0, stderr: "" });
    expect(JSON.parse(stdout)).toEqual({
      commands: [[process.execPath, expect.stringMatching(/\/judge-run\.ts$/), session]],
      held: 1,
      released: 0,
      session,
      workerHasLock: true,
    });
  } finally {
    await rm(root, { recursive: true, force: true });
  }
});
