import { expect, test } from "bun:test";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { reportOfPath } from "../test/native-path-report";

const workDirectory = temporaryDirectories("native-modules-");
const ENTRY = join(import.meta.dir, "envoy.ts");

test("a session on the relay loads no module of the native path but its clock", async () => {
  const { dialled, modules } = await reportOfPath(ENTRY, "legacy", workDirectory());
  expect([dialled, modules.filter((name) => name !== "clock.ts")]).toEqual(["relay", []]);
});

test("a token that says native loads the native path, which dials its own server", async () => {
  const { dialled, modules } = await reportOfPath(ENTRY, "native", workDirectory());
  expect(dialled).toBe("native");
  expect(modules).toEqual(expect.arrayContaining(["broker-sign-in.ts", "mail-open.ts"]));
});
