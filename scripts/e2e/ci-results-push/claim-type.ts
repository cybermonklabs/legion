// Requests a GitHub Actions OIDC ID token for the probe audience `ci-results-claim-type`,
// decodes its JWT payload, and prints one line naming the JSON type of `check_run_id`
// (`string`, `number`, or `absent`), and no part of the token.

const requestUrl = process.env.ACTIONS_ID_TOKEN_REQUEST_URL;
const requestToken = process.env.ACTIONS_ID_TOKEN_REQUEST_TOKEN;

if (!requestUrl || !requestToken) {
  console.error(
    "claim-type: ACTIONS_ID_TOKEN_REQUEST_URL and ACTIONS_ID_TOKEN_REQUEST_TOKEN are required"
  );
  process.exit(1);
}

const separator = requestUrl.includes("?") ? "&" : "?";
const url = `${requestUrl}${separator}audience=ci-results-claim-type`;

const response = await fetch(url, {
  headers: {
    Accept: "application/json; api-version=2.0",
    Authorization: `Bearer ${requestToken}`,
  },
});

if (!response.ok) {
  console.error(`claim-type: OIDC token request returned HTTP ${response.status}`);
  process.exit(1);
}

const body = (await response.json()) as { value?: unknown };
if (typeof body.value !== "string") {
  console.error("claim-type: OIDC token response had no string value");
  process.exit(1);
}

const parts = body.value.split(".");
if (parts.length !== 3 || !parts[1]) {
  console.error("claim-type: OIDC token is not a three-part JWT");
  process.exit(1);
}

const payloadText = Buffer.from(parts[1], "base64url").toString("utf8");
const payload = JSON.parse(payloadText) as Record<string, unknown>;

let claimType: string;
if (!Object.hasOwn(payload, "check_run_id") || payload.check_run_id === undefined) {
  claimType = "absent";
} else {
  claimType = typeof payload.check_run_id;
}

console.log(`check_run_id claim type: ${claimType}`);
