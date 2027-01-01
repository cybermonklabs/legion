import { writeFile } from "node:fs/promises";
import { parseArgs } from "node:util";
import { newEntry } from "../../skills/owner-proxy/scripts/lib/entry.ts";
import { type MeasuredRound, makeRoundReceipt, pairRoundReports } from "./round-report";

interface Publication {
  key: string;
  measured: MeasuredRound[];
}

export function comparePublications(previous: Publication, current: Publication) {
  const all = [previous, current];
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
      "Use two different verified round registration receipts from the INFRA evaluation platform"
    );
  }
  const kinds = ["approvals", "questions"] as const;
  return kinds.map((kind) => {
    const older = previous.measured.find((row) => row.round.kind === kind);
    const candidate = current.measured.find((row) => row.round.kind === kind);
    if (!older || !candidate) throw new Error(`Missing a registered ${kind} score`);
    return pairRoundReports(older, candidate);
  });
}

if (import.meta.main) {
  try {
    const { values } = parseArgs({
      args: Bun.argv.slice(2),
      options: {
        previous: { type: "string" },
        current: { type: "string" },
        "receipt-file": { type: "string" },
        session: { type: "string" },
        actor: { type: "string" },
        "config-at": { type: "string" },
      },
    });
    if (!values.previous || !values.current) {
      throw new Error("Use --previous <registration receipt> --current <registration receipt>");
    }
    const previous = await Bun.file(values.previous).json();
    const current = await Bun.file(values.current).json();
    const comparison = comparePublications(previous, current);
    if (values["receipt-file"]) {
      const { session, actor } = values;
      if (!session || !actor) throw new Error("A receipt file needs --session and --actor");
      const receipts = (current as Publication).measured.map((measured) => {
        const writer = newEntry({ type: "round", kind: measured.round.kind, session, actor });
        const configAt = values["config-at"];
        return makeRoundReceipt(measured, {
          ...writer,
          ...(configAt !== undefined && { config_at: configAt }),
        });
      });
      await writeFile(values["receipt-file"], JSON.stringify(receipts, null, 2), {
        mode: 0o600,
        flag: "wx",
      });
    }
    console.log(JSON.stringify(comparison, null, 2));
  } catch (error) {
    console.error(String(error));
    process.exitCode = 2;
  }
}
