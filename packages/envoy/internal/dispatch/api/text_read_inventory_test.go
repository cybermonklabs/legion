package api

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/answertreetest"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphseedtest"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphstoretest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const scopedReadField = answertreetest.QuestionDocument

const (
	scopedReadProject        = "QDOC"
	scopedReadTerm           = "quillwort"
	scopedReadSession        = "s-text-reads"
	scopedReadPeer           = "s-text-peer"
	scopedReadSecond         = "s-text-second"
	scopedReadCommentPrefix  = "c7e1d0c1"
	scopedReadAskPrefix      = "a7e1d0c1"
	scopedReadMessagePrefix  = "d7e1d0c1"
	scopedReadDocumentPrefix = "f7e1d0c1"
	scopedReadOldPrefix      = "c01dc01d"
)

const scopedReadEvent = "event"

const scopedReadDocument = "artifact"

const scopedReadEventAsk = "event ask"

const scopedReadAskField = answertreetest.AskQuestionDocument

const scopedReadHolder = "holder"

const scopedReadNode = "node"

const scopedReadThreadReply = "thread reply"

var scopedTextKinds = []string{"comment", "ask", "message"}

type scopedTextAt struct {
	path  string
	kind  string
	id    string
	field string
}

func (at scopedTextAt) place() string {
	if at.kind == scopedReadThreadReply {
		return at.path + ".reply"
	}
	return at.path
}

func (at scopedTextAt) member() string { return cmp.Or(at.field, scopedReadField) }

type scopedRead struct {
	route      string
	form       string
	kinds      []string
	target     func(f *scopedReadFixture) string
	status     int
	refusal    bool
	countsOnly bool
	texts      []scopedTextAt
	expect     []string
	authorOnly bool
	kept, etag bool
	asOf       bool
}

func (read scopedRead) key() string { return http.MethodGet + " " + read.route }

func (read scopedRead) name() string {
	if read.form == "" {
		return read.key()
	}
	return read.key() + " [" + read.form + "]"
}

func (read scopedRead) wantStatus() int { return cmp.Or(read.status, http.StatusOK) }

func (read scopedRead) conditional() bool { return (read.kept || read.etag) && !read.asOf }

type scopedReadGroup string

const (
	scopedReadGroupInboxAndPersonal  scopedReadGroup = "inbox and personal"
	scopedReadGroupSearchAndRefs     scopedReadGroup = "search and references"
	scopedReadGroupAsksAndMessages   scopedReadGroup = "asks and messages"
	scopedReadGroupCommentsAndEvents scopedReadGroup = "comments and events"
)

var scopedReadGroups = []scopedReadGroup{
	scopedReadGroupInboxAndPersonal,
	scopedReadGroupSearchAndRefs,
	scopedReadGroupAsksAndMessages,
	scopedReadGroupCommentsAndEvents,
}

var scopedDocumentInventoryParts = [][]scopedReadGroup{
	{scopedReadGroupInboxAndPersonal, scopedReadGroupSearchAndRefs},
	{scopedReadGroupAsksAndMessages, scopedReadGroupCommentsAndEvents},
}

func scopedReadGroupOf(read scopedRead) (scopedReadGroup, bool) {
	rel := strings.TrimPrefix(read.route, "/api/v1/")
	if rel == read.route {
		rel = strings.TrimPrefix(read.route, "/api/v2/")
	}
	if rel == read.route {
		return "", false
	}
	switch rel {
	case "me/inbox", "inbox", "me/replies", "me/threads", "me/answers",
		"agents/{session_id}/comments", "agents/{session_id}/messages", "broadcasts/{id}",
		"people/{login}/nodes", "nodes",
		"issues/{key}", "issues/{key}/decisions":
		return scopedReadGroupInboxAndPersonal, true
	case "search", "search/results", "search-results",
		"references", "issues/{key}/references", "reference-targets":
		return scopedReadGroupSearchAndRefs, true
	case "asks", "asks/{id}", "issues/{key}/asks", "artifacts/{id}/asks",
		"messages/{id}", "issues/{key}/messages", "issues/{key}/messages/{id}":
		return scopedReadGroupAsksAndMessages, true
	case "comments/{id}", "issues/{key}/comments", "artifacts/{id}/comments",
		"issues/{key}/events", "artifacts/{id}/events":
		return scopedReadGroupCommentsAndEvents, true
	default:
		return "", false
	}
}

func scopedReadsInGroups(t *testing.T, reads []scopedRead, groups ...scopedReadGroup) []scopedRead {
	t.Helper()
	var selected []scopedRead
	for _, read := range reads {
		group, ok := scopedReadGroupOf(read)
		if !ok {
			t.Fatalf("inventory read %s belongs to no route group (scopedReadGroupOf)", read.name())
		}
		if slices.Contains(groups, group) {
			selected = append(selected, read)
		}
	}
	if len(selected) == 0 {
		t.Fatalf("route groups %v select no reads", groups)
	}
	return selected
}

var (
	scopedArrayOfComments = []scopedTextAt{{path: "[]", kind: "comment"}, {path: "[].reply_block", id: scopedReadHolder}}
	scopedArrayOfAsks     = []scopedTextAt{{path: "[]", kind: "ask"}}
	scopedArrayOfEvents   = []scopedTextAt{{path: "[]", kind: scopedReadEvent}, {path: "[]", kind: scopedReadEventAsk, field: scopedReadAskField}}
	scopedItemsOfComments = []scopedTextAt{{path: "items[]", kind: "comment"}, {path: "items[].reply_block", id: scopedReadHolder}}
	scopedItemsOfEvents   = []scopedTextAt{{path: "items[]", kind: scopedReadEvent}, {path: "items[]", kind: scopedReadEventAsk, field: scopedReadAskField}}
	scopedCandidates      = []scopedTextAt{{path: "candidates[]"}}
	scopedCommentThread   = []scopedTextAt{{path: "comment", kind: "comment"}, {path: "replies[]", kind: "comment"},
		{path: "comment.reply_block", id: scopedReadHolder}, {path: "replies[].reply_block", id: scopedReadHolder}}
	scopedCommentThreadV2 = []scopedTextAt{{path: "", kind: "comment"}, {path: "replies[]", kind: "comment"},
		{path: "reply_block", id: scopedReadHolder}, {path: "replies[].reply_block", id: scopedReadHolder},
		{path: "blocks.item"}, {path: "blocks.item.parent"}}
	scopedCommentPage = []scopedTextAt{{path: "threads[].comment", kind: "comment"}, {path: "threads[].replies[]", kind: "comment"},
		{path: "threads[].comment.reply_block", id: scopedReadHolder}, {path: "threads[].replies[].reply_block", id: scopedReadHolder}}
	scopedAskRows = []scopedTextAt{{path: "[]", kind: "ask"}, {path: "[].thread.replies[]", kind: "comment"},
		{path: "[].thread.replies[].reply_block", id: scopedReadHolder}}
	scopedAskPage = []scopedTextAt{{path: "threads[]", kind: "ask"}, {path: "threads[].thread.replies[]", kind: "comment"},
		{path: "threads[].thread.replies[].reply_block", id: scopedReadHolder}}
	scopedAskThread = []scopedTextAt{{path: "ask", kind: "ask"}, {path: "replies[]", kind: "comment"},
		{path: "replies[].reply_block", id: scopedReadHolder}}
	scopedAskThreadV2 = []scopedTextAt{{path: "", kind: "ask"}, {path: "thread.replies[]", kind: "comment"},
		{path: "thread.replies[].reply_block", id: scopedReadHolder}}
	scopedAskItems = []scopedTextAt{{path: "items[]", kind: "ask"}, {path: "items[].thread.replies[]", kind: "comment"},
		{path: "items[].thread.replies[].reply_block", id: scopedReadHolder}}

	scopedMeInboxAsks = []scopedTextAt{{path: "items[].ask", kind: "ask"}, {path: "items[].ask.thread.replies[]", kind: "comment"},
		{path: "items[].ask.thread.replies[].reply_block", id: scopedReadHolder}}
	scopedMeInboxThreads = []scopedTextAt{{path: "items[].thread", id: "thread_id"}, {path: "items[].thread", kind: scopedReadThreadReply}}
	scopedMeInboxItems   = slices.Concat(scopedMeInboxAsks, scopedMeInboxThreads)

	scopedConversationItems = []scopedTextAt{{path: "items[]", kind: "comment"}, {path: "items[].replies[]", kind: "comment"},
		{path: "items[].reply_block", id: scopedReadHolder}, {path: "items[].replies[].reply_block", id: scopedReadHolder}}
	scopedMessageRows = []scopedTextAt{{path: "[].message", kind: "message"}, {path: "[].replies[]", kind: "message"},
		{path: "[].message.reply_block", id: scopedReadHolder}, {path: "[].replies[].reply_block", id: scopedReadHolder}}
	scopedMessagePage = []scopedTextAt{{path: "threads[].message", kind: "message"}, {path: "threads[].replies[]", kind: "message"},
		{path: "threads[].message.reply_block", id: scopedReadHolder}, {path: "threads[].replies[].reply_block", id: scopedReadHolder}}
	scopedMessageThread = []scopedTextAt{{path: "message", kind: "message"}, {path: "replies[]", kind: "message"},
		{path: "message.reply_block", id: scopedReadHolder}, {path: "replies[].reply_block", id: scopedReadHolder}}
	scopedMessageThreadV2 = []scopedTextAt{{path: "", kind: "message"}, {path: "replies[]", kind: "message"},
		{path: "reply_block", id: scopedReadHolder}, {path: "replies[].reply_block", id: scopedReadHolder},
		{path: "blocks.item"}, {path: "blocks.item.parent"}}
	scopedMessageItems = []scopedTextAt{{path: "items[]", kind: "message"}, {path: "items[].replies[]", kind: "message"},
		{path: "items[].reply_block", id: scopedReadHolder}, {path: "items[].replies[].reply_block", id: scopedReadHolder}}
	scopedRecipients = []scopedTextAt{{path: "recipients[].message", kind: "message"}, {path: "recipients[].replies[]", kind: "message"},
		{path: "recipients[].message.reply_block", id: scopedReadHolder}, {path: "recipients[].replies[].reply_block", id: scopedReadHolder}}
	scopedReplyBlocks        = []scopedTextAt{{path: "comment.reply_block", id: scopedReadHolder}, {path: "replies[].reply_block", id: scopedReadHolder}}
	scopedMessageBlocks      = []scopedTextAt{{path: "replies[].reply_block", id: scopedReadHolder}}
	scopedQuotedAsks         = []scopedTextAt{{path: "[]", kind: scopedReadEventAsk, field: scopedReadAskField}}
	scopedQuotedAsksV2       = []scopedTextAt{{path: "items[]", kind: scopedReadEventAsk, field: scopedReadAskField}}
	scopedReplyRows          = []scopedTextAt{{path: "rows[]", id: "thread_id"}, {path: "rows[]", kind: scopedReadThreadReply}}
	scopedReplyItems         = []scopedTextAt{{path: "items[]", id: "thread_id"}, {path: "items[]", kind: scopedReadThreadReply}}
	scopedAnswerRows         = []scopedTextAt{{path: "rows[]", kind: "ask", id: "ask_id"}, {path: "rows[].reply", kind: "comment"}}
	scopedAnswerItems        = []scopedTextAt{{path: "items[]", kind: "ask", id: "ask_id"}, {path: "items[].reply", kind: "comment"}}
	scopedGraphNodes         = []scopedTextAt{{path: "node"}, {path: "node.parent"}, {path: "edges[].node"}, {path: "edges[].node.parent"}}
	scopedGraphNodesV2       = []scopedTextAt{{path: "node"}, {path: "node.parent"}, {path: "items[].node"}, {path: "items[].node.parent"}}
	scopedDocumentCandidates = []scopedTextAt{{path: "candidates[]", kind: scopedReadDocument}}
)

func scopedEveryKind() []string { return []string{"comment", "ask"} }

func scopedNames(names ...string) []string { return names }

func scopedReadInventory() []scopedRead {
	issue := func(suffix string) func(f *scopedReadFixture) string {
		return func(f *scopedReadFixture) string { return "/api/v1/issues/" + f.issue + suffix }
	}
	issueV2 := func(suffix string) func(f *scopedReadFixture) string {
		return func(f *scopedReadFixture) string { return "/api/v2/issues/" + f.issue + suffix }
	}
	item := func(prefix, name, query string) func(f *scopedReadFixture) string {
		return func(f *scopedReadFixture) string { return prefix + f.id(name) + query }
	}
	atCut := func(target func(f *scopedReadFixture) string) func(f *scopedReadFixture) string {
		return func(f *scopedReadFixture) string {
			separator := "?"
			if strings.Contains(target(f), "?") {
				separator = "&"
			}
			return target(f) + separator + asOfParameter + "=" + f.cut.String()
		}
	}
	project := func(suffix string) func(f *scopedReadFixture) string {
		return func(f *scopedReadFixture) string { return "/api/v1/artifacts/" + f.project + suffix }
	}
	projectV2 := func(suffix string) func(f *scopedReadFixture) string {
		return func(f *scopedReadFixture) string { return "/api/v2/artifacts/" + f.project + suffix }
	}
	reserved := func(prefix, suffix string) func(f *scopedReadFixture) string {
		return func(f *scopedReadFixture) string { return prefix + f.reservedIssue + suffix }
	}
	referenceTo := func(prefix, name, query string) func(f *scopedReadFixture) string {
		return func(f *scopedReadFixture) string {
			return prefix + "?to=" + url.QueryEscape(f.ref(name)) + query
		}
	}
	shortReference := func(prefix, kind, id string) func(f *scopedReadFixture) string {
		return func(f *scopedReadFixture) string {
			return prefix + "?to=" + url.QueryEscape("dispatch://"+f.issue+"/"+kind+"/"+id)
		}
	}
	target := func(prefix, query string) func(f *scopedReadFixture) string {
		return func(f *scopedReadFixture) string {
			return prefix + "?to=" + url.QueryEscape("dispatch://"+f.target) + query
		}
	}
	events := func(names ...string) func(f *scopedReadFixture) string {
		return func(f *scopedReadFixture) string {
			ids := make([]string, 0, len(names))
			for _, name := range names {
				ids = append(ids, strconv.FormatInt(f.events[name], 10))
			}
			return "/api/v1/issues/" + f.issue + "/events?ids=" + strings.Join(ids, ",")
		}
	}
	fixed := func(path string) func(f *scopedReadFixture) string {
		return func(*scopedReadFixture) string { return path }
	}
	meInbox := func(query string) func(*scopedReadFixture) string {
		return fixed("/api/v2/me/inbox" + query)
	}
	commentsOnTheIssue := scopedNames("cS", "cSr", "cD2", "cD2r", "cD3", "cD3r", "aSr", "aD2r", "bn1a", "cOld", "pc1", "pc2")
	commentThreads := scopedNames("cS", "cSr", "cD2", "cD2r", "cD3", "cD3r", "cOld", "pc1", "pc2")
	openAsks := scopedNames("aS", "aD2", "aD3", "bq1", "bn1")
	askThreads := scopedNames("aS", "aSr", "aD2", "aD2r", "aD3", "bq1", "bn1", "bn1a")
	mentioning := scopedNames("cS", "cD2", "cD3", "aS", "aD2", "aD3", "mS")
	searched := scopedNames("cS", "cD2", "cD3", "aS", "aD2", "aD3", "mS", "cP")
	searchedComments := scopedNames("cS", "cD2", "cD3", "cP")
	issueEvents := scopedNames("cS", "cSr", "cD2", "cD3", "cOld", "aS", "aD2", "aD3", "mS")
	myThreads := scopedNames("cS", "cD2", "cD3", "mS", "aH", "cSr", "cD3b", "mSb", "aHr")
	myAnswers := scopedNames("bq2", "bn1", "bn1a")
	agentConversations := scopedNames("mA", "mAr", "mX", "mXr", "mRa", "mRar")
	broadcastCopies := scopedNames("mB1", "mB2", "mB1r")
	meInboxTexts := scopedNames("aS", "aSr", "aD2", "aD2r", "cS", "cSr", "mS", "mSb")
	comment, ask, message := []string{"comment"}, []string{"ask"}, []string{"message"}
	askAndComment := []string{"ask", "comment"}
	document, sharedDocuments := []string{scopedReadDocument}, scopedNames("pd1", "pd2")
	every := scopedEveryKind
	return []scopedRead{
		{route: "/api/v1/issues/{key}/comments", kinds: comment, target: issue("/comments"),
			texts: scopedArrayOfComments, expect: commentsOnTheIssue, kept: true},
		{route: "/api/v1/issues/{key}/comments", form: "one document",
			kinds: comment, target: func(f *scopedReadFixture) string {
				return "/api/v1/issues/" + f.issue + "/comments?artifact=" + f.notes
			},
			texts: scopedArrayOfComments, expect: scopedNames("cD2"), kept: true},
		{route: "/api/v1/issues/{key}/comments", form: "activity page", kinds: comment,
			target: issue("/comments?order=activity"), texts: scopedCommentPage, expect: commentThreads, kept: true},
		{route: "/api/v1/issues/{key}/comments", form: "activity page of people", kinds: comment,
			target: issue("/comments?order=activity&person=in"), texts: scopedCommentPage, expect: scopedNames("cS", "cSr", "cD3", "cD3r"), kept: true},
		{route: "/api/v1/issues/{key}/comments", form: "activity page of one document", kinds: comment,
			target: func(f *scopedReadFixture) string {
				return "/api/v1/issues/" + f.issue + "/comments?order=activity&artifact=" + f.notes
			},
			texts: scopedCommentPage, expect: scopedNames("cD2", "cD2r"), kept: true},
		{route: "/api/v1/issues/{key}/comments", form: "at a cut", kinds: comment,
			target: atCut(issue("/comments")), texts: scopedArrayOfComments, expect: scopedNames("cS", "cSr", "cD2", "cD3", "aSr"), asOf: true},
		{route: "/api/v1/comments/{id}", form: "a thread on the spec", kinds: comment,
			target: item("/api/v1/comments/", "cS", ""), texts: scopedCommentThread, expect: scopedNames("cS", "cSr")},
		{route: "/api/v1/comments/{id}", form: "a thread on the second document", kinds: comment,
			target: item("/api/v1/comments/", "cD2", ""), texts: scopedCommentThread, expect: scopedNames("cD2", "cD2r", "cOld", "pc2")},
		{route: "/api/v1/comments/{id}", form: "a thread on the reserved document", kinds: comment,
			target: item("/api/v1/comments/", "cD3", ""), texts: scopedCommentThread, expect: scopedNames("cD3", "cD3r")},
		{route: "/api/v1/comments/{id}", form: "a reply", kinds: comment,
			target: item("/api/v1/comments/", "cSr", ""), texts: scopedCommentThread, expect: scopedNames("cSr")},
		{route: "/api/v1/comments/{id}", form: "a reply to an ask", kinds: comment,
			target: item("/api/v1/comments/", "aSr", ""), texts: scopedCommentThread, expect: scopedNames("aSr")},
		{route: "/api/v1/comments/{id}", form: "a thread on a project document", kinds: comment,
			target: item("/api/v1/comments/", "cP", ""), texts: scopedCommentThread, expect: scopedNames("cP", "cPr")},
		{route: "/api/v1/comments/{id}", form: "at a cut", kinds: comment,
			target: atCut(item("/api/v1/comments/", "cD2", "")), texts: scopedCommentThread, expect: scopedNames("cD2", "cD2r"), asOf: true},
		{route: "/api/v1/comments/{id}", form: "a short id", kinds: comment, status: http.StatusConflict,
			target: fixed("/api/v1/comments/" + scopedReadCommentPrefix), texts: scopedCandidates, expect: scopedNames("pc1", "pc2")},
		{route: "/api/v1/comments/{id}", form: "a reply to a block", kinds: comment,
			target: item("/api/v1/comments/", "cBr", ""), texts: scopedReplyBlocks, expect: scopedNames("cD2")},
		{route: "/api/v1/comments/{id}", form: "a reply to a block of the reserved comment", kinds: comment,
			target: item("/api/v1/comments/", "cD3b", ""), texts: scopedReplyBlocks, expect: scopedNames("cD3")},
		{route: "/api/v2/issues/{key}/comments", kinds: comment, target: issueV2("/comments?limit=200"),
			texts: scopedItemsOfComments, expect: commentsOnTheIssue, kept: true},
		{route: "/api/v2/issues/{key}/comments", form: "one document", kinds: comment,
			target: func(f *scopedReadFixture) string {
				return "/api/v2/issues/" + f.issue + "/comments?artifact=" + f.notes
			},
			texts: scopedItemsOfComments, expect: scopedNames("cD2"), kept: true},
		{route: "/api/v2/comments/{id}", form: "a thread on the spec", kinds: comment,
			target: item("/api/v2/comments/", "cS", ""), texts: scopedCommentThreadV2, expect: scopedNames("cS", "cSr")},
		{route: "/api/v2/comments/{id}", form: "a thread on the reserved document", kinds: comment,
			target: item("/api/v2/comments/", "cD3", ""), texts: scopedCommentThreadV2, expect: scopedNames("cD3", "cD3r")},
		{route: "/api/v2/comments/{id}", form: "with its blocks", kinds: comment,
			target: item("/api/v2/comments/", "cD2", "?include=blocks"), texts: scopedCommentThreadV2, expect: scopedNames("cD2", "cD2r")},
		{route: "/api/v2/comments/{id}", form: "a reply with its blocks", kinds: comment,
			target: item("/api/v2/comments/", "cD2r", "?include=blocks"), texts: scopedCommentThreadV2, expect: scopedNames("cD2r", "cD2")},
		{route: "/api/v2/comments/{id}", form: "a reply to an ask with its blocks", kinds: askAndComment,
			target: item("/api/v2/comments/", "aRvr", "?include=blocks"), texts: scopedCommentThreadV2, expect: scopedNames("aRvr", "aRv")},
		{route: "/api/v2/comments/{id}", form: "a short id", kinds: comment, status: http.StatusConflict,
			target: fixed("/api/v2/comments/" + scopedReadCommentPrefix), texts: scopedCandidates, expect: scopedNames("pc1", "pc2")},

		{route: "/api/v1/artifacts/{id}/comments", kinds: comment, target: project("/comments"),
			texts: scopedArrayOfComments, expect: scopedNames("cP", "cPr", "aPr"), kept: true},
		{route: "/api/v1/artifacts/{id}/comments", form: "at a cut", kinds: comment,
			target: atCut(project("/comments")), texts: scopedArrayOfComments, expect: scopedNames("cP", "cPr"), asOf: true},
		{route: "/api/v1/artifacts/{id}/comments", form: "a short id", kinds: document, status: http.StatusConflict,
			target: fixed("/api/v1/artifacts/" + scopedReadDocumentPrefix + "/comments"), texts: scopedDocumentCandidates,
			expect: sharedDocuments},
		{route: "/api/v1/artifacts/{id}/asks", kinds: ask, target: project("/asks"),
			texts: scopedArrayOfAsks, expect: scopedNames("aP", "bp1")},
		{route: "/api/v1/artifacts/{id}/asks", form: "at a cut", kinds: ask,
			target: atCut(project("/asks")), texts: scopedArrayOfAsks, expect: scopedNames("aP"), asOf: true},
		{route: "/api/v1/artifacts/{id}/asks", form: "a short id", kinds: document, status: http.StatusConflict,
			target: fixed("/api/v1/artifacts/" + scopedReadDocumentPrefix + "/asks"), texts: scopedDocumentCandidates,
			expect: sharedDocuments},
		{route: "/api/v1/artifacts/{id}/events", kinds: askAndComment, target: project("/events"),
			texts: scopedArrayOfEvents, expect: scopedNames("cP", "cPr", "aP")},
		{route: "/api/v1/artifacts/{id}/events", form: "at a cut", kinds: askAndComment,
			target: atCut(project("/events")), texts: scopedArrayOfEvents, expect: scopedNames("cP", "aP"), asOf: true},
		{route: "/api/v1/artifacts/{id}/events", form: "a short id", kinds: document, status: http.StatusConflict,
			target: fixed("/api/v1/artifacts/" + scopedReadDocumentPrefix + "/events"), texts: scopedDocumentCandidates,
			expect: sharedDocuments},
		{route: "/api/v2/artifacts/{id}/comments", kinds: comment, target: projectV2("/comments"),
			texts: scopedItemsOfComments, expect: scopedNames("cP", "cPr", "aPr"), kept: true},
		{route: "/api/v2/artifacts/{id}/comments", form: "a short id", kinds: document, status: http.StatusConflict,
			target: fixed("/api/v2/artifacts/" + scopedReadDocumentPrefix + "/comments"), texts: scopedDocumentCandidates,
			expect: sharedDocuments},
		{route: "/api/v2/artifacts/{id}/asks", kinds: ask, target: projectV2("/asks"),
			texts: scopedAskItems, expect: scopedNames("aP", "bp1")},
		{route: "/api/v2/artifacts/{id}/asks", form: "with threads", kinds: askAndComment,
			target: projectV2("/asks?include=thread"), texts: scopedAskItems, expect: scopedNames("aP", "aPr", "bp1")},
		{route: "/api/v2/artifacts/{id}/asks", form: "a short id", kinds: document, status: http.StatusConflict,
			target: fixed("/api/v2/artifacts/" + scopedReadDocumentPrefix + "/asks"), texts: scopedDocumentCandidates,
			expect: sharedDocuments},
		{route: "/api/v2/artifacts/{id}/events", kinds: askAndComment, target: projectV2("/events?limit=200"),
			texts: scopedItemsOfEvents, expect: scopedNames("cP", "cPr", "aP")},
		{route: "/api/v2/artifacts/{id}/events", form: "a short id", kinds: document, status: http.StatusConflict,
			target: fixed("/api/v2/artifacts/" + scopedReadDocumentPrefix + "/events"), texts: scopedDocumentCandidates,
			expect: sharedDocuments},

		{route: "/api/v1/issues/{key}/asks", kinds: ask, target: issue("/asks"),
			texts: scopedAskRows, expect: openAsks},
		{route: "/api/v1/issues/{key}/asks", form: "every state", kinds: ask, target: issue("/asks?state=all"),
			texts: scopedAskRows, expect: append(slices.Clone(openAsks), "bq2")},
		{route: "/api/v1/issues/{key}/asks", form: "with threads", kinds: askAndComment,
			target: issue("/asks?thread=1"), texts: scopedAskRows, expect: askThreads},
		{route: "/api/v1/issues/{key}/asks", form: "thread page", kinds: askAndComment,
			target: issue("/asks?thread=1&order=activity"), texts: scopedAskPage, expect: askThreads},
		{route: "/api/v1/issues/{key}/asks", form: "at a cut", kinds: ask,
			target: atCut(issue("/asks")), texts: scopedAskRows, expect: scopedNames("aS", "aD2", "aD3"), asOf: true},
		{route: "/api/v1/issues/{key}/asks", form: "one document", kinds: ask,
			target: func(f *scopedReadFixture) string {
				return "/api/v1/issues/" + f.issue + "/asks?document=" + f.notes
			},
			texts: scopedAskRows, expect: scopedNames("aD2", "bn1")},
		{route: "/api/v1/asks/{id}", form: "an ask on the spec", kinds: askAndComment,
			target: item("/api/v1/asks/", "aS", ""), texts: scopedAskThread, expect: scopedNames("aS", "aSr")},
		{route: "/api/v1/asks/{id}", form: "an ask on the second document", kinds: askAndComment,
			target: item("/api/v1/asks/", "aD2", ""), texts: scopedAskThread, expect: scopedNames("aD2", "aD2r")},
		{route: "/api/v1/asks/{id}", form: "a block ask", kinds: askAndComment,
			target: item("/api/v1/asks/", "bn1", ""), texts: scopedAskThread, expect: scopedNames("bn1", "bn1a")},
		{route: "/api/v1/asks/{id}", form: "an ask on the reserved document", kinds: ask,
			target: item("/api/v1/asks/", "aD3", ""), texts: scopedAskThread, expect: scopedNames("aD3")},
		{route: "/api/v1/asks/{id}", form: "an ask on a project document", kinds: askAndComment,
			target: item("/api/v1/asks/", "aP", ""), texts: scopedAskThread, expect: scopedNames("aP", "aPr")},
		{route: "/api/v1/asks/{id}", form: "at a cut", kinds: askAndComment,
			target: atCut(item("/api/v1/asks/", "aD2", "")), texts: scopedAskThread, expect: scopedNames("aD2", "aD2r"), asOf: true},
		{route: "/api/v1/asks/{id}", form: "a short id", kinds: ask, status: http.StatusConflict,
			target: fixed("/api/v1/asks/" + scopedReadAskPrefix), texts: scopedCandidates, expect: scopedNames("pa1", "pa2")},
		{route: "/api/v2/issues/{key}/asks", kinds: ask, target: issueV2("/asks?limit=200"),
			texts: scopedAskItems, expect: append(slices.Clone(openAsks), "bq2")},
		{route: "/api/v2/issues/{key}/asks", form: "with threads", kinds: askAndComment,
			target: issueV2("/asks?include=thread&limit=20"), texts: scopedAskItems, expect: askThreads},
		{route: "/api/v2/asks/{id}", form: "an ask on the spec", kinds: ask,
			target: item("/api/v2/asks/", "aS", ""), texts: scopedAskThreadV2, expect: scopedNames("aS")},
		{route: "/api/v2/asks/{id}", form: "an ask on the spec with its thread", kinds: askAndComment,
			target: item("/api/v2/asks/", "aS", "?include=thread"), texts: scopedAskThreadV2, expect: scopedNames("aS", "aSr")},
		{route: "/api/v2/asks/{id}", form: "a block ask with its thread", kinds: askAndComment,
			target: item("/api/v2/asks/", "bn1", "?include=thread"), texts: scopedAskThreadV2, expect: scopedNames("bn1", "bn1a")},
		{route: "/api/v2/asks/{id}", form: "an ask on the reserved document", kinds: ask,
			target: item("/api/v2/asks/", "aD3", ""), texts: scopedAskThreadV2, expect: scopedNames("aD3")},
		{route: "/api/v2/asks/{id}", form: "a short id", kinds: ask, status: http.StatusConflict,
			target: fixed("/api/v2/asks/" + scopedReadAskPrefix), texts: scopedCandidates, expect: scopedNames("pa1", "pa2")},

		{route: "/api/v1/issues/{key}/messages", kinds: message, target: issue("/messages"),
			texts: scopedMessageRows, expect: scopedNames("mS", "mSr")},
		{route: "/api/v1/issues/{key}/messages", form: "activity page", kinds: message,
			target: issue("/messages?order=activity"), texts: scopedMessagePage, expect: scopedNames("mS", "mSr")},
		{route: "/api/v1/issues/{key}/messages", form: "activity page of people", kinds: message,
			target: issue("/messages?order=activity&person=in"), texts: scopedMessagePage, expect: scopedNames("mS", "mSr")},
		{route: "/api/v1/issues/{key}/messages", form: "activity page of agents", kinds: message,
			target: issue("/messages?order=activity&person=none"), texts: scopedMessagePage, expect: scopedNames("mN", "mNr")},
		{route: "/api/v1/issues/{key}/messages", form: "an issue whose spec is reserved", kinds: message,
			target: reserved("/api/v1/issues/", "/messages"), texts: scopedMessageRows, expect: scopedNames("mR", "mRr")},
		{route: "/api/v1/issues/{key}/messages", form: "at a cut", kinds: message,
			target: atCut(issue("/messages")), texts: scopedMessageRows, expect: scopedNames("mS", "mSr"), asOf: true},
		{route: "/api/v1/issues/{key}/messages/{id}", form: "a thread on the spec", kinds: message,
			target: func(f *scopedReadFixture) string { return "/api/v1/issues/" + f.issue + "/messages/" + f.id("mS") },
			texts:  scopedMessageThread, expect: scopedNames("mS", "mSr")},
		{route: "/api/v1/issues/{key}/messages/{id}", form: "a thread on a reserved spec", kinds: message,
			target: func(f *scopedReadFixture) string {
				return "/api/v1/issues/" + f.reservedIssue + "/messages/" + f.id("mR")
			},
			texts: scopedMessageThread, expect: scopedNames("mR", "mRr")},
		{route: "/api/v1/issues/{key}/messages/{id}", form: "at a cut", kinds: message,
			target: atCut(func(f *scopedReadFixture) string { return "/api/v1/issues/" + f.issue + "/messages/" + f.id("mS") }),
			texts:  scopedMessageThread, expect: scopedNames("mS", "mSr"), asOf: true},
		{route: "/api/v1/issues/{key}/messages/{id}", form: "a short id", kinds: comment, status: http.StatusConflict,
			target: issue("/messages/" + scopedReadMessagePrefix), texts: scopedCandidates, expect: scopedNames("pm1", "pm2")},
		{route: "/api/v1/messages/{id}", form: "a thread on the spec", kinds: message,
			target: item("/api/v1/messages/", "mS", ""), texts: scopedMessageThread, expect: scopedNames("mS", "mSr")},
		{route: "/api/v1/messages/{id}", form: "a thread read by its reply", kinds: message,
			target: item("/api/v1/messages/", "mSr", ""), texts: scopedMessageThread, expect: scopedNames("mS", "mSr")},
		{route: "/api/v1/messages/{id}", form: "a thread on a reserved spec", kinds: message,
			target: item("/api/v1/messages/", "mR", ""), texts: scopedMessageThread, expect: scopedNames("mR", "mRr")},
		{route: "/api/v1/messages/{id}", form: "a direct conversation", kinds: message,
			target: item("/api/v1/messages/", "mX", ""), texts: scopedMessageThread, expect: scopedNames("mX", "mXr")},
		{route: "/api/v1/messages/{id}", form: "at a cut", kinds: message,
			target: atCut(item("/api/v1/messages/", "mS", "")), texts: scopedMessageThread, expect: scopedNames("mS", "mSr"), asOf: true},
		{route: "/api/v1/messages/{id}", form: "a short id", kinds: comment, status: http.StatusConflict,
			target: fixed("/api/v1/messages/" + scopedReadMessagePrefix), texts: scopedCandidates, expect: scopedNames("pm1", "pm2")},
		{route: "/api/v1/messages/{id}", form: "a reply to a block", kinds: comment,
			target: item("/api/v1/messages/", "mSb", ""), texts: scopedMessageBlocks, expect: scopedNames("mS")},
		{route: "/api/v2/issues/{key}/messages", kinds: message, target: issueV2("/messages?limit=200"),
			texts: scopedMessageItems, expect: scopedNames("mS", "mSr")},
		{route: "/api/v2/issues/{key}/messages", form: "an issue whose spec is reserved", kinds: message,
			target: reserved("/api/v2/issues/", "/messages"), texts: scopedMessageItems, expect: scopedNames("mR", "mRr")},
		{route: "/api/v2/messages/{id}", form: "a thread on the spec", kinds: message,
			target: item("/api/v2/messages/", "mS", ""), texts: scopedMessageThreadV2, expect: scopedNames("mS", "mSr")},
		{route: "/api/v2/messages/{id}", form: "a thread on a reserved spec", kinds: message,
			target: item("/api/v2/messages/", "mR", ""), texts: scopedMessageThreadV2, expect: scopedNames("mR", "mRr")},
		{route: "/api/v2/messages/{id}", form: "with its blocks", kinds: message,
			target: item("/api/v2/messages/", "mS", "?include=blocks"), texts: scopedMessageThreadV2, expect: scopedNames("mS", "mSr")},
		{route: "/api/v2/messages/{id}", form: "a reply with its blocks", kinds: message,
			target: item("/api/v2/messages/", "mSr", "?include=blocks"),
			texts:  []scopedTextAt{{path: "blocks.item"}, {path: "blocks.item.parent"}}, expect: scopedNames("mSr", "mS")},
		{route: "/api/v2/messages/{id}", form: "a short id", kinds: comment, status: http.StatusConflict,
			target: fixed("/api/v2/messages/" + scopedReadMessagePrefix), texts: scopedCandidates, expect: scopedNames("pm1", "pm2")},

		{route: "/api/v1/inbox", kinds: askAndComment, target: fixed("/api/v1/inbox"), texts: scopedAskRows,
			expect: scopedNames("aS", "aSr", "aD2", "aD2r", "aD3", "bq1", "bn1", "bn1a", "aP", "aPr", "bp1")},
		{route: "/api/v1/inbox", form: "assigned to me", kinds: askAndComment, target: fixed("/api/v1/inbox?assignee=me"),
			texts: scopedAskRows, expect: askThreads, authorOnly: true},
		{route: "/api/v1/inbox", form: "one project", kinds: askAndComment,
			target: fixed("/api/v1/inbox?project=" + scopedReadProject), texts: scopedAskRows,
			expect: scopedNames("aS", "aSr", "aD3", "bn1", "bn1a", "aP", "aPr")},
		{route: "/api/v1/inbox", form: "at a cut", kinds: askAndComment, target: atCut(fixed("/api/v1/inbox")),
			texts: scopedAskRows, expect: scopedNames("aS", "aSr", "aD2", "aD2r", "aD3"), asOf: true},
		{route: "/api/v2/asks", kinds: ask, target: fixed("/api/v2/asks?limit=200"), texts: scopedAskItems,
			expect: scopedNames("aS", "aD3")},
		{route: "/api/v2/asks", form: "open with threads", kinds: askAndComment,
			target: fixed("/api/v2/asks?state=open&include=thread&limit=20"), texts: scopedAskItems,
			expect: scopedNames("aS", "aSr", "aD2", "aD3", "bq1", "bn1", "bn1a", "aP")},
		{route: "/api/v2/asks", form: "waiting on me", kinds: askAndComment,
			target: fixed("/api/v2/asks?state=open&include=thread&waiting_on=me&limit=20"), texts: scopedAskItems,
			expect: askThreads, authorOnly: true},
		{route: "/api/v2/asks", form: "a short source", kinds: comment, status: http.StatusConflict,
			target: fixed("/api/v2/asks?source=comment:" + scopedReadCommentPrefix), texts: scopedCandidates,
			expect: scopedNames("pc1", "pc2")},
		{route: "/api/v2/asks", form: "a short ask source", kinds: ask, status: http.StatusConflict,
			target: fixed("/api/v2/asks?source=ask:" + scopedReadAskPrefix), texts: scopedCandidates,
			expect: scopedNames("pa1", "pa2")},
		{route: "/api/v2/asks", form: "a short message source", kinds: comment, status: http.StatusConflict,
			target: fixed("/api/v2/asks?source=message:" + scopedReadMessagePrefix), texts: scopedCandidates,
			expect: scopedNames("pm1", "pm2")},
		{route: "/api/v2/asks", form: "waiting on a login nobody signed in as", status: http.StatusBadRequest, refusal: true,
			target: fixed("/api/v2/asks?waiting_on=mallory")},

		{route: "/api/v2/me/inbox", kinds: every(), target: meInbox(""),
			texts: scopedMeInboxItems, expect: meInboxTexts, authorOnly: true, etag: true},
		{route: "/api/v2/me/inbox", form: "unread threads", kinds: every(), target: meInbox("?state=unread"),
			texts: scopedMeInboxItems, expect: scopedNames("aS", "aSr", "cS", "cSr", "mS", "mSb"), authorOnly: true, etag: true},
		{route: "/api/v2/me/inbox", form: "waiting on anyone", kinds: every(), target: meInbox("?waiting_on=anyone"),
			texts: scopedMeInboxItems, expect: scopedNames("aS", "aSr", "aD2", "aD2r", "aD3", "cD3", "cD3b", "mS", "mSb"),
			authorOnly: true, etag: true},
		{route: "/api/v2/me/inbox", form: "waiting on one person", kinds: every(), target: meInbox("?waiting_on=bob"),
			texts: scopedMeInboxItems, expect: scopedNames("aH", "aHr", "cS", "cSr", "mS", "mSb"), authorOnly: true, etag: true},
		{route: "/api/v2/me/inbox", form: "one issue", kinds: every(), target: func(f *scopedReadFixture) string {
			return "/api/v2/me/inbox?issue=" + f.issue
		}, texts: scopedMeInboxItems, expect: meInboxTexts, authorOnly: true, etag: true},
		{route: "/api/v2/me/inbox", form: "one document", kinds: askAndComment, target: func(f *scopedReadFixture) string {
			return "/api/v2/me/inbox?waiting_on=anyone&artifact=" + f.project
		}, texts: scopedMeInboxItems, expect: scopedNames("aP", "aPr"), etag: true},
		{route: "/api/v2/me/inbox", form: "one type", kinds: comment, target: meInbox("?type=thread"),
			texts: scopedMeInboxThreads, expect: scopedNames("cS", "cSr", "mS", "mSb"), authorOnly: true, etag: true},
		{route: "/api/v2/me/inbox", form: "at a cut", kinds: askAndComment, target: atCut(meInbox("")),
			texts: scopedMeInboxAsks, expect: scopedNames("aS", "aSr", "aD2", "aD2r", "aD3"), authorOnly: true, asOf: true},
		{route: "/api/v2/me/inbox", form: "counts", target: meInbox("?shape=counts"), countsOnly: true, etag: true},
		{route: "/api/v2/me/inbox", form: "waiting on a login nobody signed in as",
			target: meInbox("?waiting_on=nobody@example.com"), status: http.StatusBadRequest, refusal: true},
		{route: "/api/v2/me/inbox", form: "two owners", target: func(f *scopedReadFixture) string {
			return "/api/v2/me/inbox?issue=" + f.issue + "&artifact=" + f.project
		}, status: http.StatusBadRequest, refusal: true},

		{route: "/api/v1/me/replies", kinds: every(), target: fixed("/api/v1/me/replies"),
			texts: scopedReplyRows, expect: myThreads, authorOnly: true},
		{route: "/api/v1/me/replies", form: "replies and agents", kinds: every(),
			target: fixed("/api/v1/me/replies?kind=reply,agent"), texts: scopedReplyRows, expect: myThreads, authorOnly: true},
		{route: "/api/v1/me/replies", form: "every row of the Inbox", kinds: every(),
			target: fixed("/api/v1/me/replies?state=inbox"), texts: scopedReplyRows, expect: myThreads, authorOnly: true},
		{route: "/api/v2/me/threads", kinds: every(), target: fixed("/api/v2/me/threads?limit=200"),
			texts: scopedReplyItems, expect: myThreads, authorOnly: true},
		{route: "/api/v2/me/threads", form: "replies and agents", kinds: every(),
			target: fixed("/api/v2/me/threads?kind=reply,agent&limit=200"), texts: scopedReplyItems, expect: myThreads, authorOnly: true},
		{route: "/api/v1/me/answers", kinds: askAndComment, target: fixed("/api/v1/me/answers"),
			texts: scopedAnswerRows, expect: myAnswers, authorOnly: true},
		{route: "/api/v2/me/answers", kinds: askAndComment, target: fixed("/api/v2/me/answers?limit=200"),
			texts: scopedAnswerItems, expect: myAnswers, authorOnly: true},

		{route: "/api/v1/issues/{key}/decisions", kinds: ask, target: issue("/decisions"),
			texts: []scopedTextAt{{path: "open_questions[]", kind: "ask"}, {path: "entries[]", id: scopedReadNode},
				{path: "decisions[]", id: scopedReadHolder}, {path: "open_questions[].thread.replies[]", kind: "comment"},
				{path: "open_questions[].thread.replies[].reply_block", id: scopedReadHolder}},
			expect: scopedNames("bq1", "bq2", "bn1", "aS", "aD2", "aD3")},
		{route: "/api/v2/issues/{key}/decisions", form: "open questions", kinds: ask,
			target: issueV2("/decisions?include=open_questions"),
			texts: []scopedTextAt{{path: "open_questions[]", kind: "ask"}, {path: "items[]", id: scopedReadHolder},
				{path: "open_questions[].thread.replies[]", kind: "comment"},
				{path: "open_questions[].thread.replies[].reply_block", id: scopedReadHolder}},
			expect: scopedNames("bq1", "bq2")},

		{route: "/api/v1/agents/{session_id}/comments", kinds: comment,
			target: fixed("/api/v1/agents/" + scopedReadSession + "/comments"), texts: scopedConversationItems, expect: agentConversations},
		{route: "/api/v2/agents/{session_id}/comments", kinds: comment,
			target: fixed("/api/v2/agents/" + scopedReadSession + "/comments?limit=200"), texts: scopedConversationItems, expect: agentConversations},
		{route: "/api/v1/agents/{session_id}/messages", kinds: message,
			target: fixed("/api/v1/agents/" + scopedReadSession + "/messages"), texts: scopedMessageRows, expect: agentConversations},
		{route: "/api/v2/agents/{session_id}/messages", kinds: message,
			target: fixed("/api/v2/agents/" + scopedReadSession + "/messages?limit=200"), texts: scopedMessageItems, expect: agentConversations},
		{route: "/api/v1/broadcasts/{id}", kinds: message,
			target: func(f *scopedReadFixture) string { return "/api/v1/broadcasts/" + f.broadcast }, texts: scopedRecipients, expect: broadcastCopies},
		{route: "/api/v2/broadcasts/{id}", kinds: message,
			target: func(f *scopedReadFixture) string { return "/api/v2/broadcasts/" + f.broadcast }, texts: scopedRecipients, expect: broadcastCopies},

		{route: "/api/v1/references", form: "the texts linking to an issue", kinds: every(),
			target: target("/api/v1/references", ""), texts: scopedGraphNodes, expect: mentioning},
		{route: "/api/v1/references", form: "the blocks of texts linking to an issue",
			kinds: comment,
			target: func(f *scopedReadFixture) string {
				return "/api/v1/references?to=" + url.QueryEscape("dispatch://"+f.blockTarget)
			},
			texts: scopedGraphNodes, expect: scopedNames("cB2", "cB3", "mB")},
		{route: "/api/v1/references", form: "a comment", kinds: comment,
			target: referenceTo("/api/v1/references", "cS", ""), texts: scopedGraphNodes, expect: scopedNames("cS")},
		{route: "/api/v1/references", form: "a comment on the reserved document", kinds: comment,
			target: referenceTo("/api/v1/references", "cD3", ""), texts: scopedGraphNodes, expect: scopedNames("cD3")},
		{route: "/api/v1/references", form: "an ask", kinds: ask,
			target: referenceTo("/api/v1/references", "aD2", ""), texts: scopedGraphNodes, expect: scopedNames("aD2")},
		{route: "/api/v1/references", form: "a message", kinds: comment,
			target: func(f *scopedReadFixture) string {
				return shortReference("/api/v1/references", "message", f.id("mS"))(f)
			}, texts: scopedGraphNodes, expect: scopedNames("mS")},
		{route: "/api/v1/references", form: "a comment on a project document", kinds: comment,
			target: referenceTo("/api/v1/references", "cP", ""), texts: scopedGraphNodes, expect: scopedNames("cP")},
		{route: "/api/v1/references", form: "a short comment id", kinds: comment, status: http.StatusConflict,
			target: shortReference("/api/v1/references", "comment", scopedReadCommentPrefix), texts: scopedCandidates, expect: scopedNames("pc1", "pc2")},
		{route: "/api/v1/references", form: "a short ask id", kinds: ask, status: http.StatusConflict,
			target: shortReference("/api/v1/references", "ask", scopedReadAskPrefix), texts: scopedCandidates, expect: scopedNames("pa1", "pa2")},
		{route: "/api/v1/references", form: "a short message id", kinds: comment, status: http.StatusConflict,
			target: shortReference("/api/v1/references", "message", scopedReadMessagePrefix), texts: scopedCandidates, expect: scopedNames("pm1", "pm2")},
		{route: "/api/v2/references", form: "the texts linking to an issue", kinds: every(),
			target: target("/api/v2/references", "&limit=200"), texts: scopedGraphNodesV2, expect: mentioning},
		{route: "/api/v2/references", form: "the blocks of texts linking to an issue",
			kinds: comment,
			target: func(f *scopedReadFixture) string {
				return "/api/v2/references?to=" + url.QueryEscape("dispatch://"+f.blockTarget) + "&limit=200"
			},
			texts: scopedGraphNodesV2, expect: scopedNames("cB2", "cB3", "mB")},
		{route: "/api/v2/references", form: "a comment", kinds: comment,
			target: referenceTo("/api/v2/references", "cS", ""), texts: scopedGraphNodesV2, expect: scopedNames("cS")},
		{route: "/api/v2/references", form: "a comment on the reserved document", kinds: comment,
			target: referenceTo("/api/v2/references", "cD3", ""), texts: scopedGraphNodesV2, expect: scopedNames("cD3")},
		{route: "/api/v2/references", form: "a short comment id", kinds: comment, status: http.StatusConflict,
			target: shortReference("/api/v2/references", "comment", scopedReadCommentPrefix), texts: scopedCandidates, expect: scopedNames("pc1", "pc2")},
		{route: "/api/v2/references", form: "a short ask id", kinds: ask, status: http.StatusConflict,
			target: shortReference("/api/v2/references", "ask", scopedReadAskPrefix), texts: scopedCandidates, expect: scopedNames("pa1", "pa2")},
		{route: "/api/v2/references", form: "a short message id", kinds: comment, status: http.StatusConflict,
			target: shortReference("/api/v2/references", "message", scopedReadMessagePrefix), texts: scopedCandidates, expect: scopedNames("pm1", "pm2")},

		{route: "/api/v1/search", kinds: every(), target: fixed("/api/v1/search?q=" + scopedReadTerm + "&limit=50"),
			texts: []scopedTextAt{{path: "results[]"}}, expect: searched},
		{route: "/api/v1/search", form: "at a cut", kinds: every(),
			target: atCut(fixed("/api/v1/search?q=" + scopedReadTerm + "&limit=50")), texts: []scopedTextAt{{path: "results[]"}},
			expect: scopedNames("cS", "aS", "mS"), asOf: true},
		{route: "/api/v1/search/results", kinds: every(),
			target: fixed("/api/v1/search/results?q=" + scopedReadTerm + "&limit=50"), texts: []scopedTextAt{{path: "results[]"}}, expect: searched},
		{route: "/api/v1/search/results", form: "one kind", kinds: comment,
			target: fixed("/api/v1/search/results?q=" + scopedReadTerm + "&limit=50&kind=comment"), texts: []scopedTextAt{{path: "results[]"}},
			expect: searchedComments},
		{route: "/api/v1/search/results", form: "at a cut", kinds: every(),
			target: atCut(fixed("/api/v1/search/results?q=" + scopedReadTerm + "&limit=50")), texts: []scopedTextAt{{path: "results[]"}},
			expect: scopedNames("cS", "aS", "mS"), asOf: true},
		{route: "/api/v2/search-results", kinds: every(),
			target: fixed("/api/v2/search-results?q=" + scopedReadTerm + "&limit=50"), texts: []scopedTextAt{{path: "items[]"}}, expect: searched},
		{route: "/api/v2/search-results", form: "one kind", kinds: comment,
			target: fixed("/api/v2/search-results?q=" + scopedReadTerm + "&limit=50&kind=comment"), texts: []scopedTextAt{{path: "items[]"}},
			expect: searchedComments},

		{route: "/api/v1/issues/{key}/references", kinds: every(),
			target: func(f *scopedReadFixture) string { return "/api/v1/issues/" + f.target + "/references" },
			texts:  []scopedTextAt{{path: "links[].node"}, {path: "linked_from[].node"}}, expect: mentioning, etag: true},
		{route: "/api/v1/issues/{key}/references", form: "paged incoming links", kinds: every(),
			target: func(f *scopedReadFixture) string {
				return "/api/v1/issues/" + f.target + "/references?direction=in&limit=200"
			},
			texts: []scopedTextAt{{path: "items[].row.node"}}, expect: mentioning, etag: true},
		{route: "/api/v2/issues/{key}/references", form: "linked from", kinds: every(),
			target: func(f *scopedReadFixture) string {
				return "/api/v2/issues/" + f.target + "/references?relation=linked_from&limit=200"
			},
			texts: []scopedTextAt{{path: "items[].node"}}, expect: mentioning, etag: true},

		{route: "/api/v1/people/{login}/nodes", kinds: comment, target: fixed("/api/v1/people/alice/nodes"),
			texts: []scopedTextAt{{path: "rows[]"}}, expect: scopedNames("cS", "cD2", "cD3")},
		{route: "/api/v2/nodes", form: "a person", kinds: comment, target: fixed("/api/v2/nodes?person=alice&limit=200"),
			texts: []scopedTextAt{{path: "items[]"}}, expect: scopedNames("cS", "cD2", "cD3")},

		{route: "/api/v1/issues/{key}/events", kinds: every(), target: issue("/events"),
			texts: scopedArrayOfEvents, expect: issueEvents, kept: true},
		{route: "/api/v1/issues/{key}/events", form: "newest first", kinds: every(), target: issue("/events?order=desc"),
			texts: scopedArrayOfEvents, expect: issueEvents, kept: true},
		{route: "/api/v1/issues/{key}/events", form: "by id", kinds: askAndComment, target: events("cS", "aD3", "cOld"),
			texts: scopedArrayOfEvents, expect: scopedNames("cS", "aD3", "cOld"), kept: true},
		{route: "/api/v1/issues/{key}/events", form: "replies quoting their asks, by id", kinds: ask,
			target: events("aRvr", "aPubr", "aSr"), texts: scopedQuotedAsks, expect: scopedNames("aRv", "aPub", "aS"), kept: true},
		{route: "/api/v1/issues/{key}/events", form: "leaving a type out", kinds: every(),
			target: issue("/events?exclude_types=artifact.version"), texts: scopedArrayOfEvents, expect: scopedNames("cS", "aS", "mS"), kept: true},
		{route: "/api/v1/issues/{key}/events", form: "an issue whose spec is reserved", kinds: comment,
			target: reserved("/api/v1/issues/", "/events"), texts: scopedArrayOfEvents, expect: scopedNames("mR", "mRr"), kept: true},
		{route: "/api/v1/issues/{key}/events", form: "at a cut", kinds: every(), target: atCut(issue("/events")),
			texts: scopedArrayOfEvents, expect: scopedNames("cS", "aS", "mS", "cOld"), asOf: true},
		{route: "/api/v2/issues/{key}/events", kinds: every(), target: issueV2("/events?limit=200"),
			texts: scopedItemsOfEvents, expect: issueEvents, kept: true},
		{route: "/api/v2/issues/{key}/events", form: "an issue whose spec is reserved", kinds: comment,
			target: reserved("/api/v2/issues/", "/events?limit=200"), texts: scopedItemsOfEvents, expect: scopedNames("mR", "mRr"), kept: true},
		{route: "/api/v2/issues/{key}/events", form: "replies quoting their asks, by id", kinds: ask,
			target: func(f *scopedReadFixture) string {
				return fmt.Sprintf("/api/v2/issues/%s/events?ids=%d,%d,%d", f.issue, f.events["aRvr"], f.events["aPubr"], f.events["aSr"])
			},
			texts: scopedQuotedAsksV2, expect: scopedNames("aRv", "aPub", "aS"), kept: true},

		{route: "/api/v1/issues/{key}", kinds: ask, target: issue(""),
			texts: []scopedTextAt{{path: "open_asks[]", kind: "ask"}}, expect: openAsks},
		{route: "/api/v1/issues/{key}", form: "at a cut", kinds: ask, target: atCut(issue("")),
			texts: []scopedTextAt{{path: "open_asks[]", kind: "ask"}}, expect: scopedNames("aS", "aD2", "aD3"), asOf: true},
		{route: "/api/v2/issues/{key}", form: "open asks", kinds: ask, target: issueV2("?include=open_asks"),
			texts: []scopedTextAt{{path: "open_asks[]", kind: "ask"}, {path: "open_asks[].thread.replies[]", kind: "comment"},
				{path: "open_asks[].thread.replies[].reply_block", id: scopedReadHolder}},
			expect: openAsks},
	}
}

var scopedReadForms = map[string][]string{
	"GET /api/v1/issues/{key}/comments": {"", "one document", "activity page", "activity page of people",
		"activity page of one document", "at a cut"},
	"GET /api/v1/comments/{id}": {"a thread on the spec", "a thread on the second document", "a thread on the reserved document",
		"a reply", "a reply to an ask", "a thread on a project document", "at a cut", "a short id", "a reply to a block",
		"a reply to a block of the reserved comment"},
	"GET /api/v2/issues/{key}/comments": {"", "one document"},
	"GET /api/v2/comments/{id}": {"a thread on the spec", "a thread on the reserved document", "with its blocks",
		"a reply with its blocks", "a reply to an ask with its blocks", "a short id"},
	"GET /api/v1/artifacts/{id}/comments": {"", "at a cut", "a short id"},
	"GET /api/v1/artifacts/{id}/asks":     {"", "at a cut", "a short id"},
	"GET /api/v1/artifacts/{id}/events":   {"", "at a cut", "a short id"},
	"GET /api/v2/artifacts/{id}/comments": {"", "a short id"},
	"GET /api/v2/artifacts/{id}/asks":     {"", "with threads", "a short id"},
	"GET /api/v2/artifacts/{id}/events":   {"", "a short id"},
	"GET /api/v1/issues/{key}/asks":       {"", "every state", "with threads", "thread page", "at a cut", "one document"},
	"GET /api/v1/asks/{id}": {"an ask on the spec", "an ask on the second document", "a block ask", "an ask on the reserved document",
		"an ask on a project document", "at a cut", "a short id"},
	"GET /api/v2/issues/{key}/asks": {"", "with threads"},
	"GET /api/v2/asks/{id}": {"an ask on the spec", "an ask on the spec with its thread", "a block ask with its thread",
		"an ask on the reserved document", "a short id"},
	"GET /api/v1/issues/{key}/messages": {"", "activity page", "activity page of people", "activity page of agents",
		"an issue whose spec is reserved", "at a cut"},
	"GET /api/v1/issues/{key}/messages/{id}": {"a thread on the spec", "a thread on a reserved spec", "at a cut", "a short id"},
	"GET /api/v1/messages/{id}": {"a thread on the spec", "a thread read by its reply", "a thread on a reserved spec",
		"a direct conversation", "at a cut", "a short id", "a reply to a block"},
	"GET /api/v2/issues/{key}/messages": {"", "an issue whose spec is reserved"},
	"GET /api/v2/messages/{id}":         {"a thread on the spec", "a thread on a reserved spec", "with its blocks", "a reply with its blocks", "a short id"},
	"GET /api/v1/inbox":                 {"", "assigned to me", "one project", "at a cut"},
	"GET /api/v2/asks": {"", "open with threads", "waiting on me", "a short source", "a short ask source",
		"a short message source", "waiting on a login nobody signed in as"},
	"GET /api/v2/me/inbox": {"", "unread threads", "waiting on anyone", "waiting on one person", "one issue",
		"one document", "one type", "at a cut", "counts", "waiting on a login nobody signed in as", "two owners"},
	"GET /api/v1/me/replies":                   {"", "replies and agents", "every row of the Inbox"},
	"GET /api/v2/me/threads":                   {"", "replies and agents"},
	"GET /api/v1/me/answers":                   {""},
	"GET /api/v2/me/answers":                   {""},
	"GET /api/v1/issues/{key}/decisions":       {""},
	"GET /api/v2/issues/{key}/decisions":       {"open questions"},
	"GET /api/v1/agents/{session_id}/comments": {""},
	"GET /api/v2/agents/{session_id}/comments": {""},
	"GET /api/v1/agents/{session_id}/messages": {""},
	"GET /api/v2/agents/{session_id}/messages": {""},
	"GET /api/v1/broadcasts/{id}":              {""},
	"GET /api/v2/broadcasts/{id}":              {""},
	"GET /api/v1/references": {"the texts linking to an issue", "the blocks of texts linking to an issue", "a comment",
		"a comment on the reserved document", "an ask", "a message", "a comment on a project document", "a short comment id",
		"a short ask id", "a short message id"},
	"GET /api/v2/references": {"the texts linking to an issue", "the blocks of texts linking to an issue", "a comment",
		"a comment on the reserved document", "a short comment id", "a short ask id", "a short message id"},
	"GET /api/v1/search":                  {"", "at a cut"},
	"GET /api/v1/search/results":          {"", "one kind", "at a cut"},
	"GET /api/v2/search-results":          {"", "one kind"},
	"GET /api/v1/issues/{key}/references": {"", "paged incoming links"},
	"GET /api/v2/issues/{key}/references": {"linked from"},
	"GET /api/v1/people/{login}/nodes":    {""},
	"GET /api/v2/nodes":                   {"a person"},
	"GET /api/v1/issues/{key}/events": {"", "newest first", "by id", "replies quoting their asks, by id", "leaving a type out",
		"an issue whose spec is reserved", "at a cut"},
	"GET /api/v2/issues/{key}/events": {"", "an issue whose spec is reserved", "replies quoting their asks, by id"},
	"GET /api/v1/issues/{key}":        {"", "at a cut"},
	"GET /api/v2/issues/{key}":        {"open asks"},
}

var scopedReadExclusions = map[string]string{
	"GET /api/v1/events/log": "no page reads it: packages/dispatch/web/src holds no read of /api/v1/events/log, and a page's " +
		"feed of every event is the shared live socket (GET /ws/live), whose frames name no document",
	"GET /api/v2/events": "the /api/v2 sibling of GET /api/v1/events/log, which no page reads",
	"GET /api/v1/comments/{id}/history": "no page reads it: packages/dispatch/web/src holds no read of " +
		"/api/v1/comments/{id}/history",
	"GET /api/v1/messages/{id}/history": "no page reads it: packages/dispatch/web/src holds no read of " +
		"/api/v1/messages/{id}/history",
	"GET /api/v1/comments/{id}/blocks": "read only by the editor for the block ids an edit carries " +
		"(web/src/api/client.ts commentBlocks, features/conversation/MentionComposer.tsx), which draws no text from it",
	"GET /api/v1/messages/{id}/blocks": "no page reads it: packages/dispatch/web/src holds no read of " +
		"/api/v1/messages/{id}/blocks",
	"GET /api/v2/comments/{id}/corrections": "the /api/v2 sibling of GET /api/v1/comments/{id}/history, which no page reads",
	"GET /api/v2/messages/{id}/corrections": "the /api/v2 sibling of GET /api/v1/messages/{id}/history, which no page reads",
	"GET /api/v1/asks/open": "no page reads it: packages/dispatch/web/src holds no read of /api/v1/asks/open; its rows " +
		"(openAsk) are a session's own open asks for the dispatch command",
	"GET /api/v1/agents/{session_id}/answers": "no page reads it: packages/dispatch/web/src holds no read of " +
		"/api/v1/agents/{session_id}/answers",
	"GET /api/v2/agents/{session_id}/answers": "the /api/v2 sibling of GET /api/v1/agents/{session_id}/answers, which no page reads",
}

var scopedReadTextTypes = []reflect.Type{
	reflect.TypeFor[model.Comment](), reflect.TypeFor[model.Ask](), reflect.TypeFor[model.Message](),
}

func reachesScopedText(typ reflect.Type, seen map[reflect.Type]bool) bool {
	for typ.Kind() == reflect.Pointer || typ.Kind() == reflect.Slice || typ.Kind() == reflect.Array || typ.Kind() == reflect.Map {
		typ = typ.Elem()
	}
	if slices.Contains(scopedReadTextTypes, typ) {
		return true
	}
	if typ.Kind() != reflect.Struct || seen[typ] {
		return false
	}
	seen[typ] = true
	for index := range typ.NumField() {
		if reachesScopedText(typ.Field(index).Type, seen) {
			return true
		}
	}
	return false
}

func requireScopedReadCoverage(t *testing.T, reads []scopedRead) {
	t.Helper()
	mounted := map[string]apiRoute{}
	for _, route := range (&server{}).routes() {
		if route.Method == http.MethodGet {
			mounted[route.Method+" "+route.Pattern] = route
		}
	}
	measured := map[string]map[string]bool{}
	for _, read := range reads {
		if _, ok := mounted[read.key()]; !ok {
			t.Errorf("inventory read %s names no mounted GET route", read.name())
		}
		if !slices.Contains(scopedReadForms[read.key()], read.form) {
			t.Errorf("inventory read %s is no pair of scopedReadForms", read.name())
		}
		if measured[read.key()] == nil {
			measured[read.key()] = map[string]bool{}
		}
		if measured[read.key()][read.form] {
			t.Errorf("inventory read %s is listed twice", read.name())
		}
		measured[read.key()][read.form] = true
		switch {
		case read.refusal:
			if read.wantStatus() < http.StatusBadRequest || len(read.kinds) != 0 || len(read.texts) != 0 || len(read.expect) != 0 {
				t.Errorf("inventory read %s is a refusal, whose answer holds no text: it answers a status of 400 or more "+
					"and names no kind, no place of its texts and no text it must hold", read.name())
			}
		case read.countsOnly:
			if read.wantStatus() != http.StatusOK || len(read.kinds) != 0 || len(read.texts) != 0 || len(read.expect) != 0 {
				t.Errorf("inventory read %s counts only: it answers 200 and names no kind, place or expected text", read.name())
			}
		case len(read.kinds) == 0 || len(read.texts) == 0 || len(read.expect) == 0:
			t.Errorf("inventory read %s names no kind, no place of its texts or no text it must hold", read.name())
		}
		for _, kind := range read.kinds {
			if !slices.Contains(scopedTextKinds, kind) && kind != scopedReadDocument {
				t.Errorf("inventory read %s names the kind %q, which is no comment, ask, message or document", read.name(), kind)
			}
		}
	}
	for key, forms := range scopedReadForms {
		if _, ok := mounted[key]; !ok {
			t.Errorf("scopedReadForms names %s, which is no mounted GET route", key)
		}
		for _, form := range forms {
			if !measured[key][form] {
				t.Errorf("inventory entry %s [%s] has no case", key, form)
			}
		}
	}
	for key, reason := range scopedReadExclusions {
		if _, ok := mounted[key]; !ok {
			t.Errorf("scopedReadExclusions names %s, which is no mounted GET route (%s)", key, reason)
		}
		if _, listed := scopedReadForms[key]; listed {
			t.Errorf("%s is both in the inventory and excluded from it", key)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(mounted)) {
		shape := mounted[key].shape()
		answers := []any{shape.Response}
		for _, also := range shape.Also {
			answers = append(answers, also.Body)
		}
		for _, answer := range answers {
			if answer == nil || !reachesScopedText(reflect.TypeOf(answer), map[reflect.Type]bool{}) {
				continue
			}
			_, listed := scopedReadForms[key]
			_, excluded := scopedReadExclusions[key]
			if !listed && !excluded {
				t.Errorf("%s answers %T, which can hold a comment, an ask or a message object, and the inventory neither "+
					"reads it nor names why not (scopedReadForms, scopedReadExclusions)", key, answer)
			}
			break
		}
	}
}

var scopedTextParts = slices.Concat(
	scopedAskParts("[]", true),
	scopedAskParts("threads[]", true),
	scopedAskParts("", true),
	scopedAskParts("items[]", true),
	scopedInboxAskParts(),
	scopedAskParts("open_questions[]", true),
	scopedAskParts("open_asks[]", true),
	scopedAskParts("ask", false),
	[]answertreetest.Part{
		{Schema: "AskAnswerWithTrees", Path: "answers[]", Holders: []string{"ask"}},
		{Schema: "AskEditPreviousWithTrees", Path: "edits[].previous", Holders: []string{"ask"}},
		{Schema: "AskOptionWithTrees", Path: "edits[].previous.options[]", Holders: []string{"ask"}},
		{Schema: "AskOptionWithTrees", Path: "entries[].options[]", Holders: []string{"entries[]"}},
		{Schema: "AskResolutionWithTrees", Path: "entries[].resolution", Holders: []string{"entries[]"}},
		{Schema: "ItemBlock", Path: "blocks.blocks[]", Holders: []string{""}},
		{Schema: "AskAnswerWithTrees", Path: "rows[].answer", Holders: []string{"rows[]"}},
		{Schema: "AskAnswerWithTrees", Path: "results[].ask.answer", Holders: []string{"results[]"}},
		{Schema: "AskResolutionWithTrees", Path: "results[].ask.resolution", Holders: []string{"results[]"}},
		{Answer: "GET /api/v2/search-results 200", Schema: "AskAnswerWithTrees", Path: "items[].ask.answer", Holders: []string{"items[]"}},
		{Answer: "GET /api/v2/search-results 200", Schema: "AskResolutionWithTrees", Path: "items[].ask.resolution", Holders: []string{"items[]"}},
		{Schema: "GraphExcerptWithTrees", Path: "edges[].excerpt", Holders: []string{"edges[].node", "edges[].node.parent"}},
		{Schema: "GraphExcerptWithTrees", Path: "items[].excerpt", Holders: []string{"items[].node", "items[].node.parent"}},
		{Schema: "BlockPinRead", Path: "node.pin", Holders: []string{"node", "node.parent"}},
		{Schema: "ReferenceLink", Path: "links[]", Holders: []string{"links[].node"}},
		{Schema: "ReferenceLink", Path: "linked_from[]", Holders: []string{"linked_from[].node"}},
		{Schema: "ReferenceLink", Path: "items[].row", Holders: []string{"items[].row.node"}},
		{Schema: "ReferenceRowV2", Path: "items[]", Holders: []string{"items[].node"}},
	},
)

func scopedInboxAskParts() []answertreetest.Part {
	const holder = "items[].ask"
	parts := scopedAskParts(holder, true)
	for index := range parts {
		parts[index].Answer = "GET /api/v2/me/inbox 200"
	}
	return parts
}

func scopedAskParts(path string, thread bool) []answertreetest.Part {
	parts := []answertreetest.Part{
		{Schema: "AskAnswerWithTrees", Path: "answer"}, {Schema: "AskOptionWithTrees", Path: "options[]"},
		{Schema: "TextWordingWithTrees", Path: "rewrite.original"},
		{Schema: "AskOptionWithTrees", Path: "rewrite.original.options[]"},
		{Schema: "AskResolutionWithTrees", Path: "resolution"},
	}
	if thread {
		parts = append(parts, answertreetest.Part{Schema: "AskAnswerWithTrees", Path: "thread.answers[]"},
			answertreetest.Part{Schema: "AskEditPreviousWithTrees", Path: "thread.edits[].previous"},
			answertreetest.Part{Schema: "AskOptionWithTrees", Path: "thread.edits[].previous.options[]"})
	}
	for index := range parts {
		parts[index].Path = strings.TrimPrefix(path+"."+parts[index].Path, ".")
		parts[index].Holders = []string{path}
	}
	return parts
}

var scopedOwnTexts = map[string]string{
	"ArtifactV2.markdown_tree": "a document's own text, which names itself as its document (documentSourceOf)",
	"ArtifactApprovalWithTrees.reason_tree": "a reviewer's reason on a document's approval, which the page reads " +
		"against that document itself (ApprovalSteps.tsx and ApprovalChip.tsx: documentSourceOf)",
	"BroadcastRead.body_tree": "a broadcast's own body, which is no record: BroadcastPage.tsx draws it with no text " +
		"source (the reading surface broadcast-sent-body)",
	"IssueDetails.components_reason_tree": "the reason an issue's components attachment gives, the issue's own text, " +
		"which IssueComponentsLine.tsx draws with no text source (issue-components-reason)",
	"IssueReadV2.components_reason_tree": "the same reason as IssueDetails.components_reason_tree, in the /api/v2 issue read",
	"TextAsk.answer_tree": "an answer embedded in the enclosing artifact (artifacts[].asks[] or " +
		"items[].artifact.asks[]); AskBlockCard displays its plain answer, not this tree",
	"TextAsk.selected_trees": "selected labels embedded in the enclosing artifact, like TextAsk.answer_tree; " +
		"the web app reads the plain selected labels, not these trees",
}

func requireScopedTreeCoverage(t *testing.T, reads []scopedRead) {
	t.Helper()
	documents := map[apiVersion]*answertreetest.Document{}
	for _, version := range openAPIVersions {
		document, err := answertreetest.Read(committedOpenAPIOf(t, version))
		if err != nil {
			t.Fatalf("read the committed /api/v%d document: %v", version, err)
		}
		documents[version] = document
	}
	cases := map[answertreetest.Case]bool{}
	answers := map[string][]answertreetest.Object{}
	walked := map[string]bool{}
	for _, read := range reads {
		answer := read.key() + " " + strconv.Itoa(read.wantStatus())
		for _, at := range read.texts {
			cases[answertreetest.Case{Answer: answer, Path: at.place(), Member: at.member()}] = true
		}
		if walked[read.key()] {
			continue
		}
		walked[read.key()] = true
		version := apiV1
		if strings.HasPrefix(read.route, "/api/v2/") {
			version = apiV2
		}
		declared, err := documents[version].Answers(http.MethodGet, read.route)
		if err != nil {
			t.Errorf("walk the answers of %s: %v", read.key(), err)
		}
		for status, objects := range declared {
			answers[read.key()+" "+status] = objects
		}
	}
	classes := answertreetest.Classes{Cases: cases, Parts: scopedTextParts, Own: scopedOwnTexts}
	for _, finding := range classes.Check(answers) {
		t.Error(finding)
	}
}

type scopedReadFixture struct {
	issue, target, blockTarget, reservedIssue   string
	spec, notes, private, reservedSpec, project string
	notesSlug, privateSlug, privateKey          string
	reservedSpecKey, projectSlug                string
	broadcast                                   string
	cut                                         asof.Cut
	ids                                         map[string]string
	kinds                                       map[string]string
	owners                                      map[string]string
	events                                      map[string]int64
}

func (f *scopedReadFixture) id(name string) string { return f.ids[name] }

func (f *scopedReadFixture) ref(name string) string {
	return cmp.Or(f.owners[name], "dispatch://"+f.issue) + "/" + f.kinds[name] + "/" + f.ids[name]
}

func (f *scopedReadFixture) tells(kind, name string) bool {
	return scopedStoredKind(kind) == f.kinds[name]
}

func scopedStoredKind(kind string) string {
	if kind == "message" {
		return "comment"
	}
	return kind
}

func (f *scopedReadFixture) add(name, kind, id string) {
	f.ids[name] = id
	f.kinds[name] = kind
}

var scopedReadReserved = []string{"cD3", "cD3r", "cD3b", "aD3", "cB3", "aRv", "aPubr", "mR", "mRr", "mRa", "mRar"}

func seedScopedReads(t *testing.T, handler http.Handler, database *store.Store) *scopedReadFixture {
	t.Helper()
	ctx := context.Background()
	f := &scopedReadFixture{ids: map[string]string{}, kinds: map[string]string{}, owners: map[string]string{}, events: map[string]int64{}}
	mark := scopedReadMark(t, database)
	say := func(words string) string { return words + " (" + mark + ")" }
	mention := " See dispatch://"
	spec := "# Spec\n\nThe plan passage.\n\n" + questionBlockText("q1", say("Ship the plan?")) + "\n" + questionBlockText("q2", say("Which region?"))
	created := createInteractionIssue(t, handler, scopedReadProject, "Texts that name their document", spec)
	f.issue, f.spec = created.Key, created.PrimaryArtifactID
	f.target = createProjectIssue(t, handler, scopedReadProject, "The issue the texts link to", "# Spec\n\nLinked to.\n")
	mention += f.target + " for the rest."
	f.blockTarget = createProjectIssue(t, handler, scopedReadProject, "The issue the texts' blocks cite", "# Spec\n\nCited.\n")
	cites := "\n\nThe second paragraph cites dispatch://" + f.blockTarget + " alone."
	notes := uploadDocument(t, handler, "/api/v1/issues/"+f.issue, "notes.md",
		"# Notes\n\nThe notes passage.\n\n"+questionBlockText("n1", say("Which notes?")))
	f.notes, f.notesSlug = notes.Artifact.ID, notes.Artifact.Slug
	private := uploadDocument(t, handler, "/api/v1/issues/"+f.issue, "private-notes.md", "# Private notes\n\nThe private passage.\n")
	f.private, f.privateSlug, f.privateKey = private.Artifact.ID, private.Artifact.Slug, private.Artifact.RefKey
	project := createProjectDocument(t, handler, scopedReadProject, "Project notes",
		"# Project notes\n\nThe project passage.\n\n"+questionBlockText("p1", say("Which project notes?")))
	f.project, f.projectSlug = project.ID, project.Slug
	projectOwner := "dispatch://" + scopedReadProject + "/artifact/" + f.projectSlug
	f.reservedIssue = createProjectIssue(t, handler, scopedReadProject, "A spec its author keeps", "# Spec\n\nThe kept passage.\n")
	f.reservedSpec, f.reservedSpecKey = scopedIssueSpec(t, database, f.reservedIssue)

	f.add("bq1", "ask", scopedBlockAsk(t, handler, f.spec, "q1"))
	f.add("bq2", "ask", scopedBlockAsk(t, handler, f.spec, "q2"))
	f.add("bn1", "ask", scopedBlockAsk(t, handler, f.notes, "n1"))
	f.add("bp1", "ask", scopedBlockAsk(t, handler, f.project, "p1"))
	f.owners["bp1"] = projectOwner

	comment := func(name, login string, input map[string]any) {
		t.Helper()
		f.add(name, "comment", createThreadComment(t, handler, f.issue, input, login).ID)
	}
	onNotes := map[string]any{"artifact": f.notesSlug, "quote": "The notes passage."}
	onPrivate := map[string]any{"artifact": f.privateSlug, "quote": "The private passage."}
	comment("cS", "alice", map[string]any{"body": say("Settle #q1 before the plan moves, "+scopedReadTerm+".") + mention})
	comment("cSr", "bob", map[string]any{"body": say("Agreed on #q2."), "reply_to": f.id("cS")})
	comment("cD2", "alice", map[string]any{"body": say("Settle #n1 in the notes, "+scopedReadTerm+".") + mention, "anchor": onNotes})
	comment("cD2r", "bob", map[string]any{"body": say("The #n1 notes hold."), "reply_to": f.id("cD2")})
	comment("cD3", "alice", map[string]any{"body": say("A remark on the private passage, "+scopedReadTerm+".") + mention, "anchor": onPrivate})
	comment("cD3r", "bob", map[string]any{"body": say("Noted."), "reply_to": f.id("cD3")})

	ask := func(name string, input map[string]any) {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+f.issue+"/asks", input, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("ask %s: status=%d body=%s", name, response.Code, response.Body.String())
		}
		f.add(name, "ask", decodeBody[struct {
			ID string `json:"id"`
		}](t, response).ID)
	}
	ask("aS", map[string]any{"question": say("Does #q1 hold, "+scopedReadTerm+"?") + mention})
	ask("aD2", map[string]any{"question": say("Do the #n1 notes hold, "+scopedReadTerm+"?") + mention, "anchor": onNotes})
	ask("aD3", map[string]any{"question": say("Does the private passage hold, "+scopedReadTerm+"?") + mention, "anchor": onPrivate})
	comment("aSr", "bob", map[string]any{"ask_id": f.id("aS"), "body": say("It holds, per #q1.")})
	comment("aD2r", "bob", map[string]any{"ask_id": f.id("aD2"), "body": say("The #n1 notes hold.")})
	comment("bn1a", "alice", map[string]any{"ask_id": f.id("bn1"), "body": say("Answered under #n1.")})
	if answered := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+f.id("bq2")+"/answer",
		map[string]any{"text": say("The east region.")}, "alice"); answered.Code != http.StatusOK {
		t.Fatalf("answer q2: status=%d body=%s", answered.Code, answered.Body.String())
	}

	message := func(name, issueKey, login string, input map[string]any) {
		t.Helper()
		f.add(name, "comment", createIssueMessage(t, handler, issueKey, input, login).ID)
	}
	message("mS", f.issue, "alice", map[string]any{"body": say("Ship #q1, "+scopedReadTerm+".") + mention})
	message("mSr", f.issue, "bob", map[string]any{"body": say("Shipping #q2 too."), "in_reply_to": f.id("mS")})
	message("mR", f.reservedIssue, "alice", map[string]any{"body": say("A note on the kept passage.")})
	message("mRr", f.reservedIssue, "bob", map[string]any{"body": say("Kept."), "in_reply_to": f.id("mR")})
	seedExec(t, database, "the first posts of two threads as messages of the release before",
		`update comments set moved = true where id = any($1::uuid[])`, []string{f.id("mS"), f.id("mR")})
	comment("cB2", "alice", map[string]any{"body": say("A first paragraph on #n1.") + cites, "anchor": onNotes})
	comment("cB3", "alice", map[string]any{"body": say("A first paragraph on the private passage.") + cites, "anchor": onPrivate})
	message("mB", f.issue, "alice", map[string]any{"body": say("A first paragraph on #q1.") + cites})
	comment("cBr", "bob", map[string]any{"body": say("On that block."), "reply_to": f.id("cD2"),
		"reply_to_block": scopedItemBlock(t, handler, "comments", f.id("cD2"), "in the notes")})
	comment("cD3b", "bob", map[string]any{"body": say("On that private block."), "reply_to": f.id("cD3"),
		"reply_to_block": scopedItemBlock(t, handler, "comments", f.id("cD3"), "private passage")})
	message("mSb", f.issue, "bob", map[string]any{"body": say("On that block of the message."), "in_reply_to": f.id("mS"),
		"in_reply_to_block": scopedItemBlock(t, handler, "messages", f.id("mS"), "Ship")})
	ask("aRv", map[string]any{"question": say("Is this kept to its author?")})
	comment("aRvr", "bob", map[string]any{"ask_id": f.id("aRv"), "body": say("Answered all the same.")})
	ask("aPub", map[string]any{"question": say("Is this open to all?")})
	comment("aPubr", "alice", map[string]any{"ask_id": f.id("aPub"), "body": say("Answered and kept.")})
	ask("aH", map[string]any{"question": say("Does #q1 hold for you?")})
	handAskOn(t, handler, f.id("aH"), "bob", "alice")
	comment("aHr", "bob", map[string]any{"ask_id": f.id("aH"), "body": say("It holds for me, per #q1.")})

	onProject := func(name, kind, collection, login string, input map[string]any) {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+f.project+"/"+collection, input, login)
		if response.Code != http.StatusCreated {
			t.Fatalf("write %s on the project document: status=%d body=%s", name, response.Code, response.Body.String())
		}
		f.add(name, kind, decodeBody[struct {
			ID string `json:"id"`
		}](t, response).ID)
		f.owners[name] = projectOwner
	}
	onProject("cP", "comment", "comments", "alice", map[string]any{"body": say("Settle #p1 in the project notes, " + scopedReadTerm + ".")})
	onProject("cPr", "comment", "comments", "bob", map[string]any{"body": say("Settled #p1."), "reply_to": f.id("cP")})
	onProject("aP", "ask", "asks", "alice", map[string]any{"question": say("Does #p1 hold?")})
	onProject("aPr", "comment", "comments", "bob", map[string]any{"ask_id": f.id("aP"), "body": say("It holds.")})

	seedScopedConversations(t, database, f, say)
	seedScopedShortIDs(t, database, f, say)
	seedScopedOldEvent(t, database, f, say)
	for _, created := range []struct{ name, eventType string }{
		{"cS", "comment.created"}, {"aD3", "ask.opened"}, {"cOld", "comment.created"},
		{"aRvr", "comment.created"}, {"aPubr", "comment.created"}, {"aSr", "comment.created"},
	} {
		var id int64
		if err := database.Pool.QueryRow(ctx, `
			select id from events where type = $1 and payload->>'id' = $2 order by id limit 1
		`, created.eventType, f.id(created.name)).Scan(&id); err != nil {
			t.Fatalf("read the %s event of %s: %v", created.eventType, created.name, err)
		}
		f.events[created.name] = id
	}

	awaitSettled(t, database, f.spec, f.notes, f.private, f.project, f.reservedSpec)
	f.cut = databaseCut(t, database)
	awaitTextVersionsPast(t, database, f.cut)
	author, err := graphstoretest.VisibilityFor(graphstore.VisibilityAuthor, graphstore.ProvesAuthor(privateNodeAuthor()))
	if err != nil {
		t.Fatalf("the visibility of a document reserved for alice: %v", err)
	}
	setScopedReservedNodes(t, database, f, author)
	requireScopedSeedDecides(t, database, f)
	return f
}

func scopedIssueSpec(t *testing.T, database *store.Store, key string) (id, refKey string) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), `select id::text, ref_key from artifacts where issue_key = $1 and is_primary`,
		key).Scan(&id, &refKey); err != nil {
		t.Fatalf("read the spec of %s: %v", key, err)
	}
	return id, refKey
}

func scopedReadMark(t *testing.T, database *store.Store) string {
	t.Helper()
	var drawn string
	if err := database.Pool.QueryRow(context.Background(), `select replace(gen_random_uuid()::text, '-', '')`).Scan(&drawn); err != nil {
		t.Fatalf("draw the seed's mark: %v", err)
	}
	mark := make([]byte, 0, 8)
	for _, digit := range drawn[:8] {
		mark = append(mark, byte('g'+strings.IndexRune("0123456789abcdef", digit)))
	}
	return "run " + string(mark)
}

func scopedBlockAsk(t *testing.T, handler http.Handler, artifactID, blockID string) string {
	t.Helper()
	return testwait.UntilPolling(t, 20*time.Millisecond, fmt.Sprintf("the ask of block %q on %s to be indexed (the Inbox's block asks)", blockID, artifactID),
		func() (string, bool) {
			inbox := dispatchRequest(t, handler, http.MethodGet, "/api/v1/inbox", nil, "alice")
			if inbox.Code != http.StatusOK {
				t.Fatalf("read the Inbox: status=%d body=%s", inbox.Code, inbox.Body.String())
			}
			for _, ask := range decodeBody[[]model.Ask](t, inbox) {
				if ask.BlockID != nil && *ask.BlockID == blockID && ask.BlockArtifact != nil && ask.BlockArtifact.ID == artifactID {
					return ask.ID, true
				}
			}
			return "", false
		})
}

func seedScopedConversations(t *testing.T, database *store.Store, f *scopedReadFixture, say func(string) string) {
	t.Helper()
	ctx := context.Background()
	const alice = `{"kind":"user","id":"alice"}`
	session := func(id string) string { return `{"kind":"session","id":"` + id + `"}` }
	target := "session:" + scopedReadSession
	idOf := func(name string) *string {
		id := f.id(name)
		return &id
	}
	insert := func(name string, issue *string, author, body, target string, replyTo, broadcast *string, position *int) {
		t.Helper()
		var id string
		if err := database.Pool.QueryRow(ctx, `
			insert into messages (issue_key, author, body, target, in_reply_to, broadcast_id, broadcast_position)
			values ($1, $2::jsonb, $3, $4, $5::text::uuid, $6::text::uuid, $7)
			returning id::text
		`, issue, author, body, target, replyTo, broadcast, position).Scan(&id); err != nil {
			t.Fatalf("seed the message %s: %v", name, err)
		}
		f.add(name, "comment", id)
		if replyTo != nil {
			return
		}
		if _, err := database.Pool.Exec(ctx, `
			insert into message_deliveries (message_id, attempt, delivery, session_id, state, envelope_id, requested_by)
			values ($1, 1, 'steer', $2, 'sent', $3, $4::jsonb)
		`, id, strings.TrimPrefix(target, "session:"), "env-"+name, author); err != nil {
			t.Fatalf("seed the first attempt of the message %s: %v", name, err)
		}
	}
	issue, reserved := &f.issue, &f.reservedIssue
	insert("mA", issue, alice, say("Look at #q1, please."), target, nil, nil, nil)
	insert("mAr", issue, session(scopedReadSession), say("Looked at #q1."), target, idOf("mA"), nil, nil)
	insert("mX", nil, alice, say("A direct question."), target, nil, nil, nil)
	insert("mXr", nil, session(scopedReadSession), say("A direct answer."), target, idOf("mX"), nil, nil)
	insert("mRa", reserved, alice, say("Keep #q1 in mind."), target, nil, nil, nil)
	insert("mRar", reserved, session(scopedReadSession), say("Kept #q1 in mind."), target, idOf("mRa"), nil, nil)
	insert("mN", issue, session(scopedReadPeer), say("Agent to agent on #q1."), target, nil, nil, nil)
	insert("mNr", issue, session(scopedReadSession), say("Agent answer on #q1."), target, idOf("mN"), nil, nil)
	if err := database.Pool.QueryRow(ctx, `
		insert into broadcasts (author, body, delivery) values ($1::jsonb, $2, 'btw') returning id::text
	`, alice, say("Everyone, look at the plan.")).Scan(&f.broadcast); err != nil {
		t.Fatalf("seed the broadcast: %v", err)
	}
	first, second := 0, 1
	insert("mB1", nil, alice, say("Everyone, look at the plan."), target, nil, &f.broadcast, &first)
	insert("mB2", nil, alice, say("Everyone, look at the plan."), "session:"+scopedReadSecond, nil, &f.broadcast, &second)
	insert("mB1r", nil, session(scopedReadSession), say("Looked at the plan."), target, idOf("mB1"), nil, nil)
}

func seedScopedShortIDs(t *testing.T, database *store.Store, f *scopedReadFixture, say func(string) string) {
	t.Helper()
	for nth, replyTo := range []*string{nil, new(f.id("cD2"))} {
		id := chosenID(scopedReadCommentPrefix, nth+1)
		seedExec(t, database, "a comment sharing a short id", `
			insert into comments (id, issue_key, author, body, reply_to) values ($1::uuid, $2, $3::jsonb, $4, $5::text::uuid)
		`, id, f.issue, idPrefixAuthor, say(fmt.Sprintf("Shared remark %d on #q1.", nth+1)), replyTo)
		f.add(fmt.Sprintf("pc%d", nth+1), "comment", id)
	}
	for nth := range 2 {
		id := chosenID(scopedReadAskPrefix, nth+1)
		question := say(fmt.Sprintf("Shared question %d on #q1?", nth+1))
		seedExec(t, database, "an ask sharing a short id", `
			insert into asks (id, issue_key, author, question) values ($1::uuid, $2, $3::jsonb, $4)
		`, id, f.issue, idPrefixAuthor, question)
		seedScopedEventCopy(t, database, f.issue, "ask.opened", f.id("aS"), id, "question", question)
		f.add(fmt.Sprintf("pa%d", nth+1), "ask", id)
	}
	for nth := range 2 {
		id := chosenID(scopedReadMessagePrefix, nth+1)
		seedExec(t, database, "a message sharing a short id", `
			insert into messages (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, $4)
		`, id, f.issue, idPrefixAuthor, say(fmt.Sprintf("Shared note %d on #q1.", nth+1)))
		f.add(fmt.Sprintf("pm%d", nth+1), "comment", id)
	}
	for nth := range 2 {
		id := chosenID(scopedReadDocumentPrefix, nth+1)
		seedExec(t, database, "a document sharing a short id", `
			insert into artifacts (id, project_key, slug, name, kind, created_by) values ($1::uuid, $2, $3, $4, 'doc', $5::jsonb)
		`, id, scopedReadProject, fmt.Sprintf("shared-notes-%d-md", nth+1), fmt.Sprintf("shared-notes-%d.md", nth+1), idPrefixAuthor)
		f.add(fmt.Sprintf("pd%d", nth+1), scopedReadDocument, id)
	}
}

func seedScopedOldEvent(t *testing.T, database *store.Store, f *scopedReadFixture, say func(string) string) {
	t.Helper()
	id := chosenID(scopedReadOldPrefix, 1)
	body := say("Stored before the change, on #n1.")
	seedExec(t, database, "a comment whose event an older server stored", `
		insert into comments (id, issue_key, author, body, reply_to)
		values ($1::uuid, $2, '{"kind":"user","id":"bob"}'::jsonb, $3, $4::uuid)
	`, id, f.issue, body, f.id("cD2"))
	seedScopedEventCopy(t, database, f.issue, "comment.created", f.id("cD2r"), id, "body", body)
	f.add("cOld", "comment", id)
}

func seedScopedEventCopy(t *testing.T, database *store.Store, issueKey, eventType, source, id, field, value string) {
	t.Helper()
	var stored int64
	if err := database.Pool.QueryRow(context.Background(), `
		with source as (
			select actor, payload from events where issue_key = $1 and type = $2 and payload->>'id' = $3
			order by id limit 1
		), bumped as (
			update issues set last_seq = last_seq + 1 where key = $1 and exists (select from source) returning key, last_seq
		)
		insert into events (issue_key, seq, type, actor, payload, notify)
		select bumped.key, bumped.last_seq, $2, source.actor,
			(source.payload - $6::text) || jsonb_build_object('id', $4::text, $5::text, $7::text), false
		from bumped, source
		returning id
	`, issueKey, eventType, source, id, field, scopedReadField, value).Scan(&stored); err != nil {
		t.Fatalf("store a copy of %s's %s event for %s: %v", source, eventType, id, err)
	}
}

func setScopedReservedNodes(t *testing.T, database *store.Store, f *scopedReadFixture, visibility string) {
	t.Helper()
	setScopedDocumentVisibility(t, database, f.privateKey, visibility)
	setScopedDocumentVisibility(t, database, f.reservedSpecKey, visibility)
	setScopedNodeVisibility(t, database, graphstore.KindAsk, f.id("aRv"), privateNodeAuthor(), visibility)
	setScopedNodeVisibility(t, database, graphstore.KindComment, f.id("aPubr"), privateNodeAuthor(), visibility)
}

func setScopedDocumentVisibility(t *testing.T, database *store.Store, refKey, visibility string) {
	t.Helper()
	setScopedNodeVisibility(t, database, graphstore.KindArtifact, refKey, privateNodeAuthor(), visibility)
}

func setScopedNodeVisibility(t *testing.T, database *store.Store, kind, id string, author model.Actor, visibility string) {
	t.Helper()
	ctx := context.Background()
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		node, found, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, tx, kind, id)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("the store holds no node of %s %s", kind, id)
		}
		if node.MadeBy.Kind != author.Kind || node.MadeBy.ID != author.ID {
			return fmt.Errorf("the node of %s %s was made by %+v, not by %+v", kind, id, node.MadeBy, author)
		}
		node.Visibility = visibility
		node.SourceEvent = graphstore.NoEvent
		if visibility == graphstore.VisibilityAuthor {
			return graphseedtest.SeedAuthorOnly(ctx, tx, node)
		}
		return graphstore.Write(ctx, tx, []graphstore.Node{node}, nil)
	}); err != nil {
		t.Fatalf("write %s %s's visibility %s: %v", kind, id, visibility, err)
	}
}

func requireScopedSeedDecides(t *testing.T, database *store.Store, f *scopedReadFixture) {
	t.Helper()
	author, reader := privateNodeAuthor(), privateNodeReader()
	for _, check := range []struct {
		name string
		who  model.Actor
		want string
	}{
		{"cS", reader, f.spec}, {"aS", reader, f.spec}, {"mS", reader, f.spec}, {"mSr", reader, f.spec}, {"bq1", reader, f.spec},
		{"cD2", reader, f.notes}, {"cD2r", reader, f.notes}, {"aD2", reader, f.notes}, {"aD2r", reader, f.notes},
		{"bn1", reader, f.notes}, {"bn1a", reader, f.notes}, {"cOld", reader, f.notes}, {"pc2", reader, f.notes},
		{"cP", reader, f.project}, {"aP", reader, f.project}, {"aPr", reader, f.project},
		{"cD3", author, f.private}, {"cD3", reader, ""}, {"cD3r", reader, ""}, {"aD3", author, f.private}, {"aD3", reader, ""},
		{"mR", author, f.reservedSpec}, {"mR", reader, ""}, {"mX", author, ""},
		{"aRvr", reader, f.spec}, {"aRv", reader, ""}, {"aRv", author, f.spec}, {"aPubr", reader, ""}, {"aPub", reader, f.spec},
		{"cBr", reader, f.notes}, {"cD3b", reader, ""}, {"cD3b", author, f.private},
		{"aH", reader, f.spec}, {"aHr", reader, f.spec},
	} {
		got, err := refs.ScopeOf(context.Background(), database.Pool, check.who, f.kinds[check.name], f.id(check.name))
		if err != nil {
			t.Fatalf("read the scope of %s as %s: %v", check.name, check.who.ID, err)
		}
		if got.Document != check.want {
			t.Fatalf("the seed decides nothing: %s's scope of %s %s (%s) = %q, want %q", check.who.ID, f.kinds[check.name],
				f.id(check.name), check.name, got.Document, check.want)
		}
	}
}

type scopedText struct {
	kind, id string
	object   map[string]any
	at       string
	field    string
}

func scopedTextsOf(answer any, read scopedRead) []scopedText {
	var found []scopedText
	for _, at := range read.texts {
		nodes := []any{answer}
		if at.path != "" {
			for step := range strings.SplitSeq(at.path, ".") {
				nodes = scopedStep(nodes, step)
			}
		}
		for _, node := range nodes {
			object, ok := node.(map[string]any)
			if !ok {
				continue
			}
			if at.kind == scopedReadThreadReply {
				if kind, id, reply := scopedThreadReply(object); kind != "" && id != "" {
					found = append(found, scopedText{kind: kind, id: id, object: reply, at: at.place(), field: scopedReadField})
				}
				continue
			}
			if kind, id := at.identify(object); kind != "" && id != "" {
				found = append(found, scopedText{kind: kind, id: id, object: object, at: cmp.Or(at.path, "the answer"),
					field: at.member()})
			}
		}
	}
	return found
}

func scopedThreadReply(row map[string]any) (kind, id string, reply map[string]any) {
	reply, _ = row["reply"].(map[string]any)
	if reply == nil {
		return "", "", nil
	}
	if replyKind, _ := reply["kind"].(string); replyKind == "answer" {
		id, _ = row["thread_id"].(string)
		return "ask", id, reply
	}
	switch rowKind, _ := row["kind"].(string); rowKind {
	case "ask", "comment":
		kind = "comment"
	case "message", "agent":
		kind = "message"
	default:
		return "", "", nil
	}
	id, _ = reply["id"].(string)
	return kind, id, reply
}

func scopedStep(nodes []any, step string) []any {
	field, each := strings.CutSuffix(step, "[]")
	var next []any
	for _, node := range nodes {
		value := node
		if field != "" {
			object, ok := node.(map[string]any)
			if !ok {
				continue
			}
			if value, ok = object[field]; !ok {
				continue
			}
		}
		if !each {
			next = append(next, value)
			continue
		}
		if elements, ok := value.([]any); ok {
			next = append(next, elements...)
		}
	}
	return next
}

func (at scopedTextAt) identify(object map[string]any) (string, string) {
	switch at.kind {
	case scopedReadEvent:
		return scopedEventText(object)
	case scopedReadEventAsk:
		eventType, _ := object["type"].(string)
		payload, _ := object["payload"].(map[string]any)
		askID, _ := payload["ask_id"].(string)
		if eventType != "comment.created" || askID == "" {
			return "", ""
		}
		return "ask", askID
	case scopedReadDocument:
		if kind, _ := object["kind"].(string); kind != scopedReadDocument {
			return "", ""
		}
		id, _ := object["id"].(string)
		return scopedReadDocument, id
	}
	if at.id == scopedReadHolder {
		reference, _ := object["ref"].(string)
		if reference == "" {
			reference, _ = object["node"].(string)
		}
		reference, _, _ = strings.Cut(reference, "#")
		segments := strings.FieldsFunc(reference, func(r rune) bool { return r == '/' || r == ':' })
		if len(segments) < 2 || !slices.Contains(scopedTextKinds, segments[len(segments)-2]) {
			return "", ""
		}
		return segments[len(segments)-2], segments[len(segments)-1]
	}
	if at.id == scopedReadNode {
		node, _ := object["node"].(map[string]any)
		kind, _ := node["kind"].(string)
		id, _ := node["id"].(string)
		if !slices.Contains(scopedTextKinds, kind) {
			return "", ""
		}
		return kind, id
	}
	kind := at.kind
	if kind == "" {
		kind, _ = object["kind"].(string)
		if kind == "agent" {
			kind = "message"
		}
	}
	if !slices.Contains(scopedTextKinds, kind) {
		return "", ""
	}
	id, _ := object[cmp.Or(at.id, "id")].(string)
	return kind, id
}

func scopedEventText(event map[string]any) (string, string) {
	eventType, _ := event["type"].(string)
	payload, _ := event["payload"].(map[string]any)
	id, _ := payload["id"].(string)
	if kind, ok := refs.EventPostKinds[eventType]; ok {
		return string(kind), id
	}
	if _, asks := payload["question"].(string); asks && strings.HasPrefix(eventType, "ask.") {
		return "ask", id
	}
	return "", ""
}

func decodeScopedAnswer(t *testing.T, what string, body []byte) any {
	t.Helper()
	var answer any
	if err := json.Unmarshal(body, &answer); err != nil {
		t.Fatalf("%s: decode the answer %q: %v", what, body, err)
	}
	return answer
}

func scopedItemBlock(t *testing.T, handler http.Handler, collection, id, phrase string) string {
	t.Helper()
	return testwait.UntilPolling(t, 20*time.Millisecond, fmt.Sprintf("the block of %s %s holding %q to be indexed", collection, id, phrase),
		func() (string, bool) {
			response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/"+collection+"/"+id+"/blocks", nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("read the blocks of %s %s: status=%d body=%s", collection, id, response.Code, response.Body.String())
			}
			blocks := decodeBody[displaymodel.ItemBlocks](t, response)
			for _, block := range blocks.Blocks {
				if blocks.Indexed && strings.Contains(block.Text, phrase) {
					return block.ID, true
				}
			}
			return "", false
		})
}
