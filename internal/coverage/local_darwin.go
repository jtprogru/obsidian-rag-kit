package coverage

import (
	"io/fs"
	"syscall"
)

func local(info fs.FileInfo) bool {
	const sfDataless = 0x40000000 // Darwin SF_DATALESS: metadata without local content.
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Flags&sfDataless == 0
}
