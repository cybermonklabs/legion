import type { WorkspaceRecreatedNotice } from "@legion/pi-shared/workspace-recreated";

export {
  type WorkspaceRecreatedNotice,
  workspaceRecreatedNotice,
} from "@legion/pi-shared/workspace-recreated";

export const WORKSPACE_RECREATED_MESSAGE = "legion-workspace-recreated";

export function workspaceRecreatedMessage(notice: WorkspaceRecreatedNotice): {
  readonly customType: string;
  readonly content: string;
  readonly display: true;
  readonly details: { readonly id: string };
} {
  return {
    customType: WORKSPACE_RECREATED_MESSAGE,
    content: notice.content,
    display: true,
    details: { id: notice.id },
  };
}

function isNoticeCopy(value: unknown, kind: "entry" | "message", id: string): boolean {
  if (typeof value !== "object" || value === null) return false;
  const typed =
    kind === "entry"
      ? "type" in value && value.type === "custom_message"
      : "role" in value && value.role === "custom";
  return (
    typed &&
    "customType" in value &&
    value.customType === WORKSPACE_RECREATED_MESSAGE &&
    "details" in value &&
    typeof value.details === "object" &&
    value.details !== null &&
    "id" in value.details &&
    value.details.id === id
  );
}

export function branchHoldsWorkspaceRecreatedNotice(
  branch: readonly unknown[],
  id: string
): boolean {
  return branch.some((entry) => isNoticeCopy(entry, "entry", id));
}

export function withoutRepeatedWorkspaceRecreatedNotice(
  messages: readonly unknown[],
  id: string
): unknown[] | undefined {
  const first = messages.findIndex((message) => isNoticeCopy(message, "message", id));
  if (first === -1) return undefined;
  const kept = messages.filter(
    (message, index) => index <= first || !isNoticeCopy(message, "message", id)
  );
  return kept.length === messages.length ? undefined : kept;
}
