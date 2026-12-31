import { lazySchema } from "@legion/contracts/lazy-schema";
import { listenerRoleKey, mayActOnRoleRecord } from "@legion/envoy-client/transport";
import { lastCustomEntry } from "@legion/pi-shared/custom-entry";
import { z } from "zod";

export const ROLE_ASKED_ENTRY = "envoy-role-asked";

const LeftRoleSchema = /* @__PURE__ */ lazySchema("LeftRoleSchema", () =>
  z.object({
    role: z.string(),
    session_id: z.string(),
    left_by: z.string().optional(),
    until: z.number().optional(),
  })
);

const RoleAskedSchema = /* @__PURE__ */ lazySchema("RoleAskedSchema", () =>
  z.object({
    asked: z
      .object({ role: z.string(), since: z.number(), leaves: LeftRoleSchema.optional() })
      .nullable(),
    left: z.array(LeftRoleSchema),
    session_id: z.string(),
    client_instance_id: z.string(),
  })
);

export type LeftRole = z.infer<typeof LeftRoleSchema>;

export type RoleAsked = z.infer<typeof RoleAskedSchema>;

const readAsked = (data: object): RoleAsked | undefined => RoleAskedSchema.safeParse(data).data;

export const lastRoleNote = (branch: readonly unknown[]): RoleAsked | undefined =>
  lastCustomEntry(branch, ROLE_ASKED_ENTRY, readAsked);

export interface AskedRole {
  readonly role: string;
  readonly since: number;
  readonly leaves: LeftRole | undefined;
  readonly sessionID: string;
  readonly askedBy: string;
}

export interface OpenRoleNote {
  readonly asked: AskedRole | undefined;
  readonly left: readonly LeftRole[];
}

export interface EndedRoleNote {
  readonly asked: Pick<AskedRole, "role" | "since"> | undefined;
  readonly left: readonly LeftRole[];
}

export function openRoleNote(
  branch: readonly unknown[],
  reader: {
    readonly lineage: readonly string[];
    readonly clientInstanceID: string;
    readonly holdsRole: boolean;
  }
): OpenRoleNote | undefined {
  const note = lastRoleNote(branch);
  if (note === undefined || (note.asked === null && note.left.length === 0)) return undefined;
  const { asked, left, session_id: sessionID, client_instance_id: askedBy } = note;
  const isOwn = askedBy === reader.clientInstanceID;
  if (isOwn && asked !== null) return undefined;
  if (!isOwn && !reader.lineage.includes(sessionID)) return undefined;
  if (!mayActOnRoleRecord(askedBy, reader.clientInstanceID, reader.holdsRole)) return undefined;
  if (asked === null) return { asked: undefined, left };
  const { role, since, leaves } = asked;
  return { asked: { role, since, leaves, sessionID, askedBy }, left };
}

const isSameRole = (role: string, other: string): boolean =>
  listenerRoleKey(role) === listenerRoleKey(other);

export function rolesLeftBefore(
  role: string,
  leaves: LeftRole | undefined,
  note: OpenRoleNote | undefined
): readonly LeftRole[] {
  if (note === undefined) return [];
  const superseded: LeftRole[] = [];
  if (note.asked !== undefined) {
    const { role: asked, leaves: held, sessionID } = note.asked;
    if (!isSameRole(asked, role)) superseded.push({ role: asked, session_id: sessionID });
    if (held !== undefined && !isSameRole(held.role, role)) {
      superseded.push({ role: held.role, session_id: held.session_id });
    }
  }
  const taken = new Set(leaves === undefined ? [] : [listenerRoleKey(leaves.role)]);
  return [...note.left, ...superseded].filter((earlier) => {
    const key = listenerRoleKey(earlier.role);
    if (taken.has(key)) return false;
    taken.add(key);
    return true;
  });
}

export function roleNoteAfterEnd(
  saved: RoleAsked | undefined,
  ended: EndedRoleNote,
  owed: readonly LeftRole[]
): Pick<RoleAsked, "asked" | "left"> {
  const asked = saved?.asked ?? null;
  const isNewer =
    process.env["LEGION_CONTROL"] !== "closes_newer" &&
    asked !== null &&
    (asked.role !== ended.asked?.role || asked.since !== ended.asked?.since);
  const settled = new Set([...ended.left, ...owed].map(({ role }) => listenerRoleKey(role)));
  const added = (saved?.left ?? []).filter(({ role }) => !settled.has(listenerRoleKey(role)));
  if (isNewer && process.env["LEGION_CONTROL"] === "owed_dropped") return { asked, left: [...(saved?.left ?? [])] };
  if (process.env["LEGION_CONTROL"] === "newer_end_drops") return { asked: isNewer ? asked : null, left: [...owed] };
  return { asked: isNewer ? asked : null, left: [...added, ...owed] };
}
