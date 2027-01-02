import { appendFileSync, readFileSync } from "node:fs";
import http from "node:http";
import https from "node:https";

interface ProjectedCredential {
  tokenFile: string;
  localKey: string;
  authHeader: "authorization" | "x-api-key";
}

export function createModelProxy(
  upstream: URL,
  projected?: ProjectedCredential,
  log?: string,
  interruptConversation = false,
  attemptsLog?: string
) {
  if (
    (upstream.protocol !== "http:" && upstream.protocol !== "https:") ||
    upstream.username ||
    upstream.password
  ) {
    throw new Error("Model proxy upstream must be an HTTP(S) URL without user information");
  }
  const client = upstream.protocol === "https:" ? https : http;
  const prefix = upstream.pathname.replace(/\/+$/, "");
  let cut = false;
  let lastAttempt = 0;
  return http.createServer((request, response) => {
    const path = request.url;
    if (!path?.startsWith("/") || path.startsWith("//")) {
      response.writeHead(400).end();
      return;
    }
    const endpoint = (prefix + path).split("?", 1)[0];
    const inference =
      request.method === "POST" && (endpoint === "/v1/messages" || endpoint === "/v1/responses");
    let upstreamStatus: number | null = null;
    let failure: "not-forwarded" | "upstream-error" | null = "not-forwarded";
    if (attemptsLog && inference) {
      const id = ++lastAttempt;
      const retry = request.headers["x-stainless-retry-count"];
      const sdkRetry = typeof retry === "string" && /^\d{1,6}$/.test(retry) ? Number(retry) : null;
      const record = (receipt: object) =>
        appendFileSync(
          attemptsLog,
          `${JSON.stringify({ at: new Date().toISOString(), id, ...receipt })}\n`,
          {
            mode: 0o600,
          }
        );
      record({ event: "attempt", endpoint, sdkRetry });
      response.on("finish", () =>
        record({ event: "outcome", result: failure ?? "complete", status: upstreamStatus })
      );
      response.on("close", () => {
        if (!response.writableFinished) {
          record({ event: "outcome", result: failure ?? "interrupted", status: upstreamStatus });
        }
      });
    }
    if (
      projected &&
      request.headers.authorization !== `Bearer ${projected.localKey}` &&
      !(projected.authHeader === "x-api-key" && request.headers["x-api-key"] === projected.localKey)
    ) {
      response.writeHead(401).end();
      return;
    }
    const chunks: Buffer[] = [];
    request.on("data", (chunk: Buffer) => chunks.push(chunk));
    request.on("end", () => {
      const body = Buffer.concat(chunks);
      const headers: http.OutgoingHttpHeaders = { ...request.headers, host: upstream.host };
      if (projected) {
        let token: string;
        try {
          token = readFileSync(projected.tokenFile, "utf8").trim();
        } catch {
          response.writeHead(503).end("Model gateway token is unavailable");
          return;
        }
        if (!/^[A-Za-z0-9._~+/-]+=*$/.test(token)) {
          response.writeHead(503).end("Model gateway token is unavailable");
          return;
        }
        delete headers.authorization;
        delete headers["x-api-key"];
        delete headers["proxy-authorization"];
        headers[projected.authHeader] =
          projected.authHeader === "authorization" ? `Bearer ${token}` : token;
      }
      let call = {};
      let interrupt = false;
      if (log) {
        try {
          const sent = JSON.parse(body.toString("utf8"));
          call = {
            model: sent.model,
            thinking: sent.thinking,
            output_config: sent.output_config,
            effort: sent.effort,
            stream: sent.stream,
            max_tokens: sent.max_tokens,
            tools: Array.isArray(sent.tools) ? sent.tools.length : undefined,
            messages: Array.isArray(sent.messages) ? sent.messages.length : undefined,
          };
          interrupt =
            interruptConversation &&
            !cut &&
            sent.stream === true &&
            sent.messages?.some(
              (message: { role: string; content: unknown }) =>
                message.role === "user" &&
                JSON.stringify(message.content)?.includes("CONVERSATION-PI-TRANSPORT-INTERRUPT")
            );
        } catch {
          call = { body: "not JSON" };
        }
      }
      const seen = log
        ? {
            at: new Date().toISOString(),
            method: request.method,
            path,
            header_names: Object.keys(request.headers).sort(),
            call,
          }
        : undefined;
      if (interrupt) headers["accept-encoding"] = "identity";
      failure = null;
      const forwarded = client.request(
        {
          protocol: upstream.protocol,
          host: upstream.hostname,
          port: upstream.port,
          path: prefix + path,
          method: request.method,
          headers,
        },
        (answer) => {
          upstreamStatus = answer.statusCode ?? null;
          if (log) {
            appendFileSync(log, `${JSON.stringify({ ...seen, status: answer.statusCode })}\n`);
          }
          response.writeHead(answer.statusCode ?? 502, answer.headers);
          answer.on("error", () => {
            failure = "upstream-error";
            response.destroy();
          });
          if (interrupt && log && answer.headers["content-type"]?.includes("text/event-stream")) {
            let pending = "";
            answer.setEncoding("utf8");
            answer.on("data", (chunk: string) => {
              pending += chunk;
              for (
                let separator = /\r?\n\r?\n/.exec(pending);
                separator !== null;
                separator = /\r?\n\r?\n/.exec(pending)
              ) {
                const end = separator.index + separator[0].length;
                const event = pending.slice(0, end);
                pending = pending.slice(end);
                response.write(event);
                const data = event
                  .split(/\r?\n/)
                  .filter((line) => line.startsWith("data:"))
                  .map((line) => line.slice(5).replace(/^ /, ""))
                  .join("\n");
                let delta: { type?: string; text?: string } | undefined;
                try {
                  const frame = JSON.parse(data);
                  if (frame?.type === "content_block_delta") delta = frame.delta;
                } catch {}
                if (!cut && delta?.type === "text_delta" && (delta.text?.length ?? 0) > 0) {
                  cut = true;
                  answer.pause();
                  appendFileSync(
                    log,
                    `${JSON.stringify({ ...seen, fixture: "interrupted after text delta" })}\n`
                  );
                  setTimeout(() => {
                    response.destroy();
                    answer.destroy();
                  }, 250);
                  return;
                }
              }
            });
            answer.on("end", () => response.end(pending));
            return;
          }
          answer.pipe(response);
        }
      );
      forwarded.on("error", () => {
        failure = "upstream-error";
        if (log) {
          appendFileSync(
            log,
            `${JSON.stringify({ ...seen, error: "model upstream connection failed" })}\n`
          );
        }
        if (response.headersSent) response.destroy();
        else response.writeHead(502).end("Model upstream connection failed");
      });
      response.on("close", () => {
        if (!response.writableFinished) forwarded.destroy();
      });
      forwarded.end(body);
    });
  });
}

if (import.meta.main) {
  const {
    MODEL_PROXY_UPSTREAM,
    MODEL_PROXY_TOKEN_FILE,
    MODEL_PROXY_LOCAL_KEY,
    MODEL_PROXY_AUTH_HEADER,
    MODEL_PROXY_LOG,
    MODEL_PROXY_ATTEMPTS_LOG,
    MODEL_PROXY_CONVERSATION,
  } = process.env;
  if (!MODEL_PROXY_UPSTREAM) throw new Error("Model proxy upstream URL is required");
  let projected: ProjectedCredential | undefined;
  if (MODEL_PROXY_TOKEN_FILE) {
    if (
      !MODEL_PROXY_LOCAL_KEY ||
      (MODEL_PROXY_AUTH_HEADER !== "authorization" && MODEL_PROXY_AUTH_HEADER !== "x-api-key")
    ) {
      throw new Error("Projected model proxy requires a local key and upstream auth header");
    }
    projected = {
      tokenFile: MODEL_PROXY_TOKEN_FILE,
      localKey: MODEL_PROXY_LOCAL_KEY,
      authHeader: MODEL_PROXY_AUTH_HEADER,
    };
  }
  const server = createModelProxy(
    new URL(MODEL_PROXY_UPSTREAM),
    projected,
    MODEL_PROXY_LOG,
    MODEL_PROXY_CONVERSATION === "1",
    MODEL_PROXY_ATTEMPTS_LOG
  );
  server.listen(0, "127.0.0.1", () => {
    const address = server.address();
    if (address && typeof address === "object") {
      console.log(`model request proxy listening on 127.0.0.1:${address.port}`);
    }
  });
}
