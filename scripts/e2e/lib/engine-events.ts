import { readFileSync } from "node:fs";
import { join } from "node:path";
import { z } from "zod";

export type EngineEventType =
  | "work.session_requested"
  | "work.obligation_opened"
  | "pull_request.finalized"
  | "issue.close_basis";

export interface DispatchEvent {
  id: number;
  issue_key: string;
  project: string;
  seq: number;
  type: string;
  actor: { kind?: string; id?: string };
  notify: boolean;
  created_at: string;
  payload: Record<string, unknown>;
}

const contract = JSON.parse(
  readFileSync(
    join(import.meta.dir, "../../../packages/contracts/schemas/engine-events.schema.json"),
    "utf8"
  )
) as {
  $schema: z.core.JSONSchema.JSONSchema["$schema"];
  $defs: Record<string, z.core.JSONSchema.JSONSchema>;
};

export function engineEventProblems(type: EngineEventType, payload: unknown): string[] {
  const parsed = z
    .fromJSONSchema({ $schema: contract.$schema, $defs: contract.$defs, $ref: `#/$defs/${type}` })
    .safeParse(payload);
  if (parsed.success) return [];
  return parsed.error.issues.map(
    (issue) => `${issue.path.join(".") || "(the payload)"}: ${issue.message}`
  );
}

export function transportedEvent(data: string): DispatchEvent {
  const envelope = JSON.parse(data) as { payload?: unknown };
  if (typeof envelope.payload !== "string") {
    throw new Error("the stored message holds no payload string, so no Dispatch event");
  }
  return JSON.parse(envelope.payload) as DispatchEvent;
}
