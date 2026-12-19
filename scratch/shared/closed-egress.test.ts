// Never merged: a closed-egress bun_test's one outside connection, to 1.1.1.1:443, which the
// rules of the closed cgroup refuse (.github/actions/setup-bazel/test-docker.sh).
import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { connect } from "node:net";

test("an outside connection is refused", async () => {
  const cgroup = readFileSync("/proc/self/cgroup", "utf8").trim();
  const closed = process.env.LEGION_TEST_NET_CGROUP ?? "unset";
  console.log(`closed-egress: LEGION_TEST_NET_CGROUP=${closed}; this process's cgroup: ${cgroup}`);
  if (process.env.CI === "true") expect(cgroup).toBe(`0::${closed}`);
  const { promise, resolve } = Promise.withResolvers<string>();
  const socket = connect({ host: "1.1.1.1", port: 443, timeout: 10_000 });
  socket.once("connect", () => {
    socket.destroy();
    resolve("connected");
  });
  socket.once("timeout", () => {
    socket.destroy();
    resolve("timed out");
  });
  socket.once("error", (error: NodeJS.ErrnoException) => resolve(`failed: ${error.code}`));
  const result = await promise;
  console.log(`closed-egress: the outside connection to 1.1.1.1:443: ${result}`);
  expect(result).toBe("failed: ECONNREFUSED");
});
