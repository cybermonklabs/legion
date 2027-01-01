import type { Kind, ProxyConfig } from "../../../../skills/owner-proxy/scripts/lib/config.ts";
import { newEntry } from "../../../../skills/owner-proxy/scripts/lib/entry.ts";
import type { Ledger } from "../../../../skills/owner-proxy/scripts/lib/ledger.ts";

export async function appendDecideMeasurements(
  ledger: Ledger,
  config: ProxyConfig,
  kind: Kind,
  session: string,
  projects: readonly (string | undefined)[] = [undefined]
): Promise<void> {
  const at = new Date(Date.parse(config.changed_at) - 1000).toISOString();
  const common = { kind, at, session, actor: session };
  const measured = {
    ...common,
    type: "round",
    state: "met",
    owner_answers: config.shadow_minimum_answers[kind],
  };
  if (kind === "approvals" || kind === "questions") {
    await ledger.append(
      newEntry({
        ...measured,
        measurement: "historical",
        report: `dispatch://EXAMPLE-1/artifact/${kind}-historical-report@v1`,
      })
    );
  }
  for (const project of projects) {
    const report = `dispatch://${project ?? "EXAMPLE"}-1/artifact/${kind}-shadow-report@v1`;
    const round = await ledger.append(
      newEntry({ ...measured, measurement: "shadow", project, report })
    );
    await ledger.append(
      newEntry({
        ...common,
        type: "shadow_report",
        project,
        report,
        round_id: round.id,
        answered_at: at,
      })
    );
  }
}
