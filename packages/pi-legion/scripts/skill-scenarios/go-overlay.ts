import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import os from "node:os";
import path from "node:path";

/** A `go build` of a program whose sources an overlay adds to a module: each added path with the file that holds its text, and the arguments. */
export interface GoOverlayBuild {
  readonly replace: Readonly<Record<string, string>>;
  readonly args: readonly string[];
}

export function withGoOverlay<T>(
  replace: Readonly<Record<string, string>>,
  run: (overlay: string) => T,
  directory?: string
): T {
  const scratch = directory ?? mkdtempSync(path.join(os.tmpdir(), "go-overlay-"));
  const overlay = path.join(scratch, "overlay.json");
  try {
    writeFileSync(overlay, JSON.stringify({ Replace: replace }));
    return run(overlay);
  } finally {
    rmSync(directory === undefined ? scratch : overlay, { recursive: true, force: true });
  }
}
