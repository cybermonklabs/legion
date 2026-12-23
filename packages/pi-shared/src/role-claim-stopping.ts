export class RoleClaimStoppingError extends Error {
  override readonly name = "RoleClaimStoppingError";

  constructor(role: string) {
    super(`this session is stopping, so it claims no role: role ${role} is not held here`);
  }
}

export function claimRefusedForStop(error: unknown): boolean {
  return error instanceof Error && error.name === "RoleClaimStoppingError";
}
