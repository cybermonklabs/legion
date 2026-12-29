import { readFile } from "node:fs/promises";
import { join } from "node:path";
import { decisionHistoryLimits } from "./judge-linked-reads.ts";
import { type JudgeModelSession, judgeModel } from "./judge-model.ts";
import { type DecisionEvidence, evidenceList } from "./judge-reader-tools.ts";

export const DECISION_READER_INSTRUCTIONS = `Read skill://dispatch-decision-support and skill://using-dispatch and their references with decision_read_skill. Follow the Decision Support procedure for fresh readers without command execution. Use decision_identity for the owner, caller and evidence cutoff, decision_dispatch_read for Dispatch reads and search, and decision_architecture for dated repository principles. Follow artifact:// continuations with read. Use repository and project scope where there is no Dispatch issue. Return only the validated JSON list.`;

export async function runDecisionReader(options: Parameters<typeof judgeModel>[0], input: object) {
  const limits: string[] = [];
  let records: DecisionEvidence[] = [];
  let reader: JudgeModelSession | undefined;
  try {
    reader = judgeModel(options);
    const evidence = evidenceList(await reader.prompt(JSON.stringify(input)));
    const skills = (await readFile(join(options.directory, "skills.jsonl"), "utf8"))
      .trimEnd()
      .split("\n")
      .map((line) => JSON.parse(line) as { skill: string; path: string });
    if (
      !["dispatch-decision-support", "using-dispatch"].every((name) =>
        skills.some(({ skill, path }) => skill === name && path === "SKILL.md")
      )
    ) {
      throw new Error("The decision reader omitted a required installed skill");
    }
    records = evidence;
  } catch (error) {
    limits.push(`Decision support could not be read: ${String(error)}`);
  } finally {
    await reader?.close();
  }
  limits.push(...(await decisionHistoryLimits(options.directory)));
  return { records, limits };
}
