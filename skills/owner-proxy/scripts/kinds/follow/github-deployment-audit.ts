import { asObject } from "../../lib/json.ts";
import type { AgentGitHub, AuditRefusal } from "./github-agent.ts";

const actions = {
  approved: "workflows.approve_workflow_job",
  rejected: "workflows.reject_workflow_job",
};

type DecisionAudit = { at: string; receipt: string } | { refusal: AuditRefusal };

function searchSecond(time: number): string {
  return new Date(time * 1000).toISOString().replace(".000Z", "Z");
}

function auditTime(value: unknown): number | undefined {
  if (typeof value === "number" && Number.isSafeInteger(value)) return value;
  if (typeof value !== "string" || !/^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d{1,3})?Z$/.test(value))
    return;
  const at = Date.parse(value);
  if (Number.isFinite(at) && new Date(at).toISOString().startsWith(value.slice(0, 19))) return at;
}

export async function deploymentAudit(
  agent: AgentGitHub,
  run: number,
  review: { outcome: keyof typeof actions; reviewer: string },
  lower: string,
  upper: string
): Promise<DecisionAudit | undefined> {
  const start = Date.parse(lower);
  const end = Date.parse(upper);
  const action = actions[review.outcome];
  const from = searchSecond(Math.floor(start / 1000));
  const through = searchSecond(Math.ceil(end / 1000));
  const result = await agent.auditLog(
    new URLSearchParams({
      phrase: `repo:${agent.repository} action:${action} created:${from}..${through}`,
      per_page: "100",
    })
  );
  if (!result || "refusal" in result) return result;
  if (!Array.isArray(result.pages) || !result.pages.every(Array.isArray)) return;

  const reviewer = review.reviewer.toLowerCase();
  let match: { at: string; receipt: string } | undefined;
  for (const value of result.pages.flat()) {
    const row = asObject(value);
    if (!row) return;
    if (
      row.action !== action ||
      (row.workflow_run_id !== run && row.workflow_run_id !== String(run)) ||
      typeof row.actor !== "string" ||
      row.actor.toLowerCase() !== reviewer ||
      (row.repo !== undefined &&
        (typeof row.repo !== "string" || row.repo.toLowerCase() !== agent.repository))
    )
      continue;
    const at = auditTime(row["@timestamp"]);
    if (at === undefined) return;
    if (at < start || at > end) continue;
    if (match) return;
    const id = typeof row._document_id === "string" ? row._document_id : "";
    const receipt = id ? `${result.receipt}#${encodeURIComponent(id)}` : result.receipt;
    match = { at: new Date(at).toISOString(), receipt };
  }
  return match;
}
