/**
 * The answers a replay stand-in (dispatch-replay.ts, replay-writes.ts, and rebuild.ts's stand-ins
 * of Envoy and the daemon) gives a request it answers as no service would: a write it keeps and
 * does not answer (`recordedWriteRefusal`), and a request whose answer stands on a read the case's
 * capture does not hold (`notCapturedAnswer`); and the shape of a read the Dispatch stand-in
 * answers from the run's memory (`ServedRead`, `jsonRead`, `UNCAPTURED_READ`).
 */

/** A read the run's memory answers in the Dispatch stand-in's place (replay-memory.ts `read`,
 *  replay-document-reads.ts): its status, its content type and its body; or `UNCAPTURED_READ`. */
export type ServedRead =
  | {
      readonly status: number;
      readonly contentType: string;
      readonly body: string | Uint8Array;
      readonly uncaptured?: undefined;
    }
  | typeof UNCAPTURED_READ;

/** A read whose captured answer the run's writes changed and that the run's memory cannot answer
 *  as Dispatch does (issue-asks.ts): the stand-in answers it as a read the capture holds no answer
 *  of, `notCapturedAnswer`, and logs it so (dispatch-replay.ts). */
export const UNCAPTURED_READ = {
  status: 404,
  uncaptured: true,
  contentType: undefined,
  body: undefined,
} as const;

/** A read answered with `body` as JSON, with `status`. */
export function jsonRead(body: unknown, status = 200): ServedRead {
  return { status, contentType: "application/json", body: JSON.stringify(body) };
}

/** The answer of a replay stand-in of `service` to a write it keeps and does not answer as its
 *  service would: 403 REBUILD_WRITE_RECORDED, with `headers` (the Dispatch stand-in names a
 *  write's Idempotency-Key back). */
export function recordedWriteRefusal(
  service: string,
  headers: Record<string, string> = {}
): Response {
  return Response.json(
    { error: `${service} write recorded locally; not sent`, code: "REBUILD_WRITE_RECORDED" },
    { status: 403, headers }
  );
}

/** The answer of a replay stand-in of `service` to a request whose answer stands on a read the
 *  case's capture does not hold, `missing` saying which: `for this route` for a read
 *  (dispatch-replay.ts, rebuild.ts recordingStandIn), `holds <what>` for a write whose object no
 *  captured read holds (write-route.ts NotCaptured). 404 REBUILD_NOT_CAPTURED, with `headers`. */
export function notCapturedAnswer(
  service: string,
  missing: string,
  headers: Record<string, string> = {}
): Response {
  return Response.json(
    { error: `no captured ${service} read ${missing}`, code: "REBUILD_NOT_CAPTURED" },
    { status: 404, headers }
  );
}
