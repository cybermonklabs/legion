import { brokerTokenClient } from "../../../packages/cipher-client/src/environment";

try {
  const [path, project, title, parent] = process.argv.slice(2);
  const {
    DISPATCH_SESSION_ID: session,
    DISPATCH_URL: origin,
    DISPATCH_TOKEN_BROKER: broker,
  } = process.env;
  const creating = path === "/api/v1/issues" || path === "/api/v2/issues";
  const selecting = /^\/api\/v2\/issues\/[A-Z0-9]+-\d+\/plans\/[0-9a-f-]{36}$/.test(path ?? "");
  if (!session || !origin || broker !== "1" || !(creating || selecting) || !project) {
    throw new Error("invalid probe inputs");
  }
  if (creating && !title) throw new Error("issue title required");
  const method = creating ? "POST" : "PUT";
  const body = creating
    ? { project, title, force: true, ...(parent ? { parent } : {}) }
    : JSON.parse(Buffer.from(project, "base64url").toString("utf8"));
  const made = await brokerTokenClient(process.env, session);
  if (!made) throw new Error("missing broker client");
  try {
    const target = new URL(path, origin).href;
    const signal = AbortSignal.timeout(30_000);
    const { accessToken } = await made.client.token(signal, { waitForReady: true });
    const proof = await made.client.key.proof({ method, url: target, accessToken });
    const response = await fetch(target, {
      method,
      signal,
      redirect: "manual",
      headers: {
        Authorization: `DPoP ${accessToken}`,
        DPoP: proof,
        "Content-Type": "application/json",
        "Idempotency-Key": crypto.randomUUID(),
      },
      body: JSON.stringify({
        ...body,
        actor: { kind: "session", id: session },
      }),
    });
    const bodyText = response.ok ? undefined : await response.text();
    if (response.ok) await response.body?.cancel();
    console.log(JSON.stringify({ status: response.status, session, body: bodyText }));
  } finally {
    made.client.close();
  }
} catch {
  console.error("issue-create pod request did not complete");
  process.exitCode = 1;
}
