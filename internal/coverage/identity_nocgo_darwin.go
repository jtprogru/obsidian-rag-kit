//go:build !cgo

package coverage

// VaultIDVersion must not fall back to a device number without the native API.
const VaultIDVersion = "2"

func directoryID(string) (string, error) { return "", ErrVaultUnavailable }
