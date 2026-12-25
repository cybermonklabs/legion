import { X509Certificate } from "node:crypto";
import { readFile } from "node:fs/promises";
import {
  type BrokerEnvironment,
  IDENTITY_TOKEN_FILE,
  IDENTITY_VAR,
  type TokenFileClient,
  tokenFileClient,
  usesTokenFile,
} from "@legion/cipher-client/environment";
import { readErrorCode } from "@legion/cipher-client/error-text";

const URL_VAR = "MODEL_GATEWAY_ACTOR_URL";
const CA_FILE_VAR = "MODEL_GATEWAY_ACTOR_CA_FILE";
const SIGNER_STATE = Symbol.for("@legion/pi-envoy/model-gateway-signer");

const PROVIDER_CREDENTIALS = [
  "Authorization",
  "Proxy-Authorization",
  "X-Api-Key",
  "DPoP",
  "Cookie",
  "X-Litellm-Api-Key",
  "Api-Key",
  "X-Goog-Api-Key",
  "Ocp-Apim-Subscription-Key",
];

interface Credentials {
  readonly ca: string;
  readonly client: TokenFileClient;
}

interface GatewaySettings {
  readonly origin: string;
  readonly credentials: Promise<Credentials | Error>;
}

type FetchTarget = {
  fetch: typeof fetch;
  [SIGNER_STATE]?: GatewaySettings["credentials"] | "warned-no-origin";
};

/** Wrap the base fetch without changing calls to other origins. */
export function buildModelGatewayFetch(
  previous: typeof fetch,
  settings: GatewaySettings
): typeof fetch {
  async function send(input: string | Request, address: string, init?: BunFetchRequestInit) {
    const request = input instanceof Request ? input : undefined;
    const options = { ...init };
    const method = (options.method ?? request?.method ?? "GET").toUpperCase();
    const signal = options.signal === undefined ? request?.signal : options.signal;
    const redirect = options.redirect ?? request?.redirect;
    const headers = new Headers(options.headers ?? request?.headers);
    const credentials = await settings.credentials;
    if (credentials instanceof Error) throw credentials;
    const { ca, client } = credentials;
    const { accessToken } = await client.token(signal ?? undefined);
    const proof = await client.key.proof({ method, url: address, accessToken });
    for (const name of PROVIDER_CREDENTIALS) headers.delete(name);
    headers.set("Authorization", `DPoP ${accessToken}`);
    headers.set("DPoP", proof);
    options.headers = headers;
    options.redirect = redirect === "manual" ? "manual" : "error";
    options.tls = { ca, rejectUnauthorized: true };
    return previous(input, options);
  }

  function wrapped(input: string | URL | Request, init?: BunFetchRequestInit): Promise<Response> {
    const url = URL.parse(input instanceof Request ? input.url : String(input));
    if (url?.origin === settings.origin) {
      const address = url.href;
      return send(input instanceof Request ? input : address, address, init);
    }
    // biome-ignore lint/complexity/noArguments: preserve omitted init without allocating a rest array on pass-through.
    return arguments.length === 1 ? previous(input) : previous(input, init);
  }
  wrapped.preconnect = (...args: Parameters<typeof fetch.preconnect>) => {
    const url = URL.parse(String(args[0]));
    if (url?.origin !== settings.origin) previous.preconnect(...args);
  };
  return wrapped;
}

async function readCredentials(
  env: BrokerEnvironment,
  raw: string,
  url: URL
): Promise<Credentials> {
  if (url.protocol !== "https:" || !/^https:\/\/[^/?#@\\\s]+\/?$/i.test(raw)) {
    throw new Error(
      `${URL_VAR} must be an HTTPS origin without user info, path, query or fragment`
    );
  }
  const caFile = env[CA_FILE_VAR]?.trim();
  if (!caFile) throw new Error(`${CA_FILE_VAR} is required when ${URL_VAR} is set`);
  let ca: string;
  try {
    ca = await readFile(caFile, "utf8");
  } catch (error) {
    throw new Error(`cannot read ${CA_FILE_VAR}: ${readErrorCode(error)}`);
  }
  try {
    if (!ca.trimStart().startsWith("-----BEGIN CERTIFICATE-----") || !new X509Certificate(ca).ca) {
      throw new Error();
    }
  } catch {
    throw new Error(`${CA_FILE_VAR} must contain a PEM CA certificate`);
  }
  if (!usesTokenFile(env)) throw new Error(`${IDENTITY_VAR} must be ${IDENTITY_TOKEN_FILE}`);
  return { ca, client: await tokenFileClient(env) };
}

/** Install once per host, even when a setting causes the actor origin to be refused. */
export async function installModelGatewaySigner(
  env: BrokerEnvironment,
  target: FetchTarget,
  logger: { warn(message: string): void }
): Promise<void> {
  const state = target[SIGNER_STATE];
  if (state !== undefined && state !== "warned-no-origin") {
    await state;
    return;
  }
  const raw = env[URL_VAR]?.trim();
  if (!raw) return;
  const url = URL.parse(raw);
  if (url === null || url.origin === "null") {
    if (state !== "warned-no-origin") {
      target[SIGNER_STATE] = "warned-no-origin";
      logger.warn(`envoy: model gateway signer off: ${URL_VAR} does not name an origin`);
    }
    return;
  }
  const credentials = readCredentials(env, raw, url).catch((error: Error) => {
    logger.warn(`envoy: model gateway requests refused: ${error.message}`);
    return error;
  });
  target.fetch = buildModelGatewayFetch(target.fetch, { origin: url.origin, credentials });
  target[SIGNER_STATE] = credentials;
  await credentials;
}
