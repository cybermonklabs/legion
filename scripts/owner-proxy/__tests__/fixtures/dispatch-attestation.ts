import { writeFileSync } from "node:fs";
import { join } from "node:path";

export function attestDispatchFixture(directory: string, origin: string) {
  const receipt = join(directory, "dispatch-origin");
  writeFileSync(receipt, `${origin}\n`, { mode: 0o600 });
  return { DISPATCH_URL: origin, OWNER_PROXY_ISOLATED_DISPATCH_ATTESTATION: receipt };
}
