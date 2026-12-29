// Package fixture builds synthetic databases for tests, never for the monitor.
package fixture

import (
	"database/sql"
	"path/filepath"
	"testing"

	_ "github.com/mattn/go-sqlite3"
)

// Schema is the subset of OHS 0.17.11 used by the adapter.
const Schema = `CREATE TABLE settings(key TEXT PRIMARY KEY,value TEXT);
INSERT INTO settings VALUES('index_schema_version','1'),('db_version','1');
CREATE TABLE notes(id INTEGER PRIMARY KEY,path TEXT UNIQUE,mtime REAL);
CREATE TABLE chunks(id INTEGER PRIMARY KEY,note_id INTEGER,embedding_status TEXT);
CREATE INDEX chunks_note ON chunks(note_id);
CREATE TABLE index_failures(path TEXT);
CREATE TABLE index_owner(id INTEGER PRIMARY KEY, token TEXT, expires_at INTEGER, queued INTEGER, is_running INTEGER);
INSERT INTO index_owner VALUES(1,'synthetic',4102444800000,0,0);
CREATE TABLE index_rebuild(run_id TEXT PRIMARY KEY);
CREATE TABLE index_rebuild_notes(run_id TEXT,path TEXT);`

// DB creates an isolated database and returns the writer and its path.
func DB(t *testing.T, names ...string) (*sql.DB, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "index #1.sqlite")
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	Exec(t, db, Schema)
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		if _, err = tx.Exec("INSERT INTO notes(path,mtime) VALUES(?,4102444800000)", name); err != nil {
			t.Fatal(err)
		}
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	Exec(t, db, "INSERT INTO chunks(note_id,embedding_status) SELECT id,'ok' FROM notes")
	return db, path
}

// Exec fails the test if a fixture mutation failed.
func Exec(t *testing.T, db *sql.DB, query string) {
	t.Helper()
	if _, err := db.Exec(query); err != nil {
		t.Fatal(err)
	}
}
