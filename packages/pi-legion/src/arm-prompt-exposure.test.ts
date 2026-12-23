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
const arm = { experiment: "trial", arm: "old", text: "Rôle.\n\nKeep $& and  spaces.\n" };
const binding = { claim: launch.claimToken, generation: launch.generation, issue: launch.issue };

function withManifest(
  check: (read: () => LaunchTrialPrompt | undefined) => void,
  { arms = [arm] as readonly unknown[], manifestBinding = binding, alternatePath = false } = {}
): void {
  const directory = mkdtempSync(join(tmpdir(), "legion-arm-prompt-"));
  try {
    const manifestPath = join(
      directory,
      `${alternatePath ? "other" : launch.claimToken}-system-prompt.md.arms.json`
    );
    writeFileSync(manifestPath, JSON.stringify({ ...manifestBinding, arms }));
    check(() => readLaunchTrialPrompt(manifestPath, join(directory, launch.claimToken), launch));
  } finally {
    rmSync(directory, { recursive: true });
  }
}

test("reads exact authenticated passages in manifest order without a prompt file", () => {
  withManifest(
    (read) => {
      expect(read()).toEqual({
        arms: [
          {
            v: 1,
            live: {
              experiment: "trial",
              arm: "old",
              issueKey: "DEMO-42",
              intendedText: "Rôle.\n\nKeep $& and  spaces.\n",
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
    { arms: [arm, { experiment: "other", arm: "new", text: "Second." }] }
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
}, 300_000);

test("rejects a correctly bound manifest at a different path", () => {
  withManifest((read) => expect(read()).toBeUndefined(), { alternatePath: true });
});

test.each([
  ["missing text", { experiment: "trial", arm: "old" }],
  ["non-string text", { ...arm, text: 17 }],
  ["invalid experiment", { ...arm, experiment: "two words" }],
  ["invalid arm", { ...arm, arm: "" }],
] as const)("rejects an arm with %s", (_case, invalidArm) => {
  withManifest((read) => expect(read).toThrow(), { arms: [invalidArm] });
}, 300_000);

test("preserves an authenticated arm with an explicit empty passage", () => {
  withManifest(
    (read) => {
      expect(read()).toEqual({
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
    { arms: [{ ...arm, arm: "remove", text: "" }] }
  );
});
