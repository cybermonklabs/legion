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
	catalogPairLeastApart = 50 * time.Minute
	catalogPairMostApart  = 70 * time.Minute
	catalogSnapshotMaxAge = 7 * 24 * time.Hour
)

var catalogSnapshotTemplates = map[string]bool{"template0": true, "template1": true}

type catalogSnapshot struct {
	StartedAt time.Time                 `json:"started_at"`
	Complete  bool                      `json:"complete"`
	Databases []catalogSnapshotDatabase `json:"databases"`
}

type catalogSnapshotDatabase struct {
	Name        string                      `json:"name"`
	State       string                      `json:"state"`
	Reason      string                      `json:"reason,omitempty"`
	TotalBytes  int64                       `json:"total_bytes,omitempty"`
	Tables      []catalogSnapshotTable      `json:"tables,omitempty"`
	Indexes     []catalogSnapshotIndex      `json:"indexes,omitempty"`
	Constraints []catalogSnapshotConstraint `json:"constraints,omitempty"`
	Misses      []catalogSnapshotMiss       `json:"misses,omitempty"`
}

type catalogSnapshotTable struct {
	Schema         string                  `json:"schema"`
	Name           string                  `json:"name"`
	Bytes          int64                   `json:"bytes"`
	Columns        []catalogSnapshotColumn `json:"columns"`
	PartitionKey   string                  `json:"partition_key,omitempty"`
	PartitionOf    string                  `json:"partition_of,omitempty"`
	PartitionBound string                  `json:"partition_bound,omitempty"`
	Inserts        int64                   `json:"n_tup_ins"`
	Updates        int64                   `json:"n_tup_upd"`
	Deletes        int64                   `json:"n_tup_del"`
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
	Bytes      int64  `json:"bytes"`
	Definition string `json:"definition"`
}

type catalogSnapshotConstraint struct {
	Schema     string `json:"schema"`
	Table      string `json:"table"`
	Name       string `json:"name"`
	Definition string `json:"definition"`
}

type catalogSnapshotMiss struct {
	Schema string `json:"schema"`
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

type catalogSnapshotFile struct {
	path     string
	sha256   string
	snapshot catalogSnapshot
}

func (f catalogSnapshotFile) name() string { return filepath.Base(f.path) }

type catalogSnapshotPair struct {
	older, newer catalogSnapshotFile
	skipped      []string
}

type catalogNoPair struct{ why string }

func (e catalogNoPair) Error() string { return e.why }

func readCatalogSnapshot(path string, now time.Time) (catalogSnapshotFile, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return catalogSnapshotFile{}, fmt.Errorf("catalog snapshot: %w", err)
	}
	return decodeCatalogSnapshot(path, b, now)
}

func decodeCatalogSnapshot(path string, b []byte, now time.Time) (catalogSnapshotFile, error) {
	name := filepath.Base(path)
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var s catalogSnapshot
	if err := dec.Decode(&s); err != nil {
		return catalogSnapshotFile{}, fmt.Errorf("catalog snapshot %s does not decode: %w", name, err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return catalogSnapshotFile{}, fmt.Errorf("catalog snapshot %s holds more than its one JSON object", name)
	}
	if err := s.check(name, now); err != nil {
		return catalogSnapshotFile{}, err
	}
	sum := sha256.Sum256(b)
	return catalogSnapshotFile{path: path, sha256: hex.EncodeToString(sum[:]), snapshot: s}, nil
}

func (s *catalogSnapshot) check(name string, now time.Time) error {
	switch {
	case s.StartedAt.IsZero():
		return fmt.Errorf("catalog snapshot %s holds no started_at", name)
	case s.StartedAt.After(now):
		return fmt.Errorf("catalog snapshot %s started at %s, in the future of %s", name, s.StartedAt.Format(time.RFC3339), now.UTC().Format(time.RFC3339))
	}
	s.StartedAt = s.StartedAt.UTC()
	s.Databases = slices.DeleteFunc(s.Databases, func(d catalogSnapshotDatabase) bool { return catalogSnapshotTemplates[d.Name] })
	seen := map[string]bool{}
	for _, d := range s.Databases {
		switch {
		case d.Name == "":
			return fmt.Errorf("catalog snapshot %s names a database with no name", name)
		case seen[d.Name]:
			return fmt.Errorf("catalog snapshot %s names database %q twice", name, d.Name)
		}
		seen[d.Name] = true
		if err := d.check(); err != nil {
			return fmt.Errorf("catalog snapshot %s: %w", name, err)
		}
	}
	return nil
}

func (d catalogSnapshotDatabase) check() error {
	if d.TotalBytes < 0 {
		return fmt.Errorf("%s holds negative total_bytes, %d", d.Name, d.TotalBytes)
	}
	switch d.State {
	case catalogStateRead:
	case catalogStateNotReadable, catalogStateMissed:
		if d.Reason == "" {
			return fmt.Errorf("%s is %s with no reason", d.Name, d.State)
		}
		for _, held := range []struct {
			what string
			n    int
		}{{"tables", len(d.Tables)}, {"indexes", len(d.Indexes)}, {"constraints", len(d.Constraints)}, {"misses", len(d.Misses)}} {
			if held.n > 0 {
				return fmt.Errorf("%s is %s and holds %s, which only a database read holds", d.Name, d.State, held.what)
			}
		}
		return nil
	default:
		return fmt.Errorf("%s's state %q is none of %s, %s and %s", d.Name, d.State, catalogStateRead, catalogStateNotReadable, catalogStateMissed)
	}
	relations := map[string]bool{}
	relation := func(schema, name string, sizes map[string]int64) error {
		key := schema + "." + name
		if relations[key] {
			return fmt.Errorf("%s names %s twice", d.Name, key)
		}
		relations[key] = true
		for what, n := range sizes {
			if n < 0 {
				return fmt.Errorf("%s's %s holds negative %s, %d", d.Name, key, what, n)
			}
		}
		return nil
	}
	for _, t := range d.Tables {
		if err := relation(t.Schema, t.Name, map[string]int64{"bytes": t.Bytes, "n_tup_ins": t.Inserts, "n_tup_upd": t.Updates, "n_tup_del": t.Deletes}); err != nil {
			return err
		}
	}
	for _, i := range d.Indexes {
		if err := relation(i.Schema, i.Name, map[string]int64{"bytes": i.Bytes}); err != nil {
			return err
		}
	}
	return nil
}

func (s catalogSnapshot) database(name string) (catalogSnapshotDatabase, bool) {
	i := slices.IndexFunc(s.Databases, func(d catalogSnapshotDatabase) bool { return d.Name == name })
	if i < 0 {
		return catalogSnapshotDatabase{}, false
	}
	return s.Databases[i], true
}

func (s catalogSnapshot) unusable() string {
	if !s.Complete {
		return "not complete"
	}
	var whys []string
	for _, d := range s.Databases {
		if d.State == catalogStateMissed {
			whys = append(whys, fmt.Sprintf("%s missed (%s)", d.Name, d.Reason))
		}
		for _, m := range d.Misses {
			whys = append(whys, fmt.Sprintf("%s could not read %s.%s (%s)", d.Name, m.Schema, m.Name, m.Reason))
		}
	}
	return strings.Join(whys, ", ")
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
		f, err := readCatalogSnapshot(filepath.Join(dir, e.Name()), now)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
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
	slices.SortStableFunc(files, func(a, b catalogSnapshotFile) int { return a.snapshot.StartedAt.Compare(b.snapshot.StartedAt) })
	var usable []catalogSnapshotFile
	var skipped []string
	for _, f := range files {
		if why := f.snapshot.unusable(); why != "" {
			skipped = append(skipped, f.name()+": "+why)
			continue
		}
		usable = append(usable, f)
	}
	note := ""
	if len(skipped) > 0 {
		note = "; skipped as not usable: " + strings.Join(skipped, "; ")
	}
	if len(usable) == 0 {
		return nil, catalogNoPair{fmt.Sprintf("%s holds no usable catalog snapshot (complete, no database missed and no relation it could not read)%s", where, note)}
	}
	newer := usable[len(usable)-1]
	for _, older := range slices.Backward(usable[:len(usable)-1]) {
		apart := newer.snapshot.StartedAt.Sub(older.snapshot.StartedAt)
		if apart > catalogPairMostApart {
			break
		}
		if apart >= catalogPairLeastApart {
			return &catalogSnapshotPair{older: older, newer: newer, skipped: skipped}, nil
		}
	}
	return nil, catalogNoPair{fmt.Sprintf("%s holds no usable catalog snapshot started %s before the newest usable one, %s%s",
		where, catalogPairWindow(), newer.name(), note)}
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
	var picked error
	for _, name := range slices.Backward(names) {
		b, err := store.get(ctx, client, tokens, strings.TrimSuffix(base, "/")+"/storage/v1/b/"+url.PathEscape(store.bucket)+"/o/"+url.PathEscape(name)+"?alt=media", name)
		if err != nil {
			return nil, nil, err
		}
		f, err := decodeCatalogSnapshot(path.Base(name), b, now)
		if err != nil {
			return nil, nil, err
		}
		files, bodies[f.name()] = append(files, f), b
		pair, err := pickCatalogPair(files, where)
		if err == nil {
			return pair, bodies, nil
		}
		picked = err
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
	s := fmt.Sprintf("newer %s, the newest usable catalog snapshot; older %s, the newest usable one started %s before it (%s)",
		p.newer.name(), p.older.name(), catalogPairWindow(), p.newer.snapshot.StartedAt.Sub(p.older.snapshot.StartedAt))
	if len(p.skipped) > 0 {
		s += "; skipped as not usable: " + strings.Join(p.skipped, "; ")
	}
	return s
}

func (p *catalogSnapshotPair) checkAge(now time.Time) error {
	for _, f := range []catalogSnapshotFile{p.older, p.newer} {
		if age := now.Sub(f.snapshot.StartedAt); age > catalogSnapshotMaxAge {
			return fmt.Errorf("catalog snapshot %s started at %s, %s before %s, more than 7 days: no pair the store holds is recent enough",
				f.name(), f.snapshot.StartedAt.Format(time.RFC3339), age.Round(time.Second), now.UTC().Format(time.RFC3339))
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
		complete := "complete"
		if !s.f.snapshot.Complete {
			complete = "not complete"
		}
		var dbs []string
		for _, d := range s.f.snapshot.Databases {
			text := d.Name + " " + d.State
			if d.Reason != "" {
				text += " (" + d.Reason + ")"
			}
			dbs = append(dbs, text)
		}
		lines = append(lines, fmt.Sprintf("%s catalog snapshot started %s, %s, sha256 %s: %s", s.role,
			s.f.snapshot.StartedAt.Format(time.RFC3339), complete, s.f.sha256, strings.Join(dbs, ", ")))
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
	out := make([]neighbourRelation, 0, len(d.Tables)+len(d.Indexes))
	for _, t := range d.Tables {
		out = append(out, neighbourRelation{Name: catalogRelationName(t.Schema, t.Name), Kind: "table", Bytes: t.Bytes})
	}
	for _, i := range d.Indexes {
		out = append(out, neighbourRelation{Name: catalogRelationName(i.Schema, i.Name), Kind: "index", Bytes: i.Bytes})
	}
	return out
}

func (t catalogSnapshotTable) counter(column string) int64 {
	switch column {
	case "n_tup_ins":
		return t.Inserts
	case "n_tup_upd":
		return t.Updates
	}
	return t.Deletes
}

func (p *catalogSnapshotPair) tableWrites(db string) (*neighbourTableWrites, string, error) {
	newer, ok := p.newer.snapshot.database(db)
	if !ok || newer.State != catalogStateRead {
		return nil, "the newer catalog snapshot does not read it: nothing divides its writes across its tables, so none runs", nil
	}
	older, ok := p.older.snapshot.database(db)
	if !ok || older.State != catalogStateRead {
		return nil, "the older catalog snapshot does not read it: nothing divides its writes across its tables, so none runs", nil
	}
	before := map[[2]string]catalogSnapshotTable{}
	for _, t := range older.Tables {
		before[[2]string{t.Schema, t.Name}] = t
	}
	tw := &neighbourTableWrites{first: p.older.snapshot.StartedAt, second: p.newer.snapshot.StartedAt, byOp: map[string]map[string]int64{}}
	for _, t := range newer.Tables {
		was := before[[2]string{t.Schema, t.Name}]
		name := catalogRelationName(t.Schema, t.Name)
		for _, w := range neighbourWriteOperations {
			switch d := t.counter(w.column) - was.counter(w.column); {
			case d < 0:
				return nil, "", fmt.Errorf("%s's %s %s fell from %d in catalog snapshot %s to %d in %s, so its statistics were reset and its share would be false",
					db, name, w.column, was.counter(w.column), p.older.name(), t.counter(w.column), p.newer.name())
			case d > 0:
				if tw.byOp[w.op] == nil {
					tw.byOp[w.op] = map[string]int64{}
				}
				tw.byOp[w.op][name] = d
			}
		}
	}
	return tw, "", nil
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
	held := map[string]catalogSnapshotTable{}
	for _, t := range d.Tables {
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
	for pending := d.Tables; len(pending) > 0; {
		var later []catalogSnapshotTable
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
