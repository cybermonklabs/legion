package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func sealedTestObject(t *testing.T, g *fakeGoogle, data []byte) (*sealedBucket, sealedObject) {
	t.Helper()
	const name = sealedTestPrefix + "rows.copy"
	g.objects[name] = &fakeSealedObject{data: data, key: g.key, generation: 7}
	client := newSealedClient(g.services())
	key, err := (&sealedOptions{KeySecret: sealedTestSecret}).readKey(t.Context(), client)
	if err != nil {
		t.Fatal(err)
	}
	listed, err := client.list(t.Context(), sealedTestBucket, sealedTestPrefix)
	if err != nil {
		t.Fatal(err)
	}
	if len(listed) != 1 || listed[0].name != name {
		t.Fatalf("the list is %+v, want %s alone", listed, name)
	}
	return &sealedBucket{client: client, name: sealedTestBucket, key: key}, listed[0]
}

func readSealedTestObject(t *testing.T, bucket *sealedBucket, object sealedObject, from, to int64) ([]byte, error) {
	t.Helper()
	body := bucket.open(t.Context(), object, from, to, 2)
	defer func() { _ = body.Close() }()
	return io.ReadAll(body)
}

// TestABrokenTransferGoesOnAtItsByte: each range breaks once in its middle, the first token is
// refused after some reads, and the server fails the first requests. The object still arrives whole,
// no byte is asked for twice, and one new token is enough.
func TestABrokenTransferGoesOnAtItsByte(t *testing.T) {
	t.Parallel()
	g := newFakeGoogle(t)
	g.failures, g.firstTokenUses = 2, 20
	data := bytes.Repeat([]byte("0123456789abcde\n"), 100_000)
	served := 0
	broken := map[int]bool{}
	g.cut = func(_ string, from, last int) int {
		sent := last - from + 1
		if !broken[last] {
			broken[last] = true
			sent /= 2
		}
		served += sent
		return sent
	}
	bucket, object := sealedTestObject(t, g, data)
	got, err := readSealedTestObject(t, bucket, object, 5, int64(len(data)-5))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, data[5:len(data)-5]) {
		t.Errorf("%d bytes arrived, and they are not the %d asked for", len(got), len(data)-10)
	}
	reads, tokens := g.counted(object.name)
	if served != len(data)-10 || reads < 2*len(broken) || len(broken) < 20 {
		t.Errorf("the server sent %d bytes of %d in %d reads of %d ranges", served, len(data)-10, reads, len(broken))
	}
	if tokens != 2 {
		t.Errorf("the client asked for %d tokens, want 2", tokens)
	}
}

// TestATransferThatAlwaysBreaksIsGivenUp: the error names the object and the byte, and the client
// asked six times.
func TestATransferThatAlwaysBreaksIsGivenUp(t *testing.T) {
	t.Parallel()
	g := newFakeGoogle(t)
	g.cut = func(string, int, int) int { return 0 }
	bucket, object := sealedTestObject(t, g, []byte("1\tone\n"))
	_, err := readSealedTestObject(t, bucket, object, 0, object.size)
	if want := object.name + ": the transfer broke at byte 0"; err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "(try 6 of 6)") {
		t.Errorf("the read gives %v, want %q and the number of tries", err, want)
	}
	if reads, _ := g.counted(object.name); reads != sealedTries {
		t.Errorf("the client asked %d times, want %d", reads, sealedTries)
	}
}

// TestARefusedReadIsAskedOnceAndSaysWhy: an answer that asking again cannot change ends the read,
// and the error holds nothing of the answer's body, which quotes the request's headers.
func TestARefusedReadIsAskedOnceAndSaysWhy(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(*testing.T, *fakeGoogle, *sealedBucket, *sealedObject)
		want   string
	}{
		{"another key", func(t *testing.T, _ *fakeGoogle, bucket *sealedBucket, _ *sealedObject) {
			other := filepath.Join(t.TempDir(), "key")
			if err := os.WriteFile(other, newSealedTestKey(t), 0o600); err != nil {
				t.Fatal(err)
			}
			key, err := (&sealedOptions{KeyFile: other}).readKey(t.Context(), bucket.client)
			if err != nil {
				t.Fatal(err)
			}
			bucket.key = key
		}, "400 Bad Request: it is sealed with another key than the one given"},
		{"no key on the object", func(_ *testing.T, g *fakeGoogle, _ *sealedBucket, object *sealedObject) {
			g.objects[object.name].key, object.keySHA256 = nil, ""
		}, "400 Bad Request: the bucket lists no customer's key for it"},
		{"another generation", func(_ *testing.T, g *fakeGoogle, _ *sealedBucket, object *sealedObject) {
			g.objects[object.name].generation++
		}, "412 Precondition Failed: its generation is no longer 7"},
		{"a deleted object", func(_ *testing.T, _ *fakeGoogle, _ *sealedBucket, object *sealedObject) {
			object.name += "-gone"
		}, "404 Not Found: the bucket listed it at the restore's start"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := newFakeGoogle(t)
			bucket, object := sealedTestObject(t, g, []byte("1\tone\n"))
			tc.change(t, g, bucket, &object)
			_, err := readSealedTestObject(t, bucket, object, 0, object.size)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("the read gives %v, want %q", err, tc.want)
			}
			if strings.Contains(err.Error(), sealedTestRow) || strings.Contains(err.Error(), sealedTestToken) {
				t.Errorf("the error quotes the answer's body: %v", err)
			}
			if reads, _ := g.counted(object.name); reads > 1 {
				t.Errorf("the client asked %d times, want once", reads)
			}
		})
	}
}

// TestASealedDumpsKeyIs32BytesThatOnlyItsOwnerMayRead: a key of another length is refused without
// its value, from a file and from a secret, and so is a file that others may read.
func TestASealedDumpsKeyIs32BytesThatOnlyItsOwnerMayRead(t *testing.T) {
	t.Parallel()
	const planted = "example-key-material-of-32-bytes"
	for _, tc := range []struct {
		value string
		mode  os.FileMode
		want  string
	}{
		{planted, 0o600, ""},
		{planted, 0o400, ""},
		{planted, 0o640, "has the mode 640"},
		{planted, 0o604, "has the mode 604"},
		{planted[1:], 0o600, "is not 32 bytes long"},
		{planted + "\n", 0o600, "is not 32 bytes long"},
	} {
		t.Run(fmt.Sprintf("%d bytes with mode %o", len(tc.value), tc.mode), func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "key")
			if err := os.WriteFile(path, []byte(tc.value), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(path, tc.mode); err != nil {
				t.Fatal(err)
			}
			_, err := (&sealedOptions{KeyFile: path}).readKey(t.Context(), nil)
			sealedTestRefusal(t, err, tc.want, planted[1:])
			if tc.mode != 0o600 {
				return
			}
			g := newFakeGoogle(t)
			g.key = []byte(tc.value)
			_, err = (&sealedOptions{KeySecret: sealedTestSecret}).readKey(t.Context(), newSealedClient(g.services()))
			sealedTestRefusal(t, err, tc.want, planted[1:])
		})
	}
}

func sealedTestRefusal(t *testing.T, err error, want, planted string) {
	t.Helper()
	switch {
	case want == "" && err != nil:
		t.Errorf("the key is refused: %v", err)
	case want != "" && (err == nil || !strings.Contains(err.Error(), want)):
		t.Errorf("the key gives %v, want %q", err, want)
	case err != nil && strings.Contains(err.Error(), planted):
		t.Errorf("the refusal quotes the key: %v", err)
	}
}

// TestTheRestoreRefusesASealedDumpsFlagsThatDoNotGoTogether: each refusal comes before the restore
// reads its -dsn-file, which does not exist here.
func TestTheRestoreRefusesASealedDumpsFlagsThatDoNotGoTogether(t *testing.T) {
	t.Parallel()
	const sum = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	missing := filepath.Join(t.TempDir(), "missing")
	bucket := []string{"-dump-bucket", sealedTestBucket, "-dump-prefix", sealedTestPrefix}
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"whole", append(bucket[:4:4], "-dump-key-secret", sealedTestSecret, "-dump-manifest-sha256", sum), "read -dsn-file"},
		{"no prefix", []string{"-dump-bucket", sealedTestBucket, "-dump-key-secret", sealedTestSecret, "-dump-manifest-sha256", sum}, "-dump-prefix is required"},
		{"no key", append(bucket[:4:4], "-dump-manifest-sha256", sum), "-dump-key-secret or -dump-key-file is required"},
		{"two keys", append(bucket[:4:4], "-dump-key-secret", sealedTestSecret, "-dump-key-file", missing, "-dump-manifest-sha256", sum), "never both"},
		{"the latest key", append(bucket[:4:4], "-dump-key-secret", strings.TrimSuffix(sealedTestSecret, "3")+"latest", "-dump-manifest-sha256", sum), "whose number is never latest"},
		{"no checksum", append(bucket[:4:4], "-dump-key-secret", sealedTestSecret), "-dump-manifest-sha256 is required"},
		{"a short checksum", append(bucket[:4:4], "-dump-key-secret", sealedTestSecret, "-dump-manifest-sha256", sum[1:]), "-dump-manifest-sha256 is required"},
		{"a directory too", append(bucket[:4:4], "-dump", missing), "is required, never two"},
		{"a seed too", append(bucket[:2:2], "-seed-manifest", missing), "is required, never two"},
		{"a key for a directory", []string{"-dump", missing, "-dump-prefix", "dumps/test/", "-dump-key-secret", sealedTestSecret}, "go with -dump-bucket"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if err := runRestore(append(tc.args, "-dsn-file", missing)); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("the restore gives %v, want %q", err, tc.want)
			}
		})
	}
}
