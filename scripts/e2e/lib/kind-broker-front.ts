// The https front of a kind proof's real secrets broker (lib/kind-broker.sh's
// kind_broker_start_cipherd): the broker serves plain http on the pod's loopback, as it does behind
// a deployment's load balancer, and this front ends the TLS of every caller on the kind network
// under the run's certificate and passes each request to the broker. The broker checks each DPoP
// proof against BROKER_PUBLIC_URL, which names this front, and never against the address it binds.
//
// KIND_BROKER_FRONT_PORT is the port it serves on, KIND_BROKER_FRONT_UPSTREAM the broker's
// http://127.0.0.1:<port>, and KIND_BROKER_FRONT_TLS_CERT and KIND_BROKER_FRONT_TLS_KEY the PEM
// certificate and key of the run's CA it serves.

function setting(name: string): string {
  const value = process.env[name];
  if (value === undefined || value === "") {
    throw new Error(`${name} is required`);
  }
  return value;
}

const upstream = setting("KIND_BROKER_FRONT_UPSTREAM");
const port = Number(setting("KIND_BROKER_FRONT_PORT"));

Bun.serve({
  hostname: "0.0.0.0",
  port,
  tls: {
    cert: Bun.file(setting("KIND_BROKER_FRONT_TLS_CERT")),
    key: Bun.file(setting("KIND_BROKER_FRONT_TLS_KEY")),
  },
  async fetch(request) {
    const url = new URL(request.url);
    const headers = new Headers(request.headers);
    headers.delete("host");
    // An answer sent on as it came: a compressed one would reach the caller decompressed under its
    // compressed length.
    headers.set("accept-encoding", "identity");
    try {
      const answer = await fetch(upstream + url.pathname + url.search, {
        method: request.method,
        headers,
        body:
          request.method === "GET" || request.method === "HEAD"
            ? undefined
            : await request.arrayBuffer(),
        redirect: "manual",
      });
      return new Response(answer.body, { status: answer.status, headers: answer.headers });
    } catch (error) {
      console.error(`kind broker front: ${request.method} ${url.pathname}: ${String(error)}`);
      return new Response("the broker did not answer", { status: 502 });
    }
  },
});
console.log(`kind broker front: serving https on ${port} in front of ${upstream}`);
