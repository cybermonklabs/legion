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
  | "base"
  | "report";

export interface Problem {
  kind: ProblemKind;
  entry?: string;
  file?: string;
  message: string;
}

export function formatProblems(problems: Problem[]): string {
  return problems
    .map((problem) => {
      const where =
        problem.kind === "drift" || problem.kind === "inventory"
          ? `${problem.file ?? ""}${problem.entry ? ` (entry ${problem.entry})` : ""}: `
          : "";
      return `contracts:check: ${problem.kind}: ${where}${problem.message}`;
    })
    .join("\n");
}
