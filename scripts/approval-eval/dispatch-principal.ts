import { mkdir, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { asObject, isStrings } from "../../skills/owner-proxy/scripts/lib/json.ts";
import { dispatchSocketReader } from "./judge-replay";

export interface DispatchPrincipal {
  kind: "user";
  login: string;
  member_kind: "full";
  scopes: string[];
  visible_projects?: string[];
}

function canonicalLogin(value: string) {
  return value.trim().replace(/[A-Z]/g, (letter) => letter.toLowerCase());
}

export function ownerViewPrincipal(
  value: unknown,
  ownerEmails?: readonly string[]
): DispatchPrincipal | undefined {
  const reply = asObject(value);
  const login = reply?.login;
  if (
    reply?.kind !== "user" ||
    reply.member_kind !== "full" ||
    reply.project_scope !== undefined ||
    typeof login !== "string" ||
    !login ||
    login !== canonicalLogin(login) ||
    !isStrings(reply.scopes) ||
    !reply.scopes.includes("person") ||
    (ownerEmails !== undefined &&
      (!ownerEmails.length ||
        ownerEmails.some((email) => typeof email !== "string" || canonicalLogin(email) !== login)))
  ) {
    return undefined;
  }
  return {
    kind: "user",
    login,
    member_kind: "full",
    scopes: reply.scopes,
    ...(isStrings(reply.visible_projects) ? { visible_projects: reply.visible_projects } : {}),
  };
}

function principalEvidence(whoami: unknown) {
  const principal = asObject(whoami);
  if (principal?.kind !== "agent" && principal?.kind !== "user") return null;
  const {
    kind,
    login,
    owner,
    session,
    service,
    project,
    project_scope,
    member_kind,
    cut,
    scopes,
    visible_projects,
  } = principal;
  const identity = { login, owner, session, service, project, project_scope, member_kind, cut };
  return {
    kind,
    ...Object.fromEntries(
      Object.entries(identity).filter(([, value]) => typeof value === "string")
    ),
    scopes: isStrings(scopes) ? scopes : null,
    visible_projects: isStrings(visible_projects) ? visible_projects : null,
  };
}

export async function datedDispatchSource(
  socket: string | undefined,
  ownerEmails: readonly string[],
  output: string
) {
  const readAt = dispatchSocketReader(socket);
  if (!readAt) return undefined;

  const whoami = await readAt("/api/v1/whoami").catch((cause: unknown) => {
    throw new Error("Could not read the native principal on the dated Dispatch socket", { cause });
  });
  const principal = ownerViewPrincipal(whoami, ownerEmails);
  if (!principal) {
    await mkdir(output, { recursive: true, mode: 0o700 });
    await writeFile(
      join(output, "dispatch-principal-refusal.json"),
      JSON.stringify({ reason: "wrong principal", principal: principalEvidence(whoami) }, null, 2),
      { mode: 0o600 }
    );
    throw new Error(
      "Dated Dispatch socket has the wrong principal. It must authenticate the owner of every replay case with their full person view."
    );
  }
  return { principal, readAt: dispatchSocketReader(socket, principal)! };
}
