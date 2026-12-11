//go:build natslive

package native_test

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// readDeliveryVectors decodes packages/contracts/fixtures/envoy-native/<name>, which the
// TypeScript twins run too (src/envoy-native-*.test.ts): one set of vectors, so a case added for
// either language is run by both and the two implementations cannot drift apart. A vector's
// sequences are decimal strings, since a JSON number holds no 64-bit sequence exactly in
// TypeScript.
func readDeliveryVectors(t *testing.T, name string, into any) {
	t.Helper()
	raw, err := os.ReadFile("../../../contracts/fixtures/envoy-native/" + name)
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	if err := json.Unmarshal(raw, into); err != nil {
		t.Fatalf("decode %s: %v", name, err)
	}
}

type digestVectors struct {
	PublicationDigests []struct {
		Name               string `json:"name"`
		Sender             string `json:"sender"`
		PublicationID      string `json:"publication_id"`
		DestinationSubject string `json:"destination_subject"`
		Digest             string `json:"digest"`
	} `json:"publication_digests"`
	EqualConcatenations      [][]string `json:"equal_concatenations"`
	PublicationDigestHeaders []struct {
		Name  string `json:"name"`
		Value string `json:"value"`
		OK    bool   `json:"ok"`
	} `json:"publication_digest_headers"`
	CopyIDs []struct {
		Name           string `json:"name"`
		Digest         string `json:"digest"`
		MailboxSubject string `json:"mailbox_subject"`
		CopyID         string `json:"copy_id"`
	} `json:"copy_ids"`
	CopyHeaders []struct {
		Name    string          `json:"name"`
		Writer  string          `json:"writer"`
		Input   copyHeaderInput `json:"input"`
		Headers [][2]string     `json:"headers"`
		Bytes   int             `json:"bytes"`
	} `json:"copy_headers"`
	CopyHeaderMaxBytes int `json:"copy_header_max_bytes"`
}

type copyHeaderInput struct {
	SourceSubject   string      `json:"source_subject"`
	SourceStreamID  string      `json:"source_stream_id"`
	SourceSeq       uint64      `json:"source_seq,string"`
	SourceHeaders   [][2]string `json:"source_headers"`
	OriginSubject   string      `json:"origin_subject"`
	Sender          string      `json:"sender"`
	PublicationID   string      `json:"publication_id"`
	OriginProject   string      `json:"origin_project"`
	MailboxSubject  string      `json:"mailbox_subject"`
	MailboxStreamID string      `json:"mailbox_stream_id"`
	FencePartition  uint64      `json:"fence_partition,string"`
	FenceSeq        uint64      `json:"fence_seq,string"`
	Nonce           string      `json:"nonce"`
	Predecessor     uint64      `json:"predecessor,string"`
}

// headerMap is a vector's header pairs as a nats.Header holds them.
func headerMap(pairs [][2]string) map[string][]string {
	headers := make(map[string][]string, len(pairs))
	for _, pair := range pairs {
		headers[pair[0]] = append(headers[pair[0]], pair[1])
	}
	return headers
}

// TestPublicationDigestVectors runs the committed publication digest vectors (empty fields,
// multi-byte UTF-8, a sender ending with the start of the publication id, subjects at the longest
// admitted subject), the tuples whose plain concatenations are equal, which the length prefixes
// keep apart, the Envoy-Publication-Digest header's decode and the copy ids.
func TestPublicationDigestVectors(t *testing.T) {
	var vectors digestVectors
	readDeliveryVectors(t, "digest.json", &vectors)
	if len(vectors.PublicationDigests) < 10 || len(vectors.EqualConcatenations) < 2 || len(vectors.PublicationDigestHeaders) < 8 || len(vectors.CopyIDs) < 4 {
		t.Fatalf("digest.json holds fewer vectors than it did when this was written: %d digests, %d groups, %d headers, %d copy ids",
			len(vectors.PublicationDigests), len(vectors.EqualConcatenations), len(vectors.PublicationDigestHeaders), len(vectors.CopyIDs))
	}
	tuples := map[string][3]string{}
	for _, vector := range vectors.PublicationDigests {
		tuples[vector.Name] = [3]string{vector.Sender, vector.PublicationID, vector.DestinationSubject}
		t.Run(vector.Name, func(t *testing.T) {
			digest, err := native.ComputePublicationDigest(vector.Sender, vector.PublicationID, vector.DestinationSubject)
			if err != nil {
				t.Fatalf("ComputePublicationDigest: %v", err)
			}
			if got := digest.String(); got != vector.Digest {
				t.Fatalf("digest = %s, want %s", got, vector.Digest)
			}
		})
	}
	for _, group := range vectors.EqualConcatenations {
		seen := map[native.PublicationDigest]string{}
		for _, name := range group {
			tuple, ok := tuples[name]
			if !ok {
				t.Fatalf("no digest vector %q", name)
			}
			digest, err := native.ComputePublicationDigest(tuple[0], tuple[1], tuple[2])
			if err != nil {
				t.Fatal(err)
			}
			if other, taken := seen[digest]; taken {
				t.Errorf("%q and %q concatenate to one string and share digest %s: the length prefixes must keep them apart", other, name, digest)
			}
			seen[digest] = name
		}
	}
	for _, vector := range vectors.PublicationDigestHeaders {
		t.Run("header: "+vector.Name, func(t *testing.T) {
			digest, err := native.ParsePublicationDigest(vector.Value)
			if (err == nil) != vector.OK {
				t.Fatalf("ParsePublicationDigest(%q) error = %v, want taken %v", vector.Value, err, vector.OK)
			}
			if vector.OK && digest.String() != vector.Value {
				t.Fatalf("ParsePublicationDigest(%q) = %s", vector.Value, digest)
			}
		})
	}
	if _, err := native.ComputePublicationDigest("\xff", "", ""); err == nil {
		t.Error("a sender that is not UTF-8 has a digest, which TypeScript cannot compute")
	}
	for _, vector := range vectors.CopyIDs {
		t.Run("copy id: "+vector.Name, func(t *testing.T) {
			digest, err := native.ParsePublicationDigest(vector.Digest)
			if err != nil {
				t.Fatal(err)
			}
			id, err := native.CopyID(digest, vector.MailboxSubject)
			if err != nil {
				t.Fatalf("CopyID: %v", err)
			}
			if id != vector.CopyID {
				t.Fatalf("copy id = %s, want %s", id, vector.CopyID)
			}
		})
	}
}
