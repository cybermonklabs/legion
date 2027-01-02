import { expect, test } from "bun:test";
import { join } from "node:path";
import { importFaults, type StartDefinitions } from "@legion/pi-shared/test/lazy-schema-checks";

const USED_AT_START: StartDefinitions = {
  "packages/contracts/src/legion-claim-recovery.ts": ["legionStepRole"],
  "packages/envoy-client/src/consumer-delivery.ts": ["ConsumerDeliverySnapshotSchema"],
  "packages/envoy-client/src/delivery-ledger.ts": ["LedgerStateSchema"],
  "packages/envoy-client/src/envoy-config.ts": [
    "httpUrlSchema",
    "DispatchSectionSchema",
    "EnvoySectionSchema",
    "EnvoyFileSchema",
  ],
  "packages/envoy-client/src/host/records.ts": [
    "text",
    "time",
    "ordinal",
    "RecordPrefixReferenceSchema",
    "LegacySourcePositionSchema",
    "TakeoverCheckpointSchema",
    "InitializationPayloadSchema",
    "envelope",
    "InitializationRecordSchema",
    "optionalEnvelope",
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
  "packages/pi-envoy/src/transcript-sources.ts": ["HeaderSchema"],
};

test("importing the Envoy entry builds the schemas a start uses and no other", async () => {
  expect(await importFaults(join(import.meta.dir, "envoy.ts"), USED_AT_START)).toEqual([]);
});
