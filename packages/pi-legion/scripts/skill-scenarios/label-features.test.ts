import { expect, test } from "bun:test";
import { writeFileSync } from "node:fs";
import path from "node:path";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { labelFeaturesCommand } from "./label-features";

const fresh = temporaryDirectories("label-features");

// Catches: a read that runs `go run` where the run names Bazel's build of label-features.go, one
// that runs a build where the run names none, or a named build that does not exist taken as unset.
test("label-features.go runs as the build SKILL_SCENARIOS_LABEL_FEATURES_PROGRAM names, by go run where it names none, and a named build that does not exist is refused", () => {
  const restore = captureEnvironment(["SKILL_SCENARIOS_LABEL_FEATURES_PROGRAM"]);
  try {
    delete process.env.SKILL_SCENARIOS_LABEL_FEATURES_PROGRAM;
    expect(labelFeaturesCommand()).toEqual([
      "go",
      "run",
      path.join(import.meta.dir, "label-features.go"),
    ]);
    const built = path.join(fresh("label-features-build"), "label_features");
    writeFileSync(built, "");
    process.env.SKILL_SCENARIOS_LABEL_FEATURES_PROGRAM = built;
    expect(labelFeaturesCommand()).toEqual([built]);
    process.env.SKILL_SCENARIOS_LABEL_FEATURES_PROGRAM = `${built}-missing`;
    expect(() => labelFeaturesCommand()).toThrow(
      `SKILL_SCENARIOS_LABEL_FEATURES_PROGRAM names ${JSON.stringify(`${built}-missing`)}, which does not exist`
    );
  } finally {
    restore();
  }
});
