-- Synthetic subset, for a NEW temporary database only.
BEGIN;
CREATE TABLE settings(key TEXT PRIMARY KEY, value TEXT);
INSERT INTO settings VALUES ('index_schema_version','1'),('db_version','1');
CREATE TABLE notes(id INTEGER PRIMARY KEY, path TEXT UNIQUE, mtime REAL);
INSERT INTO notes VALUES(1,'Index.md',4102444800000),(2,'Reference/Example.md',4102444800000);
CREATE TABLE chunks(id INTEGER PRIMARY KEY, note_id INTEGER, embedding_status TEXT);
INSERT INTO chunks VALUES(1,1,'ok'),(2,2,'ok');
CREATE TABLE index_failures(path TEXT);
CREATE TABLE index_owner(id INTEGER PRIMARY KEY, token TEXT, expires_at INTEGER, queued INTEGER, is_running INTEGER);
INSERT INTO index_owner VALUES(1,'synthetic',4102444800000,0,0);
COMMIT;
