//go:build natslive

package native_test

import (
	"encoding/base64"
	"errors"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

type budgetVectors struct {
	FanoutCopyHeaderBaseBytes int `json:"fanout_copy_header_base_bytes"`
	RoleCopyHeaderMaxBytes    int `json:"role_copy_header_max_bytes"`
	SessionContextsMaxIDs     int `json:"session_contexts_max_ids"`
	CopyHeaderBounds          []struct {
		ContextCap                 int `json:"context_cap"`
		FanoutCopyHeaderMaxBytes   int `json:"fanout_copy_header_max_bytes"`
		CopyHeaderMaxBytes         int `json:"copy_header_max_bytes"`
		ServiceFrameHeaderMaxBytes int `json:"service_frame_header_max_bytes"`
	} `json:"copy_header_bounds"`
	RepublishHeaderGrowthBytes         int `json:"republish_header_growth_bytes"`
	SessionServiceFrameHeaderBaseBytes int `json:"session_service_frame_header_base_bytes"`
	RoleServiceFrameHeaderMaxBytes     int `json:"role_service_frame_header_max_bytes"`
	RoleServiceFrameMaxBytes           int `json:"role_service_frame_max_bytes"`
	JetStreamHeaderMaxBytes            int `json:"jetstream_header_max_bytes"`
	StoredReadPageMetadataMaxBytes     int `json:"stored_read_page_metadata_max_bytes"`
	HeaderBlocks                       []struct {
		Name       string      `json:"name"`
		ContextCap int         `json:"context_cap"`
		Headers    [][2]string `json:"headers"`
		Bytes      int         `json:"bytes"`
		Fits       bool        `json:"fits"`
	} `json:"header_blocks"`
	Stages []struct {
		SourceLimit               int64 `json:"source_limit"`
		ContextCap                int   `json:"context_cap"`
		MailboxMaxMsgSize         int64 `json:"mailbox_max_msg_size"`
		RepublishedFrameMaxBytes  int64 `json:"republished_frame_max_bytes"`
		ServiceFrameMaxBytes      int64 `json:"service_frame_max_bytes"`
		StoredReadItemMaxBytes    int64 `json:"stored_read_item_max_bytes"`
		StoredReadPageBudgetBytes int64 `json:"stored_read_page_budget_bytes"`
	} `json:"stages"`
	LargestSourceLimits []struct {
		Budget      string `json:"budget"`
		ContextCap  int    `json:"context_cap"`
		SourceLimit int64  `json:"source_limit"`
		Bytes       int64  `json:"bytes"`
	} `json:"largest_source_limits"`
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
	RoleServiceFrameTerms struct {
		HeaderBlockBytes int `json:"header_block_bytes"`
		BodyBytes        int `json:"body_bytes"`
		ControlLineBytes int `json:"control_line_bytes"`
		PayloadCRLFBytes int `json:"payload_crlf_bytes"`
	} `json:"role_service_frame_terms"`
}

func buildCopyHeader(t *testing.T, writer string, in copyHeaderInput) (native.Headers, error) {
	t.Helper()
	if writer == "fanout" {
		return native.BuildFanoutCopyHeader(native.FanoutCopy{
			SourceSubject:   in.SourceSubject,
			SourceStreamID:  in.SourceStreamID,
			SourceSeq:       in.SourceSeq,
			Sender:          in.Sender,
			PublicationID:   in.PublicationID.asWritten(t),
			OriginProject:   in.OriginProject,
			MailboxSubject:  in.MailboxSubject,
			MailboxStreamID: in.MailboxStreamID,
			SessionContexts: in.SessionContexts,
			ContextCap:      in.ContextCap,
			FencePartition:  in.FencePartition,
			FenceSeq:        in.FenceSeq,
			Nonce:           in.Nonce,
		})
	}
	return native.BuildRoleCopyHeader(native.RoleCopy{
		OriginSubject:   in.OriginSubject,
		Sender:          in.Sender,
		PublicationID:   in.PublicationID.asWritten(t),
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

// TestCopyHeaderBound holds the rebuilt copy header to its stated bound: the largest fan-out copy
// header block at context caps of 1, 8 and 64, Nats-TTL: 72h included, with the
// Envoy-Mailbox-Predecessor line at its longest that fan-out writes beside the builder's lines, is
// exactly FanoutCopyHeaderMaxBytes of its cap, the formula FanoutCopyHeaderBaseBytes + 26 +
// 65·cap − 1, whatever the source's own header block held; the largest role copy header is exactly
// RoleCopyHeaderMaxBytes; a block one byte over, one that copies the source's block and one of a
// larger cap each fail the size case; every stage budget and stored-read page holds the
// committed values, every header block under JetStream's header limit; the largest role service
// frame is the committed sum of its derivation's terms; and each budget takes the largest source
// limit whose budget stays at JSONSequenceMax or below, to its exact budget, and refuses that
// limit plus one.
func TestCopyHeaderBound(t *testing.T) {
	var digests digestVectors
	readVectors(t, "digest", &digests)
	var vectors budgetVectors
	readVectors(t, "budgets", &vectors)
	atLeast(t, "copy headers", len(digests.CopyHeaders), 7)
	atLeast(t, "copy header bounds", len(vectors.CopyHeaderBounds), 4)
	atLeast(t, "header blocks", len(vectors.HeaderBlocks), 6)
	atLeast(t, "stages", len(vectors.Stages), 5)
	atLeast(t, "pages", len(vectors.Pages), 3)
	atLeast(t, "takes", len(vectors.Takes), 5)
	atLeast(t, "largest source limits", len(vectors.LargestSourceLimits), 8)

	var largestCaps []int
	for _, vector := range digests.CopyHeaders {
		t.Run(vector.Name, func(t *testing.T) {
			headers, err := buildCopyHeader(t, vector.Writer, vector.Input)
			if err != nil {
				t.Fatalf("build: %v", err)
			}
			if got := pairsOf(headers); !slices.Equal(got, vector.Headers) {
				t.Fatalf("headers = %q,\nwant %q", got, vector.Headers)
			}
			contextCap := max(vector.Input.ContextCap, 1)
			size := encodedSize(t, headers)
			if size != vector.Bytes || !native.CopyHeaderFits(size, contextCap) {
				t.Fatalf("encoded %d bytes (fits %v under a cap of %d), want %d", size, native.CopyHeaderFits(size, contextCap), contextCap, vector.Bytes)
			}
			for _, source := range vector.Input.SourceHeaders {
				if slices.Contains(vector.Headers, source) {
					t.Errorf("the copy carries the source's header %q", source)
				}
			}
			if !vector.AtBound {
				return
			}
			if vector.Writer == "role" {
				if size != native.RoleCopyHeaderMaxBytes {
					t.Fatalf("the largest role copy header is %d bytes, want RoleCopyHeaderMaxBytes = %d", size, native.RoleCopyHeaderMaxBytes)
				}
				return
			}
			largestCaps = append(largestCaps, contextCap)
			if !slices.Contains(headers, native.HeaderField{Name: native.HeaderNatsTTL, Value: native.FanoutCopyTTL}) {
				t.Errorf("the largest copy header carries no %s: %s", native.HeaderNatsTTL, native.FanoutCopyTTL)
			}
			if len(vector.Input.SessionContexts) != contextCap {
				t.Errorf("the largest copy header names %d contexts, want its cap %d", len(vector.Input.SessionContexts), contextCap)
			}
			longest, err := native.FormatMailboxPredecessor(native.MailboxPredecessor{Seq: math.MaxUint64, UnixMs: native.MailboxPredecessorTimeMaxMs})
			if err != nil {
				t.Fatalf("the longest predecessor: %v", err)
			}
			size = encodedSize(t, append(slices.Clone(headers), native.HeaderField{Name: native.HeaderMailboxPredecessor, Value: longest}))
			formula := native.FanoutCopyHeaderBaseBytes + len(native.HeaderSessionContexts) + len(": ") + 65*contextCap - 1 + len("\r\n")
			bound, err := native.FanoutCopyHeaderMaxBytes(contextCap)
			if err != nil || size != formula || bound != formula {
				t.Fatalf("the largest copy header at a cap of %d is %d bytes, its bound %d (%v); want both %d", contextCap, size, bound, err, formula)
			}
			if native.CopyHeaderFits(size+1, contextCap) {
				t.Fatalf("a copy header one byte past the bound of a cap of %d fits it", contextCap)
			}
		})
	}
	if !slices.Equal(largestCaps, []int{1, 8, 64}) {
		t.Errorf("the largest copy headers are at caps %v, want 1, 8 and 64", largestCaps)
	}

	for name, pair := range map[string][2]int{
		"fan-out copy header base":   {native.FanoutCopyHeaderBaseBytes, vectors.FanoutCopyHeaderBaseBytes},
		"role copy header":           {native.RoleCopyHeaderMaxBytes, vectors.RoleCopyHeaderMaxBytes},
		"most context ids":           {native.SessionContextsMaxIDs, vectors.SessionContextsMaxIDs},
		"republish growth":           {native.RepublishHeaderGrowthBytes, vectors.RepublishHeaderGrowthBytes},
		"session service frame base": {native.SessionServiceFrameHeaderBaseBytes, vectors.SessionServiceFrameHeaderBaseBytes},
		"role service frame header":  {native.RoleServiceFrameHeaderMaxBytes, vectors.RoleServiceFrameHeaderMaxBytes},
		"role service frame":         {native.RoleServiceFrameMaxBytes, vectors.RoleServiceFrameMaxBytes},
		"JetStream header limit":     {native.JetStreamHeaderMaxBytes, vectors.JetStreamHeaderMaxBytes},
		"page metadata":              {native.StoredReadPageMetadataMaxBytes, vectors.StoredReadPageMetadataMaxBytes},
	} {
		if pair[0] != pair[1] {
			t.Errorf("%s = %d, committed %d", name, pair[0], pair[1])
		}
	}
	terms := vectors.RoleServiceFrameTerms
	if got, want := []int{terms.HeaderBlockBytes, terms.BodyBytes, terms.ControlLineBytes, terms.PayloadCRLFBytes},
		[]int{native.RoleServiceFrameHeaderMaxBytes, native.NotificationsSourceLimitMinBytes, native.NatsMaxControlLineBytes, len("\r\n")}; !slices.Equal(got, want) {
		t.Errorf("the largest role service frame's terms = %v, want its header block, the source-limit floor, the control line and the payload's CRLF, %v", got, want)
	}
	if sum := terms.HeaderBlockBytes + terms.BodyBytes + terms.ControlLineBytes + terms.PayloadCRLFBytes; sum != native.RoleServiceFrameMaxBytes {
		t.Errorf("the largest role service frame's terms sum to %d, RoleServiceFrameMaxBytes = %d", sum, native.RoleServiceFrameMaxBytes)
	}
	for _, bound := range vectors.CopyHeaderBounds {
		fanout, err1 := native.FanoutCopyHeaderMaxBytes(bound.ContextCap)
		copyBound, err2 := native.CopyHeaderMaxBytes(bound.ContextCap)
		service, err3 := native.ServiceFrameHeaderMaxBytes(bound.ContextCap)
		got := []int{fanout, copyBound, service}
		want := []int{bound.FanoutCopyHeaderMaxBytes, bound.CopyHeaderMaxBytes, bound.ServiceFrameHeaderMaxBytes}
		if err := errors.Join(err1, err2, err3); err != nil || !slices.Equal(got, want) {
			t.Errorf("context cap %d: bounds %v (%v), want %v", bound.ContextCap, got, err, want)
		}
		if copyBound+native.RepublishHeaderGrowthBytes > native.JetStreamHeaderMaxBytes || service > native.JetStreamHeaderMaxBytes {
			t.Errorf("context cap %d: a header block passes JetStream's %d-byte header limit", bound.ContextCap, native.JetStreamHeaderMaxBytes)
		}
	}
	for _, contextCap := range []int{0, native.SessionContextsMaxIDs + 1} {
		if _, err := native.CopyHeaderMaxBytes(contextCap); err == nil {
			t.Errorf("CopyHeaderMaxBytes(%d) has a bound, want a refusal", contextCap)
		}
	}

	for _, block := range vectors.HeaderBlocks {
		t.Run("size case: "+block.Name, func(t *testing.T) {
			size := encodedSize(t, headersOf(block.Headers))
			if fits := native.CopyHeaderFits(size, block.ContextCap); size != block.Bytes || fits != block.Fits {
				t.Fatalf("encoded %d bytes, fits %v under a cap of %d; want %d bytes, fits %v", size, fits, block.ContextCap, block.Bytes, block.Fits)
			}
		})
	}

	for _, stage := range vectors.Stages {
		mailbox, err1 := native.MailboxMaxMsgSize(stage.SourceLimit, stage.ContextCap)
		republished, err2 := native.RepublishedFrameMaxBytes(stage.SourceLimit, stage.ContextCap)
		service, err3 := native.ServiceFrameMaxBytes(stage.SourceLimit, stage.ContextCap)
		item, err4 := native.StoredReadItemMaxBytes(stage.SourceLimit)
		page, err5 := native.StoredReadPageBudgetBytes(stage.SourceLimit)
		got := []int64{mailbox, republished, service, item, page}
		want := []int64{stage.MailboxMaxMsgSize, stage.RepublishedFrameMaxBytes, stage.ServiceFrameMaxBytes, stage.StoredReadItemMaxBytes, stage.StoredReadPageBudgetBytes}
		if err := errors.Join(err1, err2, err3, err4, err5); err != nil || !slices.Equal(got, want) {
			t.Errorf("source limit %d, context cap %d: budgets %v (%v), want %v", stage.SourceLimit, stage.ContextCap, got, err, want)
		}
	}

	// The TypeScript twins compute each budget as a JavaScript number, exact up to JSONSequenceMax,
	// so both languages refuse a source limit whose budget passes it. Each budget has a vector at
	// the largest limit it takes at caps of 1 and 64, or one vector, which names no cap, where it
	// reads none.
	type budgetFunc = func(sourceLimit int64, contextCap int) (int64, error)
	budgets := map[string]struct {
		budget budgetFunc
		caps   []int
	}{
		"mailbox_max_msg_size":        {native.MailboxMaxMsgSize, []int{1, 64}},
		"republished_frame_max_bytes": {native.RepublishedFrameMaxBytes, []int{1, 64}},
		"service_frame_max_bytes":     {native.ServiceFrameMaxBytes, []int{1, 64}},
		"stored_read_item_max_bytes": {func(sourceLimit int64, _ int) (int64, error) {
			return native.StoredReadItemMaxBytes(sourceLimit)
		}, []int{0}},
		"stored_read_page_budget_bytes": {func(sourceLimit int64, _ int) (int64, error) {
			return native.StoredReadPageBudgetBytes(sourceLimit)
		}, []int{0}},
	}
	covered := map[string][]int{}
	for _, vector := range vectors.LargestSourceLimits {
		entry, ok := budgets[vector.Budget]
		if !ok {
			t.Errorf("a largest source limit names no budget: %q", vector.Budget)
			continue
		}
		covered[vector.Budget] = append(covered[vector.Budget], vector.ContextCap)
		if got, err := entry.budget(vector.SourceLimit, vector.ContextCap); err != nil || got != vector.Bytes {
			t.Errorf("%s(%d, cap %d) = %d (%v), want %d", vector.Budget, vector.SourceLimit, vector.ContextCap, got, err, vector.Bytes)
		}
		if got, err := entry.budget(vector.SourceLimit+1, vector.ContextCap); err == nil {
			t.Errorf("%s(%d, cap %d) = %d, want a refusal", vector.Budget, vector.SourceLimit+1, vector.ContextCap, got)
		}
	}
	for name, entry := range budgets {
		if !slices.Equal(covered[name], entry.caps) {
			t.Errorf("%s has largest source limits at caps %v, want %v", name, covered[name], entry.caps)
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
		StreamID: longestStreamID,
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
