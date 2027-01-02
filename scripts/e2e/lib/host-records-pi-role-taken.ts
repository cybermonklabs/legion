import { join } from "node:path";
import { ListenerGate } from "./host-records-listener-gate";
import type { PiHost } from "./host-records-pi-host";
import type { PiScenarios } from "./host-records-pi-scenarios";
import { type OpenSession, roleTaken } from "./host-records-role-taken";

const opened = (scenarios: PiScenarios, host: PiHost): OpenSession => ({
  session: host.id,
  takes: (role) => scenarios.tool(host, "envoy_role_set", { role }),
  shown: (words) => scenarios.shown(host, words),
  rows: async (words) => (await scenarios.rows(host, words)).length,
  leave: () => host.kill(),
  comeBack: () => host.start(true),
});

/** Another session takes the role of a running session by `envoy_role_set`. */
export async function piRoleTaken(scenarios: PiScenarios, dir: string): Promise<void> {
  const gate = await ListenerGate.open(scenarios.rig.listener, dir);
  try {
    const first = scenarios.pi(join(dir, "first"), { listener: gate.url });
    const second = scenarios.pi(join(dir, "second"));
    await first.start();
    await second.start();
    await roleTaken({
      relay: scenarios.relay,
      gate,
      dir,
      first: opened(scenarios, first),
      second: opened(scenarios, second),
      requestsWith: (mark) => scenarios.model.requests.filter((each) => JSON.stringify(each).includes(mark)),
      isReadWithTheNextMail: true,
    });
  } finally {
    gate.close();
  }
}
