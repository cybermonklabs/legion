//go:build natslive

package native_test

import (
	"encoding/base64"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

type budgetVectors struct {
	CopyHeaderMaxBytes             int `json:"copy_header_max_bytes"`
	FanoutCopyHeaderMaxBytes       int `json:"fanout_copy_header_max_bytes"`
	RoleCopyHeaderMaxBytes         int `json:"role_copy_header_max_bytes"`
	RepublishHeaderGrowthBytes     int `json:"republish_header_growth_bytes"`
	ServiceFrameHeaderMaxBytes     int `json:"service_frame_header_max_bytes"`
	JetStreamHeaderMaxBytes        int `json:"jetstream_header_max_bytes"`
	StoredReadPageMetadataMaxBytes int `json:"stored_read_page_metadata_max_bytes"`
	HeaderBlocks                   []struct {
		Name    string      `json:"name"`
		Headers [][2]string `json:"headers"`
		Bytes   int         `json:"bytes"`
		Fits    bool        `json:"fits"`
	} `json:"header_blocks"`
	Stages []struct {
		SourceLimit               int64 `json:"source_limit"`
		MailboxMaxMsgSize         int64 `json:"mailbox_max_msg_size"`
		RepublishedFrameMaxBytes  int64 `json:"republished_frame_max_bytes"`
		ServiceFrameMaxBytes      int64 `json:"service_frame_max_bytes"`
		StoredReadItemMaxBytes    int64 `json:"stored_read_item_max_bytes"`
		StoredReadPageBudgetBytes int64 `json:"stored_read_page_budget_bytes"`
	} `json:"stages"`
	Pages []struct {
		Name string `json:"name"`
		Page struct {
			StreamID string `json:"stream_id"`
			Messages []struct {
				Seq            uint64 `json:"seq,string"`
				Subject        string `json:"subject"`
				StoredAtNs     int64  `json:"stored_at_ns,string"`
				EnvelopeBase64 string `json:"envelope_base64"`
			} `json:"messages"`
			NextSeq uint64 `json:"next_seq,string"`
			Gap     *struct {
				Kind     string `json:"kind"`
				FirstSeq uint64 `json:"first_seq,string"`
			} `json:"gap"`
			BoundEnded bool `json:"bound_ended"`
		} `json:"page"`
		Encoded   string  `json:"encoded"`
		ItemBytes []int64 `json:"item_bytes"`
	} `json:"pages"`
	Takes []struct {
		Name        string  `json:"name"`
		ItemBytes   []int64 `json:"item_bytes"`
		BudgetBytes int64   `json:"budget_bytes"`
		MaxItems    int     `json:"max_items"`
		Taken       int     `json:"taken"`
	} `json:"takes"`
}

func buildCopyHeader(writer string, in copyHeaderInput) (native.Headers, error) {
	if writer == "fanout" {
		return native.BuildFanoutCopyHeader(native.FanoutCopy{
			SourceSubject:   in.SourceSubject,
			SourceStreamID:  in.SourceStreamID,
			SourceSeq:       in.SourceSeq,
			SourceHeaders:   headerMap(in.SourceHeaders),
			Sender:          in.Sender,
			PublicationID:   in.PublicationID,
			OriginProject:   in.OriginProject,
			MailboxSubject:  in.MailboxSubject,
			MailboxStreamID: in.MailboxStreamID,
			FencePartition:  in.FencePartition,
			FenceSeq:        in.FenceSeq,
			Nonce:           in.Nonce,
		})
	}
	return native.BuildRoleCopyHeader(native.RoleCopy{
		OriginSubject:   in.OriginSubject,
		Sender:          in.Sender,
		PublicationID:   in.PublicationID,
		OriginProject:   in.OriginProject,
		MailboxSubject:  in.MailboxSubject,
		MailboxStreamID: in.MailboxStreamID,
		Predecessor:     in.Predecessor,
	})
}

func pairsOf(headers native.Headers) [][2]string {
	pairs := make([][2]string, len(headers))
	for i, field := range headers {
		pairs[i] = [2]string{field.Name, field.Value}
	}
	return pairs
}

func encodedSize(t *testing.T, headers native.Headers) int {
	t.Helper()
	block, err := native.EncodeHeaderBlock(headers)
	if err != nil {
		t.Fatalf("EncodeHeaderBlock: %v", err)
	}
	return len(block)
}

func headersOf(pairs [][2]string) native.Headers {
	headers := make(native.Headers, len(pairs))
	for i, pair := range pairs {
		headers[i] = native.HeaderField{Name: pair[0], Value: pair[1]}
	}
	return headers
}

// TestCopyHeaderBound holds the rebuilt copy header to its stated bound: the largest copy header
// block, Nats-TTL: 72h included, is exactly CopyHeaderMaxBytes whatever the source's own header
// block held, a block one byte over, one that copies the source's block and one whose bound left
// out Nats-TTL each fail the size case, and every stage budget and stored-read page holds the
// committed values, every header block under JetStream's header limit.
func TestCopyHeaderBound(t *testing.T) {
	var digests digestVectors
	readDeliveryVectors(t, "digest.json", &digests)
	var vectors budgetVectors
	readDeliveryVectors(t, "budgets.json", &vectors)
	if len(digests.CopyHeaders) < 4 || len(vectors.HeaderBlocks) < 5 || len(vectors.Stages) < 5 || len(vectors.Pages) < 3 || len(vectors.Takes) < 5 {
		t.Fatalf("the vectors hold fewer cases than they did when this was written")
	}

	for _, vector := range digests.CopyHeaders {
		t.Run(vector.Name, func(t *testing.T) {
			headers, err := buildCopyHeader(vector.Writer, vector.Input)
			if err != nil {
				t.Fatalf("build: %v", err)
			}
			if got := pairsOf(headers); !slices.Equal(got, vector.Headers) {
				t.Fatalf("headers = %q,\nwant %q", got, vector.Headers)
			}
			size := encodedSize(t, headers)
			if size != vector.Bytes || !native.CopyHeaderFits(size) {
				t.Fatalf("encoded %d bytes (fits %v), want %d within %d", size, native.CopyHeaderFits(size), vector.Bytes, native.CopyHeaderMaxBytes)
			}
			for _, source := range vector.Input.SourceHeaders {
				if slices.Contains(vector.Headers, source) {
					t.Errorf("the copy carries the source's header %q", source)
				}
			}
		})
	}
	largest := digests.CopyHeaders[0]
	headers, err := buildCopyHeader(largest.Writer, largest.Input)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(headers, native.HeaderField{Name: native.HeaderNatsTTL, Value: native.FanoutCopyTTL}) {
		t.Errorf("the largest copy header carries no %s: %s", native.HeaderNatsTTL, native.FanoutCopyTTL)
	}
	if size := encodedSize(t, headers); size != native.CopyHeaderMaxBytes || size != digests.CopyHeaderMaxBytes {
		t.Errorf("the largest copy header is %d bytes, want the bound %d (committed %d)", size, native.CopyHeaderMaxBytes, digests.CopyHeaderMaxBytes)
	}
	bulky := largest.Input
	bulky.SourceHeaders = [][2]string{{"X-Source-Bulk", strings.Repeat("b", 60000)}}
	if again, err := buildCopyHeader(largest.Writer, bulky); err != nil || !slices.Equal(again, headers) {
		t.Errorf("a 60000-byte source header block changed the copy header: %v", err)
	}

	for name, pair := range map[string][2]int{
		"copy header":            {native.CopyHeaderMaxBytes, vectors.CopyHeaderMaxBytes},
		"fan-out copy header":    {native.FanoutCopyHeaderMaxBytes, vectors.FanoutCopyHeaderMaxBytes},
		"role copy header":       {native.RoleCopyHeaderMaxBytes, vectors.RoleCopyHeaderMaxBytes},
		"republish growth":       {native.RepublishHeaderGrowthBytes, vectors.RepublishHeaderGrowthBytes},
		"service frame header":   {native.ServiceFrameHeaderMaxBytes, vectors.ServiceFrameHeaderMaxBytes},
		"JetStream header limit": {native.JetStreamHeaderMaxBytes, vectors.JetStreamHeaderMaxBytes},
		"page metadata":          {native.StoredReadPageMetadataMaxBytes, vectors.StoredReadPageMetadataMaxBytes},
	} {
		if pair[0] != pair[1] {
			t.Errorf("%s bound = %d, committed %d", name, pair[0], pair[1])
		}
	}
	if native.CopyHeaderMaxBytes+native.RepublishHeaderGrowthBytes > native.JetStreamHeaderMaxBytes || native.ServiceFrameHeaderMaxBytes > native.JetStreamHeaderMaxBytes {
		t.Errorf("a header block passes JetStream's %d-byte header limit", native.JetStreamHeaderMaxBytes)
	}

	for _, block := range vectors.HeaderBlocks {
		t.Run("size case: "+block.Name, func(t *testing.T) {
			size := encodedSize(t, headersOf(block.Headers))
			if size != block.Bytes || native.CopyHeaderFits(size) != block.Fits {
				t.Fatalf("encoded %d bytes, fits %v; want %d bytes, fits %v", size, native.CopyHeaderFits(size), block.Bytes, block.Fits)
			}
		})
	}

	for _, stage := range vectors.Stages {
		mailbox, err1 := native.MailboxMaxMsgSize(stage.SourceLimit)
		republished, err2 := native.RepublishedFrameMaxBytes(stage.SourceLimit)
		service, err3 := native.ServiceFrameMaxBytes(stage.SourceLimit)
		item, err4 := native.StoredReadItemMaxBytes(stage.SourceLimit)
		page, err5 := native.StoredReadPageBudgetBytes(stage.SourceLimit)
		got := []int64{mailbox, republished, service, item, page}
		want := []int64{stage.MailboxMaxMsgSize, stage.RepublishedFrameMaxBytes, stage.ServiceFrameMaxBytes, stage.StoredReadItemMaxBytes, stage.StoredReadPageBudgetBytes}
		if err := errors.Join(err1, err2, err3, err4, err5); err != nil || !slices.Equal(got, want) {
			t.Errorf("source limit %d: budgets %v (%v), want %v", stage.SourceLimit, got, err, want)
		}
	}

	for _, vector := range vectors.Pages {
		t.Run("page: "+vector.Name, func(t *testing.T) {
			page := native.StoredReadPage{StreamID: vector.Page.StreamID, NextSeq: vector.Page.NextSeq, BoundEnded: vector.Page.BoundEnded}
			if vector.Page.Gap != nil {
				page.Gap = &native.CatchupGap{Kind: vector.Page.Gap.Kind, FirstSeq: vector.Page.Gap.FirstSeq}
			}
			var sizes []int64
			for _, message := range vector.Page.Messages {
				envelope, err := base64.StdEncoding.DecodeString(message.EnvelopeBase64)
				if err != nil {
					t.Fatal(err)
				}
				item := native.StoredReadItem{Seq: message.Seq, Subject: message.Subject, StoredAt: time.Unix(0, message.StoredAtNs), Envelope: envelope}
				size, err := native.StoredReadItemBytes(item)
				if err != nil {
					t.Fatal(err)
				}
				sizes = append(sizes, size)
				page.Messages = append(page.Messages, item)
			}
			encoded, err := native.EncodeStoredReadPage(page)
			if err != nil {
				t.Fatalf("EncodeStoredReadPage: %v", err)
			}
			if string(encoded) != vector.Encoded {
				t.Fatalf("page = %s,\nwant %s", encoded, vector.Encoded)
			}
			if !slices.Equal(sizes, vector.ItemBytes) {
				t.Fatalf("item sizes = %v, want %v", sizes, vector.ItemBytes)
			}
		})
	}

	for _, vector := range vectors.Takes {
		taken, err := native.StoredReadPageTake(vector.ItemBytes, vector.BudgetBytes, vector.MaxItems)
		if err != nil || taken != vector.Taken {
			t.Errorf("%s: took %d (%v), want %d", vector.Name, taken, err, vector.Taken)
		}
	}

	// The item bound is the codec's own: an envelope at the source limit and a subject at the
	// subject bound whose every byte takes JSON's longest escape encode to exactly the bound, and
	// a page of the longest metadata and that item fills the page budget exactly.
	const sourceLimit = 65537
	item := native.StoredReadItem{
		Seq:      native.JSONSequenceMax,
		Subject:  strings.Repeat("\x01", native.SubjectMaxBytes),
		StoredAt: time.Unix(0, 1765492620123456789),
		Envelope: make([]byte, sourceLimit),
	}
	itemSize, err := native.StoredReadItemBytes(item)
	if err != nil {
		t.Fatal(err)
	}
	if itemMax, _ := native.StoredReadItemMaxBytes(sourceLimit); itemSize != itemMax {
		t.Errorf("the largest item encodes to %d bytes, its bound is %d", itemSize, itemMax)
	}
	encoded, err := native.EncodeStoredReadPage(native.StoredReadPage{
		StreamID: strings.Repeat("s", native.StreamIDMaxBytes),
		Messages: []native.StoredReadItem{item},
		NextSeq:  native.JSONSequenceMax,
		Gap:      &native.CatchupGap{Kind: native.GapKindStreamReplaced, FirstSeq: native.JSONSequenceMax},
	})
	if err != nil {
		t.Fatal(err)
	}
	budget, _ := native.StoredReadPageBudgetBytes(sourceLimit)
	if int64(len(encoded)) != budget {
		t.Errorf("the largest page of one source encodes to %d bytes, the page budget is %d", len(encoded), budget)
	}
	if taken, _ := native.StoredReadPageTake([]int64{itemSize}, budget, native.StoredReadPageMaxItems); taken != 1 {
		t.Errorf("the page budget takes %d sources of the largest admitted size, want 1", taken)
	}
}
