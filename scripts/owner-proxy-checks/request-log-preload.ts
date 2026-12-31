import { services } from "./request-config";
import { type RequestLogTransport, requestLogFetch } from "./request-log";

function configuredOrigins(raw: string, recorder: URL): RequestLogTransport["origins"] {
  let settings: unknown;
  try {
    settings = JSON.parse(raw);
  } catch {
    throw new Error("Expected JSON service origins in OWNER_PROXY_REQUEST_LOG_ORIGINS");
  }
  if (!settings || typeof settings !== "object" || Array.isArray(settings))
    throw new Error("Expected an object in OWNER_PROXY_REQUEST_LOG_ORIGINS");
  const origins: RequestLogTransport["origins"] = {};
  for (const [name, value] of Object.entries(settings)) {
    const service = services.find((entry) => entry === name);
    const origin = typeof value === "string" && URL.parse(value);
    if (
      !service ||
      !origin ||
      !["http:", "https:"].includes(origin.protocol) ||
      origin.username ||
      origin.password ||
      origin.pathname !== "/" ||
      origin.search ||
      origin.hash ||
      origin.origin === recorder.origin
    )
      throw new Error("Expected a known service with an HTTP(S) origin distinct from the recorder");
    origins[service] = origin.origin;
  }
  const missing = services.filter((service) => !origins[service]);
  if (missing.length)
    throw new Error(
      `Missing service origins in OWNER_PROXY_REQUEST_LOG_ORIGINS: ${missing.join(", ")}`
    );
  return origins;
}

const recorderUrl = URL.parse(process.env.OWNER_PROXY_REQUEST_LOG_URL ?? "");
const key = process.env.OWNER_PROXY_REQUEST_LOG_KEY;
if (!recorderUrl || !key) throw new Error("Configure the recorder URL and ingress key");
const origins = configuredOrigins(process.env.OWNER_PROXY_REQUEST_LOG_ORIGINS ?? "", recorderUrl);
const recorded = requestLogFetch({ url: recorderUrl.href, key, origins });
const originalFetch = globalThis.fetch;
const recordedOrigins = new Set(Object.values(origins));

globalThis.fetch = Object.assign(
  (input: string | URL | Request, init?: BunFetchRequestInit) => {
    const url = URL.parse(input instanceof Request ? input.url : input);
    return url && recordedOrigins.has(url.origin)
      ? recorded(input, init)
      : originalFetch(input, init);
  },
  { preconnect: originalFetch.preconnect }
);
