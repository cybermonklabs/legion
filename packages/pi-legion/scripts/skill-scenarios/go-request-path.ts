const decoder = new TextDecoder();

export function goPathSegments(pathname: string): string[] | undefined {
  if (/%(?![0-9A-Fa-f]{2})/.test(pathname)) return undefined;
  return pathname
    .split("/")
    .slice(1)
    .map((segment) =>
      segment.replace(/(?:%[0-9A-Fa-f]{2})+/g, (run) =>
        decoder.decode(
          Uint8Array.from(run.slice(1).split("%"), (pair) => Number.parseInt(pair, 16))
        )
      )
    );
}

export function badRequestPath(): Response {
  return new Response("400 Bad Request", {
    status: 400,
    headers: { "content-type": "text/plain; charset=utf-8", connection: "close" },
  });
}
