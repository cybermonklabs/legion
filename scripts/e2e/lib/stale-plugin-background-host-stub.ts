import { resolve } from "node:path";
import { plugin } from "bun";
import "../../../packages/pi-envoy/scripts/role-takeover/host-stub.ts";

const piEnvoy = resolve(import.meta.dir, "../../../packages/pi-envoy");

function installed(
  name: string
): () => Promise<{ exports: Record<string, unknown>; loader: "object" }> {
  return async () => {
    const real: Record<string, unknown> = await import(Bun.resolveSync(name, piEnvoy));
    return { exports: { ...real }, loader: "object" };
  };
}

plugin({
  name: "stale-plugin-background-host",
  setup(build) {
    build.module("@oh-my-pi/pi-utils", installed("@oh-my-pi/pi-utils"));
    build.module("@oh-my-pi/pi-tui", installed("@oh-my-pi/pi-tui"));
  },
});
