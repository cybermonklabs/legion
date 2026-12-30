import { afterAll, expect, test } from "bun:test";
import { brokerTokenClient } from "@legion/cipher-client/environment";
import { envoyConfigPath, readEnvoyConfig } from "@legion/envoy-client/envoy-config";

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
  const { useExtensionHarness } = await import("./extension-harness");
  useExtensionHarness();
  afterAll(tradeWithInheritedEnvironment);
}

test.skipIf(!child)("a row trades with no broker the run inherited", async () => {
  await tradeWithInheritedEnvironment();
  expect(child).toBe(true);
});

const inherited = process.env.DISPATCH_TEST_INHERITED_SETTINGS;
test.skipIf(inherited === undefined)(
  "the test startup controls which Dispatch settings are read",
  async () => {
    const path = envoyConfigPath("omp", process.env);
    const config = await readEnvoyConfig(path, process.env, { cwd: process.cwd() });
    expect(config.kind).toBe("read");
    if (config.kind !== "read") throw new Error("the test configuration could not be read");
    expect(config.dispatch.serverUrl).toBe(
      inherited === "read" ? "http://inherited-config.invalid" : undefined
    );
  }
);
