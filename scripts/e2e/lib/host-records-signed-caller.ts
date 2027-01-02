import { readFileSync } from "node:fs";
import { newDpopKey } from "../../../packages/cipher-client/src/dpop";
import { projectedToken } from "../../../packages/cipher-client/src/projected-token";
import { BrokerTokenClient } from "../../../packages/cipher-client/src/token-client";

/**
 * Posts each body of a file to one address with a session's own token of the broker, and prints the answers. Arguments: the broker, the
 * session, the file with the token of its pod, the address, and the file with the bodies.
 */
const [brokerUrl = "", session = "", tokenFile = "", url = "", bodies = ""] = process.argv.slice(2);
const key = await newDpopKey();
const client = new BrokerTokenClient({ brokerUrl, key, subject: projectedToken(tokenFile, "the token's file"), session, paths: ["legacy"] });
const { accessToken } = await client.token();
const answers: { readonly status: number; readonly text: string }[] = [];
for (const body of JSON.parse(readFileSync(bodies, "utf8")) as readonly object[]) {
  const answer = await fetch(url, {
    method: "POST",
    headers: { "Content-Type": "application/json", Authorization: `DPoP ${accessToken}`, DPoP: await key.proof({ method: "POST", url, accessToken }) },
    body: JSON.stringify(body),
  });
  answers.push({ status: answer.status, text: (await answer.text()).slice(0, 1_500) });
}
console.log(JSON.stringify(answers));
process.exit(0);
