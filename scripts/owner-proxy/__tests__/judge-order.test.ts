import { expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { parseModelReply } from "../../../skills/owner-proxy/scripts/lib/json.ts";
import {
  parseVerdict,
  readRevisionJudgement,
} from "../../../skills/owner-proxy/scripts/lib/judge-model.ts";
import { judgeInStages } from "../../../skills/owner-proxy/scripts/lib/judge-stages.ts";
import * as judgement from "../../../skills/owner-proxy/scripts/lib/judge-verdict.ts";
import { readWork } from "../../../skills/owner-proxy/scripts/lib/judge-work.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";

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
])("records an incomplete verification after $name", async ({ reply, reason }) => {
  let proposals = 0;
  let persistedHash = "";
  const result = await judgeInStages({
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
  expect(proposals).toBe(1);
  expect(persistedHash).toMatch(/^[\da-f]{64}$/);
  expect(result).toMatchObject({
    verdict: { verdict: "cannot_judge", cannot_judge_reason: expect.stringMatching(reason) },
    verdict_before: before,
    verdict_before_at: "2026-01-01T00:02:00.000Z",
    verdict_before_hash: persistedHash,
  });
  expect(JSON.stringify(result.verdict)).not.toContain(refusal);
  expect(result).not.toHaveProperty("new_fact");
});

test.each([
  { name: "missing", fields: {} },
  { name: "blank", fields: { hold_reason: "  " } },
  { name: "malformed", fields: { hold_reason: ["outside-account"] } },
])("records an incomplete late hold with a $name reason", async ({ fields }) => {
  const item = "dispatch://TEST-1/ask/item";
  const quote = "The queue has spare capacity.";
  let persistedHash = "";
  const result = await judgeInStages({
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
  expect(persistedHash).toMatch(/^[\da-f]{64}$/);
  expect(result).toMatchObject({
    verdict: {
      verdict: "cannot_judge",
      cannot_judge_reason: expect.stringMatching(/hold.*(reason|category)/i),
    },
    verdict_before: before,
    verdict_before_at: "2026-01-01T00:02:00.000Z",
    verdict_before_hash: persistedHash,
  });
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

test.each([
  {
    name: "inline disclosure",
    input: "Keep the queue. The owner's proxy wrote this.",
    expected: "Keep the queue.\n\nThe owner's proxy wrote this.",
  },
  {
    name: "standalone disclosure",
    input: "Keep the queue.\nThe owner's proxy wrote this.",
    expected: "Keep the queue.\nThe owner's proxy wrote this.",
  },
  {
    name: "missing disclosure",
    input: "Keep the queue.",
    expected: "Keep the queue.\n\nThe owner's proxy wrote this.",
  },
])("the first and late act parsers format $name", ({ input, expected }) => {
  const raw = { verdict: "act", action: "answer", act_text: input, evidence };
  expect(parseVerdict(raw, [])).toMatchObject({ act_text: expected });
  expect(
    judgement.parseLateVerdict(raw, [], { argument: "Keep the queue?", item: "dispatch://TEST-1" })
  ).toMatchObject({ act_text: expected });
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
