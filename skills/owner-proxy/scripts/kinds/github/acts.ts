import type {
  ActCheck,
  ActContext,
  ActWrite,
  PreparedAct,
  UndoCheck,
} from "../../lib/act-types.ts";
import {
  prepareDeploymentAct,
  refreshDeploymentAct,
  refreshDeploymentUndo,
  verifyDeploymentAct,
  verifyDeploymentUndo,
} from "./act-deployment.ts";
import {
  prepareReviewAct,
  refreshReviewAct,
  refreshReviewUndo,
  verifyReviewAct,
  verifyReviewUndo,
} from "./act-review.ts";
import { type GitHubRead, readAsGitHubOwner } from "./transport.ts";

export async function prepareGitHubAct(
  ctx: ActContext,
  read = readAsGitHubOwner
): Promise<PreparedAct> {
  switch (ctx.entry.kind) {
    case "code_owner_reviews":
      return prepareReviewAct(ctx, read);
    case "deployments":
      return prepareDeploymentAct(ctx, read);
    default:
      throw new Error("The entry does not name a GitHub act.");
  }
}

export async function refreshGitHubAct(
  ctx: ActContext,
  write: ActWrite,
  read: GitHubRead
): Promise<PreparedAct & { observed_attempt?: number }> {
  switch (ctx.entry.kind) {
    case "code_owner_reviews":
      return refreshReviewAct(ctx, write, read);
    case "deployments":
      return refreshDeploymentAct(ctx, write, read);
    default:
      throw new Error("The entry does not name a GitHub act.");
  }
}

export async function refreshGitHubUndo(
  ctx: ActContext,
  write: ActWrite,
  read: GitHubRead
): Promise<boolean> {
  switch (ctx.entry.kind) {
    case "deployments":
      return refreshDeploymentUndo(ctx, write, read);
    case "code_owner_reviews":
      return refreshReviewUndo(ctx, write, read);
    default:
      return false;
  }
}

export async function verifyGitHubAct(
  ctx: ActContext,
  read: GitHubRead = readAsGitHubOwner
): Promise<ActCheck> {
  try {
    switch (ctx.entry.kind) {
      case "code_owner_reviews":
        return await verifyReviewAct(ctx, read);
      case "deployments":
        return await verifyDeploymentAct(ctx, read);
    }
  } catch (error) {
    return { status: "unknown", reason: error instanceof Error ? error.message : String(error) };
  }
  return { status: "unknown", reason: "The entry does not name a GitHub act." };
}

export async function verifyGitHubUndo(
  ctx: ActContext,
  write: ActWrite,
  read: GitHubRead = readAsGitHubOwner
): Promise<UndoCheck> {
  switch (ctx.entry.kind) {
    case "code_owner_reviews":
      return verifyReviewUndo(ctx, write, read);
    case "deployments":
      return verifyDeploymentUndo(ctx, write, read);
    default:
      return { confirmed: false };
  }
}
