import { COMMIT_ID } from "@legion/contracts/commit-id";
import { STEP_TASK_PATTERN } from "@legion/contracts/dispatch-tools-constants";
import { z } from "zod";

export const nonEmpty = z.string().min(1);
export const absolutePath = z.string().startsWith("/");
export const commitId = z.string().regex(COMMIT_ID);
export const issueKey = z.string().regex(/^[A-Z][A-Z0-9]*-[1-9]\d*$/);
export const forwardIssueKey = z.string().regex(/^[A-Z][A-Z0-9]*-(?:0|[1-9]\d*)$/);
export const taskId = z.string().regex(STEP_TASK_PATTERN);
