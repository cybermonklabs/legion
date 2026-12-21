import { expect, test } from "bun:test";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import {
  armPromptExposure,
  readLaunchTrialPrompt,
  type RecordArmPrompt,
} from "./arm-prompt-exposure";

function withRecorder(run: (record: RecordArmPrompt, records: unknown[]) => void) {
  const directory = mkdtempSync(join(tmpdir(), "legion-arm-prompt-"));
  try {
    const claimToken = "legion-omp-demo-42-implementer";
    const promptPath = join(directory, `${claimToken}-system-prompt.md`);
    const launch = { claimToken, generation: 1, sessionID: "launch", issue: "DEMO-42" };
    const manifestPath = `${promptPath}.arms.json`;
    writeFileSync(promptPath, "Rôle.\n\nOld text.  ");
    writeFileSync(
      manifestPath,
      JSON.stringify({
        claim: claimToken,
        generation: 1,
        issue: launch.issue,
        spans: [{ experiment: "trial", arm: "old", start: 8, end: 19 }],
      })
    );
    const records: unknown[] = [];
    const trial = readLaunchTrialPrompt(manifestPath, join(directory, claimToken), launch);
    if (!trial) throw new Error("the authenticated fixture must bind its recorder");
    const record = armPromptExposure(trial, launch.sessionID, (type, data) => {
      records.push({ type, data });
    });
    run(record, records);
  } finally {
    rmSync(directory, { recursive: true });
  }
}

const prompt = "Rôle.\n\nOld text.";
const matchingRequest = {
  payload: {
    input: [
      { role: "developer", content: "Agent system prefix" },
      {
        role: "developer",
        content: `<project-context>\nWorkspace context\n</project-context>\n\n${prompt}`,
      },
      { role: "user", content: "Ask" },
    ],
  },
};
const intendedRecord = {
  type: "experiments",
  data: {
    v: 1,
    live: {
      experiment: "trial",
      issueKey: "DEMO-42",
      arm: "old",
      intendedText: "Old text.",
      surface: "system_prompt",
    },
  },
};

test("records the intended arm text once without claiming delivery", () => {
  withRecorder((record, records) => {
    expect(records).toEqual([]);
    record("launch", matchingRequest);
    record("launch", matchingRequest);
    expect(records).toEqual([intendedRecord]);
  });
});

test("a switched session cannot record or consume the launch session's arm", () => {
  withRecorder((record, records) => {
    record("switched", matchingRequest);
    expect(records).toEqual([]);
    record("launch", matchingRequest);
    expect(records).toEqual([intendedRecord]);
  });
});

test("a mismatched request leaves the recorder ready for a matching retry", () => {
  withRecorder((record, records) => {
    record("launch", {
      payload: {
        instructions: "Rôle.\n\nNew text.",
        input: [
          { role: "user", content: prompt },
          { role: "developer", content: prompt },
        ],
      },
    });
    expect(records).toEqual([]);
    record("launch", matchingRequest);
    expect(records).toEqual([intendedRecord]);
  });
});
