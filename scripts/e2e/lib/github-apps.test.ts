import { expect, test } from "bun:test";
import { join } from "node:path";

test("an absent review App does not leave the implement credentials in the child environment", () => {
  const result = Bun.spawnSync(
    [
      "bash",
      "-c",
      `set -euo pipefail
. "$1"
export FIXTURE_IMPLEMENT=x FIXTURE_IMPLEMENT_READ=x KEEP_THIS=y
app_credential_unsets FIXTURE_IMPLEMENT ""
env "\${app_key_unsets[@]}" sh -c 'test -z "\${FIXTURE_IMPLEMENT-}\${FIXTURE_IMPLEMENT_READ-}" && printf "%s\\n" "$KEEP_THIS"'`,
      "github-apps-test",
      join(import.meta.dir, "github-apps.sh"),
    ],
    { env: { PATH: process.env.PATH } }
  );
  expect(result.stderr.toString()).toBe("");
  expect(result.exitCode).toBe(0);
  expect(result.stdout.toString()).toBe("y\n");
});
