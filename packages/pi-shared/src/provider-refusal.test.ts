import { describe, expect, test } from "bun:test";
import {
  classifyProviderError,
  classifyProviderTurn,
  type ProviderTurnOutcome,
} from "./provider-refusal";

function errorTurn(errorMessage: string): unknown {
  return { role: "assistant", stopReason: "error", errorMessage };
}

describe("a provider's own refusal text", () => {
  test("Anthropic's bare refusal is a content filter with no category", () => {
    expect(classifyProviderTurn(errorTurn("Refusal"))).toEqual({ kind: "content-filter" });
  });

  test("Anthropic names the category in parentheses and the explanation after the colon", () => {
    expect(classifyProviderTurn(errorTurn("Refusal (csam): we cannot help with that"))).toEqual({
      kind: "content-filter",
      category: "csam",
    });
    expect(classifyProviderTurn(errorTurn("Refusal: we cannot help with that"))).toEqual({
      kind: "content-filter",
    });
    expect(classifyProviderTurn(errorTurn("Refusal (no details provided)"))).toEqual({
      kind: "content-filter",
      category: "no details provided",
    });
  });

  test("OpenAI's two filter texts are a content filter", () => {
    expect(classifyProviderTurn(errorTurn("Provider finish_reason: content_filter"))).toEqual({
      kind: "content-filter",
    });
    expect(classifyProviderTurn(errorTurn("incomplete: content_filter"))).toEqual({
      kind: "content-filter",
    });
  });

  test("a Gemini finish reason inside the filter set carries that reason as the category", () => {
    for (const reason of [
      "SAFETY",
      "PROHIBITED_CONTENT",
      "BLOCKLIST",
      "SPII",
      "RECITATION",
      "IMAGE_SAFETY",
      "IMAGE_PROHIBITED_CONTENT",
      "IMAGE_RECITATION",
      "IMAGE_OTHER",
    ]) {
      expect(
        classifyProviderTurn(errorTurn(`Generation failed with finish reason: ${reason}`))
      ).toEqual({ kind: "content-filter", category: reason });
    }
  });

  test("a Gemini finish reason outside the filter set is a provider error", () => {
    for (const reason of ["OTHER", "MALFORMED_FUNCTION_CALL", "LANGUAGE", "UNEXPECTED_TOOL_CALL"]) {
      expect(
        classifyProviderTurn(errorTurn(`Generation failed with finish reason: ${reason}`))
      ).toEqual({ kind: "provider-error" });
    }
  });

  test("Google's two blocked texts carry their reason as the category", () => {
    expect(classifyProviderTurn(errorTurn("Request blocked by Google (SAFETY): hate"))).toEqual({
      kind: "content-filter",
      category: "SAFETY",
    });
    expect(
      classifyProviderTurn(errorTurn("Generation was blocked by content filters (PROHIBITED)"))
    ).toEqual({ kind: "content-filter", category: "PROHIBITED" });
  });

  test("Google's blocked text keeps Google's reason even when its detail names cyber_policy", () => {
    expect(
      classifyProviderTurn(
        errorTurn("Request blocked by Google (SAFETY): flagged for possible cybersecurity risk")
      )
    ).toEqual({ kind: "content-filter", category: "SAFETY" });
    expect(
      classifyProviderTurn(errorTurn("Generation failed with finish reason: SAFETY (cyber_policy)"))
    ).toEqual({ kind: "content-filter", category: "SAFETY" });
    expect(
      classifyProviderTurn(errorTurn("Generation failed with finish reason: OTHER (cyber_policy)"))
    ).toEqual({ kind: "provider-error" });
  });

  test("Amazon Bedrock's filters and guardrails are a content filter", () => {
    expect(
      classifyProviderTurn(
        errorTurn("Response filtered by Amazon Bedrock content filters (stop reason: guardrail).")
      )
    ).toEqual({ kind: "content-filter" });
    expect(
      classifyProviderTurn(
        errorTurn("Response blocked by Amazon Bedrock guardrail (stop reason: guardrail).")
      )
    ).toEqual({ kind: "content-filter" });
  });
});

const CYBER_POLICY_REFUSAL =
  "cyber_policy: This content was flagged for possible cybersecurity risk. If this seems wrong, try rephrasing your request. Otherwise, confirm that the access_programs.cyber parameter is set to the appropriate tier, and note that some cybersecurity requests are still limited, even when Daybreak is on.";
const CYBER_POLICY_HOLD =
  "OpenAI refused content of this session (cyber_policy); no request goes to openai/gpt-6.2-sol or another OpenAI route until the root session's next input from outside it.";
const CYBER_POLICY: ProviderTurnOutcome = { kind: "content-filter", category: "cyber_policy" };
const CYBER_POLICY_SKIP =
  "OpenAI refused this operation's content (cyber_policy); it is not sent to openai/gpt-6.2-sol or another OpenAI route.";

describe("OpenAI's cyber_policy texts", () => {
  test("OpenAI's cyber_policy refusal is a content filter", () => {
    for (const text of [CYBER_POLICY_REFUSAL, `${CYBER_POLICY_REFUSAL} (code=cyber_policy)`]) {
      expect(classifyProviderTurn(errorTurn(text))).toEqual(CYBER_POLICY);
      expect(classifyProviderError(text)).toEqual(CYBER_POLICY);
    }
  });

  test("the host's cyber_policy reasons are a content filter, wrapped or not", () => {
    for (const reason of [
      "OpenAI refused this turn's content (cyber_policy)",
      `Request failed: ${CYBER_POLICY_REFUSAL}`,
      `Request failed: ${CYBER_POLICY_REFUSAL} (code=cyber_policy)`,
      `Request failed: ${CYBER_POLICY_HOLD}`,
    ]) {
      expect(classifyProviderError(reason)).toEqual(CYBER_POLICY);
    }
  });

  test("the hold's own text is a content filter", () => {
    expect(classifyProviderTurn(errorTurn(CYBER_POLICY_HOLD))).toEqual(CYBER_POLICY);
    expect(classifyProviderError(CYBER_POLICY_HOLD)).toEqual(CYBER_POLICY);
  });

  test("an older build's refusal guard text is a content filter, wrapped or not", () => {
    for (const text of [CYBER_POLICY_SKIP, `Request failed: ${CYBER_POLICY_SKIP}`]) {
      expect(classifyProviderTurn(errorTurn(text))).toEqual(CYBER_POLICY);
      expect(classifyProviderError(text)).toEqual(CYBER_POLICY);
    }
  });

  test("the host's other words for the same refusal are a content filter, in any case", () => {
    for (const text of [
      "Trusted Access for Cyber is required for this request",
      "This content was FLAGGED FOR POSSIBLE CYBERSECURITY RISK.",
      "CYBER_POLICY",
    ]) {
      expect(classifyProviderError(text)).toEqual(CYBER_POLICY);
    }
  });
});

function cooldownHold(cause: string): string {
  return `The route is cooling; no request goes to openai/gpt-6.2-sol until 2026-12-19T17:00:00.000Z (${cause}).`;
}

function heldTurn(errorMessage: string): unknown {
  return { role: "assistant", stopReason: "error", errorMessage, heldByModelCallGuard: true };
}

describe("a reply a model-call guard of the host held", () => {
  test("is a provider error whatever filter its reason names", () => {
    for (const text of [
      cooldownHold(CYBER_POLICY_REFUSAL),
      cooldownHold(`${CYBER_POLICY_REFUSAL} (code=cyber_policy)`),
      cooldownHold("Refusal (csam): no"),
      CYBER_POLICY_REFUSAL,
      "Refusal (csam): no",
      "Provider finish_reason: content_filter",
    ]) {
      expect(classifyProviderTurn(heldTurn(text))).toEqual({ kind: "provider-error" });
    }
  });

  test("the same reply with no mark of the guard is the filter its text names", () => {
    expect(classifyProviderTurn(errorTurn(cooldownHold(CYBER_POLICY_REFUSAL)))).toEqual(
      CYBER_POLICY
    );
    for (const held of [false, "true", 1]) {
      expect(
        classifyProviderTurn({
          role: "assistant",
          stopReason: "error",
          errorMessage: CYBER_POLICY_REFUSAL,
          heldByModelCallGuard: held,
        })
      ).toEqual(CYBER_POLICY);
    }
  });
});

describe("a structured stop the provider sent", () => {
  test("a content_filter stop is a content filter with no text to read", () => {
    expect(
      classifyProviderTurn({ stopReason: "error", stopDetails: { type: "content_filter" } })
    ).toEqual({ kind: "content-filter" });
  });

  test("a refusal or sensitive stop carries its category", () => {
    expect(
      classifyProviderTurn({
        stopReason: "error",
        stopDetails: { type: "refusal", category: "csam", explanation: "no" },
      })
    ).toEqual({ kind: "content-filter", category: "csam" });
    expect(
      classifyProviderTurn({ stopReason: "error", stopDetails: { type: "sensitive" } })
    ).toEqual({ kind: "content-filter" });
  });
});

describe("a provider failure that is no refusal", () => {
  test("a rate limit, an overload and every other failure are a provider error", () => {
    for (const text of [
      "429 Too Many Requests",
      "529 Overloaded",
      "Provider error (status:503)",
      "socket hang up",
    ]) {
      expect(classifyProviderTurn(errorTurn(text))).toEqual({ kind: "provider-error" });
    }
    expect(classifyProviderTurn({ stopReason: "error" })).toEqual({ kind: "provider-error" });
    expect(classifyProviderError("my_cyber_policy_flag failed")).toEqual({
      kind: "provider-error",
    });
  });
});

describe("a turn no provider ended badly", () => {
  test("a stop reason that is not an error is clean, whatever text rides along", () => {
    expect(classifyProviderTurn({ role: "assistant", stopReason: "stop" })).toEqual({
      kind: "clean",
    });
    const aborted = { stopReason: "aborted", errorMessage: "Refusal (csam)" };
    expect(classifyProviderTurn(aborted)).toEqual({ kind: "clean" });
    expect(classifyProviderTurn({ role: "assistant" })).toEqual({ kind: "clean" });
  });

  test("a message that is not a readable object is clean", () => {
    expect(classifyProviderTurn(undefined)).toEqual({ kind: "clean" });
    expect(classifyProviderTurn(null)).toEqual({ kind: "clean" });
    expect(classifyProviderTurn("Refusal")).toEqual({ kind: "clean" });
  });
});

describe("an error text on its own", () => {
  const FILTERS: readonly [string, ProviderTurnOutcome][] = [
    ["Refusal", { kind: "content-filter" }],
    ["Refusal (csam): we cannot help with that", { kind: "content-filter", category: "csam" }],
    ["Refusal: we cannot help with that", { kind: "content-filter" }],
    ["Provider finish_reason: content_filter", { kind: "content-filter" }],
    ["incomplete: content_filter", { kind: "content-filter" }],
    [
      "Generation failed with finish reason: SAFETY",
      { kind: "content-filter", category: "SAFETY" },
    ],
    [
      "Generation failed with finish reason: IMAGE_SAFETY",
      { kind: "content-filter", category: "IMAGE_SAFETY" },
    ],
    ["Request blocked by Google (SAFETY): hate", { kind: "content-filter", category: "SAFETY" }],
    [
      "Generation was blocked by content filters (PROHIBITED)",
      { kind: "content-filter", category: "PROHIBITED" },
    ],
    [
      "Response filtered by Amazon Bedrock content filters (stop reason: guardrail).",
      { kind: "content-filter" },
    ],
    [
      "Response blocked by Amazon Bedrock guardrail (stop reason: guardrail).",
      { kind: "content-filter" },
    ],
  ];

  test("reads every provider's filter text as the turn's own message reads it", () => {
    for (const [text, outcome] of FILTERS) {
      expect(classifyProviderError(text)).toEqual(outcome);
      expect(classifyProviderTurn(errorTurn(text))).toEqual(outcome);
    }
  });

  test("reads a filter text the host wrapped as the reason it walked its chain for", () => {
    expect(classifyProviderError("Request failed: Refusal (cyber): Declined")).toEqual({
      kind: "content-filter",
      category: "cyber",
    });
    for (const [text, outcome] of FILTERS) {
      expect(classifyProviderError(`Request failed: ${text}`)).toEqual(outcome);
    }
  });

  test("reads a rate limit and an overload as a provider error, wrapped or not", () => {
    for (const text of ["429 Too Many Requests", "529 Overloaded"]) {
      expect(classifyProviderError(text)).toEqual({ kind: "provider-error" });
      expect(classifyProviderError(`Request failed: ${text}`)).toEqual({ kind: "provider-error" });
    }
  });

  test("reads anything else as a provider error, an empty text included", () => {
    expect(classifyProviderError("socket hang up")).toEqual({ kind: "provider-error" });
    expect(classifyProviderError("Generation failed with finish reason: OTHER")).toEqual({
      kind: "provider-error",
    });
    expect(
      classifyProviderError("Request failed: provider returned an error without details")
    ).toEqual({ kind: "provider-error" });
    expect(classifyProviderError("")).toEqual({ kind: "provider-error" });
  });
});

const REPETITIONS = 250;

const GROUPS = 21;
const PAIRS_PER_GROUP = 5;

const LINEAR_GROWTH_BOUND = 3;

function workOf(text: string): number {
  const started = performance.now();
  classifyProviderError(text);
  return performance.now() - started;
}

function groupedGrowth(
  once: string,
  twice: string
): { median: number; lowest: number; highest: number } {
  const ratios: number[] = [];
  for (let group = 0; group < GROUPS; group++) {
    let leastOnce = Infinity;
    let leastTwice = Infinity;
    for (let pair = 0; pair < PAIRS_PER_GROUP; pair++) {
      if ((group + pair) % 2 === 0) {
        leastOnce = Math.min(leastOnce, workOf(once));
        leastTwice = Math.min(leastTwice, workOf(twice));
      } else {
        leastTwice = Math.min(leastTwice, workOf(twice));
        leastOnce = Math.min(leastOnce, workOf(once));
      }
    }
    ratios.push(leastTwice / leastOnce);
  }
  ratios.sort((a, b) => a - b);
  return {
    median: ratios[(GROUPS - 1) / 2],
    lowest: ratios[0],
    highest: ratios[GROUPS - 1],
  };
}

describe("an error text a provider chose the length of", () => {
  test("classifies a long text that almost matches a Google filter in linear time", () => {
    for (const prefix of [
      "Request blocked by Google (",
      "Generation was blocked by content filters (",
    ]) {
      const once = prefix.repeat(REPETITIONS);
      const twice = prefix.repeat(2 * REPETITIONS);
      expect(classifyProviderError(once)).toEqual({ kind: "provider-error" });
      expect(classifyProviderError(twice)).toEqual({ kind: "provider-error" });

      const growth = groupedGrowth(once, twice);
      expect(
        { prefix, linear: growth.median < LINEAR_GROWTH_BOUND },
        `the classifier's work on ${2 * REPETITIONS} repetitions is a median ${growth.median.toFixed(2)} times its work on ${REPETITIONS} over ${GROUPS} groups of ${PAIRS_PER_GROUP} pairs of calls (from ${growth.lowest.toFixed(2)} to ${growth.highest.toFixed(2)})`
      ).toEqual({ prefix, linear: true });
    }
  });
});
