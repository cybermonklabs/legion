/**
 * The answers a replay stand-in (dispatch-replay.ts, replay-writes.ts, and rebuild.ts's stand-ins
 * of Envoy and the daemon) gives a request it answers as no service would: a write it keeps and
 * does not answer (`recordedWriteRefusal`), and a request whose answer stands on a read the case's
 * capture does not hold (`notCapturedAnswer`).
 */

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
 *  captured read holds (replay-writes.ts NotCaptured). 404 REBUILD_NOT_CAPTURED, with `headers`. */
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
