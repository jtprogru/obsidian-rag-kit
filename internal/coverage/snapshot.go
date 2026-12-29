package coverage

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	_ "github.com/mattn/go-sqlite3"
	"golang.org/x/text/unicode/norm"
)

// Build reports staging, not a second source of published paths.
type Build struct {
	Active  bool `json:"active"`
	Staged  int  `json:"staged"`
	Pending *int `json:"pending"`
}

// Vectors counts reported embedding statuses, not independent vector validation.
type Vectors struct {
	Ready int `json:"ready"`
	Known int `json:"known"`
}

// Snapshot contains only metadata from one read transaction.
type Snapshot struct {
	ID                      string
	Paths                   []string
	Modified                map[string]float64
	Build                   Build
	Failures, WithoutChunks *int
	Vectors                 *Vectors
	Settings                map[string]string
}

var (
	errChanged = errors.New("snapshot_changed")
	errRead    = errors.New("snapshot_unreadable")
	errSchema  = errors.New("unsupported_schema")
	errWAL     = errors.New("wal_unavailable")
)

func digest(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }

// ReadSnapshot retries only a changed identity or publication, never an empty substitute.
func ReadSnapshot(ctx context.Context, path string) (*Snapshot, error) {
	return readSnapshot(ctx, path, nil)
}

func readSnapshot(ctx context.Context, path string, afterRead func()) (*Snapshot, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, errRead
	}
	for range 2 {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		s, err := attempt(ctx, path, afterRead)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err != errChanged {
			return s, err
		}
	}
	return nil, errChanged
}

// SameFile lets a client verify its own descriptor without inspecting other processes.
func SameFile(open *os.File, path string) bool {
	a, err := open.Stat()
	if err != nil {
		return false
	}
	b, err := os.Lstat(path)
	return err == nil && os.SameFile(a, b)
}

// Read handles only: row iteration and transaction errors are checked separately.
func closeReader(c io.Closer) { _ = c.Close() }

func attempt(ctx context.Context, path string, afterRead func()) (*Snapshot, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil, errRead
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, errRead
	}
	defer closeReader(file)
	if !SameFile(file, path) {
		return nil, errChanged
	}
	var header [20]byte
	if _, err = file.ReadAt(header[:], 0); err != nil || string(header[:16]) != "SQLite format 3\x00" {
		return nil, errSchema
	}
	// SQLite may create sidecars even for mode=ro. Never open a WAL DB without both.
	if header[18] == 2 || header[19] == 2 {
		for _, suffix := range []string{"-wal", "-shm"} {
			st, e := os.Lstat(path + suffix)
			if e != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0444 == 0 {
				return nil, errWAL
			}
		}
	}
	// Give a short publication transaction time to release its write lock.
	busy := int64(100)
	if end, ok := ctx.Deadline(); ok {
		busy = max(0, min(busy, time.Until(end).Milliseconds()))
	}
	u := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro&_query_only=on&_busy_timeout=" + strconv.FormatInt(busy, 10)}
	db, err := sql.Open("sqlite3", u.String())
	if err != nil {
		return nil, errRead
	}
	defer closeReader(db)
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, errRead
	}
	defer closeReader(conn)
	if !SameFile(file, path) {
		return nil, errChanged
	}
	tx, err := conn.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, errRead
	}
	s, readErr := published(ctx, tx)
	err = tx.Rollback()
	if afterRead != nil {
		afterRead()
	}
	if !SameFile(file, path) {
		return nil, errChanged
	}
	if readErr != nil {
		return nil, readErr
	}
	if err != nil {
		return nil, errRead
	}
	var version string
	if err := conn.QueryRowContext(ctx, "SELECT value FROM settings WHERE key='db_version'").Scan(&version); err != nil {
		return nil, errRead
	}
	if version != s.Settings["db_version"] || !SameFile(file, path) {
		return nil, errChanged
	}
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return nil, errChanged
	}
	if len(s.Paths) == 0 && version == "0" && s.Settings["last_indexed"] == "" {
		if !s.Build.Active {
			return nil, errors.New("publication_unknown")
		}
		return s, nil
	}
	s.ID = snapshotID(opened, version)
	return s, nil
}

func snapshotID(info os.FileInfo, version string) string {
	st := info.Sys().(*syscall.Stat_t)
	return digest(fmt.Sprintf("%d:%d:%s", st.Dev, st.Ino, version))
}

// Matches checks that a reader is still looking at the same database and generation.
func (s *Snapshot) Matches(path, version string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode().IsRegular() && s.ID == snapshotID(info, version)
}

// ReadSettings reads the manifest inside the caller's publication transaction.
func ReadSettings(ctx context.Context, tx *sql.Tx) (map[string]string, error) {
	settings := map[string]string{}
	rows, err := tx.QueryContext(ctx, `SELECT key,value FROM settings WHERE key IN
	('index_schema_version','db_version','last_indexed','ignore_patterns','vault_path','chunk_tokens','context_length','embedding_model','embedding_dim','space','vault_id','vault_id_version','policy','last_checked_at','last_published_at')`)
	if err != nil {
		return nil, errSchema
	}
	defer closeReader(rows)
	for rows.Next() {
		var k string
		var v sql.NullString
		if rows.Scan(&k, &v) != nil {
			return nil, errSchema
		}
		if v.Valid || k == "vault_id_version" {
			settings[k] = v.String
		}
	}
	if rows.Err() != nil {
		return nil, errRead
	}
	return settings, nil
}

func published(ctx context.Context, tx *sql.Tx) (*Snapshot, error) {
	settings, err := ReadSettings(ctx, tx)
	if err != nil {
		return nil, err
	}
	s := &Snapshot{Settings: settings, Modified: map[string]float64{}}
	native := s.Settings["index_schema_version"] == "ork-1"
	if native {
		var id int
		if tx.QueryRowContext(ctx, "PRAGMA application_id").Scan(&id) != nil || id != 0x4f524b31 {
			return nil, errSchema
		}
	}
	if _, err := strconv.ParseUint(s.Settings["db_version"], 10, 64); err != nil || (!native && s.Settings["index_schema_version"] != "1") {
		return nil, errSchema
	}
	var rebuild, staged, failures, chunks, mtime, statuses, owner int
	err = tx.QueryRowContext(ctx, `SELECT
	 EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name='index_rebuild'),
	 EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name='index_rebuild_notes'),
	 EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name='index_failures'),
	 EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name='chunks'),
	 EXISTS(SELECT 1 FROM pragma_table_info('notes') WHERE name='mtime'),
	 EXISTS(SELECT 1 FROM pragma_table_info('chunks') WHERE name='embedding_status'),
	 EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name='index_owner')`).Scan(&rebuild, &staged, &failures, &chunks, &mtime, &statuses, &owner)
	if err != nil || rebuild != staged {
		return nil, errSchema
	}
	if rebuild == 1 {
		if tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM index_rebuild), count(*) FROM index_rebuild_notes JOIN index_rebuild USING(run_id)`).Scan(&s.Build.Active, &s.Build.Staged) != nil {
			return nil, errSchema
		}
	}
	if owner == 1 {
		var running bool
		err := tx.QueryRowContext(ctx, `SELECT queued,is_running FROM index_owner WHERE id=1 AND token IS NOT NULL AND expires_at>unixepoch('subsec')*1000`).Scan(&s.Build.Pending, &running)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, errSchema
		}
		s.Build.Active = s.Build.Active || running
	}
	// Project only policy fields. The signature may also contain raw gitignore files.
	var include, ignore, git sql.NullString
	err = tx.QueryRowContext(ctx, `SELECT json_extract(value,'$.includePatterns'), json_extract(value,'$.ignorePatterns'), json_extract(value,'$.respectGitignore') FROM settings WHERE key='ignore_state_signature' AND json_valid(value)`).Scan(&include, &ignore, &git)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, errRead
	}
	if include.Valid {
		s.Settings["include_patterns"] = include.String
	}
	if ignore.Valid {
		s.Settings["signature_ignore"] = ignore.String
	}
	if git.Valid {
		s.Settings["respect_gitignore"] = git.String
	}
	if failures == 1 {
		if tx.QueryRowContext(ctx, "SELECT count(*) FROM index_failures").Scan(&s.Failures) != nil {
			return nil, errRead
		}
	}
	if chunks == 1 {
		if tx.QueryRowContext(ctx, `SELECT count(*) FROM notes n WHERE NOT EXISTS (SELECT 1 FROM chunks c WHERE c.note_id=n.id)`).Scan(&s.WithoutChunks) != nil {
			return nil, errSchema
		}
		if native && s.Settings["space"] != "" {
			s.Vectors = &Vectors{}
			if tx.QueryRowContext(ctx, `SELECT count(vector),count(*) FROM chunks`).Scan(&s.Vectors.Ready, &s.Vectors.Known) != nil {
				return nil, errRead
			}
		} else if statuses == 1 {
			s.Vectors = &Vectors{}
			if tx.QueryRowContext(ctx, `SELECT count(*) FILTER(WHERE embedding_status='ok'),count(*) FROM chunks`).Scan(&s.Vectors.Ready, &s.Vectors.Known) != nil {
				return nil, errRead
			}
		}
	}
	query := "SELECT path, NULL FROM notes"
	if mtime == 1 {
		query = "SELECT path, mtime FROM notes"
	}
	rows, err := tx.QueryContext(ctx, query)
	if err != nil {
		return nil, errSchema
	}
	defer closeReader(rows)
	for rows.Next() {
		var name string
		var ms sql.NullFloat64
		if rows.Scan(&name, &ms) != nil {
			return nil, errRead
		}
		s.Paths = append(s.Paths, name)
		if ms.Valid && ms.Float64 > 0 && !math.IsInf(ms.Float64, 0) {
			s.Modified[norm.NFC.String(name)] = ms.Float64
		}
	}
	if rows.Err() != nil {
		return nil, errRead
	}
	return s, nil
}
