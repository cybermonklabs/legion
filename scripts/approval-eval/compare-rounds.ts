import { parseArgs } from "node:util";
import { type MeasuredRound, pairRoundReports } from "./round-report";

interface Publication {
  key: string;
  measured: MeasuredRound[];
  principles: string | null;
}

export function comparePublications(
  previous: Publication,
  current: Publication,
  principles: Publication
) {
  const all = [previous, current, principles];
  if (
    new Set(all.map(({ key }) => key)).size !== all.length ||
    all.some(
      ({ key, measured }) =>
        !/^INFRA\/owner-proxy-round-[a-f0-9]{24}$/.test(key) ||
        measured.length !== 2 ||
        measured.some((row) => row.platformRun !== key)
    )
  ) {
    throw new Error(
      "Use three different verified round registration receipts from the INFRA evaluation platform"
    );
  }
  const kinds = ["approvals", "questions"] as const;
  return kinds.map((kind) => {
    const older = previous.measured.find((row) => row.round.kind === kind);
    const candidate = current.measured.find((row) => row.round.kind === kind);
    const changed = principles.measured.find((row) => row.round.kind === kind);
    if (
      !older ||
      !candidate ||
      !changed ||
      previous.principles !== current.principles ||
      !principles.principles ||
      principles.principles === current.principles ||
      candidate.revision !== changed.revision
    )
      throw new Error(`Missing the ${kind} candidate, previous or principles-only arm`);
    return {
      ...pairRoundReports(older, candidate),
      principlesOnly: pairRoundReports(candidate, {
        ...changed,
        revision: `${changed.revision}+${principles.principles}`,
      }).current,
    };
  });
}

if (import.meta.main) {
  try {
    const { values } = parseArgs({
      args: Bun.argv.slice(2),
      options: {
        previous: { type: "string" },
        current: { type: "string" },
        principles: { type: "string" },
      },
    });
    if (!values.previous || !values.current || !values.principles) {
      throw new Error(
        "Use --previous <registration receipt> --current <registration receipt> --principles <registration receipt>"
      );
    }
    const previous = await Bun.file(values.previous).json();
    const current = await Bun.file(values.current).json();
    const principles = await Bun.file(values.principles).json();
    console.log(JSON.stringify(comparePublications(previous, current, principles), null, 2));
  } catch (error) {
    console.error(String(error));
    process.exitCode = 2;
  }
}
