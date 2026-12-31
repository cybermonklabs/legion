export type ServedRead =
  | {
      readonly status: number;
      readonly contentType: string;
      readonly body: string | Uint8Array;
      readonly uncaptured?: undefined;
    }
  | typeof UNCAPTURED_READ;

export const UNCAPTURED_READ = {
  status: 404,
  uncaptured: true,
  contentType: undefined,
  body: undefined,
} as const;

export function jsonRead(body: unknown, status = 200): ServedRead {
  return { status, contentType: "application/json", body: JSON.stringify(body) };
}

export function pageOf(rows: readonly unknown[], query: URLSearchParams) {
  const limit = Number(query.get("limit") ?? 50);
  const offset = Number(query.get("offset") ?? 0);
  return { items: rows.slice(offset, offset + limit), total: rows.length, limit, offset };
}

export function jsonPage(rows: readonly unknown[], query: URLSearchParams): ServedRead {
  return jsonRead(pageOf(rows, query));
}

export function recordedWriteRefusal(
  service: string,
  headers: Record<string, string> = {}
): Response {
  return Response.json(
    { error: `${service} write recorded locally; not sent`, code: "REBUILD_WRITE_RECORDED" },
    { status: 403, headers }
  );
}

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
