package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/oauth2"
)

const (
	catalogStateRead        = "read"
	catalogStateNotReadable = "not_readable"
	catalogStateMissed      = "missed"
)

const (
	catalogKindTable       = "table"
	catalogKindPartitioned = "partitioned"
	catalogKindMatview     = "matview"
)

const catalogReasonNoConnect = "no_connect"

var (
	catalogStates  = []string{catalogStateRead, catalogStateNotReadable, catalogStateMissed}
	catalogKinds   = []string{catalogKindTable, catalogKindPartitioned, catalogKindMatview}
	catalogReasons = map[string][]string{
		catalogStateNotReadable: {"cloud_sql_own", "private", catalogReasonNoConnect},
		catalogStateMissed:      {"read_failed"},
	}
)

const (
	catalogPairLeastApart = 50 * time.Minute
	catalogPairMostApart  = 70 * time.Minute
	catalogSnapshotMaxAge = 7 * 24 * time.Hour
)

var catalogSnapshotTemplates = map[string]bool{"template0": true, "template1": true}

type catalogSnapshot struct {
	Started     time.Time                 `json:"started"`
	Ended       *time.Time                `json:"ended,omitempty"`
	Complete    bool                      `json:"complete"`
	StatementMs *float64                  `json:"statement_ms,omitempty"`
	Databases   []catalogSnapshotDatabase `json:"databases"`
}

type catalogSnapshotDatabase struct {
	Name        string                      `json:"name"`
	State       string                      `json:"state"`
	Reason      string                      `json:"reason,omitempty"`
	Size        *int64                      `json:"size,omitempty"`
	StatementMs *float64                    `json:"statement_ms,omitempty"`
	Relations   []catalogSnapshotRelation   `json:"relations,omitempty"`
	Indexes     []catalogSnapshotIndex      `json:"indexes,omitempty"`
	Constraints []catalogSnapshotConstraint `json:"constraints,omitempty"`
	SQLState    string                      `json:"sqlstate,omitempty"`
	ExitStatus  *int                        `json:"exit_status,omitempty"`
}

type catalogSnapshotRelation struct {
	Schema         string                  `json:"schema"`
	Name           string                  `json:"name"`
	Kind           string                  `json:"kind"`
	Size           *int64                  `json:"size,omitempty"`
	Inserts        *int64                  `json:"inserts,omitempty"`
	Updates        *int64                  `json:"updates,omitempty"`
	Deletes        *int64                  `json:"deletes,omitempty"`
	Columns        []catalogSnapshotColumn `json:"columns"`
	PartitionKey   string                  `json:"partition_key,omitempty"`
	PartitionOf    string                  `json:"partition_of,omitempty"`
	PartitionBound string                  `json:"partition_bound,omitempty"`
}

type catalogSnapshotColumn struct {
	Name    string `json:"name"`
	Type    string `json:"type"`
	NotNull bool   `json:"not_null"`
}

type catalogSnapshotIndex struct {
	Schema     string `json:"schema"`
	Name       string `json:"name"`
	Table      string `json:"table"`
	Size       *int64 `json:"size,omitempty"`
	Definition string `json:"definition"`
}

type catalogSnapshotConstraint struct {
	Schema     string `json:"schema"`
	Name       string `json:"name"`
	Table      string `json:"table"`
	Definition string `json:"definition"`
}

type catalogSnapshotFile struct {
	path     string
	sha256   string
	snapshot catalogSnapshot
	bad      string
}

func (f catalogSnapshotFile) name() string { return filepath.Base(f.path) }

type catalogSnapshotPair struct {
	older, newer    catalogSnapshotFile
	skipped, passed []string
	settled         time.Time
}

type catalogNoPair struct{ why string }

func (e catalogNoPair) Error() string { return e.why }

func decodeCatalogSnapshot(path string, b []byte, now time.Time) catalogSnapshotFile {
	sum := sha256.Sum256(b)
	f := catalogSnapshotFile{path: path, sha256: hex.EncodeToString(sum[:])}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	switch err := dec.Decode(&f.snapshot); {
	case err != nil:
		f.bad = fmt.Sprintf("does not decode: %v", err)
	default:
		if _, err := dec.Token(); !errors.Is(err, io.EOF) {
			f.bad = "holds more than its one JSON object"
		} else if err := f.snapshot.check(now); err != nil {
			f.bad = err.Error()
		}
	}
	if f.bad != "" {
		f.snapshot = catalogSnapshot{}
	}
	return f
}

func (s *catalogSnapshot) check(now time.Time) error {
	switch {
	case s.Started.IsZero():
		return errors.New("holds no started")
	case s.Started.After(now):
		return fmt.Errorf("started at %s, in the future of %s", s.Started.Format(time.RFC3339), now.UTC().Format(time.RFC3339))
	}
	s.Started = s.Started.UTC()
	if s.Ended != nil {
		*s.Ended = s.Ended.UTC()
	}
	s.Databases = slices.DeleteFunc(s.Databases, func(d catalogSnapshotDatabase) bool { return catalogSnapshotTemplates[d.Name] })
	seen := map[string]bool{}
	for _, d := range s.Databases {
		switch {
		case d.Name == "":
			return errors.New("names a database with no name")
		case seen[d.Name]:
			return fmt.Errorf("names database %q twice", d.Name)
		}
		seen[d.Name] = true
		if err := d.check(); err != nil {
			return err
		}
	}
	return nil
}

func (d catalogSnapshotDatabase) check() error {
	if d.Size != nil && *d.Size < 0 {
		return fmt.Errorf("%s holds negative size, %d", d.Name, *d.Size)
	}
	if !slices.Contains(catalogStates, d.State) {
		return fmt.Errorf("%s's state %q is none of %s", d.Name, d.State, strings.Join(catalogStates, ", "))
	}
	for _, f := range []struct {
		what   string
		held   bool
		states []string
	}{
		{"reason", d.Reason != "", []string{catalogStateNotReadable, catalogStateMissed}},
		{"statement_ms", d.StatementMs != nil, []string{catalogStateRead}},
		{"relations", len(d.Relations) > 0, []string{catalogStateRead}},
		{"indexes", len(d.Indexes) > 0, []string{catalogStateRead}},
		{"constraints", len(d.Constraints) > 0, []string{catalogStateRead}},
		{"sqlstate", d.SQLState != "", []string{catalogStateMissed}},
		{"exit_status", d.ExitStatus != nil, []string{catalogStateMissed}},
	} {
		if f.held && !slices.Contains(f.states, d.State) {
			return fmt.Errorf("%s is %s and holds %s, which only a database %s holds", d.Name, d.State, f.what, strings.Join(f.states, " or "))
		}
	}
	if words, ok := catalogReasons[d.State]; ok {
		switch {
		case d.Reason == "":
			return fmt.Errorf("%s is %s with no reason", d.Name, d.State)
		case !slices.Contains(words, d.Reason):
			return fmt.Errorf("%s's reason %q is none of %s, the reasons of %s", d.Name, d.Reason, strings.Join(words, ", "), d.State)
		}
		return nil
	}
	names := map[string]bool{}
	named := func(schema, name string) error {
		key := schema + "." + name
		if names[key] {
			return fmt.Errorf("%s names %s twice", d.Name, key)
		}
		names[key] = true
		return nil
	}
	negative := func(what string, measures ...catalogMeasure) error {
		for _, v := range measures {
			if v.n != nil && *v.n < 0 {
				return fmt.Errorf("%s's %s holds negative %s, %d", d.Name, what, v.name, *v.n)
			}
		}
		return nil
	}
	for _, r := range d.Relations {
		if err := named(r.Schema, r.Name); err != nil {
			return err
		}
		if !slices.Contains(catalogKinds, r.Kind) {
			return fmt.Errorf("%s's %s.%s has kind %q, none of %s", d.Name, r.Schema, r.Name, r.Kind, strings.Join(catalogKinds, ", "))
		}
		if err := negative(r.Schema+"."+r.Name, r.measures()...); err != nil {
			return err
		}
	}
	for _, i := range d.Indexes {
		if err := named(i.Schema, i.Name); err != nil {
			return err
		}
		if err := negative(i.Schema+"."+i.Name, catalogMeasure{"size", i.Size}); err != nil {
			return err
		}
	}
	return nil
}

type catalogMeasure struct {
	name string
	n    *int64
}

func (r catalogSnapshotRelation) measures() []catalogMeasure {
	return []catalogMeasure{{"size", r.Size}, {"inserts", r.Inserts}, {"updates", r.Updates}, {"deletes", r.Deletes}}
}

func (r catalogSnapshotRelation) counter(op string) *int64 {
	switch op {
	case "INSERT":
		return r.Inserts
	case "UPDATE":
		return r.Updates
	}
	return r.Deletes
}

func (d catalogSnapshotDatabase) describe() string {
	var parts []string
	if d.Reason != "" {
		parts = append(parts, d.Reason)
	}
	if d.SQLState != "" {
		parts = append(parts, "sqlstate "+d.SQLState)
	}
	if d.ExitStatus != nil {
		parts = append(parts, fmt.Sprintf("exit status %d", *d.ExitStatus))
	}
	if d.StatementMs != nil {
		parts = append(parts, fmt.Sprintf("statement time %g ms", *d.StatementMs))
	}
	if len(parts) == 0 {
		return d.Name + " " + d.State
	}
	return d.Name + " " + d.State + " (" + strings.Join(parts, ", ") + ")"
}

func (s catalogSnapshot) database(name string) (catalogSnapshotDatabase, bool) {
	i := slices.IndexFunc(s.Databases, func(d catalogSnapshotDatabase) bool { return d.Name == name })
	if i < 0 {
		return catalogSnapshotDatabase{}, false
	}
	return s.Databases[i], true
}

func (f catalogSnapshotFile) unusable() string {
	if f.bad != "" {
		return f.bad
	}
	var whys []string
	if !f.snapshot.Complete {
		whys = append(whys, "not complete")
	}
	for _, d := range f.snapshot.Databases {
		switch d.State {
		case catalogStateMissed:
			whys = append(whys, d.describe())
		case catalogStateRead:
			for _, r := range d.Relations {
				for _, m := range r.measures() {
					if m.n == nil {
						whys = append(whys, fmt.Sprintf("%s's %s.%s has no %s", d.Name, r.Schema, r.Name, m.name))
					}
				}
			}
			for _, i := range d.Indexes {
				if i.Size == nil {
					whys = append(whys, fmt.Sprintf("%s's index %s.%s has no size", d.Name, i.Schema, i.Name))
				}
			}
		}
	}
	return strings.Join(whys, ", ")
}

func catalogCounterFell(older, newer catalogSnapshotFile) string {
	for _, d := range newer.snapshot.Databases {
		was, ok := older.snapshot.database(d.Name)
		if d.State != catalogStateRead || !ok || was.State != catalogStateRead {
			continue
		}
		before := map[[2]string]catalogSnapshotRelation{}
		for _, r := range was.Relations {
			before[[2]string{r.Schema, r.Name}] = r
		}
		for _, r := range d.Relations {
			w, ok := before[[2]string{r.Schema, r.Name}]
			if !ok {
				continue
			}
			for _, c := range neighbourWriteOperations {
				if now, then := *r.counter(c.op), *w.counter(c.op); now < then {
					return fmt.Sprintf("%s after %s: %s's %s %s fell from %d to %d", newer.name(), older.name(), d.Name, catalogRelationName(r.Schema, r.Name), c.column, then, now)
				}
			}
		}
	}
	return ""
}

func readCatalogSnapshots(dir string, now time.Time) ([]catalogSnapshotFile, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("-catalog-snapshots: %w", err)
	}
	var out []catalogSnapshotFile
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		path := filepath.Join(dir, e.Name())
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("-catalog-snapshots: %w", err)
		}
		out = append(out, decodeCatalogSnapshot(path, b, now))
	}
	if len(out) == 0 {
		return nil, catalogNoPair{fmt.Sprintf("-catalog-snapshots %s holds no catalog snapshot, one .json file a run", dir)}
	}
	return out, nil
}

func chooseCatalogPair(dir string, now time.Time) (*catalogSnapshotPair, error) {
	files, err := readCatalogSnapshots(dir, now)
	if err != nil {
		return nil, err
	}
	return pickCatalogPair(files, "-catalog-snapshots "+dir)
}

func pickCatalogPair(files []catalogSnapshotFile, where string) (*catalogSnapshotPair, error) {
	slices.SortFunc(files, func(a, b catalogSnapshotFile) int { return cmp.Compare(a.name(), b.name()) })
	var usable []catalogSnapshotFile
	var skipped, passed []string
	for _, f := range files {
		if why := f.unusable(); why != "" {
			skipped = append(skipped, f.name()+": "+why)
			continue
		}
		usable = append(usable, f)
	}
	if len(usable) == 0 {
		return nil, catalogNoPair{fmt.Sprintf("%s holds no usable catalog snapshot (complete, no database missed and each relation read with its size and counters)%s",
			where, catalogPairNote(skipped, nil))}
	}
	slices.SortStableFunc(usable, func(a, b catalogSnapshotFile) int { return a.snapshot.Started.Compare(b.snapshot.Started) })
	for i := len(usable) - 1; i > 0; i-- {
		newer := usable[i]
		for _, older := range slices.Backward(usable[:i]) {
			apart := newer.snapshot.Started.Sub(older.snapshot.Started)
			if apart > catalogPairMostApart {
				break
			}
			if apart < catalogPairLeastApart {
				continue
			}
			if fell := catalogCounterFell(older, newer); fell != "" {
				passed = append(passed, fell)
				continue
			}
			pair := &catalogSnapshotPair{older: older, newer: newer, skipped: skipped, passed: passed}
			if i < len(usable)-1 {
				pair.settled = usable[i+1].snapshot.Started.Add(-catalogPairMostApart)
			}
			return pair, nil
		}
	}
	return nil, catalogNoPair{fmt.Sprintf("%s holds no usable catalog snapshot started %s before a newer usable one with no counter fallen between them; the newest usable is %s%s",
		where, catalogPairWindow(), usable[len(usable)-1].name(), catalogPairNote(skipped, passed))}
}

func catalogPairNote(skipped, passed []string) string {
	note := ""
	if len(skipped) > 0 {
		note += "; skipped as not usable: " + strings.Join(skipped, "; ")
	}
	if len(passed) > 0 {
		note += "; passed over, a counter having fallen between them, as at a restart or a statistics reset: " + strings.Join(passed, "; ")
	}
	return note
}

const catalogStoreBase = "https://storage.googleapis.com"

type catalogStore struct{ bucket, prefix string }

func parseCatalogStore(v string) (catalogStore, error) {
	rest, ok := strings.CutPrefix(v, "gs://")
	bucket, prefix, _ := strings.Cut(rest, "/")
	if !ok || bucket == "" || strings.ContainsAny(bucket, "?#") {
		return catalogStore{}, fmt.Errorf("-catalog-store %q is not gs://BUCKET[/PREFIX], the store whose snapshots/ holds the catalog snapshots", v)
	}
	return catalogStore{bucket: bucket, prefix: strings.Trim(prefix, "/")}, nil
}

func (s catalogStore) String() string {
	return strings.TrimSuffix("gs://"+s.bucket+"/"+s.prefix, "/")
}

func (s catalogStore) snapshots() string {
	return strings.TrimPrefix(s.prefix+"/snapshots/", "/")
}

func readCatalogStore(ctx context.Context, client *http.Client, base string, tokens oauth2.TokenSource, store catalogStore, now time.Time) (*catalogSnapshotPair, map[string][]byte, error) {
	where := "-catalog-store " + store.String()
	names, err := store.list(ctx, client, base, tokens)
	if err != nil {
		return nil, nil, err
	}
	if len(names) == 0 {
		return nil, nil, catalogNoPair{fmt.Sprintf("%s holds no catalog snapshot, one .json object a run in %s", where, store.snapshots())}
	}
	bodies := map[string][]byte{}
	var files []catalogSnapshotFile
	var pair *catalogSnapshotPair
	var picked error
	var oldest time.Time
	for _, name := range slices.Backward(names) {
		b, err := store.object(ctx, client, base, tokens, name)
		if err != nil {
			return nil, nil, err
		}
		f := decodeCatalogSnapshot(path.Base(name), b, now)
		if f.bad == "" && (oldest.IsZero() || f.snapshot.Started.Before(oldest)) {
			oldest = f.snapshot.Started
		}
		files, bodies[f.name()] = append(files, f), b
		if pair, picked = pickCatalogPair(files, where); pair != nil && (pair.settled.IsZero() || !oldest.After(pair.settled)) {
			return pair, bodies, nil
		}
	}
	if pair != nil {
		return pair, bodies, nil
	}
	return nil, nil, picked
}

func (s catalogStore) list(ctx context.Context, client *http.Client, base string, tokens oauth2.TokenSource) ([]string, error) {
	prefix := s.snapshots()
	var names []string
	for pageToken := ""; ; {
		q := url.Values{"prefix": {prefix}, "fields": {"items(name),nextPageToken"}}
		if pageToken != "" {
			q.Set("pageToken", pageToken)
		}
		b, err := s.get(ctx, client, tokens, strings.TrimSuffix(base, "/")+"/storage/v1/b/"+url.PathEscape(s.bucket)+"/o?"+q.Encode(), "the list of "+prefix)
		if err != nil {
			return nil, err
		}
		var answer struct {
			Items []struct {
				Name string `json:"name"`
			} `json:"items"`
			NextPageToken string `json:"nextPageToken"`
		}
		if err := json.Unmarshal(b, &answer); err != nil {
			return nil, fmt.Errorf("Cloud Storage's list of %s in %s did not decode: %w: %s", prefix, s, err, trunc(b))
		}
		for _, item := range answer.Items {
			if rest := strings.TrimPrefix(item.Name, prefix); !strings.Contains(rest, "/") && strings.HasSuffix(rest, ".json") {
				names = append(names, item.Name)
			}
		}
		if pageToken = answer.NextPageToken; pageToken == "" {
			break
		}
	}
	slices.Sort(names)
	return names, nil
}

func (s catalogStore) object(ctx context.Context, client *http.Client, base string, tokens oauth2.TokenSource, name string) ([]byte, error) {
	return s.get(ctx, client, tokens, strings.TrimSuffix(base, "/")+"/storage/v1/b/"+url.PathEscape(s.bucket)+"/o/"+url.PathEscape(name)+"?alt=media", name)
}

func (s catalogStore) get(ctx context.Context, client *http.Client, tokens oauth2.TokenSource, endpoint, what string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	bearer, err := cloudsqlBearer(tokens)
	if err != nil {
		return nil, fmt.Errorf("the read of %s in %s: %w", what, s, err)
	}
	req.Header.Set("Authorization", bearer)
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("the read of %s in %s failed: %w", what, s, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("the read of %s in %s failed: %w", what, s, err)
	}
	switch resp.StatusCode {
	case http.StatusOK:
		return b, nil
	case http.StatusUnauthorized, http.StatusForbidden:
		return nil, fmt.Errorf("the read of %s in %s was answered %d by Cloud Storage: this pod's Google identity may not read the store: %s", what, s, resp.StatusCode, trunc(b))
	}
	return nil, fmt.Errorf("the read of %s in %s was answered %d by Cloud Storage: %s", what, s, resp.StatusCode, trunc(b))
}

func catalogPairWindow() string {
	return fmt.Sprintf("%.0f to %.0f minutes", catalogPairLeastApart.Minutes(), catalogPairMostApart.Minutes())
}

func (p *catalogSnapshotPair) reason() string {
	return fmt.Sprintf("newer %s and older %s, started %s apart: the newest usable catalog snapshot with a usable one started %s before it and no counter fallen between them, "+
		"and the newest such one%s", p.newer.name(), p.older.name(), p.newer.snapshot.Started.Sub(p.older.snapshot.Started), catalogPairWindow(), catalogPairNote(p.skipped, p.passed))
}

func (p *catalogSnapshotPair) ages(at time.Time) string {
	var ages []string
	for _, f := range []catalogSnapshotFile{p.newer, p.older} {
		ages = append(ages, fmt.Sprintf("%s was %s old", f.name(), at.Sub(f.snapshot.Started).Round(time.Second)))
	}
	return strings.Join(ages, " and ") + " at " + at.UTC().Format(time.RFC3339)
}

func (p *catalogSnapshotPair) checkAge(now time.Time) error {
	for _, f := range []catalogSnapshotFile{p.older, p.newer} {
		if age := now.Sub(f.snapshot.Started); age > catalogSnapshotMaxAge {
			return fmt.Errorf("catalog snapshot %s started at %s, %s before %s, more than 7 days: no pair the store holds is recent enough",
				f.name(), f.snapshot.Started.Format(time.RFC3339), age.Round(time.Second), now.UTC().Format(time.RFC3339))
		}
	}
	return nil
}

func (p *catalogSnapshotPair) summary() string {
	var lines []string
	for _, s := range []struct {
		role string
		f    catalogSnapshotFile
	}{{"newer", p.newer}, {"older", p.older}} {
		snapshot := s.f.snapshot
		ended, statement, complete := "end not read", "statement time not read", "complete"
		if snapshot.Ended != nil {
			ended = "ended " + snapshot.Ended.Format(time.RFC3339)
		}
		if snapshot.StatementMs != nil {
			statement = fmt.Sprintf("statement time %g ms", *snapshot.StatementMs)
		}
		if !snapshot.Complete {
			complete = "not complete"
		}
		dbs := make([]string, len(snapshot.Databases))
		for i, d := range snapshot.Databases {
			dbs[i] = d.describe()
		}
		lines = append(lines, fmt.Sprintf("%s catalog snapshot started %s, %s, %s, %s, sha256 %s: %s", s.role,
			snapshot.Started.Format(time.RFC3339), ended, statement, complete, s.f.sha256, strings.Join(dbs, ", ")))
	}
	return strings.Join(lines, "\n")
}

func catalogRelationName(schema, name string) string {
	if schema == "public" {
		return name
	}
	return schema + "." + name
}

func (p *catalogSnapshotPair) relations(db string) []neighbourRelation {
	d, _ := p.newer.snapshot.database(db)
	out := make([]neighbourRelation, 0, len(d.Relations)+len(d.Indexes))
	for _, r := range d.Relations {
		table := neighbourRelation{Name: catalogRelationName(r.Schema, r.Name), Kind: "table", Bytes: *r.Size}
		if r.Inserts != nil && r.Deletes != nil {
			table.Rows = max(0, *r.Inserts-*r.Deletes)
			if table.Rows > 0 && r.Updates != nil {
				table.Churn = float64(*r.Updates+*r.Deletes) / float64(table.Rows)
			}
		}
		out = append(out, table)
	}
	for _, i := range d.Indexes {
		out = append(out, neighbourRelation{Name: catalogRelationName(i.Schema, i.Name), Kind: "index", Bytes: *i.Size})
	}
	return out
}

func (p *catalogSnapshotPair) tableWrites(db string) (*neighbourTableWrites, string) {
	newer, ok := p.newer.snapshot.database(db)
	if !ok || newer.State != catalogStateRead {
		return nil, "the newer catalog snapshot does not read it: nothing divides its writes across its tables, so none runs"
	}
	older, ok := p.older.snapshot.database(db)
	if !ok || older.State != catalogStateRead {
		return nil, "the older catalog snapshot does not read it: nothing divides its writes across its tables, so none runs"
	}
	before := map[[2]string]catalogSnapshotRelation{}
	for _, r := range older.Relations {
		before[[2]string{r.Schema, r.Name}] = r
	}
	tw := &neighbourTableWrites{first: p.older.snapshot.Started, second: p.newer.snapshot.Started, byOp: map[string]map[string]int64{}, rows: map[string]int64{}}
	for _, r := range newer.Relations {
		tw.rows[catalogRelationName(r.Schema, r.Name)] = max(0, *r.Inserts-*r.Deletes)
		was, held := before[[2]string{r.Schema, r.Name}]
		for _, c := range neighbourWriteOperations {
			d := *r.counter(c.op)
			if held {
				d -= *was.counter(c.op)
			}
			if d > 0 {
				if tw.byOp[c.op] == nil {
					tw.byOp[c.op] = map[string]int64{}
				}
				tw.byOp[c.op][catalogRelationName(r.Schema, r.Name)] = d
			}
		}
	}
	return tw, ""
}

func catalogConstraintRank(definition string) int {
	switch {
	case strings.HasPrefix(definition, "PRIMARY KEY"), strings.HasPrefix(definition, "UNIQUE"):
		return 0
	case strings.HasPrefix(definition, "FOREIGN KEY"):
		return 2
	}
	return 1
}

func catalogSnapshotDDL(d catalogSnapshotDatabase) (string, error) {
	var b strings.Builder
	var schemas []string
	held := map[string]catalogSnapshotRelation{}
	for _, t := range d.Relations {
		if t.Schema != "public" && !slices.Contains(schemas, t.Schema) {
			schemas = append(schemas, t.Schema)
		}
		held[t.Schema+"."+t.Name] = t
	}
	slices.Sort(schemas)
	for _, s := range schemas {
		fmt.Fprintf(&b, "create schema %s;\n", pgx.Identifier{s}.Sanitize())
	}
	made := map[string]int{}
	for pending := d.Relations; len(pending) > 0; {
		var later []catalogSnapshotRelation
		for _, t := range pending {
			ident := pgx.Identifier{t.Schema, t.Name}.Sanitize()
			if t.PartitionOf != "" {
				parent, ok := held[t.PartitionOf]
				if !ok {
					return "", fmt.Errorf("%s's %s.%s is a partition of %s, which the catalog snapshot does not hold", d.Name, t.Schema, t.Name, t.PartitionOf)
				}
				if _, ok := made[t.PartitionOf]; !ok {
					later = append(later, t)
					continue
				}
				fmt.Fprintf(&b, "create table %s partition of %s %s", ident, pgx.Identifier{parent.Schema, parent.Name}.Sanitize(), t.PartitionBound)
			} else {
				cols := make([]string, len(t.Columns))
				for i, c := range t.Columns {
					cols[i] = pgx.Identifier{c.Name}.Sanitize() + " " + c.Type
					if c.NotNull {
						cols[i] += " not null"
					}
				}
				fmt.Fprintf(&b, "create table %s (%s)", ident, strings.Join(cols, ", "))
			}
			if t.PartitionKey != "" {
				b.WriteString(" partition by " + t.PartitionKey)
			}
			b.WriteString(";\n")
			made[t.Schema+"."+t.Name] = len(made)
		}
		if len(later) == len(pending) {
			return "", fmt.Errorf("%s's partition %s.%s is under %s, which is a partition under it in turn", d.Name, later[0].Schema, later[0].Name, later[0].PartitionOf)
		}
		pending = later
	}
	constraints := slices.Clone(d.Constraints)
	slices.SortStableFunc(constraints, func(a, b catalogSnapshotConstraint) int {
		return cmp.Or(cmp.Compare(catalogConstraintRank(a.Definition), catalogConstraintRank(b.Definition)),
			cmp.Compare(made[a.Schema+"."+a.Table], made[b.Schema+"."+b.Table]))
	})
	byConstraint := map[[3]string]bool{}
	for _, c := range constraints {
		byConstraint[[3]string{c.Schema, c.Table, c.Name}] = true
		table := pgx.Identifier{c.Schema, c.Table}.Sanitize()
		fmt.Fprintf(&b, "do $catalog$ begin if not exists (select from pg_constraint where conrelid = %s::regclass and conname = %s) then alter table %s add constraint %s %s; end if; end $catalog$;\n",
			sqlLiteral(table), sqlLiteral(c.Name), table, pgx.Identifier{c.Name}.Sanitize(), c.Definition)
	}
	for _, i := range d.Indexes {
		if !byConstraint[[3]string{i.Schema, i.Table, i.Name}] {
			b.WriteString(i.Definition + ";\n")
		}
	}
	return b.String(), nil
}
