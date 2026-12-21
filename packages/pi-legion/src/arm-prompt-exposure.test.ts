import { expect, test } from "bun:test";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { type LaunchTrialPrompt, readLaunchTrialPrompt } from "./arm-prompt-exposure";

const launch = {
  claimToken: "legion-omp-demo-42-implementer",
  generation: 1,
  sessionID: "launch",
  issue: "DEMO-42",
};
const span = { experiment: "trial", arm: "old", start: 8, end: 17 };
const binding = { claim: launch.claimToken, generation: launch.generation, issue: launch.issue };

function withManifest(
  check: (read: () => LaunchTrialPrompt | undefined) => void,
  {
    prompt = "Rôle.\n\nOld text.",
    spans = [span],
    manifestBinding = binding,
    alternatePath = false,
  } = {}
): void {
  const directory = mkdtempSync(join(tmpdir(), "legion-arm-prompt-"));
  try {
    const promptPath = join(directory, `${launch.claimToken}-system-prompt.md`);
    const manifestPath = alternatePath
      ? join(directory, "other-system-prompt.md.arms.json")
      : `${promptPath}.arms.json`;
    writeFileSync(promptPath, prompt);
    writeFileSync(manifestPath, JSON.stringify({ ...manifestBinding, spans }));
    check(() => readLaunchTrialPrompt(manifestPath, join(directory, launch.claimToken), launch));
  } finally {
    rmSync(directory, { recursive: true });
  }
}

test("reads trial passages at byte offsets and keeps ordinary text between them", () => {
  withManifest(
    (read) => {
      expect(read()).toEqual({
        prompt: "Rôle.\n\nOld text.\n\nKeep.\n\nSecond.",
        ordinaryPrompt: "Rôle.\n\nKeep.",
        arms: [
          {
            v: 1,
            live: {
              experiment: "trial",
              arm: "old",
              issueKey: "DEMO-42",
              intendedText: "Old text.",
              surface: "system_prompt",
            },
          },
          {
            v: 1,
            live: {
              experiment: "other",
              arm: "new",
              issueKey: "DEMO-42",
              intendedText: "Second.",
              surface: "system_prompt",
            },
          },
        ],
      });
    },
    {
      prompt: "Rôle.\n\nOld text.\n\nKeep.\n\nSecond.",
      spans: [span, { experiment: "other", arm: "new", start: 26, end: 33 }],
    }
  );
});

test.each([
  ["claim", { claim: "legion-omp-demo-42-reviewer" }],
  ["generation", { generation: 2 }],
  ["issue", { issue: "DEMO-43" }],
] as const)("rejects the wrong manifest %s at the authenticated path", (_field, override) => {
  withManifest((read) => expect(read()).toBeUndefined(), {
    manifestBinding: { ...binding, ...override },
  });
});

test("rejects a correctly bound manifest at a different path", () => {
  withManifest((read) => expect(read()).toBeUndefined(), { alternatePath: true });
});

test.each([
  ["negative", -1, 17],
  ["fractional", 8.5, 17],
  ["reversed", 9, 8],
  ["past the prompt", 8, 18],
] as const)("rejects %s span offsets", (_case, start, end) => {
  withManifest((read) => expect(read).toThrow("invalid system prompt arm span"), {
    spans: [{ ...span, start, end }],
  });
});

test("preserves an authenticated arm with an explicit empty passage", () => {
  withManifest(
    (read) => {
      expect(read()).toMatchObject({
        prompt: "Rôle.",
        arms: [
          {
            v: 1,
            live: {
              experiment: "trial",
              arm: "remove",
              issueKey: "DEMO-42",
              intendedText: "",
              surface: "system_prompt",
            },
          },
        ],
      });
    },
    { prompt: "Rôle.", spans: [{ ...span, arm: "remove", start: 6, end: 6 }] }
  );
});
