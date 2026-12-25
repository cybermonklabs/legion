import {
  createHash,
  createPublicKey,
  generateKeyPairSync,
  type JsonWebKeyInput,
  type KeyObject,
  verify,
} from "node:crypto";
import { rename } from "node:fs/promises";
import { join } from "node:path";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { testCa, testServerTls } from "./model-gateway-test-tls";

export const modelPath = "/anthropic/v1/messages";

export interface GatewayCredential {
  readonly env: {
    AGENT_SECRETS_MACHINE_IDENTITY: string;
    CIPHER_TOKEN_FILE: string;
    AGENT_SECRETS_KEY_DIR: string;
    AGENT_SECRETS_SESSION: string;
    MODEL_GATEWAY_ACTOR_CA_FILE: string;
  };
  readonly keyFile: string;
  readonly privateKey: KeyObject;
  readonly publicJwk: JsonWebKeyInput["key"];
  readonly token: string;
  replace(next?: string): Promise<void>;
}

export async function gatewayCredential(directory: string): Promise<GatewayCredential> {
  const { privateKey, publicKey } = generateKeyPairSync("ec", { namedCurve: "P-256" });
  const tokenFile = join(directory, "token.json");
  const caFile = join(directory, "ca.pem");
  const keyFile = join(directory, "key.pem");
  const session = "model-gateway-test-session";
  let token = "";
  const replace = async (next = fixtureSecret("cipher")) => {
    await Bun.write(
      `${tokenFile}.next`,
      JSON.stringify({
        access_token: next,
        token_type: "DPoP",
        expires_at: new Date(Date.now() + 300_000).toISOString(),
        session,
      })
    );
    await rename(`${tokenFile}.next`, tokenFile);
    token = next;
  };
  await Promise.all([
    Bun.write(caFile, testCa),
    Bun.write(keyFile, privateKey.export({ type: "pkcs8", format: "pem" })),
    replace(),
  ]);
  return {
    env: {
      AGENT_SECRETS_MACHINE_IDENTITY: "token-file",
      CIPHER_TOKEN_FILE: tokenFile,
      AGENT_SECRETS_KEY_DIR: directory,
      AGENT_SECRETS_SESSION: session,
      MODEL_GATEWAY_ACTOR_CA_FILE: caFile,
    },
    keyFile,
    privateKey,
    publicJwk: publicKey.export({ format: "jwk" }),
    get token() {
      return token;
    },
    replace,
  };
}

type Verdict = { jti: string } | { refusal: "invalid_proof" | "proof_replayed" };

function thumbprint({ crv, kty, x, y }: JsonWebKeyInput["key"]): string {
  return digest(JSON.stringify({ crv, kty, x, y }));
}

function digest(text: string): string {
  return createHash("sha256").update(text).digest("base64url");
}

function checkProof(request: Request, credential: GatewayCredential, seen: Set<string>): Verdict {
  const invalid = { refusal: "invalid_proof" } as const;
  const token = credential.token;
  const proof = request.headers.get("dpop");
  if (request.headers.get("authorization") !== `DPoP ${token}` || proof === null) return invalid;
  const parts = /^([\w-]+)\.([\w-]+)\.([\w-]+)$/.exec(proof);
  const header = parts?.[1];
  const payload = parts?.[2];
  const signature = parts?.[3];
  if (!header || !payload || !signature) return invalid;
  try {
    const { typ, alg, jwk } = JSON.parse(Buffer.from(header, "base64url").toString());
    const { htm, htu, ath, iat, jti } = JSON.parse(Buffer.from(payload, "base64url").toString());
    const url = new URL(request.url);
    const now = Math.floor(Date.now() / 1000);
    if (
      typ !== "dpop+jwt" ||
      alg !== "ES256" ||
      Object.hasOwn(jwk, "d") ||
      thumbprint(jwk) !== thumbprint(credential.publicJwk) ||
      htm !== request.method ||
      htu !== url.origin + url.pathname ||
      ath !== digest(token) ||
      !Number.isInteger(iat) ||
      iat < now - 60 ||
      iat > now ||
      typeof jti !== "string" ||
      jti.length === 0 ||
      !verify(
        "sha256",
        Buffer.from(`${header}.${payload}`),
        { key: createPublicKey({ key: jwk, format: "jwk" }), dsaEncoding: "ieee-p1363" },
        Buffer.from(signature, "base64url")
      )
    ) {
      return invalid;
    }
    if (seen.has(jti)) return { refusal: "proof_replayed" };
    seen.add(jti);
    return { jti };
  } catch {
    return invalid;
  }
}

export interface GatewayAttempt {
  readonly path: string;
  readonly method: string;
  readonly body: string;
  readonly hasProof: boolean;
  readonly credentials: string[];
  readonly verdict: Verdict;
}

export function serveModelGateway(
  credential: GatewayCredential,
  answer: (attempt: GatewayAttempt) => Response = () => new Response("accepted")
) {
  const attempts: GatewayAttempt[] = [];
  const seen = new Set<string>();
  const server = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    tls: testServerTls,
    async fetch(request) {
      const verdict = checkProof(request, credential, seen);
      const attempt = {
        path: new URL(request.url).pathname,
        method: request.method,
        body: await request.text(),
        hasProof: request.headers.has("dpop"),
        credentials: [
          "proxy-authorization",
          "x-api-key",
          "cookie",
          "x-litellm-api-key",
          "api-key",
          "x-goog-api-key",
          "ocp-apim-subscription-key",
        ].filter((header) => request.headers.has(header)),
        verdict,
      };
      attempts.push(attempt);
      if ("refusal" in verdict) {
        return Response.json(
          { type: "error", error: { type: "authentication_error", message: verdict.refusal } },
          { status: 401 }
        );
      }
      return answer(attempt);
    },
  });
  return { origin: server.url.origin, attempts, stop: () => server.stop(true) };
}
