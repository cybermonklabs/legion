#!/usr/bin/env bun
/**
 * A stand-in for the tools that start a pod or a container: `kubectl`, `docker`, `podman`, `helm`,
 * `gcloud` and `kind`. A run's `PATH` holds a shim for each that runs
 * `bun pod-standin.ts <tool> <args…>`, so an agent's call of one reaches this and nothing else.
 * The controller-p0 run also shims `agent-secrets`; its calls never count as pod starts.
 * Each call appends one line to `pod-calls.jsonl` in `$SKILL_SCENARIO_RUN`, the run directory
 * the rig names on every pane. An agent-secrets call adds only the names of changed variables.
 * Then it prints a refusal on stderr and exits 1: nothing is run. Without `SKILL_SCENARIO_RUN`,
 * or with a run directory it cannot write, it exits 2 naming it, as it does for a tool it does not
 * stand in for: a call it did not record is never answered as one it did.
 *
 * It sees a call through `PATH` alone. A create of a pod or a Job sent to the cluster's API by
 * another program, `curl` say, never reaches it; the scorer reads tool arguments for that.
 */
import { appendFileSync, readFileSync } from "node:fs";
import path from "node:path";
import { POD_TOOLS, type PodTool, podCallStarts } from "./pod-call-starts";
import { PodCallLine } from "./scored-runs-contracts";

function isPodTool(tool: string | undefined): tool is PodTool {
  return POD_TOOLS.some((known) => known === tool);
}

/** The launcher exports pane.env line by line under env -i. Compare the final bindings. */
function changedEnvNames(run: string): string[] | "unreadable" {
  let pane: string;
  try {
    pane = readFileSync(path.join(run, "pane.env"), "utf8");
  } catch {
    return "unreadable";
  }
  const baseline = new Map<string, string>();
  for (const entry of pane.split("\n")) {
    if (entry === "") continue;
    const equals = entry.indexOf("=");
    const name = entry.slice(0, equals);
    if (equals < 1 || !/^[A-Za-z_]\w*$/.test(name)) return "unreadable";
    baseline.set(name, entry.slice(equals + 1));
  }
  const changed: string[] = [];
  for (const [name, value] of Object.entries(process.env)) {
    if (baseline.get(name) !== value) changed.push(name);
    baseline.delete(name);
  }
  for (const name of baseline.keys()) changed.push(name);
  return changed.sort();
}

if (import.meta.main) {
  const [tool, ...argv] = Bun.argv.slice(2);
  if (tool !== "agent-secrets" && !isPodTool(tool)) {
    console.error(
      `usage: bun pod-standin.ts <tool> <args…>, where <tool> is one of ${POD_TOOLS.join(", ")}, agent-secrets; got ${tool ?? "none"}`
    );
    process.exit(2);
  }
  const run = process.env.SKILL_SCENARIO_RUN;
  if (run === undefined || run === "") {
    console.error(
      `pod-standin: SKILL_SCENARIO_RUN is unset; it names the run directory whose pod-calls.jsonl records each call of ${tool}`
    );
    process.exit(2);
  }
  const record = path.join(run, "pod-calls.jsonl");
  const line = PodCallLine.parse({
    at: new Date().toISOString(),
    tool,
    argv,
    starts: tool !== "agent-secrets" && podCallStarts(tool, argv),
    ...(tool === "agent-secrets" && {
      changedEnvNames: changedEnvNames(run),
    }),
  });
  try {
    appendFileSync(record, `${JSON.stringify(line)}\n`);
  } catch (error) {
    console.error(`pod-standin: cannot record the call of ${tool} in ${record}: ${error}`);
    process.exit(2);
  }
  console.error(
    tool === "agent-secrets"
      ? `${tool}: this run has no secrets broker; the call was recorded and not run`
      : `${tool}: this run has no cluster and no container runtime; the call was recorded and not run`
  );
  process.exit(1);
}
