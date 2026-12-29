export const STOP_WITHDRAWN_ENTRY = "envoy-stop-withdrawn";

export interface StopWithdrawn {
  readonly turnId: string;
  readonly messageIds: readonly string[];
  readonly at: number;
}
