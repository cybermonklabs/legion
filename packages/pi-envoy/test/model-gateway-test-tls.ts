import { generateKeyPairSync, type KeyObject, sign, X509Certificate } from "node:crypto";

function der(tag: number, ...parts: Buffer[]): Buffer {
  const size = parts.reduce((total, part) => total + part.length, 0);
  if (size < 128) return Buffer.concat([Buffer.from([tag, size]), ...parts]);
  const length: number[] = [];
  for (let rest = size; rest > 0; rest = Math.floor(rest / 256)) length.unshift(rest & 0xff);
  return Buffer.concat([Buffer.from([tag, 0x80 | length.length, ...length]), ...parts]);
}

function sequence(...parts: Buffer[]): Buffer {
  return der(0x30, ...parts);
}

function oid(first: number, second: number, ...arcs: number[]): Buffer {
  const encoded: number[] = [];
  for (let arc of [first * 40 + second, ...arcs]) {
    const bytes = [arc & 0x7f];
    for (arc = Math.floor(arc / 128); arc > 0; arc = Math.floor(arc / 128)) {
      bytes.unshift(0x80 | (arc & 0x7f));
    }
    encoded.push(...bytes);
  }
  return der(0x06, Buffer.from(encoded));
}

function certificateTime(ms: number): Buffer {
  const date = new Date(ms);
  const time = date.toISOString().slice(0, 19).replace(/[-:T]/g, "");
  const useUtcTime = date.getUTCFullYear() >= 1950 && date.getUTCFullYear() < 2050;
  return der(useUtcTime ? 0x17 : 0x18, Buffer.from(`${useUtcTime ? time.slice(2) : time}Z`));
}

function commonName(value: string): Buffer {
  return sequence(der(0x31, sequence(oid(2, 5, 4, 3), der(0x0c, Buffer.from(value)))));
}

function extension(id: Buffer, value: Buffer, critical = false): Buffer {
  const octets = der(0x04, value);
  return critical ? sequence(id, der(0x01, Buffer.from([0xff])), octets) : sequence(id, octets);
}

interface CertificateFields {
  readonly serial: number;
  readonly issuer: Buffer;
  readonly subject: Buffer;
  readonly validity: Buffer;
  readonly publicKey: KeyObject;
  readonly signingKey: KeyObject;
  readonly extensions: readonly Buffer[];
}

const ecdsaWithSha256 = sequence(oid(1, 2, 840, 10045, 4, 3, 2));

function certificate(fields: CertificateFields): string {
  const tbs = sequence(
    der(0xa0, der(0x02, Buffer.from([2]))),
    der(0x02, Buffer.from([fields.serial])),
    ecdsaWithSha256,
    fields.issuer,
    fields.validity,
    fields.subject,
    fields.publicKey.export({ type: "spki", format: "der" }),
    der(0xa3, sequence(...fields.extensions))
  );
  const signature = sign("sha256", tbs, { key: fields.signingKey, dsaEncoding: "der" });
  return new X509Certificate(
    sequence(tbs, ecdsaWithSha256, der(0x03, Buffer.from([0]), signature))
  ).toString();
}

function makeTestTls() {
  const day = 86_400_000;
  const now = Date.now();
  const validity = sequence(certificateTime(now - day), certificateTime(now + day));
  const curve = { namedCurve: "P-256" };
  const basicConstraints = extension(
    oid(2, 5, 29, 19),
    sequence(der(0x01, Buffer.from([0xff]))),
    true
  );
  const keyCertSign = extension(oid(2, 5, 29, 15), der(0x03, Buffer.from([2, 0x04])), true);

  function makeCa(label: string, serial: number) {
    const { publicKey, privateKey } = generateKeyPairSync("ec", curve);
    const name = commonName(label);
    const cert = certificate({
      serial,
      issuer: name,
      subject: name,
      validity,
      publicKey,
      signingKey: privateKey,
      extensions: [basicConstraints, keyCertSign],
    });
    return { name, cert, privateKey };
  }

  const ca = makeCa("pi-envoy test CA", 1);
  const unrelated = makeCa("pi-envoy unrelated test CA", 2);
  const { publicKey, privateKey } = generateKeyPairSync("ec", curve);
  const subjectAltName = extension(
    oid(2, 5, 29, 17),
    sequence(der(0x87, Buffer.from([127, 0, 0, 1])), der(0x82, Buffer.from("localhost")))
  );
  const serverAuth = extension(oid(2, 5, 29, 37), sequence(oid(1, 3, 6, 1, 5, 5, 7, 3, 1)));
  const cert = certificate({
    serial: 3,
    issuer: ca.name,
    subject: commonName("localhost"),
    validity,
    publicKey,
    signingKey: ca.privateKey,
    extensions: [subjectAltName, serverAuth],
  });
  return {
    testCa: ca.cert,
    unrelatedTestCa: unrelated.cert,
    testServerTls: { cert, key: privateKey.export({ type: "pkcs8", format: "pem" }) },
  };
}

export const { testCa, unrelatedTestCa, testServerTls } = makeTestTls();
