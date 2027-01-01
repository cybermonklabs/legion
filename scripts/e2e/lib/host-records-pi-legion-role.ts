import { randomUUID } from "node:crypto";
import { join } from "node:path";
import { ListenerGate } from "./host-records-listener-gate";
import type { PiScenarios } from "./host-records-pi-scenarios";
import { legionRoleStays } from "./host-records-role-moves";

const LEGION = "scripts/e2e/lib/host-records-pi-legion-role-extension.ts";

/** An agent that got its role by the way of Legion's plugin asks for a second one. */
export async function piLegionRoleStays(scenarios: PiScenarios, dir: string): Promise<void> {
  const given = `legion-host-records-${randomUUID().slice(0, 8)}-implementer`;
  const gate = await ListenerGate.open(scenarios.rig.listener, dir);
  try {
    const host = scenarios.pi(dir, { listener: gate.url, environment: { HOST_RECORDS_LEGION_ROLE: given } });
    host.extensionsBefore = [join(scenarios.rig.root, LEGION)];
    await host.start();
    await legionRoleStays(
      {
        relay: scenarios.relay,
        gate,
        session: host.id,
        dir: host.dir,
        takes: (role) => scenarios.tool(host, "envoy_role_set", { role }),
        shown: (words) => scenarios.shown(host, words),
        rows: async (words) => (await scenarios.rows(host, words)).length,
        requests: () => scenarios.model.requests,
        leave: () => host.kill(),
        comeBack: () => host.start(true),
      },
      given
    );
  } finally {
    gate.close();
  }
}
