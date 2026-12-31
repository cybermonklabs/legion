import type { IssueTreeNode } from "@legion/contracts/dispatch-api-v2";
import type { DispatchClient } from "../dispatch-http";
import type { DispatchToolResult } from "./context";

function taskName(node: IssueTreeNode): string {
  return `${node.issue ?? ""} · ${node.block_id ?? node.id}`;
}

function planLines(
  nodes: readonly IssueTreeNode[],
  needs: ReadonlyMap<string, string[]>
): string[] {
  const names = new Map(
    nodes.filter((node) => node.kind === "block").map((node) => [node.id, taskName(node)])
  );
  return nodes.map((node) => {
    if (node.kind === "issue") {
      const { status = "" } = node.attributes;
      if (node.plan_start == null) {
        return `${node.id} [${status}] is closed: ${node.text}; its tasks hold no position`;
      }
      const done = node.plan_done == null ? "" : `; done at ${node.plan_done}`;
      return `${node.plan_start}. ${node.id} [${status}] starts: ${node.text}${done}`;
    }
    const at = node.plan_position == null ? "unscheduled" : `${node.plan_position}.`;
    const kind = node.supertag === "plan_task" ? "" : ` (${node.supertag})`;
    const cycle =
      node.plan_cycle == null || node.plan_cycle.length === 0
        ? ""
        : ` [cycle: ${node.plan_cycle.map((id) => names.get(id) ?? id).join(", ")}]`;
    const needed = (needs.get(node.id) ?? []).map((id) => names.get(id) ?? id);
    const after = needed.length === 0 ? "" : ` [needs ${needed.join(", ")}]`;
    return `${at} ${taskName(node)}${kind}${cycle}${after}: ${node.text}`;
  });
}

export async function planViewRead(
  client: DispatchClient,
  issueKey: string
): Promise<DispatchToolResult> {
  const nodes: IssueTreeNode[] = [];
  const needs = new Map<string, string[]>();
  let cursor: string | undefined;
  let pages = 0;
  do {
    const page = await client.issueTreeViewPage(issueKey, "plan", cursor);
    pages += 1;
    nodes.push(...page.nodes);
    for (const tuple of page.tuples) {
      if (tuple.kind !== "needs") continue;
      const previous = needs.get(tuple.from.id);
      if (previous === undefined) needs.set(tuple.from.id, [tuple.to.id]);
      else previous.push(tuple.to.id);
    }
    cursor = page.cursor ?? undefined;
  } while (cursor !== undefined);
  const tasks = nodes.filter((node) => node.supertag === "plan_task").length;
  const lines = [
    `Plan of ${issueKey} and the issues under it: ${tasks} task${tasks === 1 ? "" : "s"}, read in ${pages} page${pages === 1 ? "" : "s"}.`,
    "Each task follows the tasks it needs; the tasks of a cycle stand together.",
    ...planLines(nodes, needs),
  ];
  return { text: lines.join("\n"), details: { issue: issueKey, view: "plan", tasks, pages } };
}
