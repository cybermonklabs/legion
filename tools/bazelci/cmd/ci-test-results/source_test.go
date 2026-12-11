package main

import (
	"slices"
	"testing"
)

// tagOnlyDiff is the `git diff --unified=0` of a scratch clone of the BUILD files of internal/bus
// and internal/cistore at b7563a8277b6f7c0f422231635dc920d5f053ce0 after the external tag was
// added in each form a tag change takes: a line in a tags list, a new tags attribute with
// Gazelle's keep marker, and a one-line list rewritten one tag a line.
const tagOnlyDiff = `diff --git a/packages/envoy/internal/bus/BUILD.bazel b/packages/envoy/internal/bus/BUILD.bazel
index 371ab2e..c5e0d00 100644
--- a/packages/envoy/internal/bus/BUILD.bazel
+++ b/packages/envoy/internal/bus/BUILD.bazel
@@ -259,0 +260 @@ go_test(
+        "external",
diff --git a/packages/envoy/internal/cistore/BUILD.bazel b/packages/envoy/internal/cistore/BUILD.bazel
index 4615e2d..02d25e3 100644
--- a/packages/envoy/internal/cistore/BUILD.bazel
+++ b/packages/envoy/internal/cistore/BUILD.bazel
@@ -86,0 +87 @@ go_test(
+    tags = ["external"],  # keep
@@ -116 +117,4 @@ go_test_part(
-    tags = ["exclusive"],
+    tags = [
+        "exclusive",
+        "external",
+    ],
`

// withOtherDiff is the same diff after a test file was also added to bus_test's srcs, as a
// forced-control measurement adds one.
const withOtherDiff = `diff --git a/packages/envoy/internal/bus/BUILD.bazel b/packages/envoy/internal/bus/BUILD.bazel
index 371ab2e..ae28059 100644
--- a/packages/envoy/internal/bus/BUILD.bazel
+++ b/packages/envoy/internal/bus/BUILD.bazel
@@ -103,0 +104 @@ go_test(
+        "zz_forced_bus_test.go",
@@ -259,0 +261 @@ go_test(
+        "external",
diff --git a/packages/envoy/internal/cistore/BUILD.bazel b/packages/envoy/internal/cistore/BUILD.bazel
index 4615e2d..02d25e3 100644
--- a/packages/envoy/internal/cistore/BUILD.bazel
+++ b/packages/envoy/internal/cistore/BUILD.bazel
@@ -86,0 +87 @@ go_test(
+    tags = ["external"],  # keep
@@ -116 +117,4 @@ go_test_part(
-    tags = ["exclusive"],
+    tags = [
+        "exclusive",
+        "external",
+    ],
`

func TestMeasurementHunksClassifyTagChangesApartFromAnyOtherChange(t *testing.T) {
	t.Parallel()
	hunks := diffHunks([]byte(tagOnlyDiff))
	if len(hunks) != 3 || slices.ContainsFunc(hunks, func(h hunkRecord) bool { return h.Class != "external-tag" }) {
		t.Errorf("tag-only diff: %+v, want three external-tag hunks", hunks)
	}
	hunks = diffHunks([]byte(withOtherDiff))
	if other := otherPaths(hunks); len(hunks) != 4 || !slices.Equal(other, []string{"packages/envoy/internal/bus/BUILD.bazel"}) {
		t.Errorf("diff with a srcs line: %+v (other in %v), want four hunks, one other in internal/bus", hunks, other)
	}
}
