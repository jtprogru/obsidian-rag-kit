//go:build !darwin

package coverage

import "io/fs"

func local(fs.FileInfo) bool { return true }
