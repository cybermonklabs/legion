//go:build natslive

package native_test

import (
	"bytes"
	"encoding/json"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/listenerwire/native/subjectspec"
)

type predecessorSeqVector struct {
	Session string `json:"session"`
	LastSeq uint64 `json:"last_seq,string"`
}

func predecessorEntries(values []predecessorSeqVector) []native.PredecessorSeq {
	entries := make([]native.PredecessorSeq, len(values))
	for i, value := range values {
		entries[i] = native.PredecessorSeq{Session: value.Session, LastSeq: value.LastSeq}
	}
	return entries
}

type inheritedRequestVector struct {
	Request  string                 `json:"request"`
	Progress []predecessorSeqVector `json:"progress"`
	From     *string                `json:"from"`
}

func (v inheritedRequestVector) native() native.InheritedReadRequest {
	r := native.InheritedReadRequest{Request: v.Request, Progress: predecessorEntries(v.Progress)}
	if v.From != nil {
		r.From = *v.From
	}
	return r
}

type inheritedAnswerVector struct {
	Request string                 `json:"request"`
	Covered []predecessorSeqVector `json:"covered"`
	Next    *string                `json:"next"`
}

func (v inheritedAnswerVector) native() native.InheritedReadAnswer {
	a := native.InheritedReadAnswer{Request: v.Request, Covered: predecessorEntries(v.Covered)}
	if v.Next != nil {
		a.Next = *v.Next
	}
	return a
}

// catchupRefusalVector is a form its decoder refuses, for its reason where it names one.
type catchupRefusalVector struct {
	Name    string      `json:"name"`
	Encoded string      `json:"encoded"`
	Splice  *byteSplice `json:"splice"`
	Reason  string      `json:"reason"`
}

func (v catchupRefusalVector) body() []byte {
	return spliced(v.Encoded, v.Splice)
}

type catchupFrameVector struct {
	Name  string `json:"name"`
	Input struct {
		Stored struct {
			Subject    string      `json:"subject"`
			Sequence   uint64      `json:"sequence,string"`
			StoredAtNs int64       `json:"stored_at_ns,string"`
			Headers    [][2]string `json:"headers"`
		} `json:"stored"`
		ReadStreamID string `json:"read_stream_id"`
		RequestID    string `json:"request_id"`
		LastSequence uint64 `json:"last_sequence,string"`
	} `json:"input"`
	Headers [][2]string     `json:"headers"`
	Frame   json.RawMessage `json:"frame"`
}

func checkCatchupFrame(t *testing.T, v catchupFrameVector) native.Frame {
	t.Helper()
	in := v.Input
	built, err := native.BuildServiceFrame(native.ServiceFrame{
		Kind: native.FrameKindCatchup,
		Stored: native.StoredCopy{
			Subject: in.Stored.Subject, Sequence: in.Stored.Sequence,
			StoredAt: time.Unix(0, in.Stored.StoredAtNs), Headers: headersOf(in.Stored.Headers).Map(),
		},
		ReadStreamID: in.ReadStreamID, RequestID: in.RequestID, LastSequence: in.LastSequence,
	})
	if err != nil || !slices.Equal(pairsOf(built), v.Headers) {
		t.Fatalf("BuildServiceFrame = %v (%v), want %v", built, err, v.Headers)
	}
	decoded, err := native.DecodeFrame(headersOf(v.Headers).Map(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := frameJSON(t, decoded), compactJSON(t, v.Frame); !bytes.Equal(got, want) {
		t.Fatalf("frame = %s, want %s", got, want)
	}
	return decoded
}

type inheritedReadVectors struct {
	ProgressReports []struct {
		Name    string                 `json:"name"`
		Report  []predecessorSeqVector `json:"report"`
		Encoded string                 `json:"encoded"`
	} `json:"progress_reports"`
	ProgressReportRefusals []catchupRefusalVector `json:"progress_report_refusals"`
	PredecessorMail        []struct {
		Name    string                 `json:"name"`
		Held    native.PredecessorMail `json:"held"`
		Encoded string                 `json:"encoded"`
	} `json:"predecessor_mail"`
	PredecessorMailRefusals []catchupRefusalVector `json:"predecessor_mail_refusals"`
	Requests                []struct {
		Name    string                 `json:"name"`
		Request inheritedRequestVector `json:"request"`
		Encoded string                 `json:"encoded"`
	} `json:"requests"`
	RequestRefusals []catchupRefusalVector `json:"request_refusals"`
	Answers         []struct {
		Name    string                `json:"name"`
		Answer  inheritedAnswerVector `json:"answer"`
		Encoded string                `json:"encoded"`
	} `json:"answers"`
	AnswerRefusals []catchupRefusalVector `json:"answer_refusals"`
	Within         []struct {
		Name         string                 `json:"name"`
		Report       []predecessorSeqVector `json:"report"`
		AnswerBefore *inheritedAnswerVector `json:"answer_before"`
		Within       bool                   `json:"within"`
	} `json:"within"`
	Takes []struct {
		Name         string   `json:"name"`
		Predecessors []string `json:"predecessors"`
		SourceLimit  int64    `json:"source_limit"`
		Taken        int      `json:"taken"`
		Refused      bool     `json:"refused"`
	} `json:"takes"`
	Pages []struct {
		Name            string                 `json:"name"`
		SourceLimit     int64                  `json:"source_limit"`
		PageBudgetBytes int64                  `json:"page_budget_bytes"`
		Chain           []predecessorSeqVector `json:"chain"`
		Reads           []struct {
			Request        inheritedRequestVector `json:"request"`
			RequestEncoded string                 `json:"request_encoded"`
			Taken          int                    `json:"taken"`
			AnswerEncoded  string                 `json:"answer_encoded"`
		} `json:"reads"`
	} `json:"pages"`
	Frames     []catchupFrameVector `json:"frames"`
	Acceptance []struct {
		Name    string `json:"name"`
		Context struct {
			Session       string   `json:"session"`
			RoleMailboxes []string `json:"role_mailboxes"`
			Pending       *struct {
				Kind    string   `json:"kind"`
				Request string   `json:"request"`
				Covered []string `json:"covered"`
			} `json:"pending"`
		} `json:"context"`
		Headers  [][2]string   `json:"headers"`
		Refused  *frameRefusal `json:"refused"`
		Accepted bool          `json:"accepted"`
	} `json:"acceptance"`
}

// TestInheritedReadVectors runs the shared report, predecessor-answer, inherited-read request,
// paged-answer and frame vectors. Every encoder is held to committed bytes; each decoder is held
// independently to committed fields, including each predecessor's sequence and the continuation,
// and refuses each refusal vector for its reason where it names one.
func TestInheritedReadVectors(t *testing.T) {
	var vectors inheritedReadVectors
	readVectors(t, "inherited-read", &vectors)
	atLeast(t, "progress reports", len(vectors.ProgressReports), 3)
	atLeast(t, "predecessor answers", len(vectors.PredecessorMail), 2)
	atLeast(t, "inherited requests", len(vectors.Requests), 3)
	atLeast(t, "inherited answers", len(vectors.Answers), 4)
	atLeast(t, "inherited pages", len(vectors.Pages), 1)
	atLeast(t, "inherited frames", len(vectors.Frames), 2)
	for _, v := range vectors.ProgressReports {
		t.Run(v.Name, func(t *testing.T) {
			want := predecessorEntries(v.Report)
			if raw, err := native.EncodeProgressReport(want); err != nil || string(raw) != v.Encoded {
				t.Fatalf("report bytes = %s (%v), want %s", raw, err, v.Encoded)
			}
			got, err := native.DecodeProgressReport([]byte(v.Encoded))
			if err != nil || !slices.Equal([]native.PredecessorSeq(got), want) {
				t.Fatalf("report = %+v (%v), want %+v", got, err, want)
			}
		})
	}
	for _, v := range vectors.PredecessorMail {
		t.Run(v.Name, func(t *testing.T) {
			if got := native.EncodePredecessorMail(v.Held); string(got) != v.Encoded {
				t.Fatalf("predecessor flag bytes = %s, want %s", got, v.Encoded)
			}
			if got, err := native.DecodePredecessorMail([]byte(v.Encoded)); err != nil || got != v.Held {
				t.Fatalf("predecessor flag = %t (%v), want %t", got, err, v.Held)
			}
		})
	}
	for _, v := range vectors.Requests {
		t.Run(v.Name, func(t *testing.T) {
			want := v.Request.native()
			if raw, err := native.EncodeInheritedReadRequest(want); err != nil || string(raw) != v.Encoded {
				t.Fatalf("request bytes = %s (%v), want %s", raw, err, v.Encoded)
			}
			if got, err := native.DecodeInheritedReadRequest([]byte(v.Encoded)); err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("request = %+v (%v), want %+v", got, err, want)
			}
		})
	}
	for _, v := range vectors.Answers {
		t.Run(v.Name, func(t *testing.T) {
			want := v.Answer.native()
			if raw, err := native.EncodeInheritedReadAnswer(want); err != nil || string(raw) != v.Encoded {
				t.Fatalf("answer bytes = %s (%v), want %s", raw, err, v.Encoded)
			}
			if got, err := native.DecodeInheritedReadAnswer([]byte(v.Encoded)); err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("answer = %+v (%v), want %+v", got, err, want)
			}
		})
	}
	refuse := func(rows []catchupRefusalVector, decode func([]byte) error) {
		t.Helper()
		for _, v := range rows {
			t.Run("refuses "+v.Name, func(t *testing.T) {
				if err := decode(v.body()); !refusedFor(err, v.Reason) {
					t.Fatalf("decoded %q (%v), want a refusal %s", v.body(), err, v.Reason)
				}
			})
		}
	}
	refuse(vectors.ProgressReportRefusals, func(raw []byte) error { _, err := native.DecodeProgressReport(raw); return err })
	refuse(vectors.PredecessorMailRefusals, func(raw []byte) error { _, err := native.DecodePredecessorMail(raw); return err })
	refuse(vectors.RequestRefusals, func(raw []byte) error { _, err := native.DecodeInheritedReadRequest(raw); return err })
	refuse(vectors.AnswerRefusals, func(raw []byte) error { _, err := native.DecodeInheritedReadAnswer(raw); return err })
	for _, v := range vectors.Within {
		t.Run(v.Name, func(t *testing.T) {
			var before *native.InheritedReadAnswer
			if v.AnswerBefore != nil {
				a := v.AnswerBefore.native()
				before = &a
			}
			if got := native.ProgressReportWithin(predecessorEntries(v.Report), before); got != v.Within {
				t.Fatalf("report within = %t, want %t", got, v.Within)
			}
		})
	}
	for _, v := range vectors.Takes {
		t.Run(v.Name, func(t *testing.T) {
			entries := make([]native.PredecessorSeq, len(v.Predecessors))
			for i, session := range v.Predecessors {
				entries[i] = native.PredecessorSeq{Session: session, LastSeq: 1}
			}
			got, err := native.InheritedReadPageTake(entries, v.SourceLimit)
			if v.Refused {
				if err == nil {
					t.Fatal("taken, want refused")
				}
			} else if err != nil || got != v.Taken {
				t.Fatalf("page take = %d (%v), want %d", got, err, v.Taken)
			}
		})
	}
	for _, v := range vectors.Pages {
		t.Run(v.Name, func(t *testing.T) {
			budget, err := native.StoredReadPageBudgetBytes(v.SourceLimit)
			if err != nil || budget != v.PageBudgetBytes || len(v.Reads) != 2 {
				t.Fatalf("page budget = %d (%v), reads = %d, want %d and 2 reads", budget, err, len(v.Reads), v.PageBudgetBytes)
			}
			rest := predecessorEntries(v.Chain)
			var before *native.InheritedReadAnswer
			for _, read := range v.Reads {
				req := read.Request.native()
				if raw, err := native.EncodeInheritedReadRequest(req); err != nil || string(raw) != read.RequestEncoded {
					t.Fatalf("continuing request differs from committed bytes: %v", err)
				}
				if got, err := native.DecodeInheritedReadRequest([]byte(read.RequestEncoded)); err != nil || !reflect.DeepEqual(got, req) {
					t.Fatalf("continuing request = %+v (%v), want %+v", got, err, req)
				}
				from := ""
				if before != nil {
					from = before.Next
				}
				if req.From != from || !native.ProgressReportWithin(req.Progress, before) {
					t.Fatal("the continuing request loses its predecessor or reports uncovered progress")
				}
				built, err := native.BuildInheritedReadAnswer(req.Request, rest, v.SourceLimit)
				if err != nil || len(built.Covered) != read.Taken || !slices.Equal(built.Covered, rest[:read.Taken]) {
					t.Fatalf("page covers %d predecessors (%v), want %d", len(built.Covered), err, read.Taken)
				}
				wantNext := ""
				if read.Taken < len(rest) {
					wantNext = rest[read.Taken].Session
				}
				if built.Next != wantNext {
					t.Fatal("the continuation is not the first predecessor left out")
				}
				raw, err := native.EncodeInheritedReadAnswer(built)
				if err != nil || string(raw) != read.AnswerEncoded || int64(len(raw)) > budget {
					t.Fatalf("page bytes differ from committed bytes or pass the budget (%v)", err)
				}
				if got, err := native.DecodeInheritedReadAnswer(raw); err != nil || !reflect.DeepEqual(got, built) {
					t.Fatalf("page decoder loses its covered list or continuation (%v)", err)
				}
				if built.Next != "" {
					if int64(len(raw)) != budget {
						t.Fatalf("first page is %d bytes, want exactly the budget %d", len(raw), budget)
					}
					tooMany := native.InheritedReadAnswer{Request: req.Request, Covered: rest[:read.Taken+1]}
					if read.Taken+1 < len(rest) {
						tooMany.Next = rest[read.Taken+1].Session
					}
					over, err := native.EncodeInheritedReadAnswer(tooMany)
					if err != nil || int64(len(over)) <= budget {
						t.Fatalf("the next entry fits the budget (%v), want it to overflow", err)
					}
				}
				rest = rest[read.Taken:]
				before = &built
			}
			if len(rest) != 0 || before.Next != "" {
				t.Fatal("the second page did not finish the chain")
			}
		})
	}
	for _, v := range vectors.Frames {
		t.Run(v.Name, func(t *testing.T) {
			f := checkCatchupFrame(t, v)
			owner := strings.Split(v.Input.Stored.Subject, ".")
			if f.MailboxSession != owner[4] || f.MailboxContext != owner[5] {
				t.Fatalf("frame names %s.%s, want predecessor mailbox %s.%s", f.MailboxSession, f.MailboxContext, owner[4], owner[5])
			}
		})
	}
	t.Run("a chain whose whole answer is one byte past the budget leaves its last entry to the next page",
		inheritedReadPageOneBytePastTheBudget)
	t.Run("a page whose covered entries fit the budget only without its next leaves its last covered entry to the next page",
		inheritedReadPageCountsItsNext)
}

// inheritedReadPageCountsItsNext holds the page to the budget with its next counted: covered entries
// that fit the budget exactly with no next leave their last entry to the next page, since naming the
// entry after them as next carries that answer past the budget.
func inheritedReadPageCountsItsNext(t *testing.T) {
	const sourceLimit = 87197
	const request = "0f1e2d3c4b5a69788796a5b4c3d2e1f0"
	budget, err := native.StoredReadPageBudgetBytes(sourceLimit)
	if err != nil {
		t.Fatal(err)
	}
	size := func(covered []native.PredecessorSeq, next string) int64 {
		raw, err := native.EncodeInheritedReadAnswer(native.InheritedReadAnswer{Request: request, Covered: covered, Next: next})
		if err != nil {
			t.Fatal(err)
		}
		return int64(len(raw))
	}
	entry := func(i, length int) native.PredecessorSeq {
		prefix := "ses_" + strconv.Itoa(i) + "_"
		return native.PredecessorSeq{Session: prefix + strings.Repeat("x", length-len(prefix)), LastSeq: 1}
	}
	var covered []native.PredecessorSeq
	for size(append(slices.Clip(covered), entry(len(covered), subjectspec.NativeSessionIDMaxBytes)), "") <= budget {
		covered = append(covered, entry(len(covered), subjectspec.NativeSessionIDMaxBytes))
	}
	last := entry(len(covered), 16)
	last = entry(len(covered), 16+int(budget-size(append(slices.Clip(covered), last), "")))
	covered = append(covered, last)
	next := entry(len(covered), subjectspec.NativeSessionIDMaxBytes)
	if size(covered, "") != budget || size(covered, next.Session) <= budget {
		t.Fatalf("covered answer is %d bytes without next and %d with it, want %d and more", size(covered, ""), size(covered, next.Session), budget)
	}
	chain := append(slices.Clip(covered), next)
	built, err := native.BuildInheritedReadAnswer(request, chain, sourceLimit)
	if err != nil {
		t.Fatal(err)
	}
	if raw, err := native.EncodeInheritedReadAnswer(built); err != nil || int64(len(raw)) > budget ||
		len(built.Covered) != len(covered)-1 || built.Next != last.Session {
		t.Fatalf("page covers %d of %d predecessors in %d bytes (%v), want %d within %d bytes", len(built.Covered), len(chain), len(raw), err, len(covered)-1, budget)
	}
}

// TestInheritedReadFrameAcceptanceVectors isolates mailbox coverage from the request id and kind.
func TestInheritedReadFrameAcceptanceVectors(t *testing.T) {
	var vectors inheritedReadVectors
	readVectors(t, "inherited-read", &vectors)
	atLeast(t, "acceptance cases", len(vectors.Acceptance), 13)
	for _, v := range vectors.Acceptance {
		t.Run(v.Name, func(t *testing.T) {
			frame, err := native.DecodeFrame(headersOf(v.Headers).Map(), nil)
			if v.Refused != nil {
				checkRefusal(t, err, v.Refused)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			c := native.FrameAcceptanceContext{Session: v.Context.Session, RoleMailboxes: v.Context.RoleMailboxes}
			if p := v.Context.Pending; p != nil {
				c.Pending = &native.PendingCatchupRequest{Kind: p.Kind, Request: p.Request, Covered: p.Covered}
			}
			if got := native.AcceptFrameMailbox(frame, c); got != v.Accepted {
				t.Fatalf("frame acceptance = %t, want %t", got, v.Accepted)
			}
			if v.Accepted && frame.Mailbox == native.MailboxKindSession && frame.MailboxSession != c.Session {
				frame.Kind = native.FrameKindRole
				if native.AcceptFrameMailbox(frame, c) {
					t.Fatal("a role frame takes a foreign session mailbox")
				}
			}
		})
	}
	accepted, uncovered := vectors.Acceptance[0], vectors.Acceptance[1]
	withoutSubject := func(headers [][2]string) [][2]string {
		return slices.DeleteFunc(slices.Clone(headers), func(pair [2]string) bool { return pair[0] == native.HeaderNatsSubject })
	}
	if !accepted.Accepted || uncovered.Accepted || !slices.Equal(withoutSubject(accepted.Headers), withoutSubject(uncovered.Headers)) {
		t.Fatal("the uncovered-mailbox refusal differs from the accepted case in another header")
	}
}

type roleCatchupRequestVector struct {
	Request   string `json:"request"`
	Project   string `json:"project"`
	Role      string `json:"role"`
	Position  uint64 `json:"position,string"`
	MaxFrames int    `json:"max_frames"`
	MaxBytes  int64  `json:"max_bytes"`
}

func (v roleCatchupRequestVector) native() native.RoleCatchupRequest {
	return native.RoleCatchupRequest{Request: v.Request, Project: v.Project, Role: v.Role, Position: v.Position, MaxFrames: v.MaxFrames, MaxBytes: v.MaxBytes}
}

type roleCatchupAnswerVector struct {
	Request         string            `json:"request"`
	MailboxStreamID string            `json:"mailbox_stream_id"`
	LastSeq         uint64            `json:"last_seq,string"`
	Gaps            []native.FrameGap `json:"gaps"`
}

func (v roleCatchupAnswerVector) native() native.RoleCatchupAnswer {
	return native.RoleCatchupAnswer{Request: v.Request, MailboxStreamID: v.MailboxStreamID, LastSeq: v.LastSeq, Gaps: v.Gaps}
}

// TestRoleCatchupVectors runs the shared request, frame-chain, answer and refusal vectors, each
// refusal for its reason where it names one. Gaps below the requested position remain evidence,
// and a descriptor uses GapRangeDigest, not GapDigest.
func TestRoleCatchupVectors(t *testing.T) {
	var vectors struct {
		Requests []struct {
			Name    string                   `json:"name"`
			Session string                   `json:"session"`
			Context string                   `json:"context"`
			Subject string                   `json:"subject"`
			Request roleCatchupRequestVector `json:"request"`
			Encoded string                   `json:"encoded"`
		} `json:"requests"`
		RequestRefusals []catchupRefusalVector `json:"request_refusals"`
		Frames          []catchupFrameVector   `json:"frames"`
		Answers         []struct {
			Name    string                  `json:"name"`
			Encoded string                  `json:"encoded"`
			Answer  roleCatchupAnswerVector `json:"answer"`
		} `json:"answers"`
		AnswerRefusals []catchupRefusalVector `json:"answer_refusals"`
	}
	readVectors(t, "role-catchup", &vectors)
	atLeast(t, "role requests", len(vectors.Requests), 2)
	atLeast(t, "role frames", len(vectors.Frames), 3)
	atLeast(t, "role answers", len(vectors.Answers), 2)
	for _, v := range vectors.Requests {
		t.Run(v.Name, func(t *testing.T) {
			if subject, err := native.RoleCatchupSubject(v.Session, v.Context); err != nil || subject != v.Subject {
				t.Fatalf("role subject = %s (%v), want %s", subject, err, v.Subject)
			}
			want := v.Request.native()
			if raw, err := native.EncodeRoleCatchupRequest(want); err != nil || string(raw) != v.Encoded {
				t.Fatalf("role request bytes = %s (%v), want %s", raw, err, v.Encoded)
			}
			if got, err := native.DecodeRoleCatchupRequest([]byte(v.Encoded)); err != nil || got != want {
				t.Fatalf("role request = %+v (%v), want %+v", got, err, want)
			}
		})
	}
	req := vectors.Requests[0].Request.native()
	previous := req.Position
	for _, v := range vectors.Frames {
		t.Run(v.Name, func(t *testing.T) {
			frame := checkCatchupFrame(t, v)
			if frame.Kind != native.FrameKindCatchup || frame.CatchupRequestID != req.Request || frame.LastSequence != previous {
				t.Fatalf("role frame breaks request chain at %d", previous)
			}
			previous = frame.Sequence
		})
	}
	if previous != vectors.Answers[0].Answer.LastSeq {
		t.Fatal("the answer does not name its last frame's sequence")
	}
	for _, v := range vectors.Answers {
		t.Run(v.Name, func(t *testing.T) {
			want := v.Answer.native()
			got, err := native.DecodeRoleCatchupAnswer([]byte(v.Encoded), req)
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("role answer = %+v (%v), want %+v", got, err, want)
			}
			if raw, err := native.EncodeRoleCatchupAnswer(want, req); err != nil || string(raw) != v.Encoded {
				t.Fatalf("role answer bytes = %s (%v), want %s", raw, err, v.Encoded)
			}
			for _, gap := range got.Gaps {
				if gap.Form == native.GapFormRange {
					subject, err := native.RoleMailboxSubject(req.Project, req.Role)
					if err != nil {
						t.Fatal(err)
					}
					digest, err := native.GapRangeDigest(subject, got.MailboxStreamID, *gap.From, *gap.Through)
					if err != nil || gap.Digest != digest || gap.CoveredSeq != nil {
						t.Fatalf("descriptor is not the range gap (%v)", err)
					}
				}
			}
		})
	}
	for _, v := range vectors.RequestRefusals {
		t.Run("refuses "+v.Name, func(t *testing.T) {
			if _, err := native.DecodeRoleCatchupRequest(v.body()); !refusedFor(err, v.Reason) {
				t.Fatalf("decoded (%v), want a refusal %s", err, v.Reason)
			}
		})
	}
	for _, v := range vectors.AnswerRefusals {
		t.Run("refuses "+v.Name, func(t *testing.T) {
			if _, err := native.DecodeRoleCatchupAnswer(v.body(), req); !refusedFor(err, v.Reason) {
				t.Fatalf("decoded (%v), want a refusal %s", err, v.Reason)
			}
		})
	}
}

// TestRoleCatchupPageBoundVectors runs the shared page-bound vectors: requests at each end of both
// bounds' ranges, each encoded to its bytes and decoded to both bounds; a refusal of each bound
// missing and of each one outside its range, each for its reason, which the encoder refuses too;
// and an answer to a request of one frame, which names the last frame of that page, below the
// tail, with no gap above it.
func TestRoleCatchupPageBoundVectors(t *testing.T) {
	var vectors struct {
		Frames     []catchupFrameVector `json:"frames"`
		PageBounds struct {
			Requests []struct {
				Name    string                   `json:"name"`
				Request roleCatchupRequestVector `json:"request"`
				Encoded string                   `json:"encoded"`
			} `json:"requests"`
			RequestRefusals []catchupRefusalVector `json:"request_refusals"`
			Answers         []struct {
				Name    string                   `json:"name"`
				Request roleCatchupRequestVector `json:"request"`
				Encoded string                   `json:"encoded"`
				Answer  roleCatchupAnswerVector  `json:"answer"`
			} `json:"answers"`
		} `json:"page_bounds"`
	}
	readVectors(t, "role-catchup", &vectors)
	bounds := vectors.PageBounds
	var frameBounds []int
	var byteBounds []int64
	for _, v := range bounds.Requests {
		frameBounds = append(frameBounds, v.Request.MaxFrames)
		byteBounds = append(byteBounds, v.Request.MaxBytes)
	}
	slices.Sort(frameBounds)
	slices.Sort(byteBounds)
	if !slices.Equal(frameBounds, []int{1, native.StoredReadPageMaxItems}) || !slices.Equal(byteBounds, []int64{native.RoleServiceFrameMaxBytes, native.JSONSequenceMax}) ||
		len(bounds.RequestRefusals) != 6 || len(bounds.Answers) != 1 {
		t.Fatalf("frame bounds %v, byte bounds %v, %d refusals and %d answers; want 1 and %d, %d and %d, 6 refusals and 1 answer",
			frameBounds, byteBounds, len(bounds.RequestRefusals), len(bounds.Answers), native.StoredReadPageMaxItems, native.RoleServiceFrameMaxBytes, int64(native.JSONSequenceMax))
	}
	for _, v := range bounds.Requests {
		t.Run(v.Name, func(t *testing.T) {
			want := v.Request.native()
			if raw, err := native.EncodeRoleCatchupRequest(want); err != nil || string(raw) != v.Encoded {
				t.Fatalf("role request bytes = %s (%v), want %s", raw, err, v.Encoded)
			}
			if got, err := native.DecodeRoleCatchupRequest([]byte(v.Encoded)); err != nil || got != want {
				t.Fatalf("role request = %+v (%v), want %+v", got, err, want)
			}
		})
	}
	for _, v := range bounds.RequestRefusals {
		t.Run("refuses "+v.Name, func(t *testing.T) {
			if _, err := native.DecodeRoleCatchupRequest(v.body()); !refusedFor(err, v.Reason) {
				t.Fatalf("decoded (%v), want a refusal %s", err, v.Reason)
			}
			var fields struct {
				Request   string `json:"request"`
				Project   string `json:"project"`
				Role      string `json:"role"`
				Position  uint64 `json:"position"`
				MaxFrames *int   `json:"max_frames"`
				MaxBytes  *int64 `json:"max_bytes"`
			}
			if err := json.Unmarshal([]byte(v.Encoded), &fields); err != nil || fields.MaxFrames == nil || fields.MaxBytes == nil {
				return
			}
			request := native.RoleCatchupRequest{Request: fields.Request, Project: fields.Project, Role: fields.Role, Position: fields.Position, MaxFrames: *fields.MaxFrames, MaxBytes: *fields.MaxBytes}
			if raw, err := native.EncodeRoleCatchupRequest(request); err == nil {
				t.Fatalf("encoded %s, want the refusal its decoder gives", raw)
			}
		})
	}
	for _, v := range bounds.Answers {
		t.Run(v.Name, func(t *testing.T) {
			req, want := v.Request.native(), v.Answer.native()
			got, err := native.DecodeRoleCatchupAnswer([]byte(v.Encoded), req)
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("role answer = %+v (%v), want %+v", got, err, want)
			}
			if raw, err := native.EncodeRoleCatchupAnswer(want, req); err != nil || string(raw) != v.Encoded {
				t.Fatalf("role answer bytes = %s (%v), want %s", raw, err, v.Encoded)
			}
			if req.MaxFrames < 1 || req.MaxFrames > len(vectors.Frames) {
				t.Fatalf("a page of %d frames of the %d the vectors hold", req.MaxFrames, len(vectors.Frames))
			}
			page := vectors.Frames[:req.MaxFrames]
			for _, frame := range page {
				if frame.Input.RequestID != req.Request {
					t.Fatalf("frame %s is of request %s, want %s", frame.Name, frame.Input.RequestID, req.Request)
				}
			}
			last, tail := page[len(page)-1].Input.Stored.Sequence, vectors.Frames[len(vectors.Frames)-1].Input.Stored.Sequence
			if got.LastSeq != last || got.LastSeq >= tail {
				t.Fatalf("last_seq = %d, want the page's last frame %d, below the tail %d", got.LastSeq, last, tail)
			}
			for i, gap := range got.Gaps {
				highest := gap.CoveredSeq
				if gap.Form == native.GapFormRange {
					highest = gap.Through
				}
				if highest == nil || *highest > got.LastSeq {
					t.Fatalf("gap %d is above last_seq %d", i, got.LastSeq)
				}
			}
		})
	}
}

// TestTheLargestRoleServiceFrame builds the largest role frame with BuildServiceFrame: a role copy
// whose header block is at its bound, its subjects at SubjectMaxBytes, its project at
// ProjectKeyMaxBytes, its stream identity at StreamIDMaxBytes and its sequences at 20 digits, in a
// role frame of the longest holder with its generation and epoch at 20 digits, and a body at the
// source-limit floor. A role copy carries no Envoy-Session-Contexts, so the frame is the same at
// the largest context cap the contracts admit as at every other, and it is within that cap's
// service frame bound. RoleServiceFrameMaxBytes is that frame with its wire overhead.
func TestTheLargestRoleServiceFrame(t *testing.T) {
	mailbox, err := native.RoleMailboxSubject("INFRA", strings.Repeat("r", native.SubjectMaxBytes-len(subjectspec.RoleMailboxPrefix+"INFRA.")))
	if err != nil {
		t.Fatal(err)
	}
	const origin = "notifications.agent.INFRA."
	stored, err := native.BuildRoleCopyHeader(native.RoleCopy{
		OriginSubject:   origin + strings.Repeat("a", native.SubjectMaxBytes-len(origin)),
		Sender:          "ses_b",
		PublicationID:   native.PublicationID{Kind: native.PublicationIDKindMsgID, Text: "pub-78"},
		OriginProject:   "A" + strings.Repeat("B", native.ProjectKeyMaxBytes-1),
		MailboxSubject:  mailbox,
		MailboxStreamID: strings.Repeat("s", native.StreamIDMaxBytes),
		Predecessor:     math.MaxUint64 - 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	frame, err := native.BuildServiceFrame(native.ServiceFrame{
		Kind:             native.FrameKindRole,
		Stored:           native.StoredCopy{Subject: mailbox, Sequence: math.MaxUint64, StoredAt: time.Unix(0, math.MaxInt64), Headers: stored.Map()},
		ReadStreamID:     strings.Repeat("s", native.StreamIDMaxBytes),
		Holder:           strings.Repeat("h", subjectspec.NativeSessionIDMaxBytes),
		HolderGeneration: math.MaxUint64,
		HolderEpoch:      math.MaxUint64,
	})
	if err != nil {
		t.Fatal(err)
	}
	block, err := native.EncodeHeaderBlock(frame)
	if err != nil {
		t.Fatal(err)
	}
	body := make([]byte, native.NotificationsSourceLimitMinBytes)
	frameBytes := len(block) + len(body)
	serviceMax, err := native.ServiceFrameMaxBytes(native.NotificationsSourceLimitMinBytes, native.SessionContextsMaxIDs)
	if err != nil {
		t.Fatal(err)
	}
	carriesContexts := slices.ContainsFunc(frame, func(field native.HeaderField) bool { return field.Name == native.HeaderSessionContexts })
	wireOverhead := native.NatsMaxControlLineBytes + len("\r\n")
	if copyBytes := encodedSize(t, stored); copyBytes != native.RoleCopyHeaderMaxBytes {
		t.Errorf("the role copy's header block is %d bytes, want RoleCopyHeaderMaxBytes %d", copyBytes, native.RoleCopyHeaderMaxBytes)
	}
	if len(block) != native.RoleServiceFrameHeaderMaxBytes || carriesContexts || int64(frameBytes) > serviceMax {
		t.Errorf("the role frame's header block is %d bytes (contexts %t), the frame %d bytes; want RoleServiceFrameHeaderMaxBytes %d, no contexts, and within the largest cap's %d",
			len(block), carriesContexts, frameBytes, native.RoleServiceFrameHeaderMaxBytes, serviceMax)
	}
	if frameBytes+wireOverhead != native.RoleServiceFrameMaxBytes {
		t.Errorf("the largest role frame with its wire overhead is %d bytes, RoleServiceFrameMaxBytes = %d", frameBytes+wireOverhead, native.RoleServiceFrameMaxBytes)
	}
}

// TestCatchupAnswerRestoredThroughVectors exercises only the shared field, with the tail and stream
// identity supplied as its inputs. No whole catch-up tail answer is declared by this package.
func TestCatchupAnswerRestoredThroughVectors(t *testing.T) {
	var vectors struct {
		RestoredThrough []struct {
			Name            string  `json:"name"`
			MailboxStreamID string  `json:"mailbox_stream_id"`
			Tail            uint64  `json:"tail,string"`
			RestoredThrough *string `json:"restored_through"`
			Decoded         *string `json:"decoded"`
			Refused         bool    `json:"refused"`
		} `json:"restored_through"`
	}
	readVectors(t, "frames", &vectors)
	atLeast(t, "restore boundaries", len(vectors.RestoredThrough), 11)
	for _, v := range vectors.RestoredThrough {
		t.Run(v.Name, func(t *testing.T) {
			var raw json.RawMessage
			if v.RestoredThrough != nil {
				raw = []byte(*v.RestoredThrough)
			}
			got, err := native.DecodeRestoredThrough(v.MailboxStreamID, v.Tail, raw)
			if v.Refused {
				if err == nil {
					t.Fatalf("taken as %v, want refused", got)
				}
				if value, parseErr := strconv.ParseUint(string(raw), 10, 64); parseErr == nil {
					if _, encodeErr := native.EncodeRestoredThrough(v.MailboxStreamID, v.Tail, value); encodeErr == nil {
						t.Fatal("encoder takes refused boundary")
					}
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			want := optionalSeq(t, v.Decoded)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("restored_through = %v, want %v", got, want)
			}
			if want == nil {
				if v.RestoredThrough != nil {
					t.Fatal("an unrestored identity carries a restore boundary")
				}
			} else if encoded, err := native.EncodeRestoredThrough(v.MailboxStreamID, v.Tail, *want); err != nil || !bytes.Equal(encoded, raw) {
				t.Fatalf("restore boundary bytes = %s (%v), want %s", encoded, err, raw)
			}
		})
	}
}

// inheritedReadPageOneBytePastTheBudget holds the page to R5's stored-read page budget itself: a
// chain whose whole answer is one byte past the budget leaves its last entry to the next page.
func inheritedReadPageOneBytePastTheBudget(t *testing.T) {
	const sourceLimit = 87197
	const request = "0f1e2d3c4b5a69788796a5b4c3d2e1f0"
	budget, err := native.StoredReadPageBudgetBytes(sourceLimit)
	if err != nil {
		t.Fatal(err)
	}
	size := func(covered []native.PredecessorSeq) int64 {
		raw, err := native.EncodeInheritedReadAnswer(native.InheritedReadAnswer{Request: request, Covered: covered})
		if err != nil {
			t.Fatal(err)
		}
		return int64(len(raw))
	}
	entry := func(i, length int) native.PredecessorSeq {
		prefix := "ses_" + strconv.Itoa(i) + "_"
		return native.PredecessorSeq{Session: prefix + strings.Repeat("x", length-len(prefix)), LastSeq: 1}
	}
	var chain []native.PredecessorSeq
	for size(append(slices.Clip(chain), entry(len(chain), subjectspec.NativeSessionIDMaxBytes))) <= budget+1 {
		chain = append(chain, entry(len(chain), subjectspec.NativeSessionIDMaxBytes))
	}
	last := entry(len(chain), 16)
	last = entry(len(chain), 16+int(budget+1-size(append(slices.Clip(chain), last))))
	chain = append(chain, last)
	if size(chain) != budget+1 {
		t.Fatalf("the whole chain's answer is %d bytes, want %d", size(chain), budget+1)
	}
	built, err := native.BuildInheritedReadAnswer(request, chain, sourceLimit)
	if err != nil {
		t.Fatal(err)
	}
	if raw, err := native.EncodeInheritedReadAnswer(built); err != nil || int64(len(raw)) > budget ||
		len(built.Covered) != len(chain)-1 || built.Next != last.Session {
		t.Fatalf("page covers %d of %d predecessors in %d bytes (%v), want %d within %d bytes", len(built.Covered), len(chain), len(raw), err, len(chain)-1, budget)
	}
}
