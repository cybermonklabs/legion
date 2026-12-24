package linequery_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/linequery"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
)

type nativeRequest struct {
	Subject     string          `json:"subject"`
	Body        json.RawMessage `json:"body"`
	InboxPrefix string          `json:"inbox_prefix"`
}

type nativeFixture struct {
	readers map[string]*natsgo.Conn
	stores  map[string]natsgo.JetStreamContext
	// unimported is the store whose reader lacks the stream-information import, or none.
	unimported string
}

func nativeRequestFile(t *testing.T) nativeRequest {
	t.Helper()
	var request nativeRequest
	if err := json.Unmarshal([]byte(linequery.Query(t, "native_context_head_request.json")), &request); err != nil {
		t.Fatal(err)
	}
	if request.InboxPrefix != natsgrant.JSReadInbox {
		t.Fatalf("request inbox %q, want %q", request.InboxPrefix, natsgrant.JSReadInbox)
	}
	return request
}

func nativeGrantUser(name string) string {
	grant := natsgrant.JSRead()
	quoted := func(values []string) string {
		out := make([]string, len(values))
		for i, s := range values {
			out[i] = fmt.Sprintf("%q", s)
		}
		return strings.Join(out, ",")
	}
	return fmt.Sprintf(`{user:%q,password:"fixture",permissions:{publish:{allow:[%s]},subscribe:{allow:[%s]}}}`, name, quoted(grant.Publish), quoted(grant.Subscribe))
}

func nativeConnect(t *testing.T, uri, user string, options ...natsgo.Option) *natsgo.Conn {
	t.Helper()
	conn := testnats.Connect(t, uri, append([]natsgo.Option{natsgo.UserInfo(user, "fixture")}, options...)...)
	t.Cleanup(conn.Close)
	return conn
}

func nativeReader(t *testing.T, uri, user string, request nativeRequest) *natsgo.Conn {
	t.Helper()
	return nativeConnect(t, uri, user, natsgo.CustomInboxPrefix(request.InboxPrefix))
}

func nativeAdmin(t *testing.T, uri, user string) natsgo.JetStreamContext {
	t.Helper()
	js, err := nativeConnect(t, uri, user).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	return js
}

func nativePairFixture(t *testing.T, stores []string, noStoreImport bool, request nativeRequest) nativeFixture {
	t.Helper()
	var config strings.Builder
	config.WriteString("server_name: native-head-fixture\njetstream {}\naccounts {\n")
	grant := natsgrant.JSRead()
	for _, store := range stores {
		reader := "READER_JETSTREAM"
		if store == "Store" {
			reader = "READER_STORE"
		}
		fmt.Fprintf(&config, "%s: {jetstream: enabled,users:[{user:%q,password:\"fixture\"}],exports:[", store, "admin-"+store)
		for i, subject := range grant.Publish {
			if i > 0 {
				config.WriteString(",")
			}
			fmt.Fprintf(&config, "{service:%q,accounts:[%s]}", subject, reader)
		}
		config.WriteString("]}\n")
		fmt.Fprintf(&config, "%s: {jetstream: disabled,users:[%s],imports:[", reader, nativeGrantUser("jsread-"+store))
		// INFO suppresses the server's implicit whole-API import; the broken reader lacks STREAM.INFO.
		for i, subject := range grant.Publish {
			if i > 0 && store == "Store" && noStoreImport {
				break
			}
			if i > 0 {
				config.WriteString(",")
			}
			fmt.Fprintf(&config, "{service:{account:%s,subject:%q}}", store, subject)
		}
		config.WriteString("]}\n")
	}
	config.WriteString("}\n")
	_, uri := testnats.StartConfig(t, config.String(), []string{"-js"}, false)
	f := nativeFixture{readers: map[string]*natsgo.Conn{}, stores: map[string]natsgo.JetStreamContext{}}
	if noStoreImport {
		f.unimported = "Store"
	}
	for _, store := range stores {
		f.readers[store] = nativeReader(t, uri, "jsread-"+store, request)
		f.stores[store] = nativeAdmin(t, uri, "admin-"+store)
	}
	return f
}

// nativeReadLive sends request on conn and records its outcome in row. A reader that lacks the
// import is never answered, so its read is bounded by a second; every other read waits as long as
// the test may.
func nativeReadLive(t *testing.T, request nativeRequest, conn *natsgo.Conn, unimported bool, row linequery.NativeRead) linequery.NativeRead {
	t.Helper()
	ctx := testnats.Context(t)
	if unimported {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Second)
		defer cancel()
	}
	row.StartedAt = time.Now().UTC()
	message, err := conn.RequestWithContext(ctx, request.Subject, request.Body)
	row.CompletedAt = time.Now().UTC()
	if err != nil {
		row.MatchedHeads, row.Response = nil, nil
		switch {
		case errors.Is(err, natsgo.ErrNoResponders):
			row.Result = "no_responders"
		case errors.Is(err, context.DeadlineExceeded):
			row.Result = "timeout"
		default:
			row.Result = "refused"
		}
		return row
	}
	row.Result, row.Response = "response", append(json.RawMessage(nil), message.Data...)
	var response struct {
		Error *struct {
			Code int `json:"err_code"`
		} `json:"error"`
		Cluster *struct {
			Leader string `json:"leader"`
		} `json:"cluster"`
		Config struct {
			Name string `json:"name"`
		} `json:"config"`
		State struct {
			Subjects map[string]uint64 `json:"subjects"`
		} `json:"state"`
	}
	if err := json.Unmarshal(message.Data, &response); err != nil {
		row.Result, row.Response, row.MatchedHeads = "malformed", nil, nil
		return row
	}
	count := len(response.State.Subjects)
	row.MatchedHeads = &count
	if response.Error != nil {
		if response.Error.Code != 10059 || response.Cluster != nil {
			t.Fatalf("missing stream response is not 10059 without cluster: %s", message.Data)
		}
	} else if response.Config.Name != nativeStream || response.Cluster == nil || response.Cluster.Leader == "" {
		t.Fatalf("standalone success lacks stream name or leader: %s", message.Data)
	}
	return row
}

func nativeReadPair(t *testing.T, request nativeRequest, f nativeFixture) []linequery.NativeRead {
	t.Helper()
	rows := make([]linequery.NativeRead, 0, 2)
	for _, store := range []string{"JETSTREAM", "Store"} {
		account := "READER_JETSTREAM"
		if store == "Store" {
			account = "READER_STORE"
		}
		row := linequery.NativeRead{ReadID: "live pair", Kind: "ordinary", Mode: "paired", Account: account, StoreAccount: store,
			StoreAccounts: []string{"JETSTREAM", "Store"}, ReaderAccounts: map[string]string{"JETSTREAM": "READER_JETSTREAM", "Store": "READER_STORE"}}
		rows = append(rows, nativeReadLive(t, request, f.readers[store], store == f.unimported, row))
	}
	return rows
}

// nativeMustRejectReader runs the file unchanged over rows that a changed request or reader
// recorded, in each feed, and fails unless they answer otherwise than want, the answer of the
// unchanged read in every feed.
func nativeMustRejectReader(t *testing.T, name string, rows []linequery.NativeRead, want []string) {
	t.Helper()
	for _, feed := range []struct {
		kind string
		in   linequery.Input
	}{
		{"terminal", nativeAsTerminal(rows)},
		{"ordinary", nativeBetweenReads(rows)},
		{"ordinary alone across a gap", nativeAcrossGap(rows)},
	} {
		t.Run("control: "+name+"/"+feed.kind, func(t *testing.T) {
			if got := linequery.Run(t, "native_day_flags.sql", feed.in); slices.Equal(got, want) {
				t.Fatalf("reader control answers %v, so it did not break the expected result", got)
			}
		})
	}
}

func nativeBucket(t *testing.T, js natsgo.JetStreamContext) natsgo.KeyValue {
	t.Helper()
	kv, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: "envoy_context_records", History: 1, TTL: 144 * time.Hour, Storage: natsgo.MemoryStorage})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := kv.Put("h.sync", []byte("sync")); err != nil {
		t.Fatal(err)
	}
	return kv
}

func fanOutNativePairedStores(t *testing.T) {
	request := nativeRequestFile(t)
	t.Run("paired stores", func(t *testing.T) {
		f := nativePairFixture(t, []string{"JETSTREAM", "Store"}, false, request)
		nativeCheck(t, "neither store provisioned", nativeReadPair(t, request, f), false, false, nil)
		single := func(bucketStore string) []linequery.NativeRead {
			rows := nativeReadPair(t, request, f)[:1]
			rows[0].Mode, rows[0].ReaderAccounts, rows[0].BucketStore = "single", map[string]string{}, bucketStore
			return rows
		}
		nativeCheck(t, "two stores no placement single absence", single(""), true, false, []control{nativeAnyStore404})
		nativeCheck(t, "two stores bucket declared in the reached store single absence", single("JETSTREAM"), false, false, []control{nativeSoleStore404})
		for _, store := range []string{"JETSTREAM", "Store"} {
			t.Run(store, func(t *testing.T) {
				kv := nativeBucket(t, f.stores[store])
				syncOnly := nativeReadPair(t, request, f)
				nativeCheck(t, "h.sync only", syncOnly, false, false, []control{native404Leader})
				broad := request
				broad.Body = json.RawMessage(`{"subjects_filter":"$KV.envoy_context_records.h.>"}`)
				nativeMustRejectReader(t, "filter h greater-than includes sync", nativeReadPair(t, broad, f), nativeClear)
				if _, err := kv.Put("h.session.context", []byte("head")); err != nil {
					t.Fatal(err)
				}
				head := nativeReadPair(t, request, f)
				nativeCheck(t, "context head", head, true, true, nil)
				timed := nativeCleanRows()[:2]
				for _, r := range syncOnly {
					r.ReadID, r.StartedAt, r.CompletedAt = "final ordinary live", nativeTime("2026-12-04T23:59:00Z"), nativeTime("2026-12-04T23:59:01Z")
					timed = append(timed, r)
				}
				timed = append(timed, nativeTerminal(head)...)
				runCases(t, "native_day_flags.sql", []queryCase{{name: "head created after final ordinary live", in: nativeOneDay(timed), want: nativeFlagged,
					controls: []control{{"replace terminal head with last ordinary", []edit{{"bool_or(accepted AND heads > 0) AS has_head", "bool_or(accepted AND heads > 0 AND kind = 'ordinary') AS has_head"}}}}}})
				wrong := append([]linequery.NativeRead(nil), head...)
				for i := range wrong {
					wrong[i].Mode = "single"
					wrong[i].ReaderAccounts = map[string]string{}
					wrong[i].BucketStore = store
				}
				if store == "JETSTREAM" {
					wrong = wrong[1:]
				} else {
					wrong = wrong[:1]
				}
				nativeCheck(t, "single connection wrong store head elsewhere", wrong, true, false, []control{nativeAnyStore404})
				wrong[0].StoreAccounts, wrong[0].BucketStore = []string{wrong[0].StoreAccount}, ""
				nativeMustRejectReader(t, "wrong store alone treats not-found as no head", wrong, nativeFlagged)
				if err := kv.Delete("h.session.context"); err != nil {
					t.Fatal(err)
				}
				marker, err := f.stores[store].GetLastMsg(nativeStream, "$KV.envoy_context_records.h.session.context")
				if err != nil {
					t.Fatal(err)
				}
				if marker.Header.Get("KV-Operation") != "DEL" {
					t.Fatalf("retained head is not its KV deletion marker: %+v", marker)
				}
				deleted := nativeReadPair(t, request, f)
				nativeCheck(t, "deleted head marker", deleted, true, true, nil)
				keys, err := kv.Keys()
				if err != nil {
					t.Fatal(err)
				}
				if slices.Contains(keys, "h.session.context") {
					t.Fatalf("KV key list retained the deleted head: %v", keys)
				}
				listed := append([]linequery.NativeRead(nil), deleted...)
				for i := range listed {
					if listed[i].StoreAccount == store {
						subjects := make(map[string]uint64)
						for _, key := range keys {
							if strings.HasPrefix(key, "h.") && len(strings.Split(key, ".")) == 3 {
								subjects["$KV.envoy_context_records."+key] = 1
							}
						}
						var body map[string]any
						if err := json.Unmarshal(listed[i].Response, &body); err != nil {
							t.Fatal(err)
						}
						body["state"].(map[string]any)["subjects"] = subjects
						response, err := json.Marshal(body)
						if err != nil {
							t.Fatal(err)
						}
						listed[i].Response = response
						count := len(subjects)
						listed[i].MatchedHeads = &count
					}
				}
				nativeMustRejectReader(t, "list KV keys omits deleted marker", listed, nativeFlagged)
				if err := f.stores[store].DeleteKeyValue("envoy_context_records"); err != nil {
					t.Fatal(err)
				}
			})
		}
		for _, store := range []string{"JETSTREAM", "Store"} {
			nativeBucket(t, f.stores[store])
		}
		nativeCheck(t, "two successes h.sync only", nativeReadPair(t, request, f), true, false, []control{nativeEitherSuccess})
	})
}

func fanOutNativeLive(t *testing.T) {
	request := nativeRequestFile(t)
	t.Run("JETSTREAM-only reader topology", func(t *testing.T) {
		f := nativePairFixture(t, []string{"JETSTREAM"}, false, request)
		row := nativeReadLive(t, request, f.readers["JETSTREAM"], false, linequery.NativeRead{
			ReadID: "only reader", Kind: "ordinary", Mode: "single", Account: "READER_JETSTREAM", StoreAccount: "JETSTREAM",
			StoreAccounts: []string{"JETSTREAM"}, ReaderAccounts: map[string]string{"JETSTREAM": "READER_JETSTREAM"},
		})
		nativeCheck(t, "JETSTREAM-only reader absent", []linequery.NativeRead{row}, false, false, []control{nativeFirstReaderPair})
	})
	t.Run("reader without service import", func(t *testing.T) {
		f := nativePairFixture(t, []string{"JETSTREAM", "Store"}, true, request)
		rows := nativeReadPair(t, request, f)
		if rows[1].Result != "no_responders" && rows[1].Result != "timeout" {
			t.Fatalf("reader without import result %q, want no responders or timeout", rows[1].Result)
		}
		nativeCheck(t, "no import and other stream absent", rows, true, false, []control{nativeUnreadAsEmpty})
	})
	t.Run("single account static", func(t *testing.T) {
		config := fmt.Sprintf("server_name: native-static-fixture\njetstream {}\nauthorization {users:[{user:\"admin\",password:\"fixture\"},%s]}\n", nativeGrantUser("legion-jsread"))
		_, uri := testnats.StartConfig(t, config, []string{"-js"}, false)
		reader := nativeReader(t, uri, "legion-jsread", request)
		js := nativeAdmin(t, uri, "admin")
		read := func() []linequery.NativeRead {
			return []linequery.NativeRead{nativeReadLive(t, request, reader, false, linequery.NativeRead{ReadID: "static", Kind: "ordinary", Mode: "static", Account: "$G", StoreAccount: "$G", StoreAccounts: []string{"$G"}, ReaderAccounts: map[string]string{}})}
		}
		nativeCheck(t, "static absent", read(), false, false, []control{nativeStaticPair, native404Leader})
		kv := nativeBucket(t, js)
		nativeCheck(t, "static h.sync", read(), false, false, nil)
		if _, err := kv.Put("h.session.context", []byte("head")); err != nil {
			t.Fatal(err)
		}
		nativeCheck(t, "static head", read(), true, true, nil)
	})
	t.Run("CLIENTS imports JETSTREAM", func(t *testing.T) {
		config := fmt.Sprintf("server_name: native-middle-fixture\njetstream {}\naccounts {JETSTREAM:{jetstream:enabled,users:[{user:\"admin\",password:\"fixture\"}],exports:[{service:\"$JS.API.>\",accounts:[CLIENTS]}]},CLIENTS:{jetstream:disabled,users:[%s],imports:[{service:{account:JETSTREAM,subject:\"$JS.API.>\"}}]}}\n", nativeGrantUser("jsread"))
		_, uri := testnats.StartConfig(t, config, []string{"-js"}, false)
		reader := nativeReader(t, uri, "jsread", request)
		js := nativeAdmin(t, uri, "admin")
		read := func() []linequery.NativeRead {
			return []linequery.NativeRead{nativeReadLive(t, request, reader, false, linequery.NativeRead{ReadID: "middle", Kind: "ordinary", Mode: "single", Account: "CLIENTS", StoreAccount: "JETSTREAM", StoreAccounts: []string{"JETSTREAM"}, ReaderAccounts: map[string]string{}, BucketStore: "JETSTREAM"})}
		}
		nativeCheck(t, "correct store absent", read(), false, false, []control{nativeNonStatic404})
		noPlacement := read()
		noPlacement[0].BucketStore = ""
		nativeCheck(t, "sole store no placement", noPlacement, false, false, []control{nativeRequirePlacement})
		nativeBucket(t, js)
		nativeCheck(t, "correct store h.sync", read(), false, false, nil)
	})
}
