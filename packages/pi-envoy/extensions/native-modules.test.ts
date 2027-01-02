import { expect, test } from "bun:test";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { reportOfPath } from "../test/native-path-report";

const workDirectory = temporaryDirectories("native-modules-");
const ENTRY = join(import.meta.dir, "envoy.ts");

test("a session loads the native path, which dials its own server", async () => {
  const { dialled, modules } = await reportOfPath(ENTRY, workDirectory());
  expect(dialled).toBe("native");
  expect(modules).toEqual(expect.arrayContaining(["broker-sign-in.ts", "mail-open.ts"]));
});
