package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
)

const (
	copyVectorsBeforeFile = "vectors-before.json"
	copyVectorsAfterFile  = "vectors-after.json"
	copyVectorsTimeout    = 30 * time.Minute
	embedIdentityPrefix   = "azure:"
	measureVoidVectors    = "void.embed.vectors_dropped"
)

// copyVectors is one count of a database's vectors. An identity is written as the first 12 hex
// digits of its SHA-256, since it holds the embedder's host name.
type copyVectors struct {
	At         time.Time        `json:"at"`
	Identities map[string]int64 `json:"identities"`
	Cleared    int64            `json:"cleared"`
}

func (v copyVectors) total() int64 {
	var n int64
	for _, vectors := range v.Identities {
		n += vectors
	}
	return n
}

func identityHash(identity string) string {
	sum := sha256.Sum256([]byte(identity))
	return hex.EncodeToString(sum[:6])
}

func runCopyVectors(args []string) error {
	return copyVectorsCommand(context.Background(), args, os.Stdout)
}

func copyVectorsCommand(ctx context.Context, args []string, stdout io.Writer) error {
	fs := newCommandFlagSet("copy-vectors", "-pg-file <file> -phase before|after -step <dir> | -phase serve -embedder <place> -endpoint <url> -deployment <name>",
		"Counts the copy's vectors by the identity of the embedder that made them, into the step's\n"+
			copyVectorsBeforeFile+" or "+copyVectorsAfterFile+": identities (each named by a hash), and cleared, the rows of before the\n"+
			"first count that hold no vector and no hash of the text one was made from. Dispatch clears a row so when\n"+
			"the vector's identity is not its own embedder's; a row that waits for its first vector stands in both counts.\n"+
			"With -phase before it prints the host and the deployment of the one identity, for the run's stand-in to\n"+
			"answer under, or nothing where the copy holds no vector. Vectors of more than one identity, or of one\n"+
			"that names no "+embedIdentityPrefix+"HOST/DEPLOYMENT, are refused with the count of each.\n"+
			"The judge voids a run whose two counts show a vector cleared or one of another identity.\n"+
			"With -phase serve it writes no file: it refuses a server that is to start with the given settings where the\n"+
			"copy holds a vector of another identity than that server's, and names both.")
	pgFile := fs.String("pg-file", "", "file holding the copy's Postgres URL (required)")
	step := fs.String("step", "", "the step directory the count is written in (required but with -phase serve)")
	phase := fs.String("phase", "", "before, with no embedder behind the servers yet, after, past the window, or serve, before one server starts (required)")
	var server serverEmbedder
	fs.StringVar(&server.place, "embedder", "", "with -phase serve, the server's DISPATCH_EMBEDDER")
	fs.StringVar(&server.endpoint, "endpoint", "", "with -phase serve, its DISPATCH_AZURE_EMBED_ENDPOINT")
	fs.StringVar(&server.deployment, "deployment", "", "with -phase serve, its DISPATCH_AZURE_EMBED_DEPLOYMENT")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	serve := *phase == "serve"
	if *pgFile == "" || (*step == "") != serve || (*phase != "before" && *phase != "after" && !serve) || (!serve && server != (serverEmbedder{})) || fs.NArg() > 0 {
		return errors.New("-pg-file and -phase before or after with -step, or -phase serve with the server's settings, are required, and no argument")
	}
	url, err := os.ReadFile(*pgFile)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, copyVectorsTimeout)
	defer cancel()
	conn, err := pgx.Connect(ctx, strings.TrimSpace(string(url)))
	if err != nil {
		return fmt.Errorf("connect to the copy: %w", err)
	}
	defer conn.Close(context.Background())
	if serve {
		return server.keepsVectors(ctx, conn, stdout)
	}
	count := copyVectors{Identities: map[string]int64{}}
	if err := conn.QueryRow(ctx, "select now()").Scan(&count.At); err != nil {
		return err
	}
	until, file := count.At, copyVectorsBeforeFile
	if *phase == "after" {
		before, _, err := readStepFile[copyVectors](filepath.Join(*step, copyVectorsBeforeFile), "vectors before", "a count of the copy's vectors", false)
		if err != nil {
			return err
		}
		until, file = before.At, copyVectorsAfterFile
	}
	rows, err := conn.Query(ctx, `select coalesce(model, ''), count(*) filter (where embedding is not null),
		count(*) filter (where embedding is null and embedded_hash is null and created_at <= $1)
		from public.embeddings group by 1 order by 1`, until)
	if err != nil {
		return err
	}
	var model string
	var vectors, cleared int64
	var made, counts []string
	if _, err := pgx.ForEachRow(rows, []any{&model, &vectors, &cleared}, func() error {
		count.Cleared += cleared
		if vectors > 0 {
			count.Identities[identityHash(model)] = vectors
			made = append(made, model)
			counts = append(counts, fmt.Sprintf("%d of %s", vectors, identityHash(model)))
		}
		return nil
	}); err != nil {
		return fmt.Errorf("count the copy's vectors: %w", err)
	}
	if err := os.MkdirAll(*step, 0o755); err != nil {
		return err
	}
	if err := writeIndentedJSON(filepath.Join(*step, file), count); err != nil {
		return err
	}
	if *phase == "after" || len(made) == 0 {
		return nil
	}
	if len(made) > 1 {
		return fmt.Errorf("the copy's vectors are of %d identities, %s (each named by a hash), and a server drops each one that is not its own embedder's", len(made), strings.Join(counts, ", "))
	}
	place, azure := strings.CutPrefix(made[0], embedIdentityPrefix)
	host, deployment, _ := strings.Cut(place, "/")
	if !azure || host == "" || deployment == "" {
		return fmt.Errorf("the copy's vectors, %s (named by a hash), carry an identity that is no %sHOST/DEPLOYMENT, and the run's stand-in answers under no other", counts[0], embedIdentityPrefix)
	}
	_, err = fmt.Fprintln(stdout, host, deployment)
	return err
}

// serverEmbedder is the embedder that a Dispatch takes from its settings of the same names.
type serverEmbedder struct{ place, endpoint, deployment string }

// keepsVectors refuses the server where the database holds a vector of another identity than the
// one it will have, since it deletes each such vector once its embedder answers.
func (s serverEmbedder) keepsVectors(ctx context.Context, conn *pgx.Conn, stdout io.Writer) error {
	if s.place != embed.PlaceAzure {
		return fmt.Errorf("the server's DISPATCH_EMBEDDER is %q, and the run's stand-in answers as %s alone", s.place, embed.PlaceAzure)
	}
	client, err := embed.NewAzure(embed.AzureConfig{Endpoint: s.endpoint, Deployment: s.deployment, TokensPerMinute: 1, APIKey: "unsent"})
	if err != nil {
		return fmt.Errorf("the server's embedder: %w", err)
	}
	rows, err := conn.Query(ctx, `select coalesce(model, ''), count(*) from public.embeddings where embedding is not null group by 1 order by 1`)
	if err != nil {
		return err
	}
	named := func(identity string) string {
		_, deployment := embed.IdentityPlace(identity)
		return fmt.Sprintf("%q (identity %s)", deployment, identityHash(identity))
	}
	var model string
	var vectors, kept int64
	var others []string
	if _, err := pgx.ForEachRow(rows, []any{&model, &vectors}, func() error {
		if model == client.Identity() {
			kept = vectors
			return nil
		}
		others = append(others, fmt.Sprintf("%d of %s", vectors, named(model)))
		return nil
	}); err != nil {
		return fmt.Errorf("read the vectors' identities: %w", err)
	}
	if len(others) > 1000 {
		return fmt.Errorf("the server would embed as %s and delete the copy's vectors of another identity: %s (an identity, which holds a host, is named by a hash)", named(client.Identity()), strings.Join(others, ", "))
	}
	_, err = fmt.Fprintf(stdout, "each of the copy's %d vectors is of this server's embedder, %s\n", kept, named(client.Identity()))
	return err
}

type copyVectorsReading struct {
	Unmeasured string       `json:"unmeasured,omitempty"`
	Before     *copyVectors `json:"before,omitempty"`
	After      *copyVectors `json:"after,omitempty"`
}

func readCopyVectors(step string) (copyVectorsReading, error) {
	var r copyVectorsReading
	for _, f := range []struct {
		name string
		into **copyVectors
	}{{copyVectorsBeforeFile, &r.Before}, {copyVectorsAfterFile, &r.After}} {
		v, found, err := readStepFile[copyVectors](filepath.Join(step, f.name), "vectors", "a count of the copy's vectors", true)
		if err != nil {
			return r, err
		}
		if !found {
			return copyVectorsReading{Unmeasured: "the step holds no " + f.name}, nil
		}
		*f.into = &v
	}
	if r.Before.total() == 0 {
		r.Unmeasured = "the copy held no vector before the run"
	}
	return r, nil
}

func (r copyVectorsReading) measure() measure {
	if r.Unmeasured != "" || r.Before == nil || r.After == nil {
		return measure{ID: measureVoidVectors, Unit: unitCount, Limit: new(0.0), Comparison: compareAtMost, State: measureUnmeasured, Reason: r.Unmeasured}
	}
	var foreign int64
	for identity, n := range r.After.Identities {
		if _, own := r.Before.Identities[identity]; !own {
			foreign += n
		}
	}
	cleared := max(0, r.After.Cleared-r.Before.Cleared)
	m := atMostMeasure(measureVoidVectors, float64(foreign+cleared), 0, unitCount)
	m.Gated = false
	m.Reason = fmt.Sprintf("of the copy's %d vectors %d were cleared, and %d stand under another identity after the window", r.Before.total(), cleared, foreign)
	return m
}
