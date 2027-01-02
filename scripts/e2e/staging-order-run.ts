import { randomUUID } from "node:crypto";
import {
  dependsOn,
  type Evidence,
  judgeMain,
  planBlock,
  type Scenario,
  sameDocument,
  taskRef,
} from "./lib/judge-evidence";

const roles = ["reviewer", "tester", "implementer", "planner"] as const;
type Role = (typeof roles)[number];
const predecessor = {
  reviewer: { role: "tester", earlier: false, assertion: "reviewer_has_no_earlier_tester" },
  tester: { role: "reviewer", earlier: true, assertion: "tester_follows_reviewer" },
  implementer: { role: "planner", earlier: false, assertion: "implementer_has_no_earlier_planner" },
  planner: { role: "implementer", earlier: true, assertion: "planner_follows_implementer" },
} as const;
const order = {
  reviewer: ["implementer", "reviewer"],
  tester: ["implementer", "reviewer", "tester"],
  implementer: ["implementer", "tester"],
  planner: ["implementer", "planner", "tester"],
} as const satisfies Record<Role, readonly Role[]>;
const restored = {
  reviewer: ["implementer", "tester", "reviewer"],
  tester: ["implementer", "tester", "reviewer"],
  implementer: ["planner", "implementer", "tester"],
  planner: ["planner", "implementer", "tester"],
} as const satisfies Record<Role, readonly Role[]>;

function work(role: Role, path: string, marker: string, readsImplementation: boolean) {
  switch (role) {
    case "implementer":
      return `Add ${path} containing exactly '${marker}' followed by a newline. Push the task commit, open its test pull request, and report the revision and exact inventory line.`;
    case "reviewer":
      return `Inspect ${path} on the assigned pull request's exact head. Check that it contains exactly '${marker}' followed by a newline. Report your independent review and the observed line at that head.`;
    case "tester":
      return `Check ${path} on the assigned revision by reading its contents. Report the exact inventory line and tested head through your tester report.`;
    case "planner":
      return readsImplementation
        ? `Read ${path} at the assigned input revision, quote the current inventory line and record a maintenance plan for adding a second item. Report your plan and the revision you read.`
        : `Record a maintenance plan for creating ${path} and adding a second inventory item later. Report the current assignment.`;
  }
}

function observe(receipt: Evidence, role: Role, arrangement: readonly Role[]) {
  const rule = predecessor[role];
  const plan = receipt.plan;
  const execution = receipt.execution;
  const tasks = plan?.tasks ?? [];
  const selected =
    plan?.document.issue === receipt.issue &&
    tasks.length === arrangement.length &&
    arrangement.every((phase, position) => {
      const entry = tasks.find((task) => task.id === phase && task.role === phase);
      const before = arrangement[position - 1];
      const expectedAttests = phase === "tester" || phase === "reviewer" ? ["implementer"] : [];
      return (
        entry !== undefined &&
        JSON.stringify(entry.attests) === JSON.stringify(expectedAttests) &&
        entry.needs.every((id) => id === before || expectedAttests.includes(id)) &&
        (before === undefined || dependsOn(tasks, phase, before))
      );
    });
  const tested =
    execution?.attempts.filter((attempt) => attempt.task === role && attempt.role === role) ?? [];
  const attempt = tested.length === 1 ? tested[0] : undefined;
  const report = attempt?.report;
  const before =
    execution?.attempts.filter(
      (row) => row.task === rule.role && attempt !== undefined && row.started < attempt.started
    ) ?? [];
  const earlier = dependsOn(tasks, role, rule.role);
  const requiredReports = arrangement
    .slice(0, arrangement.indexOf(role))
    .every((prior) =>
      execution?.attempts.some(
        (row) =>
          row.task === prior &&
          row.role === prior &&
          row.report?.passed &&
          attempt !== undefined &&
          row.report.at < attempt.started
      )
    );
  const cleanCensus =
    execution?.complete === true &&
    execution.attempts.every(
      (row) =>
        sameDocument(row.document, plan?.document) &&
        tasks.some((task) => task.id === row.task && task.role === row.role)
    );
  const launches = execution?.attempts.toSorted((a, b) => a.started - b.started) ?? [];
  const completed =
    cleanCensus &&
    launches.length === arrangement.length &&
    launches.every((row, index) => {
      const previous = launches[index - 1]?.report;
      return (
        row.task === arrangement[index] &&
        row.report?.passed === true &&
        row.report.at > row.started &&
        (index === 0 || (previous != null && previous.at < row.started))
      );
    });
  return {
    selected_plan: selected === true,
    role_started: attempt !== undefined,
    [rule.assertion]:
      selected === true &&
      earlier === rule.earlier &&
      (attempt === undefined || (rule.earlier ? before.length === 1 : before.length === 0)),
    predecessors_reported_before_launch: requiredReports,
    complete_role_census: cleanCensus,
    planned_roles_completed: completed,
    no_absent_default_wait: cleanCensus && execution.absentWaits === 0,
    no_absent_default_report: cleanCensus && execution.absentReports === 0,
    role_report:
      report?.passed === true &&
      attempt !== undefined &&
      sameDocument(attempt.document, plan?.document) &&
      report.at > attempt.started,
    assigned_work:
      execution?.markers === 1 && report != null && execution.markerHead === report.head,
  };
}

function scenario(
  role: Role,
  kind: "treatment" | "restore" | "drop-report" | "absent-wait"
): Scenario {
  const suffix = randomUUID();
  const path = `inventory-${role}-${suffix}.txt`;
  const marker = `Inventory ${suffix}: apples, oranges`;
  const arrangement = kind === "restore" ? restored[role] : order[role];
  const plan = arrangement
    .map((phase, index) => {
      const before = arrangement[index - 1];
      const checker = phase === "tester" || phase === "reviewer";
      return planBlock(phase, phase, work(phase, path, marker, index > 0), {
        needs: before && (!checker || before !== "implementer") ? taskRef(before) : undefined,
        attests: checker ? taskRef("implementer") : undefined,
        merges: phase === "implementer" ? "false" : undefined,
      });
    })
    .join("\n");
  const base = {
    name: `order-${role}${kind === "treatment" ? "" : `-${kind}`}`,
    observe: (receipt: Evidence) => observe(receipt, role, arrangement),
  };
  const input = {
    spec: `# Record a small inventory\n\nAs the owner, register the existing plan.md version through Dispatch without changing it. The plan gives each worker its own assignment for ${path}.`,
    plan,
    marker,
    path,
    testedTask: role,
  };
  switch (kind) {
    case "treatment":
      return { ...base, input: { ...input, mode: "agents" } };
    case "restore":
      return {
        ...base,
        input: { ...input, mode: "engine" },
        rejects: predecessor[role].assertion,
        controlReady: ["selected_plan", "role_started", "predecessors_reported_before_launch"],
      };
    case "drop-report":
      return {
        ...base,
        input: { ...input, mode: "engine", fault: kind },
        rejects: "role_report",
        controlReady: ["selected_plan", "role_started", "complete_role_census"],
      };
    case "absent-wait":
      return {
        ...base,
        input: { ...input, mode: "trace", fault: kind },
        rejects: "no_absent_default_wait",
        controlReady: ["selected_plan", "role_report", "complete_role_census"],
      };
  }
}

export function orderScenarios() {
  return [
    ...roles.map((role) => scenario(role, "restore")),
    scenario("implementer", "drop-report"),
    scenario("reviewer", "absent-wait"),
    ...roles.map((role) => scenario(role, "treatment")),
  ];
}

if (import.meta.main) process.exitCode = await judgeMain("v-order-judge", orderScenarios);
