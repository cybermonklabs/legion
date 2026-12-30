import { expect, test } from "bun:test";
import { join } from "node:path";
import { importFaults, type StartDefinitions } from "@legion/pi-shared/test/lazy-schema-checks";

/**
 * The definitions this plugin's start uses, with those of `envoy-config.ts` and `transport.ts`.
 * pi-envoy's start uses these, so they stay plain in the source that both plugins bundle; this
 * plugin's own copy of them is built and not used.
 */
const USED_AT_START: StartDefinitions = {
  "packages/contracts/src/legion-api.ts": [
    "nonEmptyString",
    "issueKey",
    "timestamp",
    "optionalNonEmptyString",
    "optionalString",
    "optionalBoolean",
    "positiveInt",
    "nonnegativeInt",
    "legionWaitView",
    "LegionRegisterResponse",
    "turnOutcomeFields",
    "LegionTurnOutcomeAgentRequest",
    "LegionTurnOutcomeRequest",
    "LegionTurnOutcomeResponse",
    "LegionOwedRequest",
    "LegionOwedResponse",
  ],
  "packages/contracts/src/legion-claim-recovery.ts": ["legionStepRole"],
  "packages/envoy-client/src/envoy-config.ts": [
    "httpUrlSchema",
    "DispatchSectionSchema",
    "EnvoySectionSchema",
    "EnvoyFileSchema",
  ],
  "packages/envoy-client/src/transport.ts": [
    "SessionStateSchema",
    "WireStateSchema",
    "InterestWireSchema",
    "GapKeyWireSchema",
    "DeliveryAnswerWireSchema",
    "StringListWireSchema",
    "RoleSetWireSchema",
    "RoleWireSchema",
  ],
  "packages/pi-shared/src/legion-phase-ops.ts": [
    "nextLook",
    "checkOpening",
    "defectHead",
    "lookID",
    "planRating",
    "planReason",
    "handoffReport",
    "PhaseOpArguments",
  ],
};

test("importing the Legion entry builds the schemas a start uses and no other", async () => {
  expect(await importFaults(join(import.meta.dir, "legion.ts"), USED_AT_START)).toEqual([]);
});
