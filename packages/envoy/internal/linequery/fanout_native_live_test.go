package linequery_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/linequery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
)

type nativeRequest struct {
	Subject     string          `json:"subject"`
	Body        json.RawMessage `json:"body"`
	InboxPrefix string          `json:"inbox_prefix"`
}

type nativeDeclaration struct {
	mode           string
	storeAccounts  []string
	readerAccounts map[string]string
}

type nativeFixture struct {
	nativeDeclaration
	readers map[string]*natsgo.Conn
	stores  map[string]natsgo.JetStreamContext
}

const (
	nativeNotFound   = "stream not found"
	nativeNoSubjects = "success with no subject"
	nativeNoResponse = "no responders or timeout"
)

const (
	nativeSubjectPrefix = "$KV.envoy_context_records."
	nativeHeadKey       = "h.session.context"
	nativeSyncKey       = "h.sync"
	nativeHeadSubject   = nativeSubjectPrefix + nativeHeadKey
	nativeSyncSubject   = nativeSubjectPrefix + nativeSyncKey
)

func nativeSubjects(subjects ...string) string {
	return "success with subjects " + strings.Join(subjects, " ")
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

func nativePaired() nativeDeclaration {
	return nativeDeclaration{"paired", nativePairStores(), nativeReaders(nativePairStores()...)}
}

func nativeStores(t *testing.T, request nativeRequest, d nativeDeclaration, unimported string) nativeFixture {
	t.Helper()
	grant := natsgrant.JSRead()
	var config strings.Builder
	config.WriteString("server_name: native-head-fixture\njetstream {}\naccounts {\n")
	for _, store := range d.storeAccounts {
		fmt.Fprintf(&config, "%s: {jetstream: enabled,users:[{user:%q,password:\"fixture\"}]", store, "admin-"+store)
		reader, ok := d.readerAccounts[store]
		if !ok {
			config.WriteString("}\n")
			continue
		}
		var exports, imports []string
		for _, subject := range grant.Publish {
			exports = append(exports, fmt.Sprintf("{service:%q,accounts:[%s]}", subject, reader))
			if store != unimported || subject == "$JS.API.INFO" {
				imports = append(imports, fmt.Sprintf("{service:{account:%s,subject:%q}}", store, subject))
			}
		}
		fmt.Fprintf(&config, ",exports:[%s]}\n%s: {jetstream: disabled,users:[%s],imports:[%s]}\n",
			strings.Join(exports, ","), reader, nativeGrantUser("jsread-"+store), strings.Join(imports, ","))
	}
	config.WriteString("}\n")
	_, uri := testnats.StartConfig(t, config.String(), []string{"-js"}, false)
	f := nativeFixture{nativeDeclaration: d, readers: map[string]*natsgo.Conn{}, stores: map[string]natsgo.JetStreamContext{}}
	for _, store := range d.storeAccounts {
		f.stores[store] = nativeAdmin(t, uri, "admin-"+store)
		if _, ok := d.readerAccounts[store]; ok {
			f.readers[store] = nativeReader(t, uri, "jsread-"+store, request)
		}
	}
	return f
}

func (f nativeFixture) row(id, store, bucket string) linequery.NativeRead {
	return linequery.NativeRead{ReadID: id, Kind: "ordinary", Mode: f.mode, Account: f.readerAccounts[store], StoreAccount: store,
		StoreAccounts: slices.Clone(f.storeAccounts), ReaderAccounts: maps.Clone(f.readerAccounts), BucketStore: bucket}
}

func nativeClass(t *testing.T, data []byte) string {
	t.Helper()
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
	if err := json.Unmarshal(data, &response); err != nil {
		t.Fatalf("the response is no stream-information answer: %v: %s", err, data)
	}
	switch {
	case response.Error != nil:
		if response.Error.Code != 10059 || response.Cluster != nil {
			t.Fatalf("missing stream response is not 10059 without cluster: %s", data)
		}
		return nativeNotFound
	case response.Config.Name != nativeStream || response.Cluster == nil || response.Cluster.Leader == "":
		t.Fatalf("standalone success lacks stream name or leader: %s", data)
	case len(response.State.Subjects) == 0:
		return nativeNoSubjects
	}
	return nativeSubjects(slices.Sorted(maps.Keys(response.State.Subjects))...)
}

func nativeReadLive(t *testing.T, request nativeRequest, conn *natsgo.Conn, row linequery.NativeRead, want string) linequery.NativeRead {
	t.Helper()
	ctx := testnats.Context(t)
	if want == nativeNoResponse {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Second)
		defer cancel()
	}
	row.StartedAt = time.Now().UTC()
	message, err := conn.RequestWithContext(ctx, request.Subject, request.Body)
	row.CompletedAt = time.Now().UTC()
	got := nativeNoResponse
	switch {
	case errors.Is(err, natsgo.ErrNoResponders):
		row.Result = "no_responders"
	case errors.Is(err, context.DeadlineExceeded):
		row.Result = "timeout"
	case err != nil:
		row.Result, got = "refused", err.Error()
	default:
		row.Result, row.Response = "response", append(json.RawMessage(nil), message.Data...)
		got = nativeClass(t, message.Data)
	}
	if got != want {
		t.Fatalf("%s reaching %s answers %s, want %s: %s", row.Account, row.StoreAccount, got, want, row.Response)
	}
	return row
}

func nativeReadPair(t *testing.T, request nativeRequest, f nativeFixture, want map[string]string) []linequery.NativeRead {
	t.Helper()
	rows := make([]linequery.NativeRead, 0, len(f.storeAccounts))
	for _, store := range f.storeAccounts {
		rows = append(rows, nativeReadLive(t, request, f.readers[store], f.row("live pair", store, ""), want[store]))
	}
	return rows
}

func nativeMustRejectReader(t *testing.T, name string, rows []linequery.NativeRead, want []string, ordinary bool) {
	t.Helper()
	type feed struct {
		kind string
		in   linequery.Input
	}
	feeds := []feed{{"terminal", nativeAsTerminal(rows)}, {"ordinary alone across a gap", nativeAcrossGap(rows)}}
	if ordinary {
		feeds = append(feeds, feed{"ordinary", nativeBetweenReads(rows)})
	}
	for _, read := range feeds {
		t.Run("control: "+name+"/"+read.kind, func(t *testing.T) {
			if got := linequery.Run(t, "native_day_flags.sql", read.in); slices.Equal(got, want) {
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
	if _, err := kv.Put(nativeSyncKey, []byte("sync")); err != nil {
		t.Fatal(err)
	}
	return kv
}

func TestTheFanOutNumbersOfNativeDayLivePairedStores(t *testing.T) {
	request := nativeRequestFile(t)
	t.Run("paired stores", func(t *testing.T) {
		f := nativeStores(t, request, nativePaired(), "")
		absent := map[string]string{natslayout.JetStreamAccount: nativeNotFound, natslayout.StoreAccount: nativeNotFound}
		nativeCheck(t, "neither store provisioned", nativeReadPair(t, request, f, absent), readsNoHead, []control{nativeStoreSpelling})
		for _, store := range f.storeAccounts {
			t.Run(store, func(t *testing.T) {
				placed := func(class string) map[string]string {
					want := maps.Clone(absent)
					want[store] = class
					return want
				}
				kv := nativeBucket(t, f.stores[store])
				syncOnly := nativeReadPair(t, request, f, placed(nativeNoSubjects))
				nativeCheck(t, "h.sync only", syncOnly, readsNoHead, []control{native404Leader})
				broad := request
				broad.Body = json.RawMessage(fmt.Sprintf(`{"subjects_filter":%q}`, nativeSubjectPrefix+"h.>"))
				nativeMustRejectReader(t, "filter h greater-than includes sync", nativeReadPair(t, broad, f, placed(nativeSubjects(nativeSyncSubject))), nativeClear, true)
				if _, err := kv.Put(nativeHeadKey, []byte("head")); err != nil {
					t.Fatal(err)
				}
				head := nativeReadPair(t, request, f, placed(nativeSubjects(nativeHeadSubject)))
				nativeCheck(t, "context head", head, readsHead, nil)
				timed := append(nativeCleanRows()[:2], nativeOrdinary(syncOnly, "2026-12-04T23:59:00Z")...)
				runCases(t, "native_day_flags.sql", []queryCase{{name: "head created after final ordinary live",
					in: nativeOneDay(append(timed, nativeTerminal(head)...)), want: nativeFlagged, controls: []control{nativeLastOrdinary}}})
				if err := kv.Delete(nativeHeadKey); err != nil {
					t.Fatal(err)
				}
				marker, err := f.stores[store].GetLastMsg(nativeStream, nativeHeadSubject)
				if err != nil {
					t.Fatal(err)
				}
				if marker.Header.Get("KV-Operation") != "DEL" {
					t.Fatalf("retained head is not its KV deletion marker: %+v", marker)
				}
				deleted := nativeReadPair(t, request, f, placed(nativeSubjects(nativeHeadSubject)))
				nativeCheck(t, "deleted head marker", deleted, readsHead, nil)
				keys, err := kv.Keys()
				if err != nil {
					t.Fatal(err)
				}
				if slices.Contains(keys, nativeHeadKey) {
					t.Fatalf("KV key list retained the deleted head: %v", keys)
				}
				listed := append([]linequery.NativeRead(nil), deleted...)
				for i := range listed {
					if listed[i].StoreAccount == store {
						subjects := make(map[string]uint64)
						for _, key := range keys {
							if strings.HasPrefix(key, "h.") && len(strings.Split(key, ".")) == 3 {
								subjects[nativeSubjectPrefix+key] = 1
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
					}
				}
				nativeMustRejectReader(t, "list KV keys omits deleted marker", listed, nativeFlagged, true)
				if err := f.stores[store].DeleteKeyValue("envoy_context_records"); err != nil {
					t.Fatal(err)
				}
			})
		}
		for _, store := range f.storeAccounts {
			nativeBucket(t, f.stores[store])
		}
		both := map[string]string{natslayout.JetStreamAccount: nativeNoSubjects, natslayout.StoreAccount: nativeNoSubjects}
		nativeCheck(t, "two successes h.sync only", nativeReadPair(t, request, f, both), staysUnread, []control{nativeEitherSuccess})
	})
}

func TestTheFanOutNumbersOfNativeDayLiveAccountReads(t *testing.T) {
	request := nativeRequestFile(t)
	t.Run("JETSTREAM-only reader topology", func(t *testing.T) {
		f := nativeStores(t, request, nativeDeclaration{"single", []string{natslayout.JetStreamAccount}, nativeReaders(natslayout.JetStreamAccount)}, "")
		row := nativeReadLive(t, request, f.readers[natslayout.JetStreamAccount], f.row("only reader", natslayout.JetStreamAccount, ""), nativeNotFound)
		nativeCheck(t, "JETSTREAM-only reader absent", []linequery.NativeRead{row}, readsNoHead, []control{nativeFirstReaderPair})
	})
	t.Run("one connection, two stores", func(t *testing.T) {
		for _, reached := range nativePairStores() {
			placed := natslayout.StoreAccount
			if reached == placed {
				placed = natslayout.JetStreamAccount
			}
			t.Run("connection in "+reached, func(t *testing.T) {
				f := nativeStores(t, request, nativeDeclaration{"single", nativePairStores(), nativeReaders(reached)}, "")
				read := func(bucket string) []linequery.NativeRead {
					return []linequery.NativeRead{nativeReadLive(t, request, f.readers[reached], f.row("one connection", reached, bucket), nativeNotFound)}
				}
				nativeCheck(t, "no stream and no placement", read(""), staysUnread, []control{nativeAnyStore404})
				nativeCheck(t, "no stream and the bucket declared in the reached store", read(reached), readsNoHead, []control{nativeSoleStore404})
				kv := nativeBucket(t, f.stores[placed])
				if _, err := kv.Put(nativeHeadKey, []byte("head")); err != nil {
					t.Fatal(err)
				}
				elsewhere := read(placed)
				nativeCheck(t, "head in the declared other store", elsewhere, staysUnread, []control{nativeAnyStore404})
				elsewhere[0].StoreAccounts, elsewhere[0].BucketStore = []string{reached}, ""
				nativeMustRejectReader(t, "wrong store alone treats not-found as no head", elsewhere, nativeFlagged, false)
			})
		}
	})
	t.Run("reader without service import", func(t *testing.T) {
		f := nativeStores(t, request, nativePaired(), natslayout.StoreAccount)
		rows := nativeReadPair(t, request, f, map[string]string{natslayout.JetStreamAccount: nativeNotFound, natslayout.StoreAccount: nativeNoResponse})
		nativeCheck(t, "no import and other stream absent", rows, staysUnread, []control{nativeUnreadAsEmpty})
	})
	t.Run("single account static", func(t *testing.T) {
		config := fmt.Sprintf("server_name: native-static-fixture\njetstream {}\nauthorization {users:[{user:\"admin\",password:\"fixture\"},%s]}\n", nativeGrantUser("legion-jsread"))
		_, uri := testnats.StartConfig(t, config, []string{"-js"}, false)
		reader := nativeReader(t, uri, "legion-jsread", request)
		js := nativeAdmin(t, uri, "admin")
		read := func(want string) []linequery.NativeRead {
			return []linequery.NativeRead{nativeReadLive(t, request, reader, linequery.NativeRead{ReadID: "static", Kind: "ordinary", Mode: "static", Account: natslayout.SourceGlobal, StoreAccount: natslayout.SourceGlobal, StoreAccounts: []string{natslayout.SourceGlobal}, ReaderAccounts: map[string]string{}}, want)}
		}
		nativeCheck(t, "static absent", read(nativeNotFound), readsNoHead, []control{nativeStaticPair, native404Leader})
		kv := nativeBucket(t, js)
		nativeCheck(t, "static h.sync", read(nativeNoSubjects), readsNoHead, nil)
		if _, err := kv.Put(nativeHeadKey, []byte("head")); err != nil {
			t.Fatal(err)
		}
		nativeCheck(t, "static head", read(nativeSubjects(nativeHeadSubject)), readsHead, nil)
	})
	t.Run("CLIENTS imports JETSTREAM", func(t *testing.T) {
		config := fmt.Sprintf("server_name: native-middle-fixture\njetstream {}\naccounts {%[1]s:{jetstream:enabled,users:[{user:\"admin\",password:\"fixture\"}],exports:[{service:\"$JS.API.>\",accounts:[%[2]s]}]},%[2]s:{jetstream:disabled,users:[%[3]s],imports:[{service:{account:%[1]s,subject:\"$JS.API.>\"}}]}}\n",
			natslayout.JetStreamAccount, natslayout.ClientsAccount, nativeGrantUser("jsread"))
		_, uri := testnats.StartConfig(t, config, []string{"-js"}, false)
		reader := nativeReader(t, uri, "jsread", request)
		js := nativeAdmin(t, uri, "admin")
		read := func(bucket, want string) []linequery.NativeRead {
			return []linequery.NativeRead{nativeReadLive(t, request, reader, linequery.NativeRead{ReadID: "middle", Kind: "ordinary", Mode: "single", Account: natslayout.ClientsAccount, StoreAccount: natslayout.JetStreamAccount, StoreAccounts: []string{natslayout.JetStreamAccount}, ReaderAccounts: map[string]string{}, BucketStore: bucket}, want)}
		}
		nativeCheck(t, "correct store absent", read(natslayout.JetStreamAccount, nativeNotFound), readsNoHead, []control{nativeNonStatic404})
		nativeCheck(t, "sole store no placement", read("", nativeNotFound), readsNoHead, []control{nativeRequirePlacement})
		nativeBucket(t, js)
		nativeCheck(t, "correct store h.sync", read(natslayout.JetStreamAccount, nativeNoSubjects), readsNoHead, nil)
	})
}
