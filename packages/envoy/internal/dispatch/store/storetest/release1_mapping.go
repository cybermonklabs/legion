package storetest

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	release1MappingSum           = "61af687b98f6004f53d85813ba089ab73945fde1001e79998985edc2e8c6912f"
	release1MappingArmVersion    = 20261224170109
	release1BacklinkMarksVersion = 20261224170103
)

//go:embed testdata/release1-mapping/release1-mapping-migrations-b67f8769.tar.gz
var release1MappingArchive []byte

var release1MappingMigrations = sync.OnceValues(func() (fs.FS, error) {
	sum := sha256.Sum256(release1MappingArchive)
	if got := hex.EncodeToString(sum[:]); got != release1MappingSum {
		return nil, fmt.Errorf("release 1's mapping archive has sha256 %s, want %s", got, release1MappingSum)
	}
	unzipped, err := gzip.NewReader(bytes.NewReader(release1MappingArchive))
	if err != nil {
		return nil, fmt.Errorf("unzip release 1's mapping archive: %w", err)
	}
	set := fstest.MapFS{}
	for files := tar.NewReader(unzipped); ; {
		header, err := files.Next()
		if errors.Is(err, io.EOF) {
			return set, nil
		}
		if err != nil {
			return nil, fmt.Errorf("read release 1's mapping archive: %w", err)
		}
		if header.Typeflag != tar.TypeReg {
			continue
		}
		text, err := io.ReadAll(files)
		if err != nil {
			return nil, fmt.Errorf("read %s of release 1's mapping archive: %w", header.Name, err)
		}
		set[path.Base(header.Name)] = &fstest.MapFile{Data: text}
	}
})

func installRelease1Mapping(ctx context.Context, database *store.Store) error {
	set, err := release1MappingMigrations()
	if err != nil {
		return err
	}
	migrations, err := pgmigrate.LoadBuilt(set, ".")
	if err != nil {
		return err
	}
	var versions []int
	for _, migration := range migrations {
		if migration.Version != release1MappingArmVersion && migration.Version != release1BacklinkMarksVersion {
			versions = append(versions, migration.Version)
		}
	}
	_, err = database.MigrateVersions(ctx, set, versions)
	return err
}

// OpenRelease1Mapping is Open with release 1's mapping schema installed and not armed: this build's
// attempt writes stay as they are on its own schema until ArmRelease1Mapping.
func OpenRelease1Mapping(t testing.TB) *store.Store {
	t.Helper()
	return OpenFilled(t, Filled{Key: "release 1's mapping migrations before their arm", Fill: installRelease1Mapping})
}

// InstallRelease1Mapping brings database, which already holds this build's rows, to the schema that
// OpenRelease1Mapping opens on, as release 1's migrate run does while this build serves.
func InstallRelease1Mapping(t testing.TB, database *store.Store) {
	t.Helper()
	if err := installRelease1Mapping(testwait.Context(t), database); err != nil {
		t.Fatalf("install release 1's mapping migrations: %v", err)
	}
}

// ArmRelease1Mapping runs the migration that makes the mapping active: from its commit each attempt
// write reserves its pair, and release 1's triggers carry each side's writes to the other.
func ArmRelease1Mapping(t testing.TB, database *store.Store) {
	t.Helper()
	set, err := release1MappingMigrations()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.MigrateVersions(testwait.Context(t), set, []int{release1MappingArmVersion}); err != nil {
		t.Fatalf("run release 1's arm migration: %v", err)
	}
}

// CarryRelease1Posts copies each post of posts to its other side and numbers its comment attempts,
// in one transaction, as release 1's copy pass does. The mapping has to be armed.
func CarryRelease1Posts(t testing.TB, database *store.Store, posts ...string) {
	t.Helper()
	ctx := testwait.Context(t)
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		active, err := store.EnterPostAttemptWrite(ctx, tx, posts)
		if err != nil {
			return fmt.Errorf("enter the copy's transaction: %w", err)
		}
		if !active {
			return errors.New("the mapping is not armed")
		}
		var mirroring string
		if err := tx.QueryRow(ctx, `select public.mirror_enter()`).Scan(&mirroring); err != nil {
			return err
		}
		for _, post := range posts {
			if _, err := tx.Exec(ctx, `select public.mirror_carry_message($1)`, post); err != nil {
				return fmt.Errorf("carry %s: %w", post, err)
			}
			if _, err := tx.Exec(ctx, `
				select public.assign_comment_attempt_alias(comment_id, target, attempt)
				from (select comment_id, target, attempt from comment_deliveries
				      where comment_id = $1 and post_attempt is null
				      order by target, attempt offset 0) unassigned
			`, post); err != nil {
				return fmt.Errorf("number the attempts of %s: %w", post, err)
			}
		}
		_, err = tx.Exec(ctx, `select public.mirror_leave($1)`, mirroring)
		return err
	}); err != nil {
		t.Fatalf("carry %v as release 1 does: %v", posts, err)
	}
}
