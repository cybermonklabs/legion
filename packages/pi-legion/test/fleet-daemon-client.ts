// The plugin's own daemon client (`createLegionDaemonClient`) as the live-proof drivers build it
// (gate-holder-driver.ts, daemon-client-driver.ts). Each driver runs in this checkout and in the
// root of the oldest plugin contract in the fleet, so this file runs there too:
// scripts/e2e/lib/old-plugin-root.sh copies it into that root beside them, and every script that
// copies a driver there copies this file with it.
import { createLegionDaemonClient, type LegionDaemonClient } from "@legion/pi-shared/daemon-client";
import pkg from "../package.json";

// The plugin's own contract: the `legion.daemonApiVersion` the manifest declares, as every root
// from before dispatch://INFRA-1569 does, else the number `daemonContract` counts for this
// checkout, whose manifest declares none. An older root has no such module, so it is loaded only
// where the manifest declares no number.
const manifest: { name: string; legion?: { daemonApiVersion?: number } } = pkg;
export const pluginContract: number =
  manifest.legion?.daemonApiVersion ??
  (await import("@legion/contracts/daemon-contract")).daemonContract(pkg, import.meta.dir);

/** The plugin's daemon client on `daemonUrl`, sending through `daemonFetch`. This checkout's
 * client takes its options (the plugin's contract and the fetch) as an object, and an older one
 * takes the fetch alone, so one value serves both: a fetch of its own, carrying those options as
 * its own fields, which each version reads its own way. */
export function fleetDaemonClient(
  daemonUrl: string,
  daemonFetch: typeof fetch
): LegionDaemonClient {
  const send = ((request: string | URL | Request, init?: RequestInit) =>
    daemonFetch(request, init)) as typeof fetch;
  const daemonOptions = Object.assign(send, { pluginContract, fetch: daemonFetch });
  return (createLegionDaemonClient as (url: string, options: unknown) => LegionDaemonClient)(
    daemonUrl,
    daemonOptions
  );
}
