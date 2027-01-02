import { expect, test } from "bun:test";
import { SHUTDOWN_SETTLE_MS } from "@legion/envoy-client/envoy-settings";
import { HOST_SHUTDOWN_HANDLER_MS, SHUTDOWN_DEADLINE_MS } from "./session-shutdown";

test("the shutdown deadline falls inside the host's limit, and holds the settle", () => {
  expect(SHUTDOWN_DEADLINE_MS).toBeLessThan(HOST_SHUTDOWN_HANDLER_MS);
  expect(SHUTDOWN_DEADLINE_MS).toBeGreaterThan(SHUTDOWN_SETTLE_MS);
});
