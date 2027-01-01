import {
  createHash,
  createPublicKey,
  generateKeyPairSync,
  type JsonWebKey,
  type KeyObject,
  randomUUID,
  sign,
} from "node:crypto";

/** What a session sends with each request under a token of its own. */
export type ScopedSession = (method: string, url: URL) => Record<string, string>;

const encode = (value: unknown) => Buffer.from(JSON.stringify(value)).toString("base64url");
const digest = (text: string) => createHash("sha256").update(text).digest("base64url");

/** Serves the broker's introspection route on `address`, for a listener whose
 *  ENVOY_AGENT_SECRETS_URL names it, and issues each token that the route knows. */
export function serveScopedSessions(address: string) {
  const [hostname, port] = address.split(":");
  const answers = new Map<string, Record<string, unknown>>();
  const server = Bun.serve({
    fetch: async (request) => {
      if (request.method !== "POST" || new URL(request.url).pathname !== "/v1/oauth/introspect") {
        return new Response("this stand-in serves the introspection route alone", { status: 404 });
      }
      const token = new URLSearchParams(await request.text()).get("token") ?? "";
      return Response.json(answers.get(token) ?? { active: false });
    },
    hostname,
    port: Number(port),
  });
  const issue = (session: string, person: string, projects: string[]): ScopedSession => {
    const { privateKey } = generateKeyPairSync("ec", { namedCurve: "P-256" });
    const { crv, kty, x, y } = createPublicKey(privateKey).export({ format: "jwk" });
    const token = `scoped-${randomUUID()}`;
    answers.set(token, {
      active: true,
      client_id: "dispatch-token-exchange",
      exp: Math.floor(Date.now() / 1000) + 3_600,
      jkt: digest(JSON.stringify({ crv, kty, x, y })),
      person,
      project_scope: "person",
      projects,
      // A listener gives a private project's message to no session whose projects nobody has checked.
      projects_checked_at: Date.now(),
      session,
      valid_for: 8,
    });
    return (method, url) => ({
      Authorization: `DPoP ${token}`,
      DPoP: proof(privateKey, { crv, kty, x, y }, token, method, url),
    });
  };
  return { issue, stop: () => server.stop(true) };
}

function proof(key: KeyObject, jwk: JsonWebKey, token: string, method: string, url: URL): string {
  const head = encode({ alg: "ES256", jwk, typ: "dpop+jwt" });
  const claims = encode({
    ath: digest(token),
    htm: method,
    htu: `${url.origin}${url.pathname}`,
    iat: Math.floor(Date.now() / 1000),
    jti: randomUUID(),
  });
  const signature = sign("sha256", Buffer.from(`${head}.${claims}`), {
    dsaEncoding: "ieee-p1363",
    key,
  });
  return `${head}.${claims}.${signature.toString("base64url")}`;
}
