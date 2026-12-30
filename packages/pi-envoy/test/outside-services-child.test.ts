import { afterAll, expect, test } from "bun:test";
import { brokerTokenClient } from "@legion/cipher-client/environment";
import { useExtensionHarness } from "./extension-harness";

const child = process.env.ENVOY_TEST_OUTSIDE_SERVICES_CHILD === "1";

async function tradeWithInheritedEnvironment(): Promise<void> {
  const made = await brokerTokenClient(process.env, "ses_outside_services").catch(() => undefined);
  try {
    await made?.client?.token().catch(() => undefined);
  } finally {
    made?.client?.close();
  }
}

if (child) {
  await tradeWithInheritedEnvironment();
  useExtensionHarness();
  afterAll(tradeWithInheritedEnvironment);
}

test.skipIf(!child)("a row trades with no broker the run inherited", async () => {
  await tradeWithInheritedEnvironment();
  expect(child).toBe(true);
});
