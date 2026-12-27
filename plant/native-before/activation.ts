import { type NativeFrame, registrationStream } from "@legion/contracts/envoy-native";
import type { RegistrationPair } from "./positions";

/**
 * A context's activation point: the item of its own mailbox up to which it reads its merged view
 * (every native mailbox of its session, through catch-up's merged-view read), and after which it
 * takes live copies of its own subject with the predecessor check alone and reads no other
 * mailbox. The parent design's "Context admission and eligibility" and "A restored stream" give
 * the rule, which `isActivationPoint` decides with no I/O:
 *
 * - The activation point is the registration marker of the registration in force: the marker
 *   fan-out stores in the context's mailbox when it applies the registration, whose
 *   `Envoy-Source-Seq` (`marker_source.seq`) equals the commit answer's `registration_seq` and whose
 *   `Envoy-Source-Stream-Id` (`marker_source.stream_id`) hashes to its `registration_stream`
 *   (`markerStreamIsRegistrations`).
 * - After a restore whose `restored_through` the tail answer names, 0 included, it is the first
 *   such marker stored above `restored_through`, whichever identity the registration's answer
 *   named. A marker the restore kept (at or below `restored_through`), a marker of an earlier pair
 *   and a `rebuild_complete` activate no context, so a context whose marker comes late reads its
 *   merged view on past a `rebuild_complete` to the marker of its pair in force.
 * - A tail answer that leaves `restored_through` out gives no boundary: no recorded restore kept a
 *   copy, and the context activates at the marker of its registration in force, as with no
 *   restore.
 */

export function markerStreamIsRegistrations(
  markerStreamId: string,
  committedRegistrationStream: string
): boolean {
  return registrationStream(markerStreamId) === committedRegistrationStream;
}

/** A restore the context's `stream_replaced` path crossed: the identity the stream was replaced
 *  to, and the `restored_through` the tail answer for it named. */
export interface StreamRestore {
  readonly mailboxStreamId: string;
  readonly restoredThrough: bigint;
}

/** Whether `frame`, an item of the context's own mailbox read in its merged view, is its
 *  activation point under `registration` and, on the `stream_replaced` path, `restore`. */
export function isActivationPoint(
  frame: NativeFrame,
  registration: RegistrationPair | undefined,
  restore: StreamRestore | undefined
): boolean {
  const { item } = frame;
  if (
    item.type !== "marker" ||
    item.marker !== "registration" ||
    registration === undefined ||
    item.marker_source.seq !== BigInt(registration.registration_seq) ||
    !markerStreamIsRegistrations(item.marker_source.stream_id, registration.registration_stream)
  ) {
    return false;
  }
  return restore === undefined || frame.sequence > restore.restoredThrough;
}
