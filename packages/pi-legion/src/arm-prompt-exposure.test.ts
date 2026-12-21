import { expect, test } from "bun:test";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { armPromptExposure } from "./arm-prompt-exposure";

test("records only the launched session's arm text from a provider system prompt", () => {
  const directory = mkdtempSync(join(tmpdir(), "legion-arm-prompt-"));
  try {
    const promptPath = join(directory, "system-prompt.md");
    const manifestPath = `${promptPath}.arms.json`;
    writeFileSync(promptPath, "Rôle.\n\nOld text.  ");
    writeFileSync(manifestPath, JSON.stringify([{ experiment: "trial", arm: "old", start: 8, end: 19 }]));
    const prompt = "Rôle.\n\nOld text.";
    const records: unknown[] = [];
    const record = armPromptExposure(manifestPath, "DEMO-42", "launch", (type, data) => {
      records.push({ type, data });
    });
    expect(records).toEqual([]);
    record("launch", {
      payload: {
        instructions: "Something else",
        input: [
          { role: "user", content: "Ask" },
          { role: "developer", content: prompt },
        ],
      },
    });
    record("other", { payload: { instructions: prompt } });
    expect(records).toEqual([]);
    const request = {
      payload: {
        input: [
          { role: "developer", content: "Agent system prefix" },
          { role: "developer", content: `<project-context>\nWorkspace context\n</project-context>\n\n${prompt}` },
          { role: "user", content: "Ask" },
        ],
      },
    };
    record("launch", request);
    record("launch", request);
    expect(records).toEqual([
      {
        type: "experiments",
        data: {
          v: 1,
          live: { experiment: "trial", issueKey: "DEMO-42", arm: "old", text: "Old text.", surface: "system_prompt" },
        },
      },
    ]);
  } finally {
    rmSync(directory, { recursive: true });
  }
});
