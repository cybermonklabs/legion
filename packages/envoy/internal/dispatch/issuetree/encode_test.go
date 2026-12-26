package issuetree

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestEncodeWithinPopulatedTrees(t *testing.T) {
	t.Parallel()
	escaped := "quote\" slash\\ controls\b\f\n\r\t\x00\x1f <>& \u2028\u2029 café 😀 \xff\xc3("
	raw := displaymodel.DisplayTree(" \n{ \"<key>\" : \"<>&\u2028\u2029 " + `\u003C \u2028 \/ \\ \"` + "\", \"content\" : [true, false, -123, null] }\t\r")
	cursor, rank, owner, service, project := escaped, "-123.45", escaped, "service", "TREE"
	zero, negative, done, remaining := 0, -17, 23, 42
	placement := int64(-1 << 63)
	converted := false
	made := time.Date(2026, time.December, 26, 1, 2, 3, 450000000, time.UTC)
	edited := time.Date(2026, time.June, 15, 12, 34, 56, 123456789, time.FixedZone("offset", 5*60*60+30*60))
	deleted := time.Date(2026, time.January, 2, 3, 4, 5, 1, time.FixedZone("negative", -7*60*60))
	actor := model.Actor{
		Kind: "session", ID: escaped, Owner: &owner, Service: &service, Project: &project, Proven: true,
		Origin:     &model.ActorOrigin{Host: escaped, Machine: "machine", Cwd: escaped, Tmux: "tmux", Pane: "pane", SessionTitle: escaped},
		Act:        &model.ActorAct{Session: escaped, SessionProven: true, TokenID: "token", TokenName: escaped, Scopes: []string{"read", escaped}, Agent: "agent", Run: "run"},
		Credential: &model.Credential{TokenName: strings.Repeat("ignored", 1000)},
	}
	documents := &displaymodel.IssueTreeDocuments{Spec: &owner, Verification: &service, Plan: &project}
	node := displaymodel.IssueTreeNode{
		ChildCount: -123, ChildrenCursor: &cursor,
		Child: &displaymodel.IssueChild{
			Key: "TREE-2", Title: escaped, TitleTree: raw, Status: "in_progress", SubtreeDone: -12, SubtreeTotal: 345,
			ActiveAt: made, ExternalLinks: []model.ExternalLink{{URL: escaped, Kind: "tracker"}, {URL: "https://example.test/"}},
			Needs:    []string{"TREE-3", escaped},
			Blockers: []displaymodel.IssueBlocker{{Key: "TREE-3", Title: escaped, TitleTree: raw, Status: "blocked"}},
			Claim:    &model.IssueClaim{Actor: actor, At: edited},
		},
		Kind: "block", ID: escaped, BlockID: escaped, Supertag: "task", Role: "query",
		Parent:         &displaymodel.IssueTreeParent{Kind: "issue", ID: "TREE-1", Supertag: "issue", FirstLine: escaped, FirstLineTree: raw},
		RepliesToBlock: &displaymodel.IssueTreeEnd{Kind: "block", ID: escaped}, Rank: &rank,
		Author: []model.Actor{actor, {Kind: "user", ID: "reader@example.test"}}, State: "live", Visibility: "project",
		MadeAt: &made, PlacementSeq: &placement, EditedAt: &edited, DeletedAt: &deleted, DeletedBy: &actor,
		Attributes:     map[string]string{escaped: escaped, "plain": "", "empty-key": "false", "": "-42"},
		AttributeTrees: map[string]displaymodel.DisplayTree{escaped: raw, "nil": nil},
		Text:           escaped, TextTree: raw,
		Document: &displaymodel.IssueTreeDocument{ArtifactID: escaped, Slug: escaped, Position: -42, Version: 123},
		Issue:    "TREE-1", PlanPosition: &zero, PlanStart: &negative, PlanDone: &done, PlanCycle: []string{escaped, "TREE-2"},
		Converted: &converted, Documents: documents,
	}
	links := []displaymodel.IssueTreeTuple{
		{Kind: escaped, From: displaymodel.IssueTreeEnd{Kind: "block", ID: escaped}, To: displaymodel.IssueTreeEnd{Kind: "issue", ID: "TREE-2"}},
		{Kind: "part_of", From: displaymodel.IssueTreeEnd{Kind: "issue", ID: "TREE-2"}, To: displaymodel.IssueTreeEnd{Kind: "issue", ID: "TREE-1"}},
	}
	read := displaymodel.IssueTreeRead{
		Issue: "TREE-1", View: "plan", Converted: true, Documents: documents,
		Nodes:         []displaymodel.IssueTreeNode{node, {Kind: "issue", ID: "TREE-3", Attributes: map[string]string{}, Author: []model.Actor{}}},
		DocumentNodes: []displaymodel.IssueTreeDocumentNode{{ArtifactID: escaped, Slug: escaped, BlockCount: -678}},
		Tuples:        links, Cursor: &cursor, Remaining: &remaining, CommentsBefore: &rank,
	}
	for _, test := range []struct {
		name  string
		value any
	}{
		{name: "node", value: node},
		{name: "node-pointer", value: &node},
		{name: "read", value: read},
		{name: "plan-links", value: links},
	} {
		t.Run(test.name, func(t *testing.T) {
			assertExactEncoding(t, test.value)
		})
	}
}

func TestEncodeWithinNilAndEmptyTrees(t *testing.T) {
	t.Parallel()
	empty, zero, converted := "", 0, true
	zeroTime := time.Time{}
	for _, test := range []struct {
		name  string
		value any
	}{
		{name: "nil", value: nil},
		{name: "nil-node", value: (*displaymodel.IssueTreeNode)(nil)},
		{name: "zero-node", value: displaymodel.IssueTreeNode{}},
		{name: "empty-node", value: displaymodel.IssueTreeNode{
			ChildrenCursor: &empty, Parent: &displaymodel.IssueTreeParent{}, Rank: &empty,
			Author: []model.Actor{}, MadeAt: &zeroTime, Attributes: map[string]string{},
			AttributeTrees: map[string]displaymodel.DisplayTree{}, TextTree: displaymodel.DisplayTree{},
			PlanPosition: &zero, PlanCycle: []string{}, Converted: &converted, Documents: &displaymodel.IssueTreeDocuments{},
		}},
		{name: "zero-child", value: displaymodel.IssueTreeNode{Child: &displaymodel.IssueChild{}}},
		{name: "empty-child", value: displaymodel.IssueTreeNode{Child: &displaymodel.IssueChild{
			ExternalLinks: []model.ExternalLink{}, Needs: []string{}, Blockers: []displaymodel.IssueBlocker{},
			Claim: &model.IssueClaim{Actor: model.Actor{Origin: &model.ActorOrigin{}, Act: &model.ActorAct{Scopes: []string{}}}},
		}}},
		{name: "zero-read", value: displaymodel.IssueTreeRead{}},
		{name: "empty-read", value: displaymodel.IssueTreeRead{
			Documents: &displaymodel.IssueTreeDocuments{}, Nodes: []displaymodel.IssueTreeNode{},
			DocumentNodes: []displaymodel.IssueTreeDocumentNode{}, Tuples: []displaymodel.IssueTreeTuple{},
			Cursor: &empty, Remaining: &zero, CommentsBefore: &empty,
		}},
		{name: "nil-plan-links", value: []displaymodel.IssueTreeTuple(nil)},
		{name: "empty-plan-links", value: []displaymodel.IssueTreeTuple{}},
	} {
		t.Run(test.name, func(t *testing.T) {
			assertExactEncoding(t, test.value)
		})
	}
}

func TestEncodeWithinRawJSON(t *testing.T) {
	t.Parallel()
	padding := strings.Repeat(" \t\r\n", 8192)
	for _, test := range []struct {
		name string
		raw  string
		want string
	}{
		{name: "whitespace", raw: " \n { \"a\" : [ true , false , -1.20e+03 , null ] }\t", want: `{"a":[true,false,-1.20e+03,null]}`},
		{name: "padding", raw: padding + `{ "a" : ` + padding + `[ 1 , 2 ] }` + padding, want: `{"a":[1,2]}`},
		{name: "html-js", raw: "{\"<>&\u2028\u2029\":\"<>&\u2028\u2029\"}", want: `{"\u003c\u003e\u0026\u2028\u2029":"\u003c\u003e\u0026\u2028\u2029"}`},
		{name: "existing-escapes", raw: ` [ "\u003C\u2028\/\\\"\n\ud800", " a b " ] `, want: `["\u003C\u2028\/\\\"\n\ud800"," a b "]`},
		{name: "invalid-utf8-retained", raw: "{\"bad\":\"\xff\"}", want: "{\"bad\":\"\xff\"}"},
	} {
		t.Run(test.name, func(t *testing.T) {
			for _, value := range []any{json.RawMessage(test.raw), displaymodel.DisplayTree(test.raw)} {
				encoded := assertExactEncoding(t, value)
				if string(encoded) != test.want {
					t.Fatalf("raw encoding = %q, want %q", encoded, test.want)
				}
			}
		})
	}
	assertExactEncoding(t, json.RawMessage(nil))
	assertExactEncoding(t, displaymodel.DisplayTree(nil))
}

func TestEncodeWithinOrdinaryStringEscapes(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		text string
		want string
	}{
		{text: "\xff", want: "\"\ufffd\""},
		{text: "a\xc3(", want: "\"a\ufffd(\""},
		{text: "<>&\u2028\u2029", want: `"\u003c\u003e\u0026\u2028\u2029"`},
		{text: "\x00\x1f\x7f", want: `"\u0000\u001f` + "\x7f" + `"`},
		{text: "\"\\/\b\f\n\r\t", want: `"\"\\/\b\f\n\r\t"`},
	} {
		if encoded := assertExactEncoding(t, test.text); string(encoded) != test.want {
			t.Fatalf("encoding %q = %q, want %q", test.text, encoded, test.want)
		}
	}
}

func TestEncodeWithinRejectsEscapingBeforeMarshaling(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		text string
	}{
		{name: "html", text: strings.Repeat("<>&", 8192)},
		{name: "javascript", text: strings.Repeat("\u2028\u2029", 8192)},
		{name: "invalid-utf8", text: strings.Repeat("\xff", 8192)},
	} {
		t.Run(test.name, func(t *testing.T) {
			for _, placement := range []string{"text", "map-key", "raw-tree"} {
				if placement == "raw-tree" && test.name == "invalid-utf8" {
					continue
				}
				t.Run(placement, func(t *testing.T) {
					node := displaymodel.IssueTreeNode{Kind: "issue", ID: "TREE-1"}
					rawBytes := len(test.text)
					switch placement {
					case "map-key":
						node.Attributes = map[string]string{"": ""}
					case "raw-tree":
						node.TextTree = displaymodel.DisplayTree(`""`)
					}
					frame, err := json.Marshal(node)
					if err != nil {
						t.Fatal(err)
					}
					switch placement {
					case "text":
						node.Text = test.text
					case "map-key":
						node.Attributes = map[string]string{test.text: ""}
					case "raw-tree":
						node.TextTree = displaymodel.DisplayTree(`"` + test.text + `"`)
					}
					allowance := len(frame) + rawBytes
					left := allowance
					if encodedWithin(reflect.ValueOf(node), &left) {
						t.Fatal("preflight admitted escaping-dominated content whose unescaped bytes fit")
					}
					if encoded, err := EncodeWithin(node, allowance); !errors.Is(err, ErrNodeTooLarge) || encoded != nil {
						t.Fatalf("oversized encoding = %d bytes, error %v; want nil and ErrNodeTooLarge", len(encoded), err)
					}
				})
			}
		})
	}
}

func TestEncodeWithinEmbeddedSeparatorsAndOmissions(t *testing.T) {
	t.Parallel()
	type Embedded struct {
		First  string `json:"first,omitempty"`
		Second bool   `json:"second"`
	}
	type envelope struct {
		Before int `json:"before"`
		*Embedded
		After string    `json:"after,omitempty"`
		Zero  []string  `json:"zero,omitzero"`
		Empty []string  `json:"empty,omitempty"`
		At    time.Time `json:"at,omitzero"`
	}
	for _, value := range []envelope{
		{Before: -123},
		{Before: -123, Embedded: &Embedded{}},
		{Before: -123, Embedded: &Embedded{First: "<>&", Second: true}, After: "last", Zero: []string{}, Empty: []string{}},
		{Before: -123, Embedded: &Embedded{Second: false}, After: "last", Zero: []string{""}, At: time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)},
	} {
		assertExactEncoding(t, value)
	}
}

func TestEncodeWithinInvalidInputs(t *testing.T) {
	t.Parallel()
	for _, allowance := range []int{-1, -int(^uint(0)>>1) - 1, 0, 3} {
		if encoded, err := EncodeWithin(nil, allowance); !errors.Is(err, ErrNodeTooLarge) || encoded != nil {
			t.Fatalf("allowance %d: encoded %q, error %v; want nil and ErrNodeTooLarge", allowance, encoded, err)
		}
	}
	for _, value := range []any{json.RawMessage{}, json.RawMessage(`{"broken":`), displaymodel.DisplayTree(`{"broken":`), time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)} {
		if encoded, err := EncodeWithin(value, 1024); err == nil || errors.Is(err, ErrNodeTooLarge) || encoded != nil {
			t.Fatalf("invalid %T: encoded %q, error %v; want the encoding error", value, encoded, err)
		}
	}
}

func assertExactEncoding(t *testing.T, value any) []byte {
	t.Helper()
	want, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	for _, extra := range []int{0, 17} {
		left := len(want) + extra
		if !encodedWithin(reflect.ValueOf(value), &left) || left != extra {
			t.Fatalf("%T preflight left %d of %d bytes; want %d", value, left, len(want)+extra, extra)
		}
	}
	left := len(want) - 1
	if encodedWithin(reflect.ValueOf(value), &left) {
		t.Fatalf("%T preflight admitted %d bytes into %d", value, len(want), len(want)-1)
	}
	got, err := EncodeWithin(value, len(want))
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("%T exact fit = %q, error %v; want unchanged %q", value, got, err, want)
	}
	if encoded, err := EncodeWithin(value, len(want)-1); !errors.Is(err, ErrNodeTooLarge) || encoded != nil {
		t.Fatalf("%T one byte short: encoded %d bytes, error %v; want nil and ErrNodeTooLarge", value, len(encoded), err)
	}
	return got
}
