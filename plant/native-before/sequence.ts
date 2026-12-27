import { SEQUENCE_MAX } from "@legion/contracts/envoy-native";

/** Refuses `seq`, named `what` in the error, where it is no stream sequence (0 to SEQUENCE_MAX). */
export function checkSequence(seq: bigint, what: string): void {
  if (seq < 0n || seq > SEQUENCE_MAX) throw new RangeError(`${what} ${seq} is no sequence`);
}
