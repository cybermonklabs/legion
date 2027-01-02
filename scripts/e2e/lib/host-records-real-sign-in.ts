import { readFileSync, writeFileSync } from "node:fs";

/**
 * Registers one session at the real broker of scripts/e2e/native-services.sh, as the daemon does for a pod, and leaves the pod's own
 * token for the session's sign-in in a file. Arguments: the file that names the services, the session, the token's file, and the session
 * whose pod it is where that is another one, and the time at which the broker hears of it, in milliseconds. Prints when the broker had it.
 */
const [servicesFile = "", session = "", tokenFile = "", podOf = session, dueAt = "0"] = process.argv.slice(2);
const services = JSON.parse(readFileSync(servicesFile, "utf8")) as Record<string, string>;
const named = (name: string): string => {
  const value = services[name];
  if (!value) throw new Error(`${servicesFile} names no ${name}`);
  return value;
};
async function post(url: string, body: object, bearer?: string): Promise<Record<string, string>> {
  const answer = await fetch(url, {
    method: "POST",
    headers: { "Content-Type": "application/json", ...(bearer === undefined ? {} : { Authorization: `Bearer ${bearer}` }) },
    body: JSON.stringify(body),
  });
  const text = await answer.text();
  if (!answer.ok) throw new Error(`${new URL(url).pathname} answered ${answer.status}: ${text.slice(0, 400)}`);
  return JSON.parse(text) as Record<string, string>;
}
const mint = async (who: "agent" | "registrar", audience: string): Promise<string> => {
  const { token } = await post(`${named("issuer")}/_dev/mint`, {
    subject: named(who),
    audience,
    pod_uid: who === "agent" ? `pod-of-${podOf}` : "pod-of-registrar",
  });
  if (!token) throw new Error("the issuer minted no token");
  return token;
};
await Bun.sleep(Math.max(0, Number(dueAt) - Date.now() - 2_000));
const registration = { pod_token: await mint("agent", named("enrolAudience")), session };
const registrar = await mint("registrar", named("enrolAudience"));
const token = await mint("agent", named("exchangeAudience"));
await Bun.sleep(Math.max(0, Number(dueAt) - Date.now()));
await post(`${named("broker")}/v1/oauth/exchange/pod-sessions`, registration, registrar);
console.log(JSON.stringify({ registeredAt: Date.now() }));
writeFileSync(tokenFile, token, { mode: 0o600 });
