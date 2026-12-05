// The census of the carry rules the extension declares at load (`declareCarryRules`): one rule Oh
// My Pi accepts for each custom type the extension writes, and a load that changes nothing else on
// a host without `registerCarryRule`, as every Oh My Pi build before the resume record is. Its
// `describe` is "envoy OMP extension", the one `envoy.test.ts` uses, and it shares that file's
// harness (`../test/extension-harness`).
import { describe, expect, test } from "bun:test";
import { HANDLED_ATTEMPT_ENTRY } from "@legion/pi-shared/dispatch-user-turn";
import { ENVOY_MESSAGE } from "@legion/pi-shared/envoy-notice";
import { resetEnvoyPluginInterfaceForTests } from "@legion/pi-shared/interface";
import {
  type CarryRuleCall,
  carryCensusFindings,
  carryRuleRecorder,
  type HostCall,
  recordingHost,
} from "@legion/pi-shared/test/carry-census";
import { CARD_DELIVERED_ENTRY } from "../src/card-age";
import { COMMAND_RECEIPT_ENTRY } from "../src/dispatch-command-receipts";
import { resetEnvoySessionsForTests } from "../src/envoy-session";
import {
  CONSUMER_STATE_ENTRY,
  REPLAY_DELIVERED_ENTRY,
  REPLAY_NOTICE_ENTRY,
  REPLAY_STATE_ENTRY,
} from "../src/missed-messages";
import { ANSWERS_SENT_ENTRY } from "../src/session-answers-context";
import { createPi, useExtensionHarness } from "../test/extension-harness";
import { ADVISOR_GATE_ENTRY_TYPE, ADVISOR_GATE_RECORD_ENTRY_TYPE } from "./askgate/askgate-core";
import type * as EnvoyEntry from "./envoy";

useExtensionHarness();

/** The extension's module of its own for `query`, typed as the entry it loads. The import cannot
 *  be static: the entry loads after the harness's stand-ins for its host modules, each query is an
 *  instance of its own, and TypeScript resolves no specifier that carries a query. */
async function envoyEntry(query: string): Promise<typeof EnvoyEntry> {
  const specifier = `./envoy.ts?${query}`;
  return (await import(specifier)) as typeof EnvoyEntry;
}

describe("envoy OMP extension", () => {
  test("declares at load one carry rule Oh My Pi accepts for each custom type it writes", async () => {
    const entry = await envoyEntry("carry-rules-census");
    // Every custom type the extension writes, by the constant its writer names it with: the
    // `pi.appendEntry` records and the `pi.sendMessage` cards and notices.
    const written = [
      entry.ROLE_CLAIM_ENTRY,
      entry.LEGION_MANAGED_ENTRY,
      entry.ASK_REMINDER_MESSAGE,
      ENVOY_MESSAGE,
      HANDLED_ATTEMPT_ENTRY,
      COMMAND_RECEIPT_ENTRY,
      CARD_DELIVERED_ENTRY,
      REPLAY_DELIVERED_ENTRY,
      REPLAY_STATE_ENTRY,
      REPLAY_NOTICE_ENTRY,
      CONSUMER_STATE_ENTRY,
      ANSWERS_SENT_ENTRY,
      ADVISOR_GATE_ENTRY_TYPE,
      ADVISOR_GATE_RECORD_ENTRY_TYPE,
    ];
    const calls: CarryRuleCall[] = [];
    const fixture = createPi();
    const loading = entry.default({ ...fixture.pi, registerCarryRule: carryRuleRecorder(calls) });
    // Declared before the factory's first wait, so no hook of the extension runs ahead of them.
    const declaredAtLoad = calls.length;
    await loading;

    expect(declaredAtLoad).toBe(calls.length);
    expect(carryCensusFindings(calls, written)).toEqual([]);
  });

  test("loads on a host with no registerCarryRule as on one with it", async () => {
    const load = async (query: string, carry: boolean): Promise<HostCall[]> => {
      // A row's own reset, for this row's second instance: the first published the interface.
      resetEnvoyPluginInterfaceForTests();
      resetEnvoySessionsForTests();
      const entry = await envoyEntry(query);
      const fixture = createPi();
      const hostCalls: HostCall[] = [];
      const host = carry ? { ...fixture.pi, registerCarryRule: carryRuleRecorder([]) } : fixture.pi;
      await entry.default(recordingHost(host, hostCalls));
      return hostCalls;
    };

    const withRules = await load("carry-rules-host-with", true);
    const without = await load("carry-rules-host-without", false);

    expect(withRules.length).toBeGreaterThan(0);
    expect(without).toEqual(withRules);
  });
});
