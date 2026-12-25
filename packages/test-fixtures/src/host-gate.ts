import { beforeEach, describe as bunDescribe, test as bunTest } from "bun:test";
import { callerFile } from "./caller-file";
import { hostTool } from "./host-tools";

export interface HostGateNeeds {
  readonly programs?: readonly string[];
  readonly reason?: string;
  readonly never?: readonly string[];
}

export interface HostGate {
  readonly missing: boolean;
  readonly test: (
    name: string,
    fn: Parameters<typeof bunTest>[1],
    options?: Parameters<typeof bunTest>[2]
  ) => void;
  readonly describe: (name: string, fn: () => void) => void;
}

export function hostGate(needs: HostGateNeeds): HostGate {
  const never = (needs.never ?? []).filter((name) => hostTool(name) === null);
  const programs = (needs.programs ?? []).filter((name) => hostTool(name) === null);
  const reasons = [
    never.length === 0
      ? ""
      : `This host does not have: ${never.join(", ")}, which these tests never skip for.`,
    programs.length === 0 ? "" : `This host does not have: ${programs.join(", ")}.`,
    needs.reason ?? "",
  ].filter((reason) => reason !== "");
  const file = callerFile(new Error().stack, import.meta.path);
  const where = file === undefined ? "in this file" : `in ${file}`;
  const fails =
    never.length > 0 || (reasons.length > 0 && process.env["GITHUB_ACTIONS"] === "true");
  const skips = reasons.length > 0 && !fails;
  const failure =
    `This test cannot run on this host. ${reasons.join(" ")} ` +
    (never.length > 0
      ? "It fails rather than skips."
      : "Under GITHUB_ACTIONS a test this machine cannot run fails, never skips.");
  if (skips) {
    console.warn(
      `Skipped the tests ${where}. ${reasons.join(" ")} Install what is missing and run the tests again.`
    );
  }
  return {
    missing: reasons.length > 0,
    test: (name, fn, options) => {
      if (skips) bunTest.skip(name, fn, options);
      else if (fails)
        bunTest(
          name,
          () => {
            throw new Error(failure);
          },
          options
        );
      else bunTest(name, fn, options);
    },
    describe: (name, fn) => {
      if (skips) bunDescribe.skip(name, fn);
      else if (fails)
        bunDescribe(name, () => {
          beforeEach(() => {
            throw new Error(failure);
          });
          fn();
        });
      else bunDescribe(name, fn);
    },
  };
}
