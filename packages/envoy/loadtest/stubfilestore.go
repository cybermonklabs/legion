package main

import (
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"log"
	mathrand "math/rand/v2"
	"mime"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/files"
)

const (
	stubFileStoreMedia  = "media"
	stubFileStoreUpload = "upload"
)

const (
	stubFileStoreObjects = "/storage/v1/b/"
	stubFileStoreUploads = "/upload/storage/v1/b/"
)

var fileStoreStreamSeed = [32]byte{'l', 'o', 'a', 'd', 'g', 'e', 'n', ' ', 'f', 'i', 'l', 'e', ' ', 's', 't', 'o', 'r', 'e'}

func fileStoreStream(n int) []byte {
	b := make([]byte, n)
	_, _ = mathrand.NewChaCha8(fileStoreStreamSeed).Read(b)
	return b
}

const fileStoreSyllables = "bcdfghjklmnpqrstvwxz"

func fileStoreWords(n int) []byte {
	b := make([]byte, 0, n+16)
	r := mathrand.New(mathrand.NewChaCha8(fileStoreStreamSeed))
	for i := 0; len(b) < n; i++ {
		word := r.IntN(10000)
		for _, syllable := range []int{word / 100, word % 100} {
			b = append(b, fileStoreSyllables[syllable/5], "aeiou"[syllable%5])
		}
		if i%12 == 11 {
			b = append(b, '\n')
		} else {
			b = append(b, ' ')
		}
	}
	return b[:n]
}

func fileStoreSums(sizes []int) map[int]string {
	sorted := slices.Compact(slices.Sorted(slices.Values(sizes)))
	sums := make(map[int]string, len(sorted))
	stream, hash := mathrand.NewChaCha8(fileStoreStreamSeed), sha256.New()
	buf := make([]byte, 64<<10)
	at := 0
	for _, n := range sorted {
		if n < 0 {
			continue
		}
		for at < n {
			chunk := buf[:min(len(buf), n-at)]
			_, _ = stream.Read(chunk)
			hash.Write(chunk)
			at += len(chunk)
		}
		sums[n] = hex.EncodeToString(hash.Sum(nil))
	}
	return sums
}

type stubFileStoreObject struct {
	mime string
	body []byte
}

type stubFileStore struct {
	opts stubFileStoreOptions
	lg   *log.Logger

	mu         sync.Mutex
	streamed   map[string]int
	worded     map[string]int
	held       map[string]stubFileStoreObject
	heldBytes  int64
	sizesStamp time.Time
	stream     []byte
	words      []byte
}

func newStubFileStore(opts stubFileStoreOptions, lg *log.Logger) *stubFileStore {
	return &stubFileStore{opts: opts, lg: lg, streamed: map[string]int{}, worded: map[string]int{}, held: map[string]stubFileStoreObject{}}
}

func (s *stubFileStore) handler() http.Handler {
	return countStandIn(s, s.lg, func(*http.Request) string { return stubFileStoreKey }, stubFileStoreKey)
}

type stubFileStoreAnswer struct {
	status  int
	media   bool
	body    []byte
	mime    string
	object  map[string]string
	reason  string
	message string
	call    string
	refusal string
	upload  stubFileStoreUploadData
}

type stubFileStoreUploadData struct {
	key    string
	object stubFileStoreObject
}

// ServeHTTP answers a call after its drawn time, unless it refuses it at once. Cloud Storage's own
// answers of a status past 400, a missing object's metadata (the check before an upload, the
// health probe) and an object already held, are counted answers (standInAnswer); a refusal is
// counted by its status and logged with its reason. An upload is stored only once its drawn time
// has passed with its caller still waiting, so an abandoned upload leaves nothing stored.
func (s *stubFileStore) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a := s.answer(w, r)
	if a.refusal == "" {
		wait := s.opts.latency
		if s.opts.draws != nil {
			wait = s.opts.draws.draw(a.call)
		}
		if !standInWait(r, wait) {
			return
		}
		if a.upload.key != "" {
			var committed bool
			a, committed = s.commitUpload(r.Context(), &a.upload)
			if !committed {
				return
			}
		}
	}
	if a.refusal != "" {
		s.lg.Printf("refusing %s %s: HTTP %d: %s", r.Method, r.URL.Path, a.status, a.refusal)
	} else {
		standInAnswer(w)
	}
	s.write(w, a)
}

func (s *stubFileStore) write(w http.ResponseWriter, a stubFileStoreAnswer) {
	switch {
	case a.body != nil:
		w.Header().Set("Content-Type", a.mime)
		w.Header().Set("Content-Length", strconv.Itoa(len(a.body)))
		w.WriteHeader(a.status)
		_, _ = w.Write(a.body)
	case a.object != nil:
		w.Header().Set("Content-Type", "application/json; charset=UTF-8")
		w.WriteHeader(a.status)
		_ = json.NewEncoder(w).Encode(a.object)
	case a.media:
		w.Header().Set("Content-Type", "text/html; charset=UTF-8")
		w.WriteHeader(a.status)
		_, _ = io.WriteString(w, a.message)
	default:
		w.Header().Set("Content-Type", "application/json; charset=UTF-8")
		w.WriteHeader(a.status)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": a.status, "message": a.message,
			"errors": []map[string]string{{"message": a.message, "domain": "global", "reason": a.reason}}}})
	}
}

func refuse(status int, media bool, reason, message, why string) stubFileStoreAnswer {
	return stubFileStoreAnswer{status: status, media: media, reason: reason, message: message, refusal: why}
}

func (s *stubFileStore) answer(w http.ResponseWriter, r *http.Request) stubFileStoreAnswer {
	media := r.URL.Query().Get("alt") == "media"
	if !s.admits(r.Header.Get("Authorization")) {
		return refuse(http.StatusUnauthorized, media, "required", "Anonymous caller does not have storage.objects.get access.",
			"the call carries no token of the run's account (-account)")
	}
	switch {
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, stubFileStoreObjects):
		bucket, key, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, stubFileStoreObjects), "/o/")
		if bucket != s.opts.bucket {
			return refuse(http.StatusNotFound, media, "notFound", "The specified bucket does not exist.", "a bucket the stand-in does not hold")
		}
		object, ok := s.object(key)
		switch {
		case !ok && media:
			return refuse(http.StatusNotFound, media, "notFound", "No such object: "+bucket+"/"+key,
				"a read of an object the stand-in does not hold: a version's row names bytes no upload and no -sizes gave it")
		case !ok:
			return stubFileStoreAnswer{status: http.StatusNotFound, reason: "notFound", message: "No such object: " + bucket + "/" + key}
		case media:
			return stubFileStoreAnswer{status: http.StatusOK, body: object.body, mime: object.mime, call: stubFileStoreMedia}
		}
		return stubFileStoreAnswer{status: http.StatusOK, object: s.resource(key, object)}
	case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, stubFileStoreUploads):
		bucket, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, stubFileStoreUploads), "/o")
		if bucket != s.opts.bucket {
			return refuse(http.StatusNotFound, false, "notFound", "The specified bucket does not exist.", "a bucket the stand-in does not hold")
		}
		answer := s.upload(w, r)
		answer.call = stubFileStoreUpload
		return answer
	}
	return refuse(http.StatusMethodNotAllowed, media, "invalid", r.Method+" "+r.URL.Path,
		"no call of the Cloud Storage JSON API that Dispatch's store makes")
}

func (s *stubFileStore) admits(authorization string) bool {
	token, ok := strings.CutPrefix(authorization, "Bearer ")
	parts := strings.Split(token, ".")
	if !ok || len(parts) != 3 {
		return false
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return false
	}
	var claims struct {
		Issuer string `json:"iss"`
	}
	return json.Unmarshal(payload, &claims) == nil && claims.Issuer == s.opts.account
}

func (s *stubFileStore) resource(key string, object stubFileStoreObject) map[string]string {
	return map[string]string{"kind": "storage#object", "name": key, "bucket": s.opts.bucket, "generation": "1",
		"contentType": object.mime, "size": strconv.Itoa(len(object.body))}
}

func (s *stubFileStore) object(key string) (stubFileStoreObject, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if object, ok := s.held[key]; ok {
		return object, true
	}
	if size, ok := s.worded[key]; ok {
		return stubFileStoreObject{mime: "application/octet-stream", body: s.wordsPrefix(size)}, true
	}
	size, ok := s.streamed[key]
	if !ok {
		s.readSizes()
		if size, ok = s.streamed[key]; !ok {
			return stubFileStoreObject{}, false
		}
	}
	return stubFileStoreObject{mime: "application/octet-stream", body: s.streamPrefix(size)}, true
}

func (s *stubFileStore) streamPrefix(n int) []byte {
	if len(s.stream) < n {
		s.stream = fileStoreStream(n)
	}
	return s.stream[:n]
}

func (s *stubFileStore) wordsPrefix(n int) []byte {
	if len(s.words) < n {
		s.words = fileStoreWords(n)
	}
	return s.words[:n]
}

func (s *stubFileStore) readSizes() {
	if s.opts.sizesPath == "" {
		return
	}
	info, err := os.Stat(s.opts.sizesPath)
	if err != nil || info.ModTime().Equal(s.sizesStamp) {
		return
	}
	raw, err := os.ReadFile(s.opts.sizesPath)
	var sizes []int
	if err == nil {
		err = json.Unmarshal(raw, &sizes)
	}
	if err != nil {
		s.lg.Printf("read -sizes %s: %v", s.opts.sizesPath, err)
		return
	}
	s.sizesStamp = info.ModTime()
	for size, sum := range fileStoreSums(sizes) {
		s.streamed[files.Key(sum)] = size
	}
	s.lg.Printf("read %d sizes of the copy's versions whose rows hold no bytes from %s", len(sizes), s.opts.sizesPath)
}

func (s *stubFileStore) upload(w http.ResponseWriter, r *http.Request) stubFileStoreAnswer {
	query := r.URL.Query()
	if query.Get("uploadType") != "multipart" || query.Get("ifGenerationMatch") != "0" {
		return refuse(http.StatusBadRequest, false, "invalid", "uploadType="+query.Get("uploadType")+" ifGenerationMatch="+query.Get("ifGenerationMatch"),
			"the store sends one-request multipart uploads with ifGenerationMatch=0, and this is not one")
	}
	var metadata struct {
		Name        string `json:"name"`
		ContentType string `json:"contentType"`
		Crc32c      string `json:"crc32c"`
		Md5Hash     string `json:"md5Hash"`
	}
	mediaType, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "multipart/related" {
		return refuse(http.StatusBadRequest, false, "invalid", "an upload's content type must be multipart/related", "no multipart upload")
	}
	reader := multipart.NewReader(http.MaxBytesReader(w, r.Body, files.MaxObjectSize+1<<20), params["boundary"])
	var body []byte
	if part, err := reader.NextPart(); err == nil && json.NewDecoder(part).Decode(&metadata) == nil {
		if part, err := reader.NextPart(); err == nil {
			body, err = io.ReadAll(part)
			if err != nil {
				body = nil
			}
		}
	}
	if body == nil || metadata.Name == "" {
		return refuse(http.StatusBadRequest, false, "invalid", "the upload holds no object resource and media", "an upload with no object resource and media")
	}
	crc := make([]byte, 4)
	binary.BigEndian.PutUint32(crc, crc32.Checksum(body, crc32.MakeTable(crc32.Castagnoli)))
	sum := md5.Sum(body)
	if metadata.Crc32c != base64.StdEncoding.EncodeToString(crc) || metadata.Md5Hash != base64.StdEncoding.EncodeToString(sum[:]) {
		return refuse(http.StatusBadRequest, false, "invalid", "Provided CRC32C or MD5 hash doesn't match the calculated one.", "an upload whose hashes are not its body's")
	}
	return stubFileStoreAnswer{status: http.StatusOK, upload: stubFileStoreUploadData{
		key: metadata.Name, object: stubFileStoreObject{mime: metadata.ContentType, body: body}}}
}

func (s *stubFileStore) commitUpload(ctx context.Context, upload *stubFileStoreUploadData) (stubFileStoreAnswer, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	object := upload.object
	body := object.body
	streamedBody := slices.Equal(body, s.streamPrefix(len(body)))
	wordsBody := !streamedBody && slices.Equal(body, s.wordsPrefix(len(body)))
	if ctx.Err() != nil {
		return stubFileStoreAnswer{}, false
	}
	_, streamed := s.streamed[upload.key]
	_, worded := s.worded[upload.key]
	if _, held := s.held[upload.key]; held || streamed || worded {
		return stubFileStoreAnswer{status: http.StatusPreconditionFailed, reason: "conditionNotMet", message: "At least one of the pre-conditions you specified did not hold."}, true
	}
	switch {
	case streamedBody:
		s.streamed[upload.key] = len(body)
		object.body = s.stream[:len(body)]
	case wordsBody:
		s.worded[upload.key] = len(body)
		object.body = s.words[:len(body)]
	default:
		if s.heldBytes+int64(len(body)) > s.opts.holdBytes {
			return refuse(http.StatusInsufficientStorage, false, "insufficientStorage", "the stand-in holds no more bytes of uploads",
				fmt.Sprintf("an upload of %d bytes of no stream's prefix, past the %d bytes -hold-bytes keeps", len(body), s.opts.holdBytes)), true
		}
		s.held[upload.key] = object
		s.heldBytes += int64(len(body))
	}
	return stubFileStoreAnswer{status: http.StatusOK, object: s.resource(upload.key, object)}, true
}

var stubFileStoreDispatchRoutes = map[string]string{
	"GET /api/v1/agents/{session_id}/artifacts/{slug}/versions/{number}": stubFileStoreMedia,
	"GET /api/v1/artifacts/{id}/versions/{number}":                       stubFileStoreMedia,
	"GET /api/v1/issues/{key}/artifacts/{slug}/versions/{number}":        stubFileStoreMedia,
	"GET /api/v1/projects/{key}/artifacts/{slug}/versions/{number}":      stubFileStoreMedia,
	"GET /api/v2/artifacts/{id}/versions/{number}":                       stubFileStoreMedia,
	"POST /api/v1/agents/{session_id}/artifacts":                         stubFileStoreUpload,
	"POST /api/v1/issues/{key}/artifacts":                                stubFileStoreUpload,
	"POST /api/v1/projects/{key}/artifacts":                              stubFileStoreUpload,
	"POST /api/v2/agents/{session_id}/artifacts":                         stubFileStoreUpload,
	"POST /api/v2/issues/{key}/artifacts":                                stubFileStoreUpload,
	"POST /api/v2/projects/{key}/artifacts":                              stubFileStoreUpload,
}

func stubFileStoreSample(sample stubSample) (*stubDraws[time.Duration], standIn, error) {
	lines, err := stubRequestLines(sample)
	if err != nil {
		return nil, standIn{}, err
	}
	draws := newStubDraws[time.Duration]()
	for i, line := range lines {
		call, ok := stubFileStoreDispatchRoutes[line.line.Method+" "+line.line.Route]
		if !ok {
			return nil, standIn{}, fmt.Errorf("line %d is a request of %s %s, which calls no file store", i+1, line.line.Method, line.line.Route)
		}
		if line.line.Status < 200 || line.line.Status > 299 {
			return nil, standIn{}, fmt.Errorf("line %d answered %d, so its store call may not have been made", i+1, line.line.Status)
		}
		draws.add(call, line.outside)
	}
	answerTime, err := standInSampled(sample, draws.all)
	return draws, answerTime, err
}

type stubFileStoreOptions struct {
	listen, certOut string
	hosts           []string
	bucket, account string
	sizesPath       string
	holdBytes       int64
	latency         time.Duration
	draws           *stubDraws[time.Duration]
	answerTime      standIn
	describe        bool
}

func stubFileStoreArgs(args []string) (stubFileStoreOptions, error) {
	fs := newCommandFlagSet("stub-file-store", "", "")
	listen := fs.String("listen", "127.0.0.1:8446", "address to serve https on, which the Service storage reaches on port 443")
	var hosts standInHosts
	fs.Var(&hosts, "host", "a name or IP the certificate covers: storage.<GOOGLE_CLOUD_UNIVERSE_DOMAIN>, the store's endpoint host (repeatable; default the loopback names)")
	certOut := fs.String("cert-out", "", "file the certificate's PEM is written to once the port is taken, for the SSL_CERT_DIR of whoever starts Dispatch")
	bucket := fs.String("bucket", "", "the bucket the stand-in holds: DISPATCH_FILE_STORE_BUCKET's name after gs:// (required, but with -describe)")
	account := fs.String("account", "", "the client_email of the throwaway service account GOOGLE_APPLICATION_CREDENTIALS names, whose self-signed token every call carries (required, but with -describe)")
	sizes := fs.String("sizes", "", "file of a JSON array of the sizes of the copy's versions whose rows hold no bytes, which loadgen file-store-rewrite writes; read again whenever it changes")
	hold := fs.Int64("hold-bytes", 1<<30, "the most bytes of uploads of other bytes than the stream's the stand-in keeps to read back, more than 0; an upload past it is refused")
	answer := addStandInAnswerFlags(fs, "", "each line the textPayload or jsonPayload of one of Dispatch's \"dispatch: request\" lines of a route that calls the file store, answered 2xx, holding only "+strings.Join(stubRequestLineFields, ", "),
		time.Second, "the default is the one fallback every stand-in states")
	describe := fs.Bool("describe", false, "print the answer time the stand-in applies, as stand-ins.json names it, and exit")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen stub-file-store -bucket <name> -account <email> [-sample <file> | [-no-record <why>] [-latency <duration>]] [-listen <addr>] [-host <name>]... [-cert-out <file>] [-sizes <file>] [-hold-bytes <n>] [-describe]")
		_, _ = fmt.Fprintln(fs.Output(), "Serves over https the Cloud Storage JSON API calls Dispatch's file store makes, each answered after a")
		_, _ = fmt.Fprintln(fs.Output(), "time drawn from -sample, or after -latency with none, holding generated bytes of each size -sizes names")
		_, _ = fmt.Fprintln(fs.Output(), "and each upload: point DISPATCH_FILE_STORE_BUCKET at gs://<bucket>, with GOOGLE_CLOUD_UNIVERSE_DOMAIN")
		_, _ = fmt.Fprintln(fs.Output(), "naming the universe the -host storage.<universe> is of, and GOOGLE_APPLICATION_CREDENTIALS a")
		_, _ = fmt.Fprintln(fs.Output(), "service-account file of it.")
		fs.PrintDefaults()
	}
	if err := parseCommandFlags(fs, args); err != nil {
		return stubFileStoreOptions{}, err
	}
	switch {
	case fs.NArg() > 0:
		return stubFileStoreOptions{}, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *listen == "":
		return stubFileStoreOptions{}, errors.New("-listen is required")
	case *bucket == "" && !*describe:
		return stubFileStoreOptions{}, errors.New("-bucket is required: the bucket DISPATCH_FILE_STORE_BUCKET names")
	case *hold <= 0:
		return stubFileStoreOptions{}, fmt.Errorf("-hold-bytes must be more than 0, not %d", *hold)
	case *account == "" && !*describe:
		return stubFileStoreOptions{}, errors.New("-account is required: the service account whose token every call carries")
	}
	opts := stubFileStoreOptions{listen: *listen, certOut: *certOut, hosts: hosts, bucket: *bucket, account: *account, sizesPath: *sizes,
		holdBytes: *hold, latency: *answer.latency, describe: *describe}
	var err error
	opts.answerTime, err = answer.resolve(fs, "no sample of Dispatch's request lines of the routes that call the file store was given (-sample), so each call waits the stated -latency",
		func(sample stubSample) (standIn, error) {
			var in standIn
			var err error
			opts.draws, in, err = stubFileStoreSample(sample)
			return in, err
		})
	if err != nil {
		return stubFileStoreOptions{}, err
	}
	return opts, nil
}

func runStubFileStore(args []string) error {
	opts, err := stubFileStoreArgs(args)
	if err != nil {
		return err
	}
	if opts.describe {
		return json.NewEncoder(os.Stdout).Encode(opts.answerTime)
	}
	lg := newLogger("stub-file-store")
	ln, config, _, err := listenStandInTLS(opts.listen, opts.hosts, opts.certOut, "")
	if err != nil {
		return err
	}
	server := &http.Server{Handler: newStubFileStore(opts, lg).handler(), TLSConfig: config, ReadHeaderTimeout: 10 * time.Second}
	standInServing(lg, "https", ln.Addr(), fmt.Sprintf("the bucket %s of the Cloud Storage JSON API Dispatch's file store calls; %s", opts.bucket, opts.answerTime.says()))
	if err := server.ServeTLS(ln, "", ""); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func runFileStoreRewrite(args []string) error {
	fs := newCommandFlagSet("file-store-rewrite", "", "")
	var pg, pgFile string
	var pgGiven argvFlag
	pgGiven.register(fs, "pg", &pg, pgValueRefusal, "direct Postgres URL of the copy's dispatch database, with no password in it (required, or -pg-file)")
	fs.StringVar(&pgFile, "pg-file", "", "file holding the -pg value, so no password reaches the command line")
	out := fs.String("sizes-out", "", "where the sizes are written as a JSON array, the file loadgen stub-file-store -sizes reads (required)")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen file-store-rewrite (-pg <postgres url> | -pg-file <path>) -sizes-out <file>")
		_, _ = fmt.Fprintln(fs.Output(), "Gives each version of the copy whose row holds no bytes the SHA-256 of its recorded size's prefix of")
		_, _ = fmt.Fprintln(fs.Output(), "loadgen stub-file-store's fixed stream, hashing every size in one pass, and writes the sizes, so the")
		_, _ = fmt.Fprintln(fs.Output(), "stand-in serves each such version generated bytes that hash to its row's sum. A second run changes nothing.")
		fs.PrintDefaults()
	}
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if err := readCredentials(credentialFile{"-pg", "-pg-file", pgFile, &pg}); err != nil {
		return err
	}
	switch {
	case pg == "":
		return errors.New("-pg or -pg-file is required: the copy's dispatch database")
	case *out == "":
		return errors.New("-sizes-out is required: the file loadgen stub-file-store -sizes reads")
	}
	if _, ok := parsePG(pg); !ok {
		return fmt.Errorf("-pg %s is not a Postgres URL", redactPG(pg))
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, pg)
	if err != nil {
		return fmt.Errorf("connect to %s: %w", redactPG(pg), err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	rows, err := conn.Query(ctx, `select distinct size from artifact_versions where content is null and sha256 is not null and size is not null order by size`)
	if err != nil {
		return fmt.Errorf("read the sizes of the versions whose rows hold no bytes: %w", err)
	}
	sizes, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		return fmt.Errorf("read the sizes of the versions whose rows hold no bytes: %w", err)
	}
	if sizes == nil {
		sizes = []int{}
	}
	sums := fileStoreSums(sizes)
	sumOf := make([]string, len(sizes))
	for i, size := range sizes {
		sumOf[i] = sums[size]
	}
	tag, err := conn.Exec(ctx, `
		update artifact_versions v set sha256 = s.sum
		from unnest($1::int[], $2::text[]) as s(size, sum)
		where v.content is null and v.sha256 is not null and v.size = s.size and v.sha256 is distinct from s.sum
	`, sizes, sumOf)
	if err != nil {
		return fmt.Errorf("give the versions whose rows hold no bytes the stream's sums: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(*out), 0o755); err != nil {
		return err
	}
	b, err := json.Marshal(sizes)
	if err != nil {
		return err
	}
	tmp := *out + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, *out); err != nil {
		return err
	}
	newLogger("file-store-rewrite").Printf("gave %d versions whose rows hold no bytes the sums of their sizes' prefixes of the fixed stream (%d sizes), written to %s",
		tag.RowsAffected(), len(sizes), *out)
	return nil
}
