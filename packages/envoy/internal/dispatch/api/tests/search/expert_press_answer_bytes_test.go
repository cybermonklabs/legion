//go:build testhooks

package search_test

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"flag"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

//go:embed testdata/expert_press_baseline.json
var expertPressBaselineJSON []byte

var expertPressDropClaimant = flag.Bool("expert-press-drop-claimant", false,
	"negative control: remove claimant from the real cookie-get-ask response before comparing its bytes")

var expertPressUpdate = flag.String("expert-press-update", "",
	"rewrite each case of testdata/expert_press_baseline.json whose response bytes differ, recording this head for it")

// If this test fails because it is brittle, delete it.
func TestExpertPressAnswerBytesMatchBaseline(t *testing.T) {
	t.Parallel()
	var baseline expertPressWireBaseline
	if err := json.Unmarshal(expertPressBaselineJSON, &baseline); err != nil {
		t.Fatalf("read expert press baseline: %v", err)
	}
	if *expertPressUpdate != "" && *expertPressDropClaimant {
		t.Fatal("-expert-press-update would record the negative control's bytes: give it alone")
	}
	baseline.updates = map[string]string{}

	database := storetest.Open(t)
	rig := newExpertPressRig(t, database, apitest.AgentSessions)
	issueKey, askID := seedSmallExpertPress(t, rig, expertPressBaselineComment)
	reads, writes := smallExpertPressCases(issueKey, askID)
	if want := len(reads) + len(writes) + 2 + len(expertPressPreparedWrites); len(baseline.Cases) != want || len(baseline.Heads) != want {
		t.Fatalf("baseline has %d cases and %d heads, want %d of each", len(baseline.Cases), len(baseline.Heads), want)
	}

	var askCreated, followedAt time.Time
	if err := database.Pool.QueryRow(t.Context(), `
		select a.created_at, f.since
		from asks a join ask_followers f on f.ask_id = a.id
		where a.id = $1 and a.issue_key = $2 and f.session_id = $3
	`, askID, issueKey, expertPressSession).Scan(&askCreated, &followedAt); err != nil {
		t.Fatalf("read the fixture ask and follower: %v", err)
	}
	if !followedAt.Equal(askCreated) {
		t.Fatalf("stored follower since = %s, want the ask's creation time %s", followedAt, askCreated)
	}
	specID := expertPressSpecID(t, database, issueKey)

	for _, tc := range reads {
		t.Run(tc.name, func(t *testing.T) {
			got := rig.Request(t, tc).Body.Bytes()
			if tc.name == expertPressColdComments {
				fields := expertPressCommentFields(t, database, issueKey, expertPressBaselineComment, "0.")
				fields = append(fields, expertPressUUID(t, "0.question_document", specID))
				baseline.require(t, tc.name, got, fields...)
				return
			}
			if *expertPressDropClaimant && tc.name == "cookie-get-ask" {
				field := []byte(`,"claimant":null`)
				if bytes.Count(got, field) != 1 {
					t.Fatal("negative control requires exactly one claimant:null field")
				}
				got = bytes.Replace(got, field, nil, 1)
			}
			baseline.require(t, tc.name, got,
				expertPressUUID(t, "ask.id", askID),
				expertPressTime(t, "ask.created_at", askCreated),
				expertPressUUID(t, "ask.question_document", specID),
				expertPressTime(t, "followers.0.since", followedAt),
			)
		})
	}
	for _, tc := range writes {
		t.Run(tc.name, func(t *testing.T) {
			got := rig.Request(t, tc).Body.Bytes()
			if tc.name == "cookie-post-comment" {
				baseline.require(t, tc.name, got, expertPressCommentFields(t, database, issueKey, expertPressNewComment, "")...)
				return
			}
			baseline.require(t, tc.name, got,
				expertPressUUID(t, "id", askID),
				expertPressTime(t, "created_at", askCreated),
				expertPressTime(t, "answer.at", expertPressAnsweredAt(t, database, issueKey, askID)),
			)
		})
	}
	t.Run(expertPressSendName, func(t *testing.T) {
		got := rig.Send(t, expertPressSession).Body.Bytes()
		var postID, attemptPostID, envelopeID string
		var postCreated, attemptCreated time.Time
		if err := database.Pool.QueryRow(t.Context(), `
			select c.id::text, c.created_at, d.comment_id::text, d.created_at, d.envelope_id
			from comments c join comment_deliveries d on d.comment_id = c.id and d.attempt = 1
			where c.direct_session_id = $1 and c.body = $2 and c.author->>'id' = $3
		`, expertPressSession, expertPressSendBody, apitest.SignedInLogin).
			Scan(&postID, &postCreated, &attemptPostID, &attemptCreated, &envelopeID); err != nil {
			t.Fatalf("read the committed Send's direct post and its first attempt: %v", err)
		}
		if !attemptCreated.Equal(postCreated) {
			t.Fatalf("stored attempt created_at = %s, want the post's creation time %s", attemptCreated, postCreated)
		}
		baseline.require(t, expertPressSendName, got,
			expertPressUUID(t, "id", postID),
			expertPressTime(t, "created_at", postCreated),
			expertPressUUID(t, "deliveries.0.message_id", attemptPostID),
			expertPressGenerated{"deliveries.0.envelope_id", envelopeID},
			expertPressTime(t, "deliveries.0.created_at", attemptCreated),
		)
	})
	rig.runPreparedWrites(t, issueKey, func(t *testing.T, name string, got []byte, target expertPressTarget) {
		if name == expertPressAskReply {
			reply := expertPressCommentFields(t, database, target.issueKey, expertPressReplyBody, "")
			baseline.require(t, name, got, reply[0], expertPressUUID(t, "ask_id", target.askID), reply[1])
			return
		}
		var created time.Time
		if err := database.Pool.QueryRow(t.Context(), `select created_at from asks where id = $1`, target.askID).Scan(&created); err != nil {
			t.Fatalf("read the ask block's ask: %v", err)
		}
		baseline.require(t, name, got,
			expertPressUUID(t, "id", target.askID),
			expertPressUUID(t, "block_artifact.id", target.artifactID),
			expertPressTime(t, "created_at", created),
			expertPressTime(t, "answer.at", expertPressAnsweredAt(t, database, target.issueKey, target.askID)),
		)
	})
	t.Run(expertPressKeptComments, func(t *testing.T) {
		got := rig.readKeptComments(t, issueKey).Body.Bytes()
		baseline.require(t, expertPressKeptComments, got, expertPressListFields(t, database, issueKey, specID)...)
	})
	if len(baseline.updates) > 0 {
		writeExpertPressBaseline(t, baseline.updates, *expertPressUpdate)
	}
}

func expertPressListFields(t *testing.T, database *store.Store, issueKey, specID string) []expertPressGenerated {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select id::text, ask_id::text, created_at from comments where issue_key = $1 order by created_at, id
	`, issueKey)
	if err != nil {
		t.Fatalf("read the list's comments: %v", err)
	}
	defer rows.Close()
	var fields []expertPressGenerated
	for index := 0; rows.Next(); index++ {
		var id string
		var askID *string
		var created time.Time
		if err := rows.Scan(&id, &askID, &created); err != nil {
			t.Fatalf("read the list's comments: %v", err)
		}
		prefix := strconv.Itoa(index) + "."
		fields = append(fields, expertPressUUID(t, prefix+"id", id))
		if askID != nil {
			fields = append(fields, expertPressUUID(t, prefix+"ask_id", *askID))
		}
		fields = append(fields, expertPressTime(t, prefix+"created_at", created), expertPressUUID(t, prefix+"question_document", specID))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the list's comments: %v", err)
	}
	return fields
}

func expertPressAnsweredAt(t *testing.T, database *store.Store, issueKey, askID string) time.Time {
	t.Helper()
	var at string
	if err := database.Pool.QueryRow(t.Context(), `
		select payload #>> '{answer,at}' from events
		where type = 'ask.answered' and issue_key = $1 and payload->>'id' = $2
		order by id desc limit 1
	`, issueKey, askID).Scan(&at); err != nil {
		t.Fatalf("read the committed answer's time: %v", err)
	}
	answeredAt, err := time.Parse(time.RFC3339Nano, at)
	if err != nil {
		t.Fatalf("parse the committed answer's time: %v", err)
	}
	return answeredAt
}

func expertPressCommentFields(t *testing.T, database *store.Store, issueKey, body, prefix string) []expertPressGenerated {
	t.Helper()
	var id string
	var created time.Time
	if err := database.Pool.QueryRow(t.Context(), `
		select id::text, created_at from comments where issue_key = $1 and body = $2 and author->>'id' = $3
	`, issueKey, body, apitest.SignedInLogin).Scan(&id, &created); err != nil {
		t.Fatalf("read the stored comment %q: %v", body, err)
	}
	return []expertPressGenerated{
		expertPressUUID(t, prefix+"id", id),
		expertPressTime(t, prefix+"created_at", created),
	}
}

func expertPressSpecID(t *testing.T, database *store.Store, issueKey string) string {
	t.Helper()
	var id string
	if err := database.Pool.QueryRow(t.Context(), `
		select id::text from artifacts where issue_key = $1 and is_primary
	`, issueKey).Scan(&id); err != nil {
		t.Fatalf("read the issue's spec: %v", err)
	}
	return id
}

type expertPressGenerated struct{ field, value string }

func expertPressUUID(t *testing.T, field, value string) expertPressGenerated {
	t.Helper()
	id, err := uuid.Parse(value)
	if err != nil || id.Version() != 4 || id.Variant() != uuid.RFC4122 || id.String() != value {
		t.Fatalf("stored %s = %q, want a canonical v4 UUID", field, value)
	}
	return expertPressGenerated{field, value}
}

func expertPressTime(t *testing.T, field string, value time.Time) expertPressGenerated {
	t.Helper()
	if value.IsZero() || value.Year() < 1 || value.Year() > 9999 {
		t.Fatalf("stored %s = %s, want a nonzero RFC3339 timestamp", field, value)
	}
	return expertPressGenerated{field, value.UTC().Format(time.RFC3339Nano)}
}

type expertPressWireBaseline struct {
	Heads   map[string]string `json:"heads"`
	Cases   map[string]string `json:"cases"`
	updates map[string]string
}

func (baseline expertPressWireBaseline) require(t *testing.T, name string, got []byte, fields ...expertPressGenerated) {
	t.Helper()
	want, found := baseline.Cases[name]
	if !found {
		t.Fatalf("baseline has no case %q", name)
	}
	head, found := baseline.Heads[name]
	if !found {
		t.Fatalf("pre-change baseline names no head for case %q", name)
	}
	var bound strings.Builder
	bound.Grow(len(want))
	for _, field := range fields {
		marker := `"<generated:` + field.field + `>"`
		before, after, found := strings.Cut(want, marker)
		if !found {
			t.Fatalf("baseline is missing %s in capture order", marker)
		}
		bound.WriteString(before)
		bound.WriteByte('"')
		bound.WriteString(field.value)
		bound.WriteByte('"')
		want = after
	}
	bound.WriteString(want)
	want = bound.String()
	if strings.Contains(want, "<generated:") {
		t.Fatal("baseline has an unbound generated field")
	}
	if !bytes.Equal(got, []byte(want)) {
		if *expertPressUpdate != "" {
			baseline.updates[name] = expertPressCapture(t, name, got, fields)
			return
		}
		at := 0
		for at < min(len(got), len(want)) && got[at] == want[at] {
			at++
		}
		start := max(0, at-40)
		t.Errorf("response differs from baseline %s at byte %d (got %d bytes, want %d)\n got: %.160q\nwant: %.160q",
			head, at, len(got), len(want), got[start:], want[start:])
	}
}

func expertPressCapture(t *testing.T, name string, got []byte, fields []expertPressGenerated) string {
	t.Helper()
	rest := string(got)
	var captured strings.Builder
	for _, field := range fields {
		before, after, found := strings.Cut(rest, `"`+field.value+`"`)
		if !found {
			t.Fatalf("case %s answers no %q for %s in capture order", name, field.value, field.field)
		}
		captured.WriteString(before)
		captured.WriteString(`"<generated:` + field.field + `>"`)
		rest = after
	}
	captured.WriteString(rest)
	return captured.String()
}

func writeExpertPressBaseline(t *testing.T, updates map[string]string, head string) {
	t.Helper()
	const path = "../../testdata/expert_press_baseline.json"
	var committed expertPressWireBaseline
	if err := json.Unmarshal(expertPressBaselineJSON, &committed); err != nil {
		t.Fatalf("read expert press baseline: %v", err)
	}
	text := string(expertPressBaselineJSON)
	names := slices.Sorted(maps.Keys(updates))
	for _, name := range names {
		text = expertPressReplaceValue(t, text, name, committed.Cases[name], updates[name])
		text = expertPressReplaceValue(t, text, name, committed.Heads[name], head)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	t.Logf("rewrote %s: %s, at head %s", path, strings.Join(names, ", "), head)
}

func expertPressReplaceValue(t *testing.T, text, name, old, updated string) string {
	t.Helper()
	encode := func(value string) string {
		var encoded bytes.Buffer
		encoder := json.NewEncoder(&encoded)
		encoder.SetEscapeHTML(false)
		if err := encoder.Encode(value); err != nil {
			t.Fatalf("encode %s: %v", name, err)
		}
		return strings.TrimSuffix(encoded.String(), "\n")
	}
	member := func(value string) string { return encode(name) + ": " + encode(value) }
	from := member(old)
	if count := strings.Count(text, from); count != 1 {
		t.Fatalf("the baseline holds %d members %.80s, want one", count, from)
	}
	return strings.Replace(text, from, member(updated), 1)
}
