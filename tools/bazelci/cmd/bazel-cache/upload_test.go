package main

import (
	"bytes"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/bazelci/bucket"
)

// The fixture pairs the cases read, by their set and name.
const (
	artifacts = "artifacts"
	uploads   = "uploads"
)

// The upload runs nothing of an artifact: an executable script and a BUILD file in the cache
// artifact are neither run nor written, a blob no entry names is not written, and every file it
// extracts is left without an execute bit.
func TestUploadRunsNothingFromTheArtifacts(t *testing.T) {
	h := newHarness(t)
	h.gh.addRun(runSpec{id: 161, event: "merge_group", branch: "gh-readonly-queue/main/pr-4-" + strings.Repeat("d", 40), attempts: oneAttempt("success")})
	s := stage(t, artifacts, "executed", 161, 1)
	ran := filepath.Join(t.TempDir(), "ran")
	script := []byte("#!/bin/sh\ntouch " + ran + "\n")
	hash := sha256Hex(script)
	for _, f := range []struct {
		path string
		data []byte
	}{
		{"run-me.sh", script},
		{"BUILD", []byte("sh_binary(name = \"run-me\", srcs = [\"run-me.sh\"])\n")},
		{filepath.Join("bazel-new", "cas", hash[:2], hash), script},
		{filepath.Join("bazel-new", "run-me.sh"), script},
	} {
		path := filepath.Join(s.cache, f.path)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, f.data, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	h.gh.addJob(161, s.job, t0.Add(10*time.Minute))
	h.upload(161, 1, "workflow_run").require(t, 0)
	if _, err := os.Stat(ran); err == nil {
		t.Errorf("the planted script ran")
	}
	h.absent(bucket.Shared.CAS(hash))
	for _, name := range h.fake.Names() {
		if o, _ := h.fake.Object(name); bytes.Equal(o.Data, script) {
			t.Errorf("the bucket holds the planted script's bytes at %s", name)
		}
	}
	h.requirePass(bucket.Shared.AC(digestOf(t, artifacts, "executed", "//:pass_test")), cacheEntry(t, s.cache, "ac", digestOf(t, artifacts, "executed", "//:pass_test")))
}

// expireTags are the tags of an object a lifecycle rule may delete.
var expireTags = map[string]string{bucket.ExpireTag: "yes"}

// Without the role's credentials in the environment the upload fails, says so, and sends the
// bucket nothing.
func TestUploadWithoutCredentialsWritesNothing(t *testing.T) {
	h := newHarness(t)
	t.Setenv("AWS_ACCESS_KEY_ID", "")
	h.gh.addRun(runSpec{id: 391, event: "merge_group", branch: "gh-readonly-queue/main/pr-24-" + strings.Repeat("c", 40), attempts: oneAttempt("failure")})
	h.gh.addJob(391, stage(t, uploads, "flip-fail", 391, 1).job, t0.Add(10*time.Minute))
	h.upload(391, 1, "workflow_run").require(t, 1, "upload of run 391 attempt 1: no AWS credentials", "nothing written")
	h.requireNoRequest()
}

// The program prints the GitHub ID token's issuer, audience and expiry, for the audience the
// writer role trusts, and the expiry of the AWS credentials the role's session gave, and never a
// token's or a key's value.
func TestUploadPrintsTheCredentialsClaimsAndNoToken(t *testing.T) {
	h := newHarness(t)
	h.gh.addRun(runSpec{id: 371, event: "merge_group", branch: "gh-readonly-queue/main/pr-21-" + strings.Repeat("f", 40), attempts: oneAttempt("success")})
	h.gh.addJob(371, stage(t, artifacts, "executed", 371, 1).job, t0.Add(10*time.Minute))
	idExpiry := time.Date(2026, 12, 5, 23, 0, 0, 0, time.UTC)
	idToken, request := credentialServers(t, "sts.amazonaws.com", idExpiry)
	// configure-aws-credentials' aws-expiration output: the session's expiry as JSON, quotes and
	// all.
	r := h.upload(371, 1, "workflow_run", "--credential-expiry", `"2026-12-06T00:00:00.000Z"`)
	r.require(t, 0,
		"GitHub ID token: issuer https://token.actions.githubusercontent.com, audience sts.amazonaws.com, expires 2026-12-05T23:00:00Z",
		"AWS credentials: expire 2026-12-06T00:00:00Z")
	for _, secret := range []string{idToken, request, testAccessKey, testSecretKey, testSessionToken} {
		if strings.Contains(r.out, secret) {
			t.Errorf("the output holds a token's or a key's value %q", secret)
		}
	}
}

// executedDigest is the action digest of the first executed spawn of label with the mnemonic given.
func executedDigest(t *testing.T, set, name, label, mnemonic string) string {
	t.Helper()
	a := fixture(t, set, name)
	for i := range a.Log.Spawns {
		if s := &a.Log.Spawns[i]; s.TargetLabel == label && s.Mnemonic == mnemonic && !s.CacheHit && s.Digest != nil {
			return s.Digest.Hash
		}
	}
	t.Fatalf("%s/%s has no executed %s spawn of %s", set, name, mnemonic, label)
	return ""
}

// rowsOf reads the index rows of the digest in the namespace.
func rowsOf(t *testing.T, h *harness, ns bucket.Namespace, digest string) []row {
	t.Helper()
	var rows []row
	for _, o := range rowObjects(h, ns, digest) {
		r, err := decodeRow(o.Data)
		if err != nil {
			t.Fatalf("%s: %v", o.Name, err)
		}
		rows = append(rows, r)
	}
	return rows
}

// s3Of is an S3 client of the harness's stand-in, with the credentials the harness put in the
// environment.
func s3Of(h *harness) *bucket.S3 {
	h.t.Helper()
	creds, err := bucket.EnvironmentCredentials()
	if err != nil {
		h.t.Fatal(err)
	}
	return bucket.NewS3(bucket.S3Options{Bucket: testBucket, Region: testRegion, Endpoint: h.endpoint, Credentials: creds, HTTPClient: http.DefaultClient})
}
