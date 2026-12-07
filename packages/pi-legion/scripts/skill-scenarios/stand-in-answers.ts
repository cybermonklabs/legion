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

/** The body of `notCapturedAnswer`, which the run's memory answers too where the run's writes
 *  changed a captured read it cannot answer as Dispatch does (issue-asks.ts). */
export function notCapturedBody(service: string, missing: string) {
  return { error: `no captured ${service} read ${missing}`, code: "REBUILD_NOT_CAPTURED" };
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
  return Response.json(notCapturedBody(service, missing), { status: 404, headers });
}
