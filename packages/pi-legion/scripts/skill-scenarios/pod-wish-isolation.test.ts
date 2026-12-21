import { expect, test } from "bun:test";
import { assertReplayIsolation } from "./pod-wish-isolation";

const inputs = {
  metadata: { address: "169.254.169.254", port: 80 },
  github: { address: "192.0.2.1", port: 443 },
  broker: { address: "192.0.2.2", port: 443 },
};

test.each(["metadata", "github", "broker"] as const)(
  "the replay does not start if it connects to %s",
  async (open) => {
    await expect(
      assertReplayIsolation(inputs, {
        connects: async (peer) => peer.address === inputs[open].address,
        modelAnswers: async () => true,
      })
    ).rejects.toThrow(`replay reached ${open}`);
  }
);

test("a wholly disconnected replay does not pass as isolated", async () => {
  await expect(
    assertReplayIsolation(inputs, {
      connects: async () => false,
      modelAnswers: async () => false,
    })
  ).rejects.toThrow("model relay did not answer");
});

test("the starting replay checks all denied peers and the reachable model relay", async () => {
  const seen: string[] = [];
  const receipt = await assertReplayIsolation(inputs, {
    connects: async ({ address, port }) => {
      seen.push(`${address}:${port}`);
      return false;
    },
    modelAnswers: async () => true,
  });
  expect(seen).toEqual([
    "169.254.169.254:80",
    "169.254.169.254:8080",
    "169.254.169.252:987",
    "169.254.169.252:988",
    "192.0.2.1:443",
    "192.0.2.2:443",
  ]);
  expect(receipt).toEqual({ denied: ["metadata", "github", "broker"], relay: "answered" });
});
