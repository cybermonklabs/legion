import { expect, test } from "bun:test";
import {
  ROLE_CLAIM_RETRY_FIRST_DELAY_MS,
  roleClaimRetryFirstDelayMs,
} from "./role-claim-retry-delay";

/** The log the reader warns to, with the warnings it was given. */
function firstDelayLog(): {
  readonly warn: (message: string) => void;
  readonly warnings: string[];
} {
  const warnings: string[] = [];
  return { warn: (message) => warnings.push(message), warnings };
}

test("the first wait after a 503 is 1 second; one variable shortens it, and no value lengthens it or leaves it 0", () => {
  expect(ROLE_CLAIM_RETRY_FIRST_DELAY_MS).toBe(1_000);

  const read = firstDelayLog();
  expect(roleClaimRetryFirstDelayMs({}, read)).toBe(ROLE_CLAIM_RETRY_FIRST_DELAY_MS);
  expect(roleClaimRetryFirstDelayMs({ LEGION_ROLE_CLAIM_RETRY_FIRST_DELAY_MS: "" }, read)).toBe(
    ROLE_CLAIM_RETRY_FIRST_DELAY_MS
  );
  expect(roleClaimRetryFirstDelayMs({ LEGION_ROLE_CLAIM_RETRY_FIRST_DELAY_MS: "100" }, read)).toBe(
    100
  );
  expect(roleClaimRetryFirstDelayMs({ LEGION_ROLE_CLAIM_RETRY_FIRST_DELAY_MS: "1" }, read)).toBe(1);
  expect(roleClaimRetryFirstDelayMs({ LEGION_ROLE_CLAIM_RETRY_FIRST_DELAY_MS: "1000" }, read)).toBe(
    1_000
  );
  expect(read.warnings).toEqual([]);

  // 0 is refused with the rest: a first wait of 0 doubles to 0, so a claim with no bound on its
  // tries would ask again with no wait at all. A value above the default is refused too: no
  // value makes a deployment's first wait longer.
  for (const bad of [" ", "soon", "1.5", "-1", "0", "+5", "1e3", "0x10", "1001", "60000"]) {
    const refused = firstDelayLog();
    expect(
      roleClaimRetryFirstDelayMs({ LEGION_ROLE_CLAIM_RETRY_FIRST_DELAY_MS: bad }, refused),
      bad
    ).toBe(ROLE_CLAIM_RETRY_FIRST_DELAY_MS);
    expect(refused.warnings, bad).toEqual([
      `legion: LEGION_ROLE_CLAIM_RETRY_FIRST_DELAY_MS=${bad} is no whole number of milliseconds from 1 to ${ROLE_CLAIM_RETRY_FIRST_DELAY_MS} written in digits, so the wait stays ${ROLE_CLAIM_RETRY_FIRST_DELAY_MS} ms`,
    ]);
  }
});
