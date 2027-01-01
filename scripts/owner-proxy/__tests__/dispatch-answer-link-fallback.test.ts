import { expect, test } from "bun:test";
import { dispatchAnswerEventLink } from "../../../skills/owner-proxy/scripts/lib/dispatch-answer-receipt.ts";

const item = "dispatch://FIX-10/ask/4dbcfc25-3f8a-4a4f-98d6-bafa8941e2fd";

test.each(["https://dispatch.example-ns.svc.cluster.local:8766", "http://127.0.0.1:8766"])(
  "a receipt with an unattested API origin %s has no browser link",
  (apiOrigin) => {
    const env = process.env;
    const keys = [
      "DISPATCH_URL",
      "DISPATCH_PUBLIC_URL",
      "OWNER_PROXY_ISOLATED_DISPATCH_ATTESTATION",
      "OWNER_PROXY_ISOLATED_DISPATCH_ORIGIN",
    ];
    const prior = keys.map((key) => [key, env[key]] as const);
    try {
      for (const key of keys) delete env[key];
      env.DISPATCH_URL = apiOrigin;
      expect(dispatchAnswerEventLink(item, "questions", 42)).toBeUndefined();
      env.DISPATCH_PUBLIC_URL = "http://127.0.0.1:8766";
      expect(dispatchAnswerEventLink(item, "questions", 42)).toBeUndefined();
    } finally {
      for (const [key, value] of prior) {
        if (value === undefined) delete env[key];
        else env[key] = value;
      }
    }
  }
);

test.each([
  "https://[::ffff:127.0.0.1]:8766",
  "https://[2001:db8::4]",
  "https://192.0.2.4",
  "https://0x7f000001",
  "https://2130706433",
  "https://dispatch",
  "https://invalid_host.example",
  "https://-invalid.example",
])("the public receipt origin rejects %s", (origin) => {
  expect(dispatchAnswerEventLink(item, "questions", 42, origin)).toBeUndefined();
});
