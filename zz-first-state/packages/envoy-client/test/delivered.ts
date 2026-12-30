import type { KeyTakenResult } from "../src/transport";

export function delivered<T extends { readonly keyTaken?: undefined }>(
  result: T | KeyTakenResult
): T {
  if (result.keyTaken !== undefined) {
    throw new Error(`expected a delivered result, got key taken by ${result.keyTaken.eventId}`);
  }
  return result;
}
