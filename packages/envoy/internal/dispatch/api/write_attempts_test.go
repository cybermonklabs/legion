package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testtmp"
)

func serializationFailure(r *http.Request) error {
	return fmt.Errorf("write the row: %w", storetest.SerializationFailure(r.Context(), refusingAttemptTx{}))
}

type refusingAttemptTx struct{ pgx.Tx }

func (tx refusingAttemptTx) BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error) {
	return tx, nil
}

func (refusingAttemptTx) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, &pgconn.PgError{Code: "40001", Message: "serialization failure"}
}

func (refusingAttemptTx) Rollback(context.Context) error { return nil }

func testAttempt(s *server, handler http.HandlerFunc) http.HandlerFunc {
	return s.writeAttempts(http.MethodPost, "/writes", uploadBodyLimit, nil, handler, false)
}

func TestAnAnswerThatLeftItsAttemptStandsWithNoSecondAttempt(t *testing.T) {
	t.Parallel()
	for _, size := range []int{128, writeAttemptAnswerHeld + 1} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			var s server
			response := httptest.NewRecorder()
			body := strings.Repeat("x", size)
			runs := 0
			handler := testAttempt(&s, func(w http.ResponseWriter, r *http.Request) {
				runs++
				if runs == 2 {
					_, _ = io.WriteString(w, "won")
					return
				}
				w.Header().Set("X-From-First", "first")
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = io.WriteString(w, body)
				want := 0
				if size > writeAttemptAnswerHeld {
					want = size
				}
				if response.Body.Len() != want {
					t.Errorf("client has %d bytes before the handler returns, want %d", response.Body.Len(), want)
				}
				s.writeHandlerError(w, r, serializationFailure(r))
			})
			handler(response, httptest.NewRequest(http.MethodPost, "/writes", nil))
			if size > writeAttemptAnswerHeld {
				if runs != 1 || response.Code != 500 || !strings.HasPrefix(response.Body.String(), body) {
					t.Fatalf("streamed failure ran %d times and answered %d with %d bytes", runs, response.Code, response.Body.Len())
				}
			} else if runs != 2 || response.Code != 200 || response.Body.String() != "won" || response.Header().Get("X-From-First") != "" {
				t.Fatalf("buffered failure ran %d times: %d %s %v", runs, response.Code, response.Body.String(), response.Header())
			}
		})
	}
}

func TestANewAttemptWaitsAtMostTenMilliseconds(t *testing.T) {
	t.Parallel()
	for _, delay := range []time.Duration{0, 7 * time.Millisecond, 10 * time.Millisecond, time.Second} {
		t.Run(delay.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := server{writeAttemptDelay: func() time.Duration { return delay }}
				var firstReturned time.Time
				runs := 0
				handler := testAttempt(&s, func(w http.ResponseWriter, r *http.Request) {
					runs++
					if runs == 1 {
						defer func() { firstReturned = time.Now() }()
						s.writeHandlerError(w, r, serializationFailure(r))
						return
					}
					if got, want := time.Since(firstReturned), min(delay, 10*time.Millisecond); got != want {
						t.Errorf("wait from return to retry = %v, want %v", got, want)
					}
					w.WriteHeader(204)
				})
				response := httptest.NewRecorder()
				handler(response, httptest.NewRequest(http.MethodPost, "/writes", nil))
				if runs != 2 || response.Code != 204 {
					t.Fatalf("ran %d times and answered %d", runs, response.Code)
				}
			})
		})
	}
}

func TestTheWriteAttemptMetricsCountByRoute(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	mux := http.NewServeMux()
	s := register(mux, t.Context(), Deps{Metrics: registry})
	testcleanup.Add(t, s.waitBackground)
	method, pattern := http.MethodPost, "/writes/{id}"
	var runs int
	mux.HandleFunc(method+" "+pattern, s.wrapWriteMount(method, pattern, func(w http.ResponseWriter, r *http.Request) {
		runs++
		if r.PathValue("id") == "wins" && runs == 2 {
			w.WriteHeader(204)
			return
		}
		s.writeHandlerError(w, r, serializationFailure(r))
	}))
	check := func(retried, conflicts int) {
		t.Helper()
		scrape := httptest.NewRecorder()
		registry.Handler().ServeHTTP(scrape, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		for _, sample := range []string{
			fmt.Sprintf(`envoy_dispatch_write_attempts_retried_total{route="POST /writes/{id}"} %d`, retried),
			fmt.Sprintf(`envoy_dispatch_write_conflicts_total{route="POST /writes/{id}"} %d`, conflicts),
			`envoy_dispatch_write_attempts_retried_total{route="POST /api/v1/issues"} 0`,
		} {
			if !strings.Contains(scrape.Body.String(), "\n"+sample+"\n") {
				t.Errorf("scrape does not contain %s", sample)
			}
		}
	}
	check(0, 0)
	for path, want := range map[string]int{"/writes/wins": 204, "/writes/fails": 503} {
		runs = 0
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, httptest.NewRequest(method, path, nil))
		if response.Code != want {
			t.Fatalf("%s: status %d, want %d", path, response.Code, want)
		}
	}
	check(3, 1)
}

func TestAMountsAnswerIsNotWrappedForItsRecipients(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		status int
		body   string
	}{
		{http.StatusNoContent, ""},
		{http.StatusOK, "[]\n"},
	} {
		handler := (&server{}).wrapWriteMount(http.MethodPost, "/mounted", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-Mounted", "kept")
			w.WriteHeader(row.status)
			if row.body != "" {
				_, _ = io.WriteString(w, row.body)
			}
		})
		request := httptest.NewRequest(http.MethodPost, "/mounted", nil)
		request.Header.Set("Prefer", recipientPreference)
		response := httptest.NewRecorder()
		handler(response, request)
		if response.Code != row.status || response.Body.String() != row.body || response.Header().Get("X-Mounted") != "kept" ||
			response.Header().Get("Preference-Applied") != "" || response.Header().Get("Vary") != "" {
			t.Errorf("a mount that answers %d %q to a request for recipients sent %d %q with %v", row.status, row.body, response.Code, response.Body.String(), response.Header())
		}
	}
}

func TestTheConflictHooksAreTestHooks(t *testing.T) {
	t.Parallel()
	hooks := []string{
		"POST /api/v1/writes/_test/conflicts",
		"DELETE /api/v1/writes/_test/conflicts/{id}",
		"GET /api/v1/writes/_test/attempts",
		"POST /api/v1/artifacts/_test/recovery-holds",
	}
	for _, enabled := range []bool{false, true} {
		mux := http.NewServeMux()
		lifetime, cancel := context.WithCancel(t.Context())
		s := register(mux, lifetime, Deps{TestHooksEnabled: enabled, Identity: identity.HeaderIdentity{People: unrecordedPeople{}}})
		testcleanup.Add(t, func() { cancel(); s.waitBackground() })
		for _, version := range []apiVersion{apiV1, apiV2} {
			index := versionPrefix(version)
			response := httptest.NewRecorder()
			mux.ServeHTTP(response, httptest.NewRequest(http.MethodGet, index, nil))
			if response.Code != http.StatusOK {
				t.Fatalf("index %s: %d %s", index, response.Code, response.Body.String())
			}
			var body struct {
				Routes []routeIndexEntry `json:"routes"`
				Items  []routeIndexEntry `json:"items"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			entries := body.Routes
			if version == apiV2 {
				entries = body.Items
			}
			listed := make(map[string]bool, len(entries))
			for _, entry := range entries {
				listed[entry.Method+" "+entry.Path] = true
			}
			for _, name := range hooks {
				method, path, _ := strings.Cut(name, " ")
				if version == apiV2 {
					path = testHookV2Pattern(path)
				}
				if listed[method+" "+path] != enabled {
					t.Errorf("index %s lists %s %s=%t with hooks enabled=%t",
						index, method, path, listed[method+" "+path], enabled)
				}
				requestPath := strings.ReplaceAll(path, "{id}", "example")
				refused := httptest.NewRecorder()
				mux.ServeHTTP(refused, httptest.NewRequest(method, requestPath, nil))
				want := http.StatusNotFound
				if enabled {
					want = http.StatusUnauthorized
				}
				if refused.Code != want {
					t.Errorf("%s %s with hooks enabled=%t: %d %s, want %d",
						method, requestPath, enabled, refused.Code, refused.Body.String(), want)
				}
			}
		}
	}
}

func TestEveryV2WriteRouteDeclaresWriteConflict(t *testing.T) {
	t.Parallel()
	_, document := readOpenAPI(t, apiV2)
	var writes, infra979 int
	for _, route := range (&server{deps: Deps{TestHooksEnabled: true}}).routes() {
		if route.Version != apiV2 || !writeMethod(route.Method) {
			continue
		}
		writes++
		codes := document.Paths[route.Pattern][strings.ToLower(route.Method)].RefusalCodes
		if codes["WRITE_CONFLICT"] != float64(503) {
			t.Errorf("%s %s lists WRITE_CONFLICT as %v", route.Method, route.Pattern, codes["WRITE_CONFLICT"])
		}
		if route.OfINFRA979 {
			infra979++
			if len(codes) != 1 {
				t.Errorf("%s %s extended its legacy contract by %v, want only WRITE_CONFLICT", route.Method, route.Pattern, codes)
			}
		}
	}
	if writes == 0 || infra979 != 3 {
		t.Fatalf("checked %d writes, including %d of the three INFRA-979 writes", writes, infra979)
	}
}

func attemptBody(t *testing.T, size int) (contentType string, data []byte) {
	t.Helper()
	var buffer bytes.Buffer
	form := multipart.NewWriter(&buffer)
	if err := form.WriteField("name", "notes.txt"); err != nil {
		t.Fatal(err)
	}
	part, err := form.CreateFormFile("file", "notes.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(part, strings.Repeat("x", size)); err != nil {
		t.Fatal(err)
	}
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}
	return form.FormDataContentType(), buffer.Bytes()
}

func TestEachAttemptStartsFromTheRequestAsItArrived(t *testing.T) {
	spoolDir := testtmp.Dir(t, "dispatch-keyed-body-1234567890")
	t.Setenv("TMPDIR", spoolDir)
	for _, name := range []string{"v1 JSON", "unkeyed JSON read partly", "v1 form", "v2 nested comment", "keyed v2 upload", "unkeyed spool removed", "route body limit"} {
		t.Run(name, func(t *testing.T) {
			var s server
			var decoder *v2Decoder
			var contentType = "application/json"
			payload := []byte(`{"body":"before"}`)
			limit := uploadBodyLimit
			switch name {
			case "v1 form":
				contentType, payload = attemptBody(t, 32)
			case "v2 nested comment":
				payload = []byte(`{"body":"before","suggestion":{"replace_with":"original"}}`)
				decoder = mustV2Decoder(apiRoute{routeRow: routeRow{Body: requestBody{Kind: bodyJSON, Type: commentInput{}}, BodyLimit: limit}})
			case "keyed v2 upload":
				contentType, payload = attemptBody(t, keyedBodyInMemory+1)
				decoder = mustV2Decoder(apiRoute{routeRow: routeRow{Body: requestBody{Kind: bodyUpload, Type: jsonArtifactUpload{}}, BodyLimit: limit}})
			case "unkeyed spool removed":
				payload = bytes.Repeat([]byte("x"), keyedBodyInMemory+1)
			case "route body limit":
				limit = routeBodyLimit{Bytes: 1, TooLarge: errUploadTooLarge}
			}
			source := bytes.NewReader(payload)
			calls := 0
			h := func(w http.ResponseWriter, r *http.Request) {
				calls++
				if r.Form != nil || r.PostForm != nil || (r.MultipartForm != nil && name != "keyed v2 upload") {
					t.Errorf("%s started with a parsed form", name)
				}
				switch name {
				case "unkeyed JSON read partly":
					if calls == 1 {
						if source.Len() != len(payload) {
							t.Fatal("the runner read the body before the handler")
						}
						const prefixLen = 5
						var prefix [prefixLen]byte
						if _, err := io.ReadFull(r.Body, prefix[:]); err != nil ||
							!bytes.Equal(prefix[:], payload[:prefixLen]) || source.Len() != len(payload)-prefixLen {
							t.Fatalf("first attempt read %q (%v), with %d bytes left on the source", prefix, err, source.Len())
						}
						break
					}
					got, err := io.ReadAll(r.Body)
					if !bytes.Equal(got, payload) || err != nil {
						t.Fatalf("second attempt read %q (%v), want %q", got, err, payload)
					}
				case "route body limit":
					got, err := io.ReadAll(r.Body)
					var tooLarge *http.MaxBytesError
					if len(got) != int(limit.Bytes) || !errors.As(err, &tooLarge) ||
						source.Len() != len(payload)-int(limit.Bytes)-1 {
						t.Fatalf("read %d bytes (%v), with %d bytes left on the source", len(got), err, source.Len())
					}
				case "v1 form":
					file, _, err := r.FormFile("file")
					if err != nil {
						t.Fatal(err)
					}
					got, err := io.ReadAll(file)
					_ = file.Close()
					if err != nil || string(got) != strings.Repeat("x", 32) || r.FormValue("name") != "notes.txt" {
						t.Fatalf("form read as %q, %v", got, err)
					}
					r.Form.Set("name", "changed")
				case "v2 nested comment":
					input := v2Body[commentInput](r)
					if input.Suggestion == nil || input.Suggestion.ReplaceWith != "original" {
						t.Fatalf("attempt %d sees suggestion %#v", calls, input.Suggestion)
					}
					input.Suggestion.ReplaceWith = "changed"
				case "keyed v2 upload":
					file := v2Upload(r)
					if file == nil || len(file.Content) != keyedBodyInMemory+1 {
						t.Fatal("upload did not decode its whole file")
					}
					if spools, _ := filepath.Glob(filepath.Join(spoolDir, "dispatch-keyed-body-*")); len(spools) != 1 {
						t.Fatalf("%d keyed spools, want exactly the original spool", len(spools))
					}
				default:
					got, err := io.ReadAll(r.Body)
					if !bytes.Equal(got, payload) || err != nil {
						t.Fatalf("attempt %d read %d bytes (%v), want %d", calls, len(got), err, len(payload))
					}
					if name == "unkeyed spool removed" {
						if spools, _ := filepath.Glob(filepath.Join(spoolDir, "dispatch-keyed-body-*")); len(spools) != 1 {
							t.Fatalf("%d unkeyed spools while reading the body, want 1", len(spools))
						}
					}
				}
				if calls == 1 {
					s.writeHandlerError(w, r, serializationFailure(r))
					return
				}
				w.WriteHeader(204)
			}
			if decoder != nil {
				h = s.readV2Upload(decoder, h)
			}
			run := s.writeAttempts(http.MethodPost, "/writes", limit, decoder, h, false)
			if decoder != nil {
				run = s.readV2Query(decoder, s.readV2Body(decoder, run))
			}
			r := httptest.NewRequest(http.MethodPost, "/writes", source)
			r.Header.Set("Content-Type", contentType)
			r.Form = url.Values{"ignored": {"outer form"}}
			response := httptest.NewRecorder()
			if name == "keyed v2 upload" {
				spool, err := readKeyedBody(r.Body, io.Discard, contentType, limit.Bytes)
				if err != nil {
					t.Fatal(err)
				}
				run(response, r.WithContext(context.WithValue(r.Context(), keyedAttemptsKey{}, &keyedAttempts{body: spool, client: r.Context()})))
				spool.close()
			} else {
				run(response, r)
			}
			if name == "route body limit" {
				if code, _ := refusalOf(t, response); calls != 1 || response.Code != 413 || code != apicode.CapExceededTooLarge.V1Name() {
					t.Fatalf("body limit: ran %d times and answered %d %s", calls, response.Code, response.Body.String())
				}
			} else if calls != 2 || response.Code != 204 {
				t.Fatalf("ran %d times, answered %d %s", calls, response.Code, response.Body.String())
			}
			spools, err := os.ReadDir(spoolDir)
			if err != nil || len(spools) != 0 {
				t.Fatalf("spools left after the request: %v (%v)", spools, err)
			}
		})
	}
}

func checkCanceledAttempt(t *testing.T) {
	t.Helper()
	var s server
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	runs := 0
	h := testAttempt(&s, func(w http.ResponseWriter, r *http.Request) {
		runs++
		store.AttemptFrom(r.Context()).AddWait(func(ctx context.Context) error {
			cancel()
			return ctx.Err()
		})
		s.writeHandlerError(w, r, serializationFailure(r))
	})
	response := httptest.NewRecorder()
	h(response, httptest.NewRequest(http.MethodPost, "/writes", nil).WithContext(ctx))
	requireWriteConflict(t, response, "")
	if runs != 1 || response.Flushed || !errors.Is(ctx.Err(), context.Canceled) {
		t.Fatalf("canceled attempt ran %d times (want 1), flushed=%t (want false), context error=%v (want canceled)", runs, response.Flushed, ctx.Err())
	}
}

func checkRetryBudget(t *testing.T) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		const budget = 10 * time.Second
		s := server{requestKeyRunLimit: budget}
		start := time.Now()
		runs := 0
		h := testAttempt(&s, func(w http.ResponseWriter, r *http.Request) {
			runs++
			synctest.Sleep(7 * time.Second)
			store.AttemptFrom(r.Context()).AddWait(func(ctx context.Context) error {
				<-ctx.Done()
				if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
					t.Errorf("room recovery ended with %v, want the deadline", ctx.Err())
				}
				return ctx.Err()
			})
			s.writeHandlerError(w, r, serializationFailure(r))
		})
		w := httptest.NewRecorder()
		h(w, httptest.NewRequest(http.MethodPost, "/writes", nil))
		requireWriteConflict(t, w, "")
		if elapsed := time.Since(start); elapsed != budget || runs != 1 {
			t.Fatalf("waited %v over %d attempts, want %v with no second attempt", elapsed, runs, budget)
		}
	})
}

func TestAWriteThatLandedKeepsItsAnswerWhenItsBodyReadFails(t *testing.T) {
	t.Parallel()
	for _, landed := range []bool{true, false} {
		t.Run(fmt.Sprintf("landed=%t", landed), func(t *testing.T) {
			t.Parallel()
			var s server
			runs := 0
			run := s.writeAttempts(http.MethodPost, "/writes", jsonBodyLimit, nil, func(w http.ResponseWriter, r *http.Request) {
				runs++
				decoder := json.NewDecoder(r.Body)
				var value struct{ Title string }
				if err := decoder.Decode(&value); err != nil || value.Title != "landed" {
					t.Fatalf("decoded %+v (%v)", value, err)
				}
				if _, err := io.Copy(io.Discard, r.Body); err == nil {
					t.Fatal("the rest of the body read without its error")
				}
				if landed {
					store.AttemptFrom(r.Context()).RecordDurable("the create committed")
				}
				w.WriteHeader(http.StatusCreated)
			}, false)
			body := io.MultiReader(strings.NewReader(`{"title":"landed"}`), iotest.ErrReader(io.ErrUnexpectedEOF))
			response := httptest.NewRecorder()
			run(response, httptest.NewRequest(http.MethodPost, "/writes", body))
			if runs != 1 {
				t.Fatalf("ran %d times, want 1", runs)
			}
			if landed {
				if response.Code != http.StatusCreated {
					t.Fatalf("a write that landed was answered %d %s, want its own 201", response.Code, response.Body.String())
				}
				return
			}
			if code, _ := refusalOf(t, response); response.Code != http.StatusBadRequest || code != apicode.RequestBodyUnreadable.V1Name() {
				t.Fatalf("a write that made nothing durable was answered %d %s, want 400 REQUEST_BODY_UNREADABLE", response.Code, response.Body.String())
			}
		})
	}
}
