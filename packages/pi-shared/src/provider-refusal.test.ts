import { describe, expect, test } from "bun:test";
import {
  classifyProviderError,
  classifyProviderTurn,
  type ProviderTurnOutcome,
} from "./provider-refusal";

/** A turn that ended on a provider error, as `agent_end` hands its last assistant message. */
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
    // The Google adapter appends the provider's own detail to its blocked text
    // (`google-shared.ts:809-815` at the pinned tag), so only the reason Google names classes it.
    expect(
      classifyProviderTurn(
        errorTurn("Request blocked by Google (SAFETY): flagged for possible cybersecurity risk")
      )
    ).toEqual({ kind: "content-filter", category: "SAFETY" });
    expect(
      classifyProviderTurn(errorTurn("Generation failed with finish reason: SAFETY (cyber_policy)"))
    ).toEqual({ kind: "content-filter", category: "SAFETY" });
    // A finish reason outside the filter set is Google's text and no filter, whatever it names.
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

/** OpenAI's `cyber_policy` refusal as Oh My Pi writes it into the message (the `errorMessage` of
 * LINUX-2216 entry `e0ac4216`, LINUX-2224's subagent entry `e3ce1bc3` and LINUX-1961 entry
 * `50f3686d`, one text in all three; dispatch://LINUX-2309/artifact/refused-turns-md, part 2). */
const CYBER_POLICY_REFUSAL =
  "cyber_policy: This content was flagged for possible cybersecurity risk. If this seems wrong, try rephrasing your request. Otherwise, confirm that the access_programs.cyber parameter is set to the appropriate tier, and note that some cybersecurity requests are still limited, even when Daybreak is on.";
/** The error of a call the hold of an older build held (`cyberPolicyHoldMessage`,
 * `packages/coding-agent/src/session/cyber-policy-closure.ts:13-18` at Oh My Pi `7d9fff6d`); the
 * pinned build has no hold. */
const CYBER_POLICY_HOLD =
  "OpenAI refused content of this session (cyber_policy); no request goes to openai/gpt-6.2-sol or another OpenAI route until the root session's next input from outside it.";
const CYBER_POLICY: ProviderTurnOutcome = { kind: "content-filter", category: "cyber_policy" };
/** The error the refusal guard of builds `v18.18.6-sami.20261215-204018` to `…20261218-162745`
 * gave a call it skipped after a refusal (`refusalScopeMessage`,
 * `packages/coding-agent/src/session/refusal-scope.ts:90-95` at v18.18.6-sami.20261215-204018);
 * the pinned build has no such guard, and its refusal walk skips a route without a call. */
const CYBER_POLICY_SKIP =
  "OpenAI refused this operation's content (cyber_policy); it is not sent to openai/gpt-6.2-sol or another OpenAI route.";

describe("OpenAI's cyber_policy texts", () => {
  test("OpenAI's cyber_policy refusal is a content filter", () => {
    // `finalize` may add the code after the text (`packages/ai/src/error/finalize.ts:98-102` at
    // the pinned tag).
    for (const text of [CYBER_POLICY_REFUSAL, `${CYBER_POLICY_REFUSAL} (code=cyber_policy)`]) {
      expect(classifyProviderTurn(errorTurn(text))).toEqual(CYBER_POLICY);
      expect(classifyProviderError(text)).toEqual(CYBER_POLICY);
    }
  });

  test("the host's cyber_policy reasons are a content filter, wrapped or not", () => {
    // The reason of the switch an older build, Oh My Pi `7d9fff6d`, made before a call on a held
    // route (`session/turn-recovery.ts:2630-2642` there), and of the walk after a refused call
    // (`Request failed: <errorMessage>`, `:3241` there and `:3832` at
    // v18.18.6-sami.20261215-204018), or after that older build's held call.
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
    // The host's own pattern (`packages/ai/src/error/flags.ts:268` at Oh My Pi `7d9fff6d`).
    for (const text of [
      "Trusted Access for Cyber is required for this request",
      "This content was FLAGGED FOR POSSIBLE CYBERSECURITY RISK.",
      "CYBER_POLICY",
    ]) {
      expect(classifyProviderError(text)).toEqual(CYBER_POLICY);
    }
  });
});

/** The error of a call the host's cooldown guard held, its cause naming the refusal the route
 * cools for (`modelCooldownHoldMessage`,
 * `packages/coding-agent/src/session/model-cooldown-guard.ts:5-10` at the pinned tag). */
function cooldownHold(cause: string): string {
  return `The route is cooling; no request goes to openai/gpt-6.2-sol until 2026-12-19T17:00:00.000Z (${cause}).`;
}

/** A turn a model-call guard of the host held: the host sent no request, so no provider ended it
 * (`AssistantMessage.heldByModelCallGuard`, `packages/ai/src/types.ts:1605-1613` at the pinned
 * tag). */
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
    // The control: the mark, not the text, is what reads the reply as held.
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
  // The step-down exists for a model that refuses the prompt. A busy model answers the same prompt
  // a minute later, so a rate limit and an overload stay provider errors.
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
    // A word that only contains `cyber_policy` is no cyber_policy refusal.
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
  /** Every filter text the module matches, and the outcome it reads as. */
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
      // The one list of patterns: the two exports answer the same text the same way.
      expect(classifyProviderTurn(errorTurn(text))).toEqual(outcome);
    }
  });

  test("reads a filter text the host wrapped as the reason it walked its chain for", () => {
    // What `retry_fallback_applied` carried in the live pane proof of INFRA-956 R1.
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

/** The shorter text is small enough that rescanning to the end from each prefix still fails
 * at the assertion, not the command's guard. At 16,000 repetitions one such call took 12.3 s
 * (see `GOOGLE_FINISH_REASON` in `provider-refusal.ts`). */
const REPETITIONS = 250;

/** How many groups of calls the row times, and how many pairs of calls each group holds. A pair
 * calls the classifier on the two texts back to back, the shorter text first in one pair and
 * second in the next. A group gives the ratio of the two texts' least times within it. The count
 * of groups is odd, so the median is one group's ratio. */
const GROUPS = 21;
const PAIRS_PER_GROUP = 5;

/** Doubling the text takes about twice the work for a linear scan and about four times the
 * work when each prefix starts a scan to the end. The bound falls between them. */
const LINEAR_GROWTH_BOUND = 3;

/** The real time one call of the classifier on `text` takes, in milliseconds. */
function workOf(text: string): number {
  const started = performance.now();
  classifyProviderError(text);
  return performance.now() - started;
}

/** The median, over `GROUPS` groups of `PAIRS_PER_GROUP` pairs of calls timed back to back, of
 * the classifier's least time on `twice` in the group divided by its least time on `once` in the
 * group, with the lowest and highest of those ratios. */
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
  /** The text a provider error carries is the provider's own, and nothing bounds its length: the
   * host hands `message.errorMessage` through as it arrived, and the fallback reason is that text
   * behind `Request failed: `. A gateway that answers an error with its own page makes it long,
   * so every pattern this module runs must stay linear in that length. CodeQL reported the two
   * Google patterns as polynomial (`js/polynomial-redos`, two high alerts) at the head before the
   * patterns were bounded, and reports neither since.
   *
   * The row compares the classifier's own work on a text and one twice as long, not its time
   * against a deadline. It times the two texts in groups of pairs of calls, back to back, and
   * reads the median, over the groups, of the ratio of each text's least time in its group. The
   * host runs a call at one of two speeds, the slower about twice as slow, and moves between them
   * while the row runs, so the two texts' least times over the whole row can come from different
   * speeds: under load, the least of 50 calls on each text read up to 3.52 times with the bounded
   * patterns, past the bound. A group is short, so its calls share one speed. Within it, the
   * least time leaves out a call the host stopped to run another process or the collector, and a
   * broken classifier's long calls are stopped often. The median then leaves out a group whose
   * calls did not share a speed.
   *
   * Measured under the calibrated load on Bun 1.4.4, in Jobs of the cluster's builds namespace (two
   * CPUs and 8 GiB, gVisor), going from 250 to 500 repetitions: with the bounded patterns the
   * median read 2.00 to 2.05 in 300 fresh processes of one pod (infra-6555-gpgood2), whose short
   * texts ran at the fast speed in about a third of them (0.052 ms and 0.059 ms at their tenth
   * percentile) and where the least of 50 calls read 3.12, 3.43 and 3.49, each with the short
   * text at the fast speed and the long one at the slow. With both Google patterns unbounded
   * (`[^)]*`), it read at least 4.35 in 300 (infra-6555-gpbroken1 to -gpbroken6), and the row
   * failed 300 of 300 runs with a median of at least 4.04 (infra-6555-prrb1 to -prrb6). */

  test("classifies a long text that almost matches a Google filter in linear time", () => {
    for (const prefix of [
      "Request blocked by Google (",
      "Generation was blocked by content filters (",
    ]) {
      const once = prefix.repeat(REPETITIONS);
      const twice = prefix.repeat(2 * REPETITIONS);
      // Compile the patterns and flatten both strings before any timed call.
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
