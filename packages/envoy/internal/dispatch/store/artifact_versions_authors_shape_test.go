package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const authorsShapeMigrationSuffix = "_artifact_versions_authors_shape.up.sql"

const authorsGuardRefusal = "artifact_versions.authors does not decode into []model.Actor"

type authorsShapeVerdict int

const (
	authorsStored authorsShapeVerdict = iota
	authorsRefusedByTheGuard
	authorsRefusedByGo
)

type authorsShapeRow struct {
	name    string
	value   string
	verdict authorsShapeVerdict
}

type actorLevel struct {
	typ reflect.Type
	key string
}

var actorLevels = []actorLevel{
	{reflect.TypeFor[model.Actor](), ""},
	{reflect.TypeFor[model.ActorOrigin](), "origin"},
	{reflect.TypeFor[model.ActorAct](), "act"},
}

type actorField struct {
	level actorLevel
	name  string
	typ   reflect.Type
}

func (f actorField) String() string {
	if f.level.key == "" {
		return f.name
	}
	return f.level.key + "." + f.name
}

func actorFields(t *testing.T) []actorField {
	t.Helper()
	var fields []actorField
	for _, level := range actorLevels {
		for index := range level.typ.NumField() {
			field := level.typ.Field(index)
			name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
			if name == "-" {
				continue
			}
			if name == "" {
				t.Fatalf("%s.%s has no JSON name, so the guard's closed set of keys cannot name it", level.typ, field.Name)
			}
			fields = append(fields, actorField{level: level, name: name, typ: field.Type})
		}
	}
	return fields
}

func wrongJSONTypes(t *testing.T, field actorField) map[string]any {
	t.Helper()
	typ := field.typ
	if typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	switch {
	case typ.Kind() == reflect.String:
		return map[string]any{"a number": 1, "a boolean": true, "an object": map[string]any{}, "an array": []any{}}
	case typ.Kind() == reflect.Bool:
		return map[string]any{"a string": "yes", "a number": 1, "an object": map[string]any{}, "an array": []any{}}
	case typ.Kind() == reflect.Struct:
		return map[string]any{"a string": "x", "a number": 1, "a boolean": true, "an array": []any{}}
	case typ.Kind() == reflect.Slice && typ.Elem().Kind() == reflect.String:
		return map[string]any{"a string": "x", "a number": 1, "a boolean": true, "an object": map[string]any{}}
	}
	t.Fatalf("no JSON type is known that %s, of Go type %s, does not decode from", field, field.typ)
	return nil
}

func rightJSONValue(t *testing.T, field actorField) any {
	t.Helper()
	typ := field.typ
	if typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	switch {
	case typ.Kind() == reflect.String:
		return "x"
	case typ.Kind() == reflect.Bool:
		return true
	case typ.Kind() == reflect.Struct:
		return map[string]any{}
	case typ.Kind() == reflect.Slice && typ.Elem().Kind() == reflect.String:
		return []any{"x"}
	}
	t.Fatalf("no JSON value is known that %s, of Go type %s, decodes from", field, field.typ)
	return nil
}

func actorElement(t *testing.T, level actorLevel, drop, key string, value any) string {
	t.Helper()
	element := map[string]any{"kind": "user", "id": "alice"}
	holder := element
	if level.key != "" {
		holder = map[string]any{}
		element[level.key] = holder
	}
	if drop != "" {
		delete(holder, drop)
	}
	holder[key] = value
	encoded, err := json.Marshal([]any{element})
	if err != nil {
		t.Fatalf("encode an element with %s set: %v", key, err)
	}
	return string(encoded)
}

func fullActor(t *testing.T) model.Actor {
	t.Helper()
	var actor model.Actor
	fillFields(t, reflect.ValueOf(&actor).Elem())
	return actor
}

func fillFields(t *testing.T, value reflect.Value) {
	t.Helper()
	for index := range value.NumField() {
		field := value.Type().Field(index)
		if name, _, _ := strings.Cut(field.Tag.Get("json"), ","); name == "-" {
			continue
		}
		fillValue(t, value.Field(index), value.Type().String()+"."+field.Name)
	}
}

func fillValue(t *testing.T, value reflect.Value, name string) {
	t.Helper()
	switch value.Kind() {
	case reflect.String:
		value.SetString(name)
	case reflect.Bool:
		value.SetBool(true)
	case reflect.Pointer:
		value.Set(reflect.New(value.Type().Elem()))
		fillValue(t, value.Elem(), name)
	case reflect.Struct:
		fillFields(t, value)
	case reflect.Slice:
		if value.Type().Elem().Kind() != reflect.String {
			t.Fatalf("%s is a slice of %s, which the full actor has no value for", name, value.Type().Elem())
		}
		value.Set(reflect.ValueOf([]string{name}))
	default:
		t.Fatalf("%s is of Go type %s, which the full actor has no value for", name, value.Type())
	}
}

func authorsShapeRows(t *testing.T) []authorsShapeRow {
	t.Helper()
	top := actorLevels[0]
	rows := []authorsShapeRow{
		{"a JSON string", `"alice"`, authorsRefusedByGo},
		{"a number", `1`, authorsRefusedByGo},
		{"an object", `{"kind":"user","id":"alice"}`, authorsRefusedByGo},
		{"an array that holds a number", `[1]`, authorsRefusedByGo},
		{"an act whose scopes holds a number", actorElement(t, actorLevels[2], "", "scopes", []any{1}), authorsRefusedByGo},
		{"an array that holds JSON null", `[null]`, authorsRefusedByTheGuard},
		{"an unknown key at the top level", actorElement(t, top, "", "unknown", "x"), authorsRefusedByTheGuard},
		{"an unknown key inside origin", actorElement(t, actorLevels[1], "", "unknown", "x"), authorsRefusedByTheGuard},
		{"an unknown key inside act", actorElement(t, actorLevels[2], "", "unknown", "x"), authorsRefusedByTheGuard},
		{"the empty array", `[]`, authorsStored},
		{"JSON null", `null`, authorsStored},
		{"an act whose scopes holds JSON null", actorElement(t, actorLevels[2], "", "scopes", []any{nil}), authorsStored},
	}
	full, err := json.Marshal([]model.Actor{fullActor(t)})
	if err != nil {
		t.Fatalf("encode the full actor: %v", err)
	}
	rows = append(rows, authorsShapeRow{"an actor with every field set", string(full), authorsStored})
	for _, field := range actorFields(t) {
		for typeName, wrong := range wrongJSONTypes(t, field) {
			rows = append(rows, authorsShapeRow{
				fmt.Sprintf("%s holding %s", field, typeName), actorElement(t, field.level, "", field.name, wrong), authorsRefusedByGo,
			})
		}
		right := rightJSONValue(t, field)
		spellings := map[string]string{"in upper case": strings.ToUpper(field.name)}
		if strings.Contains(field.name, "s") {
			spellings["with U+017F for s"] = strings.ReplaceAll(field.name, "s", "\u017f")
		}
		if strings.Contains(field.name, "k") {
			spellings["with U+212A for k"] = strings.ReplaceAll(field.name, "k", "\u212a")
		}
		for spelling, key := range spellings {
			rows = append(rows, authorsShapeRow{
				fmt.Sprintf("%s named %s", field, spelling), actorElement(t, field.level, field.name, key, right), authorsRefusedByTheGuard,
			})
		}
		rows = append(rows, authorsShapeRow{
			fmt.Sprintf("%s set to JSON null", field), actorElement(t, field.level, "", field.name, nil), authorsStored,
		})
	}
	return rows
}

type authorsWrite struct {
	name    string
	replica bool
	update  bool
}

var authorsWrites = []authorsWrite{
	{"an insert", false, false},
	{"an update", false, true},
	{"an insert under session_replication_role replica", true, false},
	{"an update under session_replication_role replica", true, true},
}

type authorsArtifact struct {
	db      *store.Store
	id      string
	version string
	numbers int
}

func newAuthorsArtifact(t *testing.T, db *store.Store, project string) *authorsArtifact {
	t.Helper()
	ctx := context.Background()
	if _, err := db.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ($1, $1, 'alice')`, project); err != nil {
		t.Fatalf("seed project %s: %v", project, err)
	}
	artifact := &authorsArtifact{db: db, numbers: 1}
	if err := db.Pool.QueryRow(ctx, `
		insert into artifacts (project_key, slug, name, kind, created_by)
		values ($1, 'credits-md', 'credits.md', 'doc', '{"kind":"user","id":"alice"}')
		returning id::text
	`, project).Scan(&artifact.id); err != nil {
		t.Fatalf("seed the document: %v", err)
	}
	if err := db.Pool.QueryRow(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1, 1, 'The first version.', '[]') returning id::text
	`, artifact.id).Scan(&artifact.version); err != nil {
		t.Fatalf("seed the document's first version: %v", err)
	}
	return artifact
}

func (a *authorsArtifact) write(write authorsWrite, value string) error {
	ctx := context.Background()
	tx, err := a.db.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin the write: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if write.replica {
		if _, err := tx.Exec(ctx, `select set_config('session_replication_role', 'replica', true)`); err != nil {
			return fmt.Errorf("set session_replication_role: %w", err)
		}
	}
	if write.update {
		_, err = tx.Exec(ctx, `update artifact_versions set authors = $2::jsonb where id = $1::uuid`, a.version, value)
	} else {
		a.numbers++
		_, err = tx.Exec(ctx, `
			insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, $2, 'A later version.', $3::jsonb)
		`, a.id, a.numbers, value)
	}
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func isAuthorsGuardRefusal(err error) bool {
	var refusal *pgconn.PgError
	return errors.As(err, &refusal) && refusal.Code == pgerrcode.CheckViolation && strings.HasPrefix(refusal.Message, authorsGuardRefusal)
}

// Deriving cases from model.Actor keeps new fields from silently bypassing the guard's coverage.
func TestABrokenCreditListCannotBeWritten(t *testing.T) {
	t.Parallel()
	rows := authorsShapeRows(t)
	db := store.OpenMigratedTestStoreForTest(t, store.LatestMigrationVersionForTest())
	artifact := newAuthorsArtifact(t, db, "CRED")
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			var actors []model.Actor
			decoded := json.Unmarshal([]byte(row.value), &actors)
			switch {
			case row.verdict == authorsRefusedByGo && decoded == nil:
				t.Errorf("json.Unmarshal into []model.Actor decodes %s, want a refusal", row.value)
			case row.verdict != authorsRefusedByGo && decoded != nil:
				t.Errorf("json.Unmarshal into []model.Actor refuses %s: %v, want it decoded", row.value, decoded)
			}
			for _, write := range authorsWrites {
				err := artifact.write(write, row.value)
				switch {
				case row.verdict == authorsStored && err != nil:
					t.Errorf("%s of %s was refused: %v, want it stored", write.name, row.value, err)
				case row.verdict != authorsStored && err == nil:
					t.Errorf("%s of %s was stored, want the guard's refusal", write.name, row.value)
				case row.verdict != authorsStored && !isAuthorsGuardRefusal(err):
					t.Errorf("%s of %s was refused by %v, want the guard's refusal (%s)", write.name, row.value, err, authorsGuardRefusal)
				}
			}
		})
	}

	t.Run("a refused value stored before the guard fails the read of the stored versions", func(t *testing.T) {
		migrations, err := store.EmbeddedMigrations()
		if err != nil {
			t.Fatalf("load the embedded migrations: %v", err)
		}
		shape, before := 0, 0
		for _, migration := range migrations {
			if strings.HasSuffix(migration.Name, authorsShapeMigrationSuffix) {
				shape = migration.Version
				break
			}
			before = migration.Version
		}
		if shape == 0 {
			t.Fatalf("no embedded migration's name ends in %s", authorsShapeMigrationSuffix)
		}
		old := store.OpenMigratedTestStoreForTest(t, before)
		stored := newAuthorsArtifact(t, old, "OLDC")
		const refused = `"alice"`
		if _, err := old.Pool.Exec(context.Background(), `update artifact_versions set authors = $2::jsonb where id = $1::uuid`, stored.version, refused); err != nil {
			t.Fatalf("store %s as the authors of version %s before the guard: %v", refused, stored.version, err)
		}
		err = old.Migrate(context.Background())
		if err == nil {
			t.Fatalf("the migrations above %d applied over version %s, whose authors %s no reader decodes", before, stored.version, refused)
		}
		var failed string
		for _, migration := range migrations {
			if migration.Version > shape && strings.Contains(err.Error(), migration.Name) {
				failed = migration.Name
			}
		}
		if failed == "" {
			t.Errorf("the migrations above %d failed on %v, which names no migration after the guard's (%d)", before, err, shape)
		}
		if !strings.Contains(err.Error(), stored.version) && !strings.Contains(err.Error(), stored.id) {
			t.Errorf("the migrations above %d failed on %v, which names neither version %s nor its document %s", before, err, stored.version, stored.id)
		}
	})
}
