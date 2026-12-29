import { ArgsError, parseFlags } from "./args.ts";
import { answer, EXIT, type GraphCliDeps, usage } from "./cli-io.ts";
import { settleCommand } from "./cli-settle.ts";
import { readCommand, writeCommand } from "./cli-write.ts";
import { CoverageUnreadable, type PullRequest, reviewCoverage } from "./coverage.ts";

export { answer, EXIT, type GraphCliDeps, usage } from "./cli-io.ts";

const PR = /^([A-Za-z0-9_.-]+)\/([A-Za-z0-9_.-]+)#(\d+)$/;

async function coveredCommand(
  argv: string[],
  deps: GraphCliDeps,
  configPath: string | undefined
): Promise<number> {
  const named = PR.exec(parseFlags(argv, ["--pr"]).one("--pr") ?? "");
  if (named === null) return usage("--pr <owner>/<repo>#<n> is required");
  const pr: PullRequest = {
    owner: named[1] as string,
    repo: named[2] as string,
    number: Number(named[3]),
  };
  const config = await deps.readConfig(configPath);
  try {
    const coverage = await reviewCoverage(
      pr,
      {
        orgs: deps.orgs,
        teams: deps.teams,
        ownerGithub: config.ownerGithub,
        ownerEmail: config.ownerEmail,
        recordsProject: config.recordsProject,
        modeOf: deps.modeOf,
      },
      deps.gh,
      deps.dispatchGet
    );
    return answer({ ...coverage }, 0);
  } catch (error) {
    if (!(error instanceof CoverageUnreadable)) throw error;
    return answer({ result: "unknown", error: error.message }, EXIT.unknown as number);
  }
}

export async function main(argv: string[], deps: GraphCliDeps): Promise<number> {
  const configPath = argv[0] === "--config" ? argv[1] : undefined;
  const rest = argv[0] === "--config" ? argv.slice(2) : argv;
  const [command, ...flags] = rest;
  try {
    if (command === "read") return await readCommand(flags, deps);
    if (command === "write") return await writeCommand(flags, deps, false);
    if (command === "reverse") return await writeCommand(flags, deps, true);
    if (command === "settle-unknown") return await settleCommand(flags, deps);
    if (command === "covered") return await coveredCommand(flags, deps, configPath);
  } catch (error) {
    if (!(error instanceof ArgsError)) throw error;
    return usage(error.message);
  }
  return usage(`unknown subcommand ${command ?? ""}`);
}
