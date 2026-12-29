package coverage

import (
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jtprogru/obsidian-rag-kit/internal/embedding"
	"golang.org/x/text/unicode/norm"
)

// Config is the owner's policy, independent of the database being checked.
type Config struct {
	Engine       string             `json:"engine,omitempty"`
	Embedding    *embedding.Profile `json:"embedding,omitempty"`
	Vault        string             `json:"vault"`
	Database     string             `json:"database"`
	Scopes       []Scope            `json:"scopes"`
	Include      []string           `json:"include"`
	Exclude      []string           `json:"exclude"`
	Git          string             `json:"git"`
	WarnMissing  int                `json:"warn_missing"`
	WarnStale    int                `json:"warn_stale"`
	SyncInterval time.Duration      `json:"sync_interval"`
	Timeout      time.Duration      `json:"timeout"`
}

// ManifestError is a public reason code, never a path or a raw OS error.
type ManifestError string

func (e ManifestError) Error() string { return string(e) }

const (
	ErrVaultUnavailable ManifestError = "vault_identity_unavailable"
	ErrVaultLegacy      ManifestError = "vault_identity_legacy"
	ErrVaultMismatch    ManifestError = "vault_mismatch"
	ErrManifest         ManifestError = "manifest_invalid"
)

// VaultID binds a native publication to the physical directory without storing its path.
func (c Config) VaultID() (string, error) {
	p, err := filepath.Abs(c.Vault)
	if err != nil {
		return "", ErrVaultUnavailable
	}
	p, err = filepath.EvalSymlinks(p)
	if err != nil {
		return "", ErrVaultUnavailable
	}
	return directoryID(p)
}

func validDigest(value string) bool {
	if len(value) != 64 || strings.ToLower(value) != value {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

// CheckVault rejects unversioned Darwin publications even if the old device number still matches.
func (c Config) CheckVault(settings map[string]string) error {
	stored := settings["vault_id"]
	space, ok := settings["space"]
	if !ok || (space != "" && !validDigest(space)) || !validDigest(settings["policy"]) || !validDigest(stored) {
		return ErrManifest
	}
	version, present := settings["vault_id_version"]
	if !present && VaultIDVersion != "" {
		return ErrVaultLegacy
	}
	if present && (version == "" || version != VaultIDVersion) {
		return ErrManifest
	}
	id, err := c.VaultID()
	if err != nil {
		return err
	}
	if id != stored {
		return ErrVaultMismatch
	}
	return nil
}

// LoadConfig resolves locations relative to the config without opening either.
func LoadConfig(file string) (Config, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return Config{}, errors.New("config: не удалось прочитать файл")
	}
	var c Config
	durations := json.UnmarshalFunc(func(raw []byte, d *time.Duration) error {
		var value string
		if err := json.Unmarshal(raw, &value); err != nil {
			return err
		}
		valueDuration, err := time.ParseDuration(value)
		*d = valueDuration
		return err
	})
	if err := json.Unmarshal(data, &c, json.RejectUnknownMembers(true), json.WithUnmarshalers(durations)); err != nil {
		var field *json.SemanticError
		if errors.As(err, &field) && !errors.Is(err, json.ErrUnknownName) {
			return Config{}, fmt.Errorf("config: недопустимое значение %s", field.JSONPointer)
		}
		return Config{}, errors.New("config: некорректный JSON или неизвестное поле")
	}
	if err := c.validate(); err != nil {
		return Config{}, err
	}
	for _, location := range []*string{&c.Vault, &c.Database} {
		if !filepath.IsAbs(*location) {
			*location = filepath.Join(filepath.Dir(file), *location)
		}
	}
	return c, nil
}

func (c Config) validate() error {
	if c.Engine != "" && c.Engine != "native" {
		return errors.New("engine: нужен native или профиль монитора без engine")
	}
	if c.Embedding != nil {
		if c.Engine != "native" {
			return errors.New("embedding: нужен engine native")
		}
		if err := c.Embedding.Validate(); err != nil {
			return err
		}
	}
	for field, value := range map[string]string{"vault": c.Vault, "database": c.Database} {
		if strings.TrimSpace(value) == "" || strings.ContainsRune(value, 0) {
			return fmt.Errorf("%s: нужен путь", field)
		}
	}
	if len(c.Scopes) == 0 {
		return errors.New("scopes: нужна хотя бы одна область")
	}
	names := make(map[string]bool)
	for j, scope := range c.Scopes {
		name := norm.NFC.String(strings.TrimSpace(scope.Name))
		if name == "" || names[name] || strings.ContainsAny(scope.Name, "\r\n\t") {
			return fmt.Errorf("scopes[%d].name: неверное или повторяющееся имя", j)
		}
		names[name] = true
		if len(scope.Paths) > 0 {
			if c.Engine != "native" || scope.Path != "" {
				return fmt.Errorf("scopes[%d].paths: только для native, вместо path", j)
			}
			for k, path := range scope.Paths {
				if !validRelative(path) {
					return fmt.Errorf("scopes[%d].paths[%d]: нужен относительный путь", j, k)
				}
			}
		} else if !validRelative(scope.Path) {
			return fmt.Errorf("scopes[%d].path: нужен относительный путь", j)
		}
	}
	if len(c.Include) == 0 {
		return errors.New("include: нужен хотя бы один путь")
	}
	for field, paths := range map[string][]string{"include": c.Include, "exclude": c.Exclude} {
		for j, path := range paths {
			if !validRelative(path) {
				return fmt.Errorf("%s[%d]: нужен относительный путь", field, j)
			}
		}
	}
	if c.Git != "respect" && c.Git != "off" {
		return errors.New("git: допустимы только respect или off")
	}
	if c.WarnMissing < 1 || c.WarnStale < 1 {
		return errors.New("warn_missing и warn_stale должны быть положительными")
	}
	if c.SyncInterval <= 0 {
		return errors.New("sync_interval: нужен положительный интервал")
	}
	if c.Timeout <= 0 {
		return errors.New("timeout: нужен положительный интервал")
	}
	return nil
}
