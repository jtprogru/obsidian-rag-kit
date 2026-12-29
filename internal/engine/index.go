// Package engine owns a private SQLite index. Reading never starts a writer.
package engine

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"errors"
	"io"
	"maps"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jtprogru/obsidian-rag-kit/internal/coverage"
	"github.com/jtprogru/obsidian-rag-kit/internal/embedding"
	"golang.org/x/text/unicode/norm"
)

const (
	ErrPolicy  coverage.ManifestError = "policy_mismatch"
	ErrSpace   coverage.ManifestError = "embedding_mismatch"
	ErrChanged coverage.ManifestError = "snapshot_changed"
)

var (
	ErrStorage = errors.New("нужен собственный индекс в приватном каталоге вне vault")
	ErrBusy    = errors.New("каталог индекса уже занят писателем")
	ErrVectors = errors.New("некорректные векторы в индексе")
	ErrNoModel = errors.New("для этого режима нужна модель в профиле")
	ErrScan    = errors.New("изменился или недоступен состав хранилища")
	ErrFTS     = errors.New("SQLite без FTS5: пересоберите через make build")
)

const schema = `
PRAGMA application_id=0x4f524b31;
CREATE TABLE settings(key TEXT PRIMARY KEY,value TEXT NOT NULL);
INSERT INTO settings VALUES ('index_schema_version','ork-1'),('db_version','0');
CREATE TABLE notes(id INTEGER PRIMARY KEY,path TEXT UNIQUE NOT NULL,mtime REAL NOT NULL,hash BLOB NOT NULL,status TEXT NOT NULL);
CREATE TABLE chunks(id INTEGER PRIMARY KEY,note_id INTEGER NOT NULL REFERENCES notes ON DELETE CASCADE,section TEXT NOT NULL,vector BLOB);
CREATE INDEX by_note ON chunks(note_id);
CREATE VIRTUAL TABLE terms USING fts5(title,aliases,body,tokenize='unicode61 remove_diacritics 0');
CREATE TRIGGER forget_chunk AFTER DELETE ON chunks BEGIN DELETE FROM terms WHERE rowid=old.id; END;
CREATE TABLE links(note_id INTEGER NOT NULL REFERENCES notes ON DELETE CASCADE,target TEXT NOT NULL,kind TEXT NOT NULL,PRIMARY KEY(note_id,target,kind));`

type Stats struct {
	Generation int `json:"generation"`
	Documents  int `json:"documents"`
	Updated    int `json:"updated"`
	Removed    int `json:"removed"`
	Chunks     int `json:"chunks"`
	Vectors    int `json:"vectors"`
}

func space(c coverage.Config) string {
	if c.Embedding == nil {
		return ""
	}
	return c.Embedding.Fingerprint()
}

func private(info os.FileInfo) bool {
	return info.Mode().Perm()&0077 == 0 && info.Sys().(*syscall.Stat_t).Uid == uint32(os.Geteuid())
}

// Resolve the existing parent before creating even a directory. Check ancestors by inode on case-insensitive volumes.
func location(c coverage.Config, write bool) (string, error) {
	if c.Engine != "native" {
		return "", ErrStorage
	}
	file, err := filepath.Abs(c.Database)
	if err != nil {
		return "", ErrStorage
	}
	v, err := os.Stat(c.Vault)
	if err != nil || !v.IsDir() {
		return "", ErrStorage
	}
	dir := filepath.Dir(file)
	parent, err := filepath.EvalSymlinks(filepath.Dir(dir))
	if err != nil {
		return "", ErrStorage
	}
	dir = filepath.Join(parent, filepath.Base(dir))
	for p := parent; ; p = filepath.Dir(p) {
		info, e := os.Stat(p)
		if e != nil || os.SameFile(info, v) {
			return "", ErrStorage
		}
		if p == filepath.Dir(p) {
			break
		}
	}
	if write {
		if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return "", ErrStorage
		}
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || os.SameFile(info, v) || !private(info) {
		return "", ErrStorage
	}
	return filepath.Join(dir, filepath.Base(file)), nil
}

func closeHandle(c io.Closer) { _ = c.Close() }

func open(ctx context.Context, file string, write bool) (*sql.DB, error) {
	mode := "ro&_query_only=on"
	if write {
		mode = "rw&_foreign_keys=on"
	}
	u := url.URL{Scheme: "file", Path: file, RawQuery: "mode=" + mode + "&_busy_timeout=1000"}
	db, err := sql.Open("sqlite3", u.String())
	if err != nil {
		return nil, ErrStorage
	}
	db.SetMaxOpenConns(1)
	var ok bool
	if db.QueryRowContext(ctx, "SELECT sqlite_compileoption_used('ENABLE_FTS5')").Scan(&ok) != nil {
		closeHandle(db)
		return nil, ErrStorage
	}
	if !ok {
		closeHandle(db)
		return nil, ErrFTS
	}
	return db, nil
}

func verified(file string) bool {
	info, err := os.Lstat(file)
	if err != nil || !info.Mode().IsRegular() || !private(info) || info.Sys().(*syscall.Stat_t).Nlink != 1 {
		return false
	}
	f, err := os.Open(file)
	if err != nil {
		return false
	}
	defer closeHandle(f)
	var id [4]byte
	_, err = f.ReadAt(id[:], 68)
	return err == nil && string(id[:]) == "ORK1" && coverage.SameFile(f, file)
}

type manifest struct {
	generation    int
	space, policy string
}

func readManifest(ctx context.Context, tx *sql.Tx, c coverage.Config) (manifest, error) {
	s, err := coverage.ReadSettings(ctx, tx)
	if err != nil {
		return manifest{}, ErrStorage
	}
	generation, err := strconv.Atoi(s["db_version"])
	if err != nil || generation < 1 || s["index_schema_version"] != "ork-1" {
		return manifest{}, coverage.ErrManifest
	}
	if err := c.CheckVault(s); err != nil {
		return manifest{}, err
	}
	return manifest{generation, s["space"], s["policy"]}, nil
}

// Write holds one directory lock across the initial scan and every optional polling cycle.
func Write(ctx context.Context, c coverage.Config, rebuild, watch bool, emit func(Stats) error) error {
	file, err := location(c, true)
	if err != nil {
		return err
	}
	lock, err := os.Open(filepath.Dir(file))
	if err != nil {
		return ErrStorage
	}
	defer closeHandle(lock)
	if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return ErrBusy
	}
	for {
		if !coverage.SameFile(lock, filepath.Dir(file)) {
			return ErrStorage
		}
		stats, err := publish(ctx, c, file, rebuild)
		if err != nil {
			return err
		}
		if err = emit(stats); err != nil {
			return err
		}
		if !watch {
			return nil
		}
		rebuild = false
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(c.SyncInterval):
		}
	}
}

func publish(ctx context.Context, c coverage.Config, file string, rebuild bool) (Stats, error) {
	var stats Stats
	root, err := os.OpenRoot(c.Vault)
	if err != nil {
		return stats, ErrScan
	}
	defer closeHandle(root)
	id, err := c.VaultID()
	if err != nil {
		return stats, err
	}
	inv, err := coverage.Scan(ctx, c)
	if err != nil {
		return stats, ErrScan
	}
	_, err = os.Lstat(file)
	fresh := errors.Is(err, os.ErrNotExist)
	if fresh && !rebuild {
		return stats, ErrStorage
	}
	if !fresh && !verified(file) {
		return stats, ErrStorage
	}
	// Keep an interrupted first build invisible. Link publishes without replacing any existing file.
	destination := file
	if fresh {
		f, e := os.CreateTemp(filepath.Dir(file), ".ork-build-*")
		if e != nil {
			return stats, ErrStorage
		}
		file = f.Name()
		defer func() { _ = os.Remove(file) }()
		if f.Close() != nil {
			return stats, ErrStorage
		}
	}
	info, err := os.Lstat(file)
	if err != nil {
		return stats, ErrStorage
	}
	db, err := open(ctx, file, true)
	if err != nil {
		return stats, err
	}
	defer closeHandle(db)
	if _, err = db.ExecContext(ctx, `PRAGMA cache_spill=off; PRAGMA temp_store=MEMORY`); err != nil {
		return stats, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return stats, err
	}
	defer func() { _ = tx.Rollback() }()
	policy := policyHash(c)
	key := space(c)
	if fresh {
		if _, err = tx.ExecContext(ctx, schema); err != nil {
			return stats, err
		}
	} else {
		m, err := readManifest(ctx, tx, c)
		if err != nil {
			return stats, err
		}
		if !rebuild && m.policy != policy {
			return stats, ErrPolicy
		}
		if !rebuild && m.space != key {
			return stats, ErrSpace
		}
		stats.Generation = m.generation
	}
	// Never send notes from a root swapped between the walk and the manifest check.
	pinned, err := root.Stat(".")
	if err != nil {
		return stats, ErrScan
	}
	current, err := os.Stat(c.Vault)
	if err != nil || !os.SameFile(pinned, current) {
		return stats, coverage.ErrVaultMismatch
	}
	var client *embedding.Client
	if c.Embedding != nil {
		client, err = embedding.New(ctx, *c.Embedding, c.Timeout)
		if err != nil {
			return stats, err
		}
	}
	changed, err := writeNotes(ctx, tx, root, inv, client, rebuild, &stats)
	if err != nil {
		return stats, err
	}
	stats.Documents = len(inv.Expected)
	if err = tx.QueryRowContext(ctx, `SELECT count(*),count(vector) FROM chunks`).Scan(&stats.Chunks, &stats.Vectors); err != nil {
		return stats, err
	}
	if changed && client != nil {
		if err = client.Verify(ctx); err != nil {
			return stats, err
		}
	}
	after, err := coverage.Scan(ctx, c)
	if err != nil || !slices.Equal(inv.Expected, after.Expected) || !maps.Equal(inv.Modified, after.Modified) {
		return stats, ErrScan
	}
	now, err := c.VaultID()
	if err != nil {
		return stats, err
	}
	if now != id {
		return stats, coverage.ErrVaultMismatch
	}
	if fi, e := os.Lstat(file); e != nil || !os.SameFile(info, fi) {
		return stats, ErrStorage
	}
	checked := time.Now().UTC().Format(time.RFC3339Nano)
	settings := map[string]string{"last_checked_at": checked}
	if changed {
		stats.Generation++
		settings["last_published_at"] = checked
		settings["db_version"] = strconv.Itoa(stats.Generation)
		settings["vault_id"] = id
		if coverage.VaultIDVersion != "" {
			settings["vault_id_version"] = coverage.VaultIDVersion
		}
		settings["policy"], settings["space"] = policy, key
	}
	for k, v := range settings {
		if _, err = tx.ExecContext(ctx, `INSERT OR REPLACE INTO settings VALUES(?,?)`, k, v); err != nil {
			return stats, err
		}
	}
	if err = tx.Commit(); err != nil {
		return stats, err
	}
	if fresh {
		if db.Close() != nil || os.Link(file, destination) != nil {
			return stats, ErrStorage
		}
		if os.Remove(file) != nil {
			return stats, ErrStorage
		}
	}
	return stats, nil
}

func writeNotes(ctx context.Context, tx *sql.Tx, root *os.Root, inv *coverage.Inventory, client *embedding.Client, rebuild bool, stats *Stats) (bool, error) {
	changed := rebuild
	type previous struct {
		hash  string
		mtime float64
	}
	old := make(map[string]previous)
	rows, err := tx.QueryContext(ctx, "SELECT path,hash,mtime FROM notes")
	if err != nil {
		return false, err
	}
	defer closeHandle(rows)
	for rows.Next() {
		var name string
		var p previous
		if err := rows.Scan(&name, &p.hash, &p.mtime); err != nil {
			return false, err
		}
		old[name] = p
	}
	if err = rows.Err(); err != nil {
		return false, err
	}
	for _, name := range inv.Expected {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		data, err := readNote(root, name)
		if err != nil {
			return false, err
		}
		hash := sha256.Sum256(data)
		mtime := inv.Modified[norm.NFC.String(name)]
		prev, exists := old[name]
		delete(old, name)
		if !rebuild && exists && prev.hash == string(hash[:]) {
			if prev.mtime != mtime {
				changed = true
				if _, err = tx.ExecContext(ctx, "UPDATE notes SET mtime=? WHERE path=?", mtime, name); err != nil {
					return false, err
				}
			}
			continue
		}
		if exists {
			if _, err = tx.ExecContext(ctx, "DELETE FROM notes WHERE path=?", name); err != nil {
				return false, err
			}
		}
		d, err := parse(name, data)
		if err != nil {
			return false, err
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO notes(path,mtime,hash,status) VALUES(?,?,?,?)`, name, mtime, hash[:], d.status)
		if err != nil {
			return false, err
		}
		note, err := res.LastInsertId()
		if err != nil {
			return false, err
		}
		if err := insert(ctx, tx, note, d, client); err != nil {
			return false, err
		}
		stats.Updated++
	}
	for name := range old {
		if _, err = tx.ExecContext(ctx, "DELETE FROM notes WHERE path=?", name); err != nil {
			return false, err
		}
		stats.Removed++
	}
	return changed || stats.Updated > 0 || stats.Removed > 0, nil
}

func readNote(root *os.Root, name string) ([]byte, error) {
	info, err := root.Lstat(name)
	if err != nil || !info.Mode().IsRegular() {
		return nil, ErrScan
	}
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, ErrScan
	}
	defer closeHandle(f)
	actual, err := f.Stat()
	if err != nil || !os.SameFile(info, actual) {
		return nil, ErrScan
	}
	const maxSize = 16 << 20
	data, err := io.ReadAll(io.LimitReader(f, maxSize+1))
	if err != nil || len(data) > maxSize {
		return nil, ErrScan
	}
	return data, nil
}

func insert(ctx context.Context, tx *sql.Tx, id int64, d document, client *embedding.Client) error {
	for _, l := range d.links {
		target := norm.NFC.String(strings.TrimSuffix(strings.TrimSpace(l.target), ".md"))
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO links VALUES(?,?,?)`, id, target, l.kind); err != nil {
			return err
		}
	}
	for parts := range slices.Chunk(d.parts, 16) {
		var vectors [][]float32
		if client != nil {
			input := make([]string, len(parts))
			for i, p := range parts {
				input[i] = d.title + "\n" + p.body
			}
			var err error
			vectors, err = client.Embed(ctx, embedding.Document, input)
			if err != nil {
				return err
			}
		}
		for i, p := range parts {
			var b []byte
			if client != nil {
				for _, x := range vectors[i] {
					b = binary.LittleEndian.AppendUint32(b, math.Float32bits(x))
				}
			}
			res, err := tx.ExecContext(ctx, `INSERT INTO chunks(note_id,section,vector) VALUES(?,?,?)`, id, p.section, b)
			if err != nil {
				return err
			}
			row, err := res.LastInsertId()
			if err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, `INSERT INTO terms(rowid,title,aliases,body) VALUES(?,?,?,?)`, row, norm.NFC.String(d.title), norm.NFC.String(d.aliases), norm.NFC.String(p.body)); err != nil {
				return err
			}
		}
	}
	return nil
}
