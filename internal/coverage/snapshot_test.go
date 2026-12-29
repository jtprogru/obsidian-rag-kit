package coverage

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/jtprogru/obsidian-rag-kit/internal/fixture"
)

func contents(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestSnapshotWAL(t *testing.T) {
	db, path := fixture.DB(t, "original.md")
	fixture.Exec(t, db, `PRAGMA journal_mode=WAL; PRAGMA wal_autocheckpoint=0; INSERT INTO notes(path) VALUES('committed.md')`)
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec("INSERT INTO notes(path) VALUES('uncommitted.md')"); err != nil {
		t.Fatal(err)
	}
	before, wal := contents(t, path), contents(t, path+"-wal")
	s, err := ReadSnapshot(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(s.Paths)
	if !slices.Equal(s.Paths, []string{"committed.md", "original.md"}) || len(wal) == 0 || !bytes.Equal(before, contents(t, path)) || !bytes.Equal(wal, contents(t, path+"-wal")) {
		t.Fatal("wrong snapshot or monitor mutated DB/WAL")
	}
	if err = tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	if s, err := ReadSnapshot(t.Context(), path); err != errWAL || s != nil {
		t.Fatalf("missing WAL: %v", err)
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if _, err = os.Stat(path + suffix); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("monitor created sidecars")
		}
	}
}

func TestPublishedDuringBuild(t *testing.T) {
	db, path := fixture.DB(t)
	fixture.Exec(t, db, `UPDATE settings SET value='0' WHERE key='db_version'; INSERT INTO index_rebuild VALUES('r'); INSERT INTO index_rebuild_notes VALUES('r','new.md')`)
	s, err := ReadSnapshot(t.Context(), path)
	if err != nil || s.ID != "" || !s.Build.Active || s.Build.Staged != 1 || len(s.Paths) != 0 {
		t.Fatalf("first: %+v %v", s, err)
	}
	fixture.Exec(t, db, `INSERT INTO notes(path) VALUES('old.md'); UPDATE settings SET value='1' WHERE key='db_version'`)
	old, err := ReadSnapshot(t.Context(), path)
	if err != nil || !old.Build.Active || !slices.Equal(old.Paths, []string{"old.md"}) {
		t.Fatalf("old: %+v %v", old, err)
	}
	fixture.Exec(t, db, `DELETE FROM index_rebuild; UPDATE notes SET path='new.md'; UPDATE settings SET value='2' WHERE key='db_version'`)
	next, err := ReadSnapshot(t.Context(), path)
	if err != nil || next.ID == old.ID || next.Build.Active || !slices.Equal(next.Paths, []string{"new.md"}) {
		t.Fatalf("new: %+v %v", next, err)
	}
}

func TestReplacedSnapshot(t *testing.T) {
	for _, n := range []int{1, 2} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			a, path := fixture.DB(t, "a.md")
			if err := a.Close(); err != nil {
				t.Fatal(err)
			}
			client, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer closeReader(client)
			reads := 0
			s, err := readSnapshot(t.Context(), path, func() {
				reads++
				if reads > n {
					return
				}
				b, other := fixture.DB(t, fmt.Sprintf("b%d.md", reads))
				fixture.Exec(t, b, fmt.Sprintf("UPDATE settings SET value='%d' WHERE key='db_version'", reads+1))
				if err := b.Close(); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(other, path); err != nil {
					t.Fatal(err)
				}
			})
			if reads != 2 || SameFile(client, path) {
				t.Fatalf("wrong attempts or stale client accepted: %d", reads)
			}
			if n == 1 && (err != nil || !slices.Equal(s.Paths, []string{"b1.md"})) {
				t.Fatalf("retry: %+v %v", s, err)
			}
			if n == 2 && (s != nil || err != errChanged) {
				t.Fatal("second change must stop")
			}
		})
	}
}

func TestSnapshotErrors(t *testing.T) {
	path := filepath.Join(t.TempDir(), "absent.db")
	if s, err := ReadSnapshot(t.Context(), path); s != nil || err == nil {
		t.Fatal("missing file accepted")
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("file created")
	}
	db, path := fixture.DB(t, "old.md")
	ctx, cancel := context.WithTimeout(t.Context(), 0)
	defer cancel()
	if s, err := ReadSnapshot(ctx, path); s != nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("timeout ignored")
	}
	fixture.Exec(t, db, "UPDATE settings SET value='2' WHERE key='index_schema_version'")
	if s, err := ReadSnapshot(t.Context(), path); s != nil || err != errSchema {
		t.Fatal("schema accepted")
	}
}

func TestSnapshotOptionalFields(t *testing.T) {
	db, path := fixture.DB(t, "a.md")
	fixture.Exec(t, db, `DROP TABLE chunks; DROP TABLE index_failures; ALTER TABLE notes DROP COLUMN mtime`)
	s, err := ReadSnapshot(t.Context(), path)
	if err != nil || s.Vectors != nil || s.Failures != nil || s.WithoutChunks != nil || len(s.Modified) != 0 {
		t.Fatalf("optional: %+v %v", s, err)
	}
}
