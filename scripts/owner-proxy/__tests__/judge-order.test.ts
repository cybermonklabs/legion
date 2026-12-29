import { expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { judgeInStages } from "../../../skills/owner-proxy/scripts/lib/judge-stages.ts";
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
const after = { verdict: "hold" as const, hold_reason: "owner-only-setting", evidence };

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
  });
  expect(result.verdict).toEqual(before);
  expect(result).not.toHaveProperty("new_fact");
});

test("an argument cannot remove a mandatory hold", async () => {
  const result = await judgeInStages({
    initial: async () => after,
    persistBefore: async () => {},
    readArgument: async () => "The second project opted in.",
    final: async (argument) => ({ verdict: before, new_fact: argument, new_fact_span: argument }),
  });
  expect(result.verdict).toEqual(after);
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
    resume,
  });
  expect(result.verdict).toEqual(after);
  expect(result.verdict_before_hash).toBe(resume.hash);
  expect(result.verdict_before_at).toBe(resume.at);
});
