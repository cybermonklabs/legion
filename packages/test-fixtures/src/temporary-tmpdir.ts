import { afterAll, beforeAll } from "bun:test";
import { captureEnvironment, type EnvironmentRestore } from "./environment";
import { temporaryDirectory } from "./temporary-directories";

export function temporaryTmpdir(prefix: string): string {
  let restore: EnvironmentRestore | undefined;
  afterAll(() => {
    restore?.();
    restore = undefined;
  });
  const root = temporaryDirectory(prefix, { real: true });
  beforeAll(() => {
    restore ??= captureEnvironment(["TMPDIR"]);
    process.env["TMPDIR"] = root;
  });
  return root;
}
