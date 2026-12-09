// What `bun run contracts:check` reports: each problem a check of the command finds, with the
// kind of rule it breaks, and the lines it prints for them.

export type ProblemKind =
  | "register"
  | "pin"
  | "graph"
  | "step"
  | "inventory"
  | "drift"
  | "tracking"
  | "header"
  | "cases"
  | "replay"
  | "base"
  | "report"
  | "copies";

// entry and file may be undefined as well as absent, so a module that builds a Problem compiles
// under exactOptionalPropertyTypes too: packages/test-fixtures's tsconfig.json sets it, and its
// src/contracts.test.ts imports steps.ts.
export interface Problem {
  kind: ProblemKind;
  entry?: string | undefined;
  file?: string | undefined;
  message: string;
}

export function formatProblems(problems: Problem[], prefix = "contracts:check: "): string {
  return problems
    .map((problem) => {
      let where = "";
      if (problem.kind === "drift" || problem.kind === "inventory") {
        where = problem.file ?? "";
        if (problem.entry) where += `${where ? " " : ""}(entry ${problem.entry})`;
        if (where) where += ": ";
      }
      return `${prefix}${problem.kind}: ${where}${problem.message}`;
    })
    .join("\n");
}
