import type { RecordRuntime } from "@legion/envoy-client/host/record-runtime";

export function relayLease(records: RecordRuntime): RecordRuntime {
  const lease = new AbortController();
  return {
    ...records,
    deliver: (request) =>
      records.deliver({
        ...request,
        signal:
          request.signal === undefined
            ? lease.signal
            : AbortSignal.any([lease.signal, request.signal]),
      }),
    close: () => lease.abort(new Error("the relay closed")),
  };
}
