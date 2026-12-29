//go:build !darwin

package coverage

import (
	"fmt"
	"os"
	"syscall"
)

// VaultIDVersion keeps the original unversioned binding outside Darwin.
const VaultIDVersion = ""

func directoryID(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil || !info.IsDir() {
		return "", ErrVaultUnavailable
	}
	st := info.Sys().(*syscall.Stat_t)
	return digest(fmt.Sprintf("%s:%d:%d", path, st.Dev, st.Ino)), nil
}
