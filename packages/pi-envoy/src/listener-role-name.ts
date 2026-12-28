import { canonicalRole, ROLE_TOPIC_PREFIX, roleClaimKey } from "@legion/contracts";
import { goTrimSpace } from "@legion/contracts/go-blank";

export function listenerRoleName(role: string): string {
  return goTrimSpace(role);
}

export function listenerRoleKey(role: string): string {
  const { project, name } = canonicalRole(listenerRoleName(role));
  return roleClaimKey(project, name);
}

export function listenerRoleTopicKey(topic: string): string {
  return listenerRoleKey(topic.slice(ROLE_TOPIC_PREFIX.length));
}
