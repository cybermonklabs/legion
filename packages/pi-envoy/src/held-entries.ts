const RUNTIME_NOT_READY = "Extension runtime not initialized";

export type HeldEntries = Map<string, { readonly session: string; readonly data: unknown }>;

type AppendEntry = (customType: string, data: unknown) => void;

function runtimeNotReady(error: unknown): boolean {
  return error instanceof Error && error.message.startsWith(RUNTIME_NOT_READY);
}

export function appendOrHold(
  append: AppendEntry,
  held: HeldEntries,
  session: string,
  customType: string,
  data: unknown
): void {
  held.delete(customType);
  try {
    append(customType, data);
  } catch (error) {
    if (!runtimeNotReady(error)) throw error;
    held.set(customType, { session, data });
  }
}

export function writeHeldEntries(
  append: AppendEntry,
  held: HeldEntries,
  session: string,
  failed: (customType: string, error: unknown) => void
): void {
  for (const [customType, entry] of [...held]) {
    held.delete(customType);
    if (entry.session !== session) continue;
    try {
      append(customType, entry.data);
    } catch (error) {
      if (runtimeNotReady(error)) held.set(customType, entry);
      else failed(customType, error);
    }
  }
}
