export function currentSessionID(): string {
  return process.env.DISPATCH_SESSION_ID ?? "";
}
