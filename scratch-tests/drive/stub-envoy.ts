const port = Number(process.env.STUB_PORT);
Bun.serve({
  hostname: "127.0.0.1",
  port,
  fetch(request) {
    const url = new URL(request.url);
    if (url.pathname === "/healthz") return Response.json({ ok: true });
    if (url.pathname === "/v1/sessions") return Response.json({ sessions: [] });
    if (url.pathname.startsWith("/v1/interests")) return Response.json([]);
    return Response.json({ error: "no live session" }, { status: 404 });
  },
});
console.log("stub up");
