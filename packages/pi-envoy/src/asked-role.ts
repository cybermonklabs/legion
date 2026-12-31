import { lazySchema } from "@legion/contracts/lazy-schema";
import { mayActOnRoleRecord } from "@legion/envoy-client/transport";
import { lastCustomEntry } from "@legion/pi-shared/custom-entry";
import { z } from "zod";

export const ROLE_ASKED_ENTRY = "envoy-role-asked";

const RoleAskedSchema = /* @__PURE__ */ lazySchema("RoleAskedSchema", () =>
  z.object({
    role: z.string().nullable(),
    session_id: z.string(),
    client_instance_id: z.string(),
  })
);

export type RoleAsked = z.infer<typeof RoleAskedSchema>;

const readAsked = (data: object): RoleAsked | undefined => RoleAskedSchema.safeParse(data).data;

export interface AskedRole {
  readonly role: string;
  readonly sessionID: string;
}

export function askedRole(
  branch: readonly unknown[],
  reader: {
    readonly lineage: readonly string[];
    readonly clientInstanceID: string;
    readonly holdsRole: boolean;
  }
): AskedRole | undefined {
  const asked = lastCustomEntry(branch, ROLE_ASKED_ENTRY, readAsked);
  if (asked === undefined || asked.role === null) return undefined;
  const { role, session_id: sessionID, client_instance_id: writer } = asked;
  if (writer === reader.clientInstanceID || !reader.lineage.includes(sessionID)) return undefined;
  if (!mayActOnRoleRecord(writer, reader.clientInstanceID, reader.holdsRole)) return undefined;
  return { role, sessionID };
}
