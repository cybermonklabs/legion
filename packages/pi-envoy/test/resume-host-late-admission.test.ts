// External-only control of the genuine undeclared-reader pre-hook guard. Strict bad-state SDK
// admission is tested separately and is not delayed: no state, I/O result or hook is invented.
import { afterEach, expect, test } from "bun:test";
import { writeFile } from "node:fs/promises";
import * as path from "node:path";
import type { Cleanup } from "@legion/pi-shared/test/omp-harness";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { assertPrefixBeforeFirstHook } from "./resume-host-coverage";
import {
  digest,
  jsonLines,
  life,
  prepareRecord,
  privateSnapshot,
  prompt,
  required,
  restorationEffects,
  restore,
  seedBytes,
  startProof,
  TWO_LIFE_GUARD_MS,
  textOf,
  withoutResume,
} from "./resume-host-fixture";

const control = process.env.LEGION_RESUME_NEGATIVE_CONTROL === "late-admission";
const enabled =
  control ||
  (process.env.LEGION_RESUME_PROOF === "1" &&
    (process.env.LEGION_RESUME_BACKEND ?? "file") === "file");
const cleanup: Cleanup = [];
afterEach(async () => {
  for (const close of cleanup.splice(0).reverse()) await close();
}, TWO_LIFE_GUARD_MS);

test.skipIf(!enabled)(
  "prefix admission must finish before the first real session_start hook",
  async () => {
    useRowGuard(TWO_LIFE_GUARD_MS);
    const output = path.join(
      required("LEGION_RESUME_PROOF_OUTPUT"),
      control ? "late-admission-control" : "undeclared-reader"
    );
    const readerOutput = path.join(output, "older-reader.jsonl");
    const proof = await startProof({
      output,
      cleanup,
      binary: control
        ? {
            file: required("LEGION_TEST_OMP_LATE_ADMISSION"),
            sha256: required("LEGION_TEST_OMP_LATE_ADMISSION_SHA256"),
          }
        : undefined,
      extensionsBefore: [
        path.join(import.meta.dir, "resume-host-admission-probe.ts"),
        path.join(import.meta.dir, "resume-host-undeclared-reader.ts"),
      ],
      env: {
        OMP_TEST_RESUME_ADMISSION_PROBE: path.join(output, "first-hook.jsonl"),
        OMP_TEST_RESUME_OLD_READER: readerOutput,
      },
    });
    await seedBytes(proof, 1_200_000);
    await prepareRecord(proof);
    const input = await textOf(proof);
    await writeFile(
      path.join(output, "late-admission-input.json"),
      JSON.stringify(
        {
          file: (await proof.pane.session()).file,
          bytes: Buffer.byteLength(input),
          sha256: digest(input),
        },
        null,
        2
      )
    );
    const resetPrivate = await privateSnapshot(proof, "late-admission-private");
    const from = proof.pane.requests.length;
    const effectsFrom = proof.services.effects.length;
    const candidate = await life(
      proof,
      async (rpc) => {
        await prompt(proof, rpc, "Read the actual older-entry result after startup.");
      },
      { fullAdmission: true, idStart: 0x74000000 }
    );
    const requests = proof.pane.requests
      .slice(from)
      .filter((request) => request.path === "/anthropic/v1/messages");
    expect(requests.length).toBeGreaterThan(0);
    const effects = proof.services.effects
      .slice(effectsFrom)
      .map(({ path, body }) => ({ path, body }));
    const restoration = restorationEffects(proof.pane.requests.slice(from));
    const provider = candidate.trace.findIndex((event) => event.event === "provider.request");
    const startup = candidate.trace
      .slice(0, provider)
      .filter((event) => event.event === "hook.begin" && event.hook === "session_start");
    const paths = startup.map((event) => event.extension);
    expect(new Set(paths).size, "no actual startup hook may run twice").toBe(paths.length);
    expect(paths).toContain(proof.entries.envoy);
    expect(paths).toContain(proof.entries.legion);
    const reader = (
      await jsonLines<{ loaded: boolean; first: string; firstHash: string }>(readerOutput)
    ).at(-1);
    expect(reader?.loaded).toBe(true);
    await restore(proof, withoutResume(input));
    await resetPrivate();
    const baselineFrom = proof.pane.requests.length;
    const fullEffectsFrom = proof.services.effects.length;
    await life(
      proof,
      async (rpc) => {
        await prompt(proof, rpc, "Read the actual older-entry result after startup.");
      },
      { partial: false, idStart: 0x74000000 }
    );
    expect(
      proof.pane.requests
        .slice(baselineFrom)
        .filter((request) => request.path === "/anthropic/v1/messages")
    ).toEqual(requests);
    const fullReader = (
      await jsonLines<{ loaded: boolean; first: string; firstHash: string }>(readerOutput)
    ).at(-1);
    expect(fullReader).toEqual(reader);
    expect(
      proof.services.effects.slice(fullEffectsFrom).map(({ path, body }) => ({ path, body }))
    ).toEqual(effects);
    expect(restorationEffects(proof.pane.requests.slice(baselineFrom))).toEqual(restoration);
    await writeFile(
      path.join(output, "undeclared-reader-comparison.json"),
      JSON.stringify(
        {
          fixture: digest(input),
          candidate,
          requests,
          effects,
          restoration,
          reader,
          fullReader,
        },
        null,
        2
      )
    );
    // The unchanged positive invariant MUST fail here on --late-admission: the scalar-only first
    // real hook saw partial history. Subsequent reader answers/provider requests remain genuine.
    assertPrefixBeforeFirstHook(candidate.trace);
  },
  TWO_LIFE_GUARD_MS
);
