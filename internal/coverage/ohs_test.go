//go:build ohs

package coverage

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
)

// TestOHSStorage exercises real migrations and staging, not a model or a live vault.
func TestOHSStorage(t *testing.T) {
	const setup = `
import {openDb,closeDb,claimIndexLease,releaseIndexLease} from './dist/src/storage/db.js';
import {beginRebuild} from './dist/src/storage/index-rebuild.js';
import {readFileSync} from 'node:fs';
if(JSON.parse(readFileSync('package.json')).version!=='0.17.11') throw Error('version');
const db=openDb(), lease=claimIndexLease('ork-test','bootstrap');
const insert=db.prepare('INSERT INTO notes(path,title,tags,content,mtime,hash) VALUES(?,?,?,?,?,?)');
db.transaction(()=>{for(let i=0;i<137;i++)insert.run('doc-'+i+'.md','doc','[]','sample',1,'synthetic');})();
db.prepare("UPDATE settings SET value='1' WHERE key='db_version'").run();
const id=beginRebuild(lease,{});
db.prepare('INSERT INTO index_rebuild_notes(run_id,path,note_json,frontmatter_raw,mtime,size) VALUES(?,?,?,?,?,?)').run(id,'staged.md','{}','',1,0);
console.log('ready');process.stdin.resume();process.stdin.on('end',()=>{releaseIndexLease(lease);closeDb()});`
	vault := t.TempDir()
	cmd := exec.CommandContext(t.Context(), "node", "--input-type=module", "-e", setup)
	cmd.Dir = os.Getenv("ORK_OHS_INSTALL")
	cmd.Env = []string{"HOME=" + t.TempDir(), "OBSIDIAN_VAULT_PATH=" + vault}
	cmd.Stderr = os.Stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := in.Close(); err != nil {
			t.Error(err)
		}
		if err := cmd.Wait(); err != nil {
			t.Error(err)
		}
	}()
	if line, err := bufio.NewReader(out).ReadString('\n'); err != nil || line != "ready\n" {
		t.Fatal("OHS setup failed", err)
	}
	s, err := ReadSnapshot(t.Context(), filepath.Join(vault, ".obsidian-hybrid-search.db"))
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for i := range 137 {
		want = append(want, fmt.Sprintf("doc-%d.md", i))
	}
	slices.Sort(want)
	slices.Sort(s.Paths)
	if !slices.Equal(s.Paths, want) || !s.Build.Active || s.Build.Staged != 1 {
		t.Fatal("published/staging mismatch")
	}
}
