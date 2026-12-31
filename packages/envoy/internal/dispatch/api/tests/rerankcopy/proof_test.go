//go:build testhooks

package rerankcopy

import (
	"bytes"
	"compress/gzip"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/binary"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	proofMarker = "zqxmarker7"
	proofWord   = "harrier"
)

var proofPlant = plantedToken()

func plantedToken() string {
	const letters = "0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ"
	sum := sha256.Sum256([]byte("rerankcopy planted token"))
	out := []byte("gh" + "p_")
	for i := range 36 {
		out = append(out, letters[int(sum[i%32]+byte(i*7))%len(letters)])
	}
	return string(out)
}

type proofRun struct {
	t       *testing.T
	dir     string
	stay    string
	env     map[string]string
	outputs []string
	logs    []string
	gated   int
}

func (p *proofRun) job(condition string, holds bool) {
	p.t.Helper()
	dir := os.Getenv("RERANK_COPY_JOB")
	if dir == "" {
		return
	}
	bun, err := exec.LookPath("bun")
	if err != nil {
		p.t.Fatalf("RERANK_COPY_JOB is set and bun is not on PATH: %v", err)
	}
	if p.gated == 0 {
		probe := filepath.Join(p.dir, "gate-control.jsonl")
		if err := os.WriteFile(probe, []byte(`{"search":"s-marker","title":"shore nests"}`+"\n"), 0o600); err != nil {
			p.t.Fatal(err)
		}
		if logs, err := exec.Command(bun, filepath.Join(dir, "gate_rerank.mjs"), probe, probe+".gated").CombinedOutput(); err == nil {
			p.t.Fatalf("CONTROL: the Job's gate let a line with a text key through: %s", logs)
		}
	}
	out := p.outputs[len(p.outputs)-1]
	gated := out + ".gated"
	if logs, err := exec.Command(bun, filepath.Join(dir, "gate_rerank.mjs"), out, gated).CombinedOutput(); err != nil {
		p.t.Errorf("the Job's gate keeps %s: %v: %s", filepath.Base(out), err, logs)
		return
	}
	logs, err := exec.Command(bun, filepath.Join(dir, "check.mjs"), gated, condition).CombinedOutput()
	if (err == nil) != holds {
		p.t.Errorf("the Job's check %s on %s: %s; want it to hold: %v", condition, filepath.Base(out), strings.TrimSpace(string(logs)), holds)
	}
	p.gated++
}

func (p *proofRun) run(mode string, extra map[string]string) []map[string]any {
	p.t.Helper()
	out := filepath.Join(p.dir, fmt.Sprintf("%s-%d.jsonl", mode, len(p.outputs)))
	env := []string{"PATH=/usr/bin:/bin", "HOME=" + p.dir, "TMPDIR=" + p.dir, "COMPARE_MODE=" + mode, "COMPARE_OUT=" + out, "COMPARE_STAY=" + p.stay}
	for name, value := range p.env {
		env = append(env, name+"="+value)
	}
	for name, value := range extra {
		env = append(env, name+"="+value)
	}
	command := exec.Command(os.Args[0], "-test.run", "^TestRerankCopy$", "-test.count", "1")
	command.Env = env
	logs, _ := command.CombinedOutput()
	p.outputs = append(p.outputs, out)
	p.logs = append(p.logs, string(logs))
	lines := []map[string]any{}
	if err := eachLine(out, false, func(raw []byte) error {
		var line map[string]any
		if err := json.Unmarshal(raw, &line); err != nil {
			return err
		}
		lines = append(lines, line)
		return nil
	}); err != nil {
		p.t.Fatalf("%s: the output does not read: %v", mode, err)
	}
	return lines
}

func stopped(lines []map[string]any) string {
	for _, line := range lines {
		if why, ok := line["STOPPED"].(string); ok {
			return why
		}
	}
	return ""
}

func pages(lines []map[string]any, arm string) map[string][]string {
	out := map[string][]string{}
	for _, line := range lines {
		if line["arm"] != arm || line["reading"] != float64(1) {
			continue
		}
		rows, _ := line["rows"].([]any)
		ids := []string{}
		for _, row := range rows {
			cells := row.([]any)
			ids = append(ids, fmt.Sprint(cells[1], " ", cells[2]))
		}
		out[line["search"].(string)] = ids
	}
	return out
}

func pageRows(lines []map[string]any, arm string) map[string][][3]string {
	out := map[string][][3]string{}
	for _, line := range lines {
		if line["arm"] != arm || line["reading"] != float64(1) {
			continue
		}
		rows, _ := line["rows"].([]any)
		held := [][3]string{}
		for _, row := range rows {
			cells := row.([]any)
			issue, _ := cells[3].(string)
			held = append(held, [3]string{fmt.Sprint(cells[1]), fmt.Sprint(cells[2]), issue})
		}
		out[line["search"].(string)] = held
	}
	return out
}

func reversedPlacement(rows [][3]string) []string {
	issues := map[string]int{}
	for i, row := range rows {
		if row[0] == "issue" {
			issues[row[1]] = i
		}
	}
	placed, out := make([]bool, len(rows)), []string{}
	put := func(i int) {
		if !placed[i] {
			placed[i] = true
			out = append(out, rows[i][0]+" "+rows[i][1])
		}
	}
	for i := len(rows) - 1; i >= 0; i-- {
		if issue, found := issues[rows[i][2]]; found && rows[i][0] == "document" {
			put(issue)
		}
		put(i)
	}
	return out
}

func tableCounts(t *testing.T, database *store.Store) map[string]int64 {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select format('%I.%I', schemaname, tablename) from pg_tables where schemaname not in ('pg_catalog', 'information_schema') order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
	}
	rows.Close()
	counts := map[string]int64{}
	for _, name := range names {
		var n int64
		if err := database.Pool.QueryRow(t.Context(), "select count(*) from "+name).Scan(&n); err != nil {
			t.Fatalf("count %s: %v", name, err)
		}
		counts[name] = n
	}
	return counts
}

func openSealed(t *testing.T, private *rsa.PrivateKey, path string) []sealedLine {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil || !bytes.HasPrefix(raw, []byte("DXRR1\n")) {
		t.Fatalf("the ciphertext does not read: %v", err)
	}
	raw = raw[6:]
	size := int(binary.BigEndian.Uint16(raw))
	keyAndDigest, err := rsa.DecryptOAEP(sha256.New(), nil, private, raw[2:2+size], nil)
	if err != nil {
		t.Fatal(err)
	}
	iv, body := raw[2+size:2+size+aes.BlockSize], slices.Clone(raw[2+size+aes.BlockSize:])
	block, _ := aes.NewCipher(keyAndDigest[:32])
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(body, body)
	body = body[:len(body)-int(body[len(body)-1])]
	if digest := sha256.Sum256(body); !bytes.Equal(digest[:], keyAndDigest[32:]) {
		t.Fatal("the ciphertext's digest does not match")
	}
	unzipped, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	plain, _ := io.ReadAll(unzipped)
	out := []sealedLine{}
	for _, raw := range bytes.Split(bytes.TrimSpace(plain), []byte("\n")) {
		var line sealedLine
		if err := json.Unmarshal(raw, &line); err != nil {
			t.Fatal(err)
		}
		out = append(out, line)
	}
	return out
}

func writeAnswers(t *testing.T, path string, sealed []sealedLine, score func(index, documents int) (float64, bool)) {
	t.Helper()
	var buffer bytes.Buffer
	zipped := gzip.NewWriter(&buffer)
	for _, line := range sealed {
		results := [][2]float64{}
		for i := range line.Documents {
			if s, keep := score(i, line.Documents); keep {
				results = append(results, [2]float64{float64(i), s})
			}
		}
		raw, _ := json.Marshal(answerLine{Hash: line.Hash, Status: 200, Results: results})
		_, _ = zipped.Write(append(raw, '\n'))
	}
	_ = zipped.Close()
	if err := os.WriteFile(path, buffer.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestRerankCopyLocalProof runs the program the way the copy's Job does, against a small database of this tree's schema
// under a login with read rights alone, and checks its controls. It runs only where RERANK_COPY_PROOF=1.
func TestRerankCopyLocalProof(t *testing.T) {
	if os.Getenv("RERANK_COPY_PROOF") != "1" {
		t.Skip("RERANK_COPY_PROOF is not 1")
	}
	gitleaks := os.Getenv("RERANK_COPY_GITLEAKS")
	embedder := &apitest.FakeEmbedder{}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Embedder: embedder})
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "ACME", "name": "Acme"}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project ACME: status=%d body=%s", response.Code, response.Body.String())
	}
	issues := []string{}
	for n := range 24 {
		body := fmt.Sprintf("The %s survey %d counts nests along the shore. %s", proofWord, n, strings.Repeat("Tide and wind notes. ", 20))
		if n == 3 {
			body += " The " + proofMarker + " note is here."
		}
		issues = append(issues, apitest.CreateSearchIssue(t, handler, "ACME", fmt.Sprintf("Harrier count %d", n), body))
	}
	apitest.CreateSearchIssue(t, handler, "ACME", "Osprey ledger", "The osprey ledger token is "+proofPlant+" for the ledger.")
	apitest.CreateSearchIssue(t, handler, "ACME", "Osprey ledger notes", "More osprey ledger notes.")
	kestrel := apitest.CreateSearchIssue(t, handler, "ACME", "Kestrel roost tally", "The kestrel roost tally of the cliff.")
	askShapes := [][2]string{
		{"::::ask{#a urgency=\"med\" multiple=\"false\"}\nWhat about this example?\n:::\nDoes WORD QUESTION stay?\n", "::::\n"},
		{":::ask{#a}\nQ?\n    :::\nWORD QUESTION\n", ":::\n"},
		{":::ask{#a}\nQ?\n> :::\nWORD QUESTION\n", ":::\n"},
		{"> :::ask{#a}\n> Q?\n> > :::\n> WORD QUESTION\n", "> :::\n"},
		{"::::ask{#a}\nQ?\n:::reading{#r1}\ntext\n:::\n:::reading{#r2}\nWORD QUESTION\n", ":::\n::::\n"},
		{"::::ask{#a}\n```\n:::\n```\nWORD QUESTION\n", "::::\n"},
		{":::ask\nWORD QUESTION\n", ":::\n"},
	}
	plantMarkdown := func(title, markdown string) {
		issue := apitest.CreateSearchIssue(t, handler, "ACME", title, "Wrenfield placeholder.")
		apitest.SeedExec(t, database, "write the primary document's exact markdown",
			`update artifact_versions set markdown = $2 where artifact_id in (select id from artifacts where issue_key = $1 and is_primary)`, issue, markdown)
	}
	for n, shape := range askShapes {
		opening := strings.NewReplacer("WORD", "quillwort", "QUESTION", "leakquestion").Replace(shape[0])
		lead := strings.Repeat("Tide and wind notes. ", 3040) + fmt.Sprintf("\n\nWrenfield line before the ask wfatag%c.\n\n", 'a'+n)
		markdown := lead + opening + strings.Repeat("Tide and wind notes. ", 150) + "\n" + shape[1] + "\nAfter the ask.\n"
		if len(lead)+len(opening) >= 65536 || len(markdown) <= 65536 {
			t.Fatalf("ask shape %d: the opening ends at %d and the text has %d characters, want the opening before 65,536 and the text past it", n+1, len(lead)+len(opening), len(markdown))
		}
		plantMarkdown(fmt.Sprintf("Wrenfield long shape %d", n+1), markdown)
		short := strings.NewReplacer("WORD", "shortwort", "QUESTION", "shortquestion").Replace(shape[0]) + shape[1]
		plantMarkdown(fmt.Sprintf("Wrenfield short shape %d", n+1), fmt.Sprintf("Wrenfield short line wfstag%c.\n\n", 'a'+n)+short+"\nAfter the ask.\n")
	}
	cleanComment := readerSeedRow(t, database, "a comment on an ACME issue",
		`insert into comments (issue_key, author, body) values ($1, '{"kind":"user","id":"alice"}'::jsonb, $2) returning id::text`, issues[1], "A "+proofWord+" note on the count.")
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "VLX", "name": "Left out"}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project VLX: status=%d body=%s", response.Code, response.Body.String())
	}
	leftOutIssue := apitest.CreateSearchIssue(t, handler, "VLX", "Harrier survey of the left-out project", "The "+proofWord+" survey of a left-out project.")
	orphanFile := readerSeedRow(t, database, "a file of an agent's own conversation",
		`insert into artifacts (session_id, slug, name, kind, created_by) values ($1, 'proof-own-md', 'proof-own.md', 'file',
			jsonb_build_object('kind', 'session', 'id', $1::text)) returning id::text`, readerSession)
	orphanComment := readerSeedRow(t, database, "a comment of no project",
		`insert into comments (artifact_id, author, body) values ($1::uuid, '{"kind":"user","id":"alice"}'::jsonb, $2) returning id::text`,
		orphanFile, "The "+proofWord+" survey of an agent's own file.")
	testserver.AwaitBackgroundWrites(t, served)
	apitest.DrainSearchItems(t, t.Context(), database)
	apitest.ProcessAllPending(t, database, embedder)
	if schema := os.Getenv("RERANK_COPY_SCHEMA_SQL"); schema != "" {
		readerPsql(t, database, schema)
		t.Logf("applied %s, so the program reads a database of that schema", filepath.Base(schema))
	}

	dir := t.TempDir()
	stay := filepath.Join(dir, "stay")
	if err := os.Mkdir(stay, 0o700); err != nil {
		t.Fatal(err)
	}
	var model, columns string
	if err := database.Pool.QueryRow(t.Context(), `select coalesce((select model from embeddings where kind = 'document_block' and embedding is not null order by embedded_at desc nulls last limit 1), 'none'),
		(select atttypmod::text from pg_attribute where attrelid = 'embeddings'::regclass and attname = 'embedding')`).Scan(&model, &columns); err != nil {
		t.Fatal(err)
	}
	searchDir := filepath.Join(dir, "searches")
	_ = os.Mkdir(searchDir, 0o700)
	searchTexts := map[string]string{"s-plain": proofWord + " survey", "s-marker": proofMarker + " " + proofWord, "s-shore": "shore nests " + proofWord, "s-leak": "osprey ledger", "s-kestrel": "kestrel roost", "s-quill": "wrenfield quillwort leakquestion shortwort"}
	var searchLines, argLines, vectorLines []string
	for _, id := range []string{"s-plain", "s-marker", "s-shore", "s-leak", "s-kestrel", "s-quill"} {
		raw, _ := json.Marshal(map[string]string{"id": id, "text": searchTexts[id]})
		searchLines = append(searchLines, string(raw))
		raw, _ = json.Marshal(map[string]string{"id": id, "ranked": "yes"})
		argLines = append(argLines, string(raw))
		raw, _ = json.Marshal(map[string]any{"id": id, "model": model, "vector": apitest.QueryVector()})
		vectorLines = append(vectorLines, string(raw))
	}
	for name, lines := range map[string][]string{"searches.jsonl": searchLines, "args.jsonl": argLines} {
		if err := os.WriteFile(filepath.Join(searchDir, name), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	vectors := filepath.Join(dir, "vectors.jsonl")
	if err := os.WriteFile(vectors, []byte(strings.Join(vectorLines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(embed.Dimension) != columns {
		t.Logf("the column holds %s values and the embedder gives %d", columns, embed.Dimension)
	}
	forbiddenSQL := filepath.Join(readerSQLDir(t), "forbidden_items.sql")

	var prepared bool
	if err := database.Pool.QueryRow(t.Context(), `select coalesce((select rolbypassrls and pg_has_role('rerank_copy_reader', 'pg_read_all_data', 'member')
		from pg_roles where rolname = 'rerank_copy_reader'), false)`).Scan(&prepared); err != nil || !prepared {
		t.Fatalf("make the login first, as a superuser: create role rerank_copy_reader login bypassrls; grant pg_read_all_data to rerank_copy_reader (%v)", err)
	}
	config := database.Pool.Config().ConnConfig
	values := url.Values{"host": {config.Host}, "user": {"rerank_copy_reader"}, "options": {"-c default_transaction_read_only=on"}}
	if config.Port != 0 {
		values.Set("port", fmt.Sprint(config.Port))
	}
	dsn := "postgres:///" + config.Database + "?" + strings.ReplaceAll(values.Encode(), "+", "%20")

	private, err := rsa.GenerateKey(rand.Reader, 4096)
	if err != nil {
		t.Fatal(err)
	}
	der, _ := x509.MarshalPKIXPublicKey(&private.PublicKey)
	publicPath := filepath.Join(dir, "public.pem")
	if err := os.WriteFile(publicPath, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}

	p := &proofRun{t: t, dir: dir, stay: stay, env: map[string]string{
		"COMPARE_DSN": dsn, "COMPARE_SEARCHES": searchDir, "COMPARE_VECTORS": vectors, "COMPARE_PERSON": readerControl, "COMPARE_LIMIT": "50",
		"COMPARE_LEFT_OUT": "VLX,VLXB,SMOKE", "COMPARE_FORBIDDEN_SQL": forbiddenSQL, "COMPARE_DEPLOYMENT": "stand-in-model",
		"COMPARE_RERANK_TIMEOUT": "1000ms", "COMPARE_GITLEAKS": gitleaks, "COMPARE_PUBLIC_KEY": publicPath,
	}}

	withoutReader := tableCounts(t, database)
	readerPsql(t, database, filepath.Join(readerSQLDir(t), "add_reader.sql"), "left_out=VLX,VLXB,SMOKE")
	before := tableCounts(t, database)
	controlCount, forbiddenCounted := p.run("count", nil), 0.0
	for _, line := range controlCount {
		if n, ok := line["forbidden_rows"].(float64); ok {
			forbiddenCounted += n
		}
	}
	if why := stopped(controlCount); why != "" || forbiddenCounted == 0 {
		t.Fatalf("CONTROL: the count as %s must end and count forbidden rows: stopped %q, counted %v", readerControl, why, forbiddenCounted)
	}
	p.job("control", true)
	p.env["COMPARE_PERSON"] = readerEmail
	counts := p.run("count", map[string]string{"COMPARE_WRITE_CANDIDATES": "1", "COMPARE_GONE_SQL": filepath.Join(readerSQLDir(t), "gone.sql")})
	if why := stopped(counts); why != "" {
		t.Fatalf("the reader's count stopped: %s\n%s", why, p.logs[len(p.logs)-1])
	}
	p.job("check", true)
	raw, err := os.ReadFile(filepath.Join(stay, "candidates.txt"))
	if err != nil {
		t.Fatal(err)
	}
	candidates := strings.Fields(string(raw))
	if !slices.Contains(candidates, "issue/"+kestrel) || !slices.Contains(candidates, "comment/"+cleanComment) {
		t.Fatalf("the reader's count does not answer the kestrel issue and the clean comment")
	}
	sentinelLine := "gone\t" + strings.Replace(goneSentinel, "/", "\t", 1)
	clean := strings.Split(strings.TrimSpace(readerPsql(t, database, filepath.Join(stay, "gone_query.sql"))), "\n")
	if want := []string{sentinelLine, fmt.Sprintf("checked\t%d\t1", len(candidates)+1)}; !slices.Equal(clean, want) {
		t.Fatalf("CONTROL: on the database the copy was made from, the query must find the control id gone and nothing else: got %q, want %q", clean, want)
	}
	t.Logf("the query read %d candidates and the control id, and found only the control id gone", len(candidates))
	goneFile := filepath.Join(dir, "gone.tsv")
	if err := os.WriteFile(goneFile, []byte(fmt.Sprintf("gone\tissue\t%s\n%s\nchecked\t%d\t2\n", kestrel, sentinelLine, len(candidates)+1)), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"empty":                  "",
		"cut":                    "gone\tissue\t" + kestrel + "\n" + sentinelLine + "\n",
		"without the control id": fmt.Sprintf("gone\tissue\t%s\nchecked\t%d\t1\n", kestrel, len(candidates)+1),
		"of another count":       fmt.Sprintf("%s\nchecked\t%d\t1\n", sentinelLine, len(candidates)),
		"naming every item": func() string {
			lines := []string{}
			for _, item := range candidates {
				lines = append(lines, "gone\t"+strings.Replace(item, "/", "\t", 1))
			}
			return strings.Join(append(lines, sentinelLine, fmt.Sprintf("checked\t%d\t%d", len(candidates)+1, len(candidates)+1)), "\n") + "\n"
		}(),
	} {
		path := filepath.Join(dir, "gone-"+strings.ReplaceAll(name, " ", "-")+".tsv")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		why := stopped(p.run("record", map[string]string{"COMPARE_GONE": path}))
		p.job("record", false)
		t.Logf("CONTROL: a gone list %s stops the record: %q", name, why)
		if !strings.HasPrefix(why, "UNKNOWN") {
			t.Errorf("CONTROL: a gone list %s gave %q, want a stop that starts with UNKNOWN", name, why)
		}
	}
	p.env["COMPARE_GONE"] = goneFile

	p.env["COMPARE_PERSON"] = readerControl
	control := p.run("record", nil)
	p.job("record", false)
	why := stopped(control)
	seen, counted, blocked := map[string]bool{}, 0.0, 0.0
	for _, line := range control {
		if n, ok := line["forbidden_rows"].(float64); ok {
			counted += n
		}
		if n, ok := line["rerank_blocked"].(float64); ok {
			blocked += n
		}
		rows, _ := line["rows"].([]any)
		for _, row := range rows {
			seen[fmt.Sprint(row.([]any)[1], "/", row.([]any)[2])] = true
		}
	}
	_, recordErr := os.Stat(filepath.Join(stay, "record.jsonl"))
	t.Logf("CONTROL as %s: stopped %q; rows counted against forbidden_items.sql %v; rerank requests refused by the guard %v; the comment of no project answered %v; the left-out issue answered %v",
		readerControl, why, counted, blocked, seen["comment/"+orphanComment], seen["issue/"+leftOutIssue])
	if why == "" || counted == 0 || !seen["comment/"+orphanComment] || !seen["issue/"+leftOutIssue] || !errors.Is(recordErr, os.ErrNotExist) {
		t.Fatalf("CONTROL: a reader who sees the comment of no project and the left-out issue must stop the record with nothing written")
	}

	p.env["COMPARE_PERSON"] = readerEmail
	recorded := p.run("record", nil)
	p.job("record", true)
	for _, line := range recorded {
		if n, _ := line["forbidden_rows"].(float64); n > 0 {
			t.Errorf("the reader's search %v answered %v forbidden rows", line["search"], n)
		}
		rows, _ := line["rows"].([]any)
		for _, row := range rows {
			if id := row.([]any)[2]; id == orphanComment || id == leftOutIssue {
				t.Errorf("the reader's search %v answered %v", line["search"], id)
			}
		}
	}
	if why := stopped(recorded); why != "" {
		t.Fatalf("record stopped: %s\n%s", why, p.logs[len(p.logs)-1])
	}
	kestrelAnswered, leftAsGone := false, -1.0
	for _, line := range recorded {
		if n, ok := line["searches_left_out_as_gone"].(float64); ok {
			leftAsGone = n
		}
		if line["search"] == "s-kestrel" {
			rows, _ := line["rows"].([]any)
			for _, row := range rows {
				kestrelAnswered = kestrelAnswered || row.([]any)[2] == kestrel
			}
		}
	}
	raw, _ = os.ReadFile(filepath.Join(stay, "gone.json"))
	var goneSearches []string
	_ = json.Unmarshal(raw, &goneSearches)
	recordText, _ := os.ReadFile(filepath.Join(stay, "record.jsonl"))
	t.Logf("searches left out as gone: %v %v; the kestrel search answered the gone issue %v", leftAsGone, goneSearches, kestrelAnswered)
	if !kestrelAnswered || leftAsGone != 1 || !slices.Equal(goneSearches, []string{"s-kestrel"}) || bytes.Contains(recordText, []byte(`"search":"s-kestrel"`)) {
		t.Errorf("CONTROL: the search that answers a gone item must run, be left out of the record and be counted")
	}
	record, err := os.ReadFile(filepath.Join(stay, "record.jsonl"))
	if err != nil || !bytes.Contains(record, []byte(proofMarker)) {
		t.Fatalf("CONTROL: the plain record does not hold the marker, so the marker test could not fail: %v", err)
	}
	markerFound := false
	for _, line := range recorded {
		if line["search"] == "s-marker" {
			rows, _ := line["rows"].([]any)
			for _, row := range rows {
				if row.([]any)[2] == issues[3] {
					markerFound = true
				}
			}
		}
	}
	if !markerFound {
		t.Errorf("CONTROL: the search for the marker does not find the issue %s that holds it", issues[3])
	}

	sealedRun := p.run("seal", nil)
	p.job("seal", true)
	if why := stopped(sealedRun); why != "" {
		t.Fatalf("seal stopped: %s\n%s", why, p.logs[len(p.logs)-1])
	}
	t.Logf("seal: %v", sealedRun[len(sealedRun)-1])
	sealed := openSealed(t, private, filepath.Join(stay, "requests.dxrr"))
	var flagged []string
	raw, _ = os.ReadFile(filepath.Join(stay, "flagged.json"))
	_ = json.Unmarshal(raw, &flagged)
	t.Logf("searches left out by the credential scan: %v; requests sealed: %d", flagged, len(sealed))
	if !slices.Equal(flagged, []string{"s-leak"}) {
		t.Errorf("CONTROL: the credential scan left out %v, want exactly the search that finds the planted token", flagged)
	}
	for _, line := range sealed {
		if strings.Contains(line.Body, proofPlant) {
			t.Errorf("a sealed request holds the planted key")
		}
	}
	sentDocuments := []string{}
	for _, line := range sealed {
		var body rerankBody
		if err := json.Unmarshal([]byte(line.Body), &body); err != nil {
			t.Fatalf("a sealed request does not read: %v", err)
		}
		sentDocuments = append(sentDocuments, body.Documents...)
	}
	for _, text := range sentDocuments {
		for _, word := range []string{"quillwort", "leakquestion"} {
			if strings.Contains(text, word) {
				t.Errorf("a sealed text holds %q, a word of an ask that a cut at 65,536 characters left open", word)
			}
		}
	}
	shortKept := []string{}
	for n := range askShapes {
		long, short := fmt.Sprintf("wfatag%c", 'a'+n), fmt.Sprintf("wfstag%c", 'a'+n)
		if !slices.ContainsFunc(sentDocuments, func(text string) bool { return strings.Contains(text, long) }) {
			t.Errorf("CONTROL: no sealed request holds the line before ask shape %d over the bound, so the test of its cut proves nothing", n+1)
		}
		if slices.ContainsFunc(sentDocuments, func(text string) bool { return strings.Contains(text, short) && strings.Contains(text, "shortwort") }) {
			shortKept = append(shortKept, fmt.Sprint(n+1))
		}
	}
	t.Logf("ask shapes under the bound whose question words the full reader keeps, as Dispatch indexes them: %v of %d", shortKept, len(askShapes))

	for _, name := range []string{"record.jsonl", "requests.dxrr"} {
		if err := os.Remove(filepath.Join(stay, name)); err != nil {
			t.Fatal(err)
		}
	}
	answers := filepath.Join(dir, "answers.jsonl.gz")
	writeAnswers(t, answers, sealed, func(i, _ int) (float64, bool) { return float64(i), true })
	reversed := p.run("replay", map[string]string{"COMPARE_ANSWERS": answers, "COMPARE_READINGS": "1"})
	p.job("replay", true)
	if why := stopped(reversed); why != "" {
		t.Fatalf("replay stopped: %s\n%s", why, p.logs[len(p.logs)-1])
	}
	for _, line := range reversed {
		if line["search"] == "s-kestrel" {
			t.Errorf("the replay asked the search left out as gone")
			break
		}
	}
	plain, rer := pageRows(reversed, armPlain), pages(reversed, armPlainReranked)
	checked := 0
	for search, rows := range plain {
		if slices.Contains(flagged, search) || len(rows) < 2 {
			continue
		}
		want := reversedPlacement(rows)
		if !slices.Equal(rer[search], want) {
			t.Errorf("CONTROL: with scores that reverse the order, search %s reranked is %v, want %v", search, rer[search], want)
		}
		checked++
	}
	if checked == 0 {
		t.Error("CONTROL: no search was checked against the reversed order")
	}

	writeAnswers(t, answers, sealed, func(i, n int) (float64, bool) { return float64(i), i != n-1 })
	dropped := p.run("replay", map[string]string{"COMPARE_ANSWERS": answers, "COMPARE_READINGS": "1"})
	p.job("replay", true)
	fallbacks, missing := 0, 0.0
	for _, line := range dropped {
		if line["rerank_fallback"] == "failed" {
			fallbacks++
		}
		if m, ok := line["rerank_missing"].(float64); ok {
			missing += m
		}
	}
	if fallbacks == 0 || missing == 0 {
		t.Errorf("CONTROL: a text without a score gave %d fallbacks and %v missing, want both above 0", fallbacks, missing)
	}
	plainDropped, rerDropped := pages(dropped, armPlain), pages(dropped, armPlainReranked)
	for search, ids := range plainDropped {
		if !slices.Contains(flagged, search) && !slices.Equal(rerDropped[search], ids) {
			t.Errorf("with a refused rerank, search %s keeps %v, want the fused %v", search, rerDropped[search], ids)
		}
	}

	refused := 0.0
	for _, lines := range [][]map[string]any{recorded, reversed, dropped} {
		for _, line := range lines {
			if broken, ok := line["statements_that_failed"].(map[string]any); ok {
				if n, ok := broken["25006"].(float64); ok {
					refused += n
				}
			}
		}
	}
	after := tableCounts(t, database)
	for name, n := range before {
		if after[name] != n {
			t.Errorf("table %s held %d rows before the runs and %d after", name, n, after[name])
		}
	}
	t.Logf("writes the database refused (SQLSTATE 25006): %v; tables compared: %d", refused, len(before))

	for i, out := range p.outputs {
		text, _ := os.ReadFile(out)
		for _, secret := range []string{proofMarker, proofPlant, "shore nests", "osprey", "roost"} {
			if bytes.Contains(text, []byte(secret)) || strings.Contains(p.logs[i], secret) {
				t.Errorf("run %d's output or log holds %q", i, secret)
			}
		}
	}
	for _, name := range []string{"index.jsonl", "flagged.json", "gone.json", "candidates.txt", "gone_query.sql"} {
		text, _ := os.ReadFile(filepath.Join(stay, name))
		if len(text) == 0 {
			t.Errorf("%s is empty or missing, so the check of it proves nothing", name)
		}
		if bytes.Contains(text, []byte(proofMarker)) || bytes.Contains(text, []byte(proofWord)) || bytes.Contains(text, []byte("roost")) {
			t.Errorf("%s holds the marker", name)
		}
	}
	if os.Getenv("RERANK_COPY_JOB") == "" {
		t.Log("UNKNOWN: RERANK_COPY_JOB is not set, so the Job's gate and checks did not read these outputs")
	} else {
		t.Logf("the Job's gate passed and its checks gave the wanted answer on %d outputs", p.gated)
	}
	readerPsql(t, database, filepath.Join(readerSQLDir(t), "remove_reader.sql"))
	for name, n := range tableCounts(t, database) {
		if withoutReader[name] != n {
			t.Errorf("table %s held %d rows before add_reader.sql and %d after remove_reader.sql", name, withoutReader[name], n)
		}
	}

	commentOn := func(what, column, target string) string {
		return readerSeedRow(t, database, what, `insert into comments (`+column+`, author, body) values ($1, '{"kind":"user","id":"alice"}'::jsonb, 'A note.') returning id::text`, target)
	}
	deletedDoc := apitest.UploadVersionsTo(t, handler, issues[4], "proof-gone.md", "A note of the count.")
	onDeletedDoc := commentOn("a comment on a document to delete", "artifact_id", deletedDoc)
	apitest.SeedExec(t, database, "mark the document deleted, as a newer release's DELETE /api/v1/artifacts/{id} does",
		`insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count) values ($1::uuid, now(), '{"kind":"user","id":"alice"}'::jsonb, 1)`, deletedDoc)
	hiddenDoc := apitest.UploadVersionsTo(t, handler, issues[2], "proof-hidden.md", "A note of the count.")
	onHiddenDoc := commentOn("a comment on a document of the issue to hide", "artifact_id", hiddenDoc)
	onHiddenIssue := commentOn("a comment on the issue to hide", "issue_key", issues[2])
	cleanDoc := apitest.UploadVersionsTo(t, handler, issues[5], "proof-clean.md", "A note of the count.")
	onCleanDoc := commentOn("a comment on a clean document", "artifact_id", cleanDoc)
	apitest.SeedExec(t, database, "mark the primary document of an issue deleted",
		`insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count) select id, now(), '{"kind":"user","id":"alice"}'::jsonb, 1 from artifacts where issue_key = $1 and is_primary`, issues[6])
	projectIssue := map[string]string{}
	for _, key := range []string{"PRIV", "PREP", "PREPB", "SMOKE"} {
		var held bool
		if err := database.Pool.QueryRow(t.Context(), `select exists (select 1 from projects where key = $1)`, key).Scan(&held); err != nil {
			t.Fatalf("read project %s: %v", key, err)
		}
		if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": key, "name": key}, "alice"); !held && response.Code != http.StatusCreated {
			t.Fatalf("create project %s: status=%d body=%s", key, response.Code, response.Body.String())
		}
		projectIssue[key] = apitest.CreateSearchIssue(t, handler, key, "A count of "+key, "A note of the count.")
	}
	apitest.SeedExec(t, database, "make a project private", `update projects set visibility = 'private' where key = 'PRIV'`)
	apitest.SeedExec(t, database, "begin two projects' privacy, and cancel one", `insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at)
		values ('PREP', 1, 'preparing', 'alice', now()), ('PREPB', 1, 'preparing', 'alice', now()), ('PREPB', 2, 'cancelled', 'alice', now())`)
	hiddenAsk := apitest.CreatePartAsk(t, handler, issues[7], "Which count stands?")
	apitest.SeedExec(t, database, "hide an ask's node", `update graph_nodes set visibility = 'author' where kind = 'ask' and id = $1`, hiddenAsk.ID)
	inHiddenAsk := readerSeedRow(t, database, "a comment in the thread of the hidden ask",
		`insert into comments (issue_key, ask_id, author, body) values ($1, $2::uuid, '{"kind":"user","id":"alice"}'::jsonb, 'A note.') returning id::text`, issues[7], hiddenAsk.ID)
	deletedParent := commentOn("a comment to delete, with a reply", "issue_key", issues[8])
	commentUnder := func(what, column, parent string) string {
		return readerSeedRow(t, database, what, `insert into comments (issue_key, `+column+`, author, body) values ($1, $2::uuid, '{"kind":"user","id":"alice"}'::jsonb, 'A reply.') returning id::text`, issues[8], parent)
	}
	replyToDeleted := commentUnder("a reply to the comment to delete", "reply_to", deletedParent)
	twoBelowDeleted := commentUnder("a reply to that reply", "reply_to", replyToDeleted)
	answersDeleted := commentUnder("a comment that answers the comment to delete", "answers", deletedParent)
	belowAnswer := commentUnder("a reply to that answer", "reply_to", answersDeleted)
	hiddenComment := apitest.CreateThreadComment(t, handler, issues[8], map[string]any{"body": "A note."}, "alice").ID
	twoBelowHidden := commentUnder("a reply to a reply to the hidden comment", "reply_to", commentUnder("a reply to the hidden comment", "reply_to", hiddenComment))
	cleanParent := commentOn("a clean comment with replies", "issue_key", issues[8])
	twoBelowClean := commentUnder("a reply to a reply to the clean comment", "reply_to", commentUnder("a reply to the clean comment", "reply_to", cleanParent))
	answersClean := commentUnder("a comment that answers the clean comment", "answers", cleanParent)
	apitest.SeedExec(t, database, "delete the clean comment and the replied one", `update comments set deleted_at = now(), deleted_by = '{"kind":"user","id":"alice"}'::jsonb where id = any($1::uuid[])`, []string{cleanComment, deletedParent})
	apitest.SeedExec(t, database, "hide a comment's node", `update graph_nodes set visibility = 'author' where kind = 'comment' and id = $1`, hiddenComment)
	messageUnder := func(issue, parent string) string {
		return apitest.CreateIssueMessage(t, handler, issue, map[string]any{"body": "A note of the count.", "in_reply_to": parent}, "alice").ID
	}
	deletedFirst := apitest.CreateIssueMessage(t, handler, issues[14], map[string]any{"body": "A note of the count."}, "alice").ID
	replyToDeletedFirst := messageUnder(issues[14], deletedFirst)
	twoBelowDeletedFirst := messageUnder(issues[14], replyToDeletedFirst)
	hiddenFirst := apitest.CreateIssueMessage(t, handler, issues[14], map[string]any{"body": "A note of the count."}, "alice").ID
	replyToHiddenFirst := messageUnder(issues[14], hiddenFirst)
	cleanFirst := apitest.CreateIssueMessage(t, handler, issues[14], map[string]any{"body": "A note of the count."}, "alice").ID
	twoBelowCleanFirst := messageUnder(issues[14], messageUnder(issues[14], cleanFirst))
	apitest.SeedExec(t, database, "delete a first message with replies", `update messages set deleted_at = now(), deleted_by = '{"kind":"user","id":"alice"}'::jsonb where id = $1::uuid`, deletedFirst)
	apitest.SeedExec(t, database, "hide a first message's node", `update graph_nodes set visibility = 'author' where kind = 'message' and id = $1`, hiddenFirst)
	var hid int64
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from graph_nodes where visibility = 'author' and ((kind = 'comment' and id = $1) or (kind = 'message' and id = $2))`, hiddenComment, hiddenFirst).Scan(&hid); err != nil || hid != 2 {
		t.Fatalf("hid %d of the comment's and the first message's nodes (%v), want 2, so the hidden-parent cases prove nothing", hid, err)
	}
	apitest.SeedExec(t, database, "hide an issue's node", `update graph_nodes set visibility = 'author' where kind = 'issue' and id = $1`, issues[2])
	blockNode := func(what, artifactID, visibility string) {
		apitest.SeedExec(t, database, what, `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, project_key)
			select 'block', a.ref_key || '#zqx-block', 'paragraph', $2, 'live', now(), '{"kind":"user","id":"alice"}'::jsonb, coalesce((select max(id) from events), 0), 'ACME'
			from artifacts a where a.id = $1::uuid`, artifactID, visibility)
	}
	primaryOf := func(issue string) string {
		var id string
		if err := database.Pool.QueryRow(t.Context(), `select id::text from artifacts where issue_key = $1 and is_primary`, issue).Scan(&id); err != nil {
			t.Fatalf("read the primary document of %s: %v", issue, err)
		}
		return id
	}
	authorBlockDoc := apitest.UploadVersionsTo(t, handler, issues[11], "proof-author-block.md", "A note of the count.")
	blockNode("an author-only block of a public document", authorBlockDoc, "author")
	plainBlockDoc := apitest.UploadVersionsTo(t, handler, issues[12], "proof-plain-block.md", "A note of the count.")
	blockNode("the same block, without the mark", plainBlockDoc, "project")
	blockNode("an author-only block of an issue's primary document", primaryOf(issues[9]), "author")
	blockNode("the same block of another issue's primary document, without the mark", primaryOf(issues[10]), "project")
	publicMessage := apitest.CreateIssueMessage(t, handler, issues[13], map[string]any{"body": "A note of the count."}, "alice").ID
	publicAsk := "00000000-0000-4000-8000-000000009301"
	apitest.SeedAsk(t, database, issues[14], publicAsk, "Is the count right?")
	absent := "comment/00000000-0000-4000-8000-0000000000aa"
	present := []string{"issue/" + issues[0], "document/" + cleanDoc, "comment/" + onCleanDoc, "issue/" + projectIssue["PREPB"],
		"document/" + plainBlockDoc, "issue/" + issues[10], "message/" + publicMessage, "ask/" + publicAsk,
		"comment/" + twoBelowClean, "comment/" + answersClean, "message/" + twoBelowCleanFirst}
	gone := []string{"comment/" + cleanComment, "issue/" + issues[2], absent, "issue/" + leftOutIssue, "document/" + deletedDoc, "comment/" + onDeletedDoc,
		"document/" + hiddenDoc, "comment/" + onHiddenDoc, "comment/" + onHiddenIssue, "issue/" + issues[6], "issue/" + projectIssue["PRIV"],
		"issue/" + projectIssue["PREP"], "issue/" + projectIssue["SMOKE"], "comment/" + inHiddenAsk, "comment/" + deletedParent, "comment/" + replyToDeleted,
		"document/" + authorBlockDoc, "issue/" + issues[9], "comment/" + orphanComment,
		"comment/" + twoBelowDeleted, "comment/" + answersDeleted, "comment/" + belowAnswer, "comment/" + twoBelowHidden,
		"message/" + deletedFirst, "message/" + replyToDeletedFirst, "message/" + twoBelowDeletedFirst, "message/" + hiddenFirst, "message/" + replyToHiddenFirst}
	asked := append(slices.Clone(present), gone...)
	query, err := os.ReadFile(filepath.Join(readerSQLDir(t), "gone.sql"))
	if err != nil {
		t.Fatal(err)
	}
	withoutSmoke := filepath.Join(dir, "gone-without-smoke.sql")
	if err := os.WriteFile(withoutSmoke, append([]byte("\\set ids '{"+strings.Join(asked, ",")+"}'\n\\set left_out '{VLX,VLXB}'\n"), query...), 0o600); err != nil {
		t.Fatal(err)
	}
	if refused := readerPsqlRefused(t, database, withoutSmoke); !strings.Contains(refused, "lacks VLX, VLXB or SMOKE") {
		t.Errorf("CONTROL: a given list without SMOKE stopped with %q, want the refusal of the given list", refused)
	}
	controlQuery := filepath.Join(dir, "gone-control.sql")
	if err := os.WriteFile(controlQuery, append([]byte("\\set ids '{"+strings.Join(asked, ",")+"}'\n\\set left_out '{VLX,VLXB,SMOKE}'\n"), query...), 0o600); err != nil {
		t.Fatal(err)
	}
	wantGone := []string{}
	for _, item := range gone {
		wantGone = append(wantGone, "gone\t"+strings.Replace(item, "/", "\t", 1))
	}
	slices.Sort(wantGone)
	got := strings.Split(strings.TrimSpace(readerPsql(t, database, controlQuery)), "\n")
	t.Logf("CONTROL of the query: %d ids gone (deleted, hidden, absent, left out, on a deleted or hidden document or issue, of a private, preparing or listed project, an issue with a deleted primary document, a comment in a hidden ask's thread, a reply or answer at any depth below a deleted or hidden comment, a reply at any depth below a deleted or hidden first message, a document and an issue's primary document with an author-only block, a comment of no project) and %d present (a clean issue, document and comment, a project whose preparation was cancelled, the same document and primary document with the block not marked, a message and an ask on a public issue, replies two deep and an answer below clean ones): %q", len(gone), len(present), got)
	sorted := slices.Clone(got)
	if len(sorted) > 1 {
		slices.Sort(sorted[:len(sorted)-1])
	}
	if want := append(wantGone, fmt.Sprintf("checked\t%d\t%d", len(asked), len(gone))); !slices.Equal(sorted, want) {
		t.Errorf("CONTROL: the query found %q, want %q", got, want)
	}
}
