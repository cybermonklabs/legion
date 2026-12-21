import { goTrimSpace } from "@legion/contracts/go-blank";
import { canonicalRole, roleClaimKey } from "@legion/contracts/subject-project";

/**
 * A role's name as the listener reads a claim's: with the characters Go's `strings.TrimSpace`
 * takes trimmed from both ends (`goTrimSpace`), which is Go's set and not JavaScript's `trim`
 * (`GO_TRIM_SPLIT` says where the two differ).
 */
export function listenerRoleName(role: string): string {
  return goTrimSpace(role);
}

/** The listener stores both spellings of a role under this claim key. */
export function listenerRoleKey(role: string): string {
  const { project, name } = canonicalRole(listenerRoleName(role));
  return roleClaimKey(project, name);
}
