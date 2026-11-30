import { chmod } from "node:fs/promises";
import { join } from "node:path";

export async function yqFixture(root: string): Promise<string> {
  const path = join(root, "startup-tools/yq");
  await Bun.write(
    path,
    "#!/bin/sh\necho 'Discovery-only yq fixture must not execute' >&2\nexit 99\n"
  );
  await chmod(path, 0o700);
  return path;
}
