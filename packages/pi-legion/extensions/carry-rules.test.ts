// The census of the carry rules the Legion entry declares at load (`declareCarryRules`): one rule
// Oh My Pi accepts for each custom type the entry writes, and a load that changes nothing else on a
// host without `registerCarryRule`, as every Oh My Pi build before the resume record is.
import { beforeAll, describe, expect, mock, test } from "bun:test";
import { PHASE_REMINDER_MESSAGE } from "@legion/pi-shared/phase-reminder";
import { PHASE_STALL_ENTRY } from "@legion/pi-shared/phase-stall";
import type { PiApi } from "@legion/pi-shared/pi-types";
import {
  type CarryRuleCall,
  carryCensusFindings,
  carryRuleRecorder,
  type HostCall,
  recordingHost,
} from "@legion/pi-shared/test/carry-census";
import { hostAgentRegistryMock } from "@legion/pi-shared/test/host-registry";
import { STALL_RESTART_MESSAGE } from "../src/stall-abort";
import { STALL_WATCH_ENTRY } from "../src/stall-evidence";
import { WATCHED_WORKFLOWS_NOTICE } from "../src/watched-workflows";
import { WORKSPACE_RECREATED_MESSAGE } from "../src/workspace-recreated";
import type legionEntryDefault from "./legion";

mock.module("@oh-my-pi/pi-coding-agent", () => ({
  copyToClipboard: async () => undefined,
  ...hostAgentRegistryMock,
}));

/** The entry, loaded in the `beforeAll` below: it imports Oh My Pi's host module, which must be
 *  mocked first, so the import cannot be a static one. */
let legionExtension: typeof legionEntryDefault;

beforeAll(async () => {
  legionExtension = (await import("./legion.ts?carry-rules")).default;
});

/** A host whose every member does nothing, which is all the entry's load asks of one. */
function quietHost(): PiApi {
  const nothing = () => undefined;
  const property = () => ({
    optional: property,
    nullable: property,
    describe: property,
    int: property,
    min: property,
    max: property,
  });
  return {
    zod: {
      object: (shape: unknown) => shape,
      string: property,
      number: property,
      boolean: property,
      array: property,
      enum: property,
      unknown: property,
      discriminatedUnion: () => ({}),
    },
    sendMessage: nothing,
    sendUserMessage: nothing,
    appendEntry: nothing,
    setSessionName: async () => undefined,
    getActiveTools: () => [],
    setActiveTools: async () => undefined,
    on: nothing,
    registerTool: nothing,
    registerCommand: nothing,
    registerMessageRenderer: nothing,
  } as unknown as PiApi;
}

describe("legion entry", () => {
  test("declares at load one carry rule Oh My Pi accepts for each custom type it writes", () => {
    // Every custom type the entry writes, by the constant its writer names it with: the phase
    // reminder's and the stall watch's records, the reminder, the stall ladder's restart message,
    // the controller's watched-workflows notice and the recreated-workspace notice.
    const written = [
      PHASE_STALL_ENTRY,
      PHASE_REMINDER_MESSAGE,
      STALL_WATCH_ENTRY,
      STALL_RESTART_MESSAGE,
      WATCHED_WORKFLOWS_NOTICE,
      WORKSPACE_RECREATED_MESSAGE,
    ];
    const calls: CarryRuleCall[] = [];

    legionExtension({ ...quietHost(), registerCarryRule: carryRuleRecorder(calls) });

    expect(carryCensusFindings(calls, written)).toEqual([]);
  });

  test("loads on a host with no registerCarryRule as on one with it", () => {
    const load = (host: PiApi): HostCall[] => {
      const hostCalls: HostCall[] = [];
      legionExtension(recordingHost(host, hostCalls));
      return hostCalls;
    };

    const withRules = load({ ...quietHost(), registerCarryRule: carryRuleRecorder([]) });
    const without = load(quietHost());

    expect(withRules.length).toBeGreaterThan(0);
    expect(without).toEqual(withRules);
  });
});
