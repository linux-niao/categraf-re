package inputs

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"flashcat.cloud/categraf/pkg/cfg"
)

const (
	remoteConfigMetaDir      = ".n9e-remote"
	remoteConfigManifestFile = "manifest.json"
	remoteConfigFilePrefix   = "n9e-remote-"
)

var remoteInputNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

type remoteConfigFile struct {
	File          string           `json:"file"`
	Format        cfg.ConfigFormat `json:"format"`
	ContentSHA256 string           `json:"content_sha256,omitempty"`
}

type remoteConfigManifest struct {
	Version        string                                 `json:"version"`
	ManagedInputs  []string                               `json:"managed_inputs"`
	DisabledInputs []string                               `json:"disabled_inputs"`
	Configs        map[string]map[string]remoteConfigFile `json:"configs"`
}

func remoteManifestPath(configDir string) string {
	return filepath.Join(configDir, remoteConfigMetaDir, remoteConfigManifestFile)
}

func validRemoteInputName(name string) bool {
	name = strings.ToLower(strings.TrimPrefix(name, inputFilePrefix))
	return remoteInputNamePattern.MatchString(name)
}

func remoteConfigExtension(format cfg.ConfigFormat) (string, error) {
	switch format {
	case cfg.TomlFormat:
		return ".toml", nil
	case cfg.YamlFormat:
		return ".yaml", nil
	case cfg.JsonFormat:
		return ".json", nil
	default:
		return "", fmt.Errorf("unsupported remote config format %q", format)
	}
}

func remoteConfigFilename(checksum string, format cfg.ConfigFormat) (string, error) {
	ext, err := remoteConfigExtension(format)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(checksum))
	return remoteConfigFilePrefix + hex.EncodeToString(sum[:]) + ext, nil
}

func readRemoteConfigManifest(configDir string) (*remoteConfigManifest, error) {
	data, err := os.ReadFile(remoteManifestPath(configDir))
	if errors.Is(err, os.ErrNotExist) {
		return &remoteConfigManifest{Configs: make(map[string]map[string]remoteConfigFile)}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read remote config manifest: %w", err)
	}

	manifest := &remoteConfigManifest{}
	if err := json.Unmarshal(data, manifest); err != nil {
		return nil, fmt.Errorf("decode remote config manifest: %w", err)
	}
	if manifest.Configs == nil {
		manifest.Configs = make(map[string]map[string]remoteConfigFile)
	}
	managed := make(map[string]struct{}, len(manifest.ManagedInputs)+len(manifest.DisabledInputs))
	for _, name := range append(append([]string{}, manifest.ManagedInputs...), manifest.DisabledInputs...) {
		if !validRemoteInputName(name) {
			return nil, fmt.Errorf("invalid managed input name in remote config manifest: %q", name)
		}
		managed[name] = struct{}{}
	}
	for inputName := range manifest.Configs {
		if !validRemoteInputName(inputName) {
			return nil, fmt.Errorf("invalid config input name in remote config manifest: %q", inputName)
		}
		if _, ok := managed[inputName]; !ok {
			return nil, fmt.Errorf("remote config input %q is not listed as managed", inputName)
		}
	}
	return manifest, nil
}

// remoteManagedInputNames returns all plugins that have ever been claimed by
// N9E on this host. Disabled inputs remain in the list so local configuration
// cannot silently reactivate them after a Categraf restart.
func remoteManagedInputNames(configDir string) (map[string]struct{}, error) {
	manifest, err := readRemoteConfigManifest(configDir)
	if err != nil {
		return nil, err
	}
	managed := make(map[string]struct{}, len(manifest.ManagedInputs)+len(manifest.DisabledInputs))
	for _, name := range manifest.ManagedInputs {
		managed[name] = struct{}{}
	}
	for _, name := range manifest.DisabledInputs {
		managed[name] = struct{}{}
	}

	// The manifest is metadata, not the only indication that a directory is
	// remotely managed. If it was accidentally removed while remote files
	// remain, keep those files out of LocalProvider until the next full sync
	// reconstructs the manifest. This avoids loading the same plugin twice.
	orphaned, err := discoverRemoteConfigInputs(configDir)
	if err != nil {
		return nil, err
	}
	for name := range orphaned {
		managed[name] = struct{}{}
	}
	return managed, nil
}

// discoverRemoteConfigInputs finds plugin directories containing reserved
// N9E-managed files. It is deliberately read-only and is used as a recovery
// guard when manifest.json has been deleted or lost.
func discoverRemoteConfigInputs(configDir string) (map[string]struct{}, error) {
	managed := make(map[string]struct{})
	dirs, err := os.ReadDir(configDir)
	if errors.Is(err, os.ErrNotExist) {
		return managed, nil
	}
	if err != nil {
		return nil, fmt.Errorf("list config directory %s: %w", configDir, err)
	}
	for _, dir := range dirs {
		if !dir.IsDir() || !strings.HasPrefix(dir.Name(), inputFilePrefix) {
			continue
		}
		name := strings.TrimPrefix(dir.Name(), inputFilePrefix)
		if !validRemoteInputName(name) {
			continue
		}
		entries, err := os.ReadDir(filepath.Join(configDir, dir.Name()))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("list remote input directory %s: %w", dir.Name(), err)
		}
		for _, entry := range entries {
			if !entry.IsDir() && strings.HasPrefix(entry.Name(), remoteConfigFilePrefix) {
				managed[name] = struct{}{}
				break
			}
		}
	}
	return managed, nil
}

// remoteConfigSnapshotIntact verifies the persisted snapshot against both its
// manifest and the in-memory snapshot. The version alone is not sufficient:
// local files may be deleted or modified without changing the remote version.
func remoteConfigSnapshotIntact(configDir, version string, configs map[string]map[string]*cfg.ConfigWithFormat) (bool, error) {
	manifestPath := remoteManifestPath(configDir)
	_, statErr := os.Stat(manifestPath)
	if errors.Is(statErr, os.ErrNotExist) {
		if version != "" || remoteConfigCount(configs) != 0 {
			return false, nil
		}
		orphaned, err := discoverRemoteConfigInputs(configDir)
		if err != nil {
			return false, err
		}
		return len(orphaned) == 0, nil
	}
	if statErr != nil {
		return false, fmt.Errorf("stat remote config manifest: %w", statErr)
	}

	manifest, err := readRemoteConfigManifest(configDir)
	if err != nil {
		return false, err
	}
	if manifest.Version != version {
		return false, nil
	}
	if remoteConfigCount(configs) != remoteManifestConfigCount(manifest) {
		return false, nil
	}

	for inputName, entries := range manifest.Configs {
		current := configs[inputName]
		if len(current) != len(entries) {
			return false, nil
		}
		for checksum, entry := range entries {
			if filepath.Base(entry.File) != entry.File || !strings.HasPrefix(entry.File, remoteConfigFilePrefix) {
				return false, nil
			}
			expectedName, err := remoteConfigFilename(checksum, entry.Format)
			if err != nil || entry.File != expectedName {
				return false, nil
			}
			remoteConfig := current[checksum]
			if remoteConfig == nil || remoteConfig.Format != entry.Format {
				return false, nil
			}
			configPath := filepath.Join(configDir, inputFilePrefix+inputName, entry.File)
			data, err := os.ReadFile(configPath)
			if err != nil {
				// A cache read failure must trigger authoritative re-download.
				// Do not fail Provider startup because the remote snapshot can
				// recreate the file once the directory becomes writable.
				log.Printf("W! N9E remote config cache integrity check failed for %s: %v", configPath, err)
				return false, nil
			}
			if entry.ContentSHA256 == "" || sha256Hex(data) != entry.ContentSHA256 {
				// Manifests written by pre-recovery builds did not keep an
				// independent content digest. Force one full sync to upgrade them.
				return false, nil
			}
			if string(data) != remoteConfig.Config || !remoteConfigChecksumMatches(checksum, entry.Format, string(data)) {
				return false, nil
			}
		}
	}
	return true, nil
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func remoteConfigCount(configs map[string]map[string]*cfg.ConfigWithFormat) int {
	count := 0
	for _, entries := range configs {
		count += len(entries)
	}
	return count
}

func remoteManifestConfigCount(manifest *remoteConfigManifest) int {
	count := 0
	for _, entries := range manifest.Configs {
		count += len(entries)
	}
	return count
}

// remoteConfigChecksumMatches validates the SHA-256 content identity used by
// the bundled N9E HTTP and gRPC config endpoints. Non-SHA256 legacy checksum
// values remain accepted for compatibility with older/custom HTTP providers.
func remoteConfigChecksumMatches(checksum string, format cfg.ConfigFormat, content string) bool {
	if len(checksum) != sha256.Size*2 {
		return true
	}
	if _, err := hex.DecodeString(checksum); err != nil {
		return true
	}
	sum := sha256.Sum256([]byte(string(format) + "\x00" + content))
	return strings.EqualFold(hex.EncodeToString(sum[:]), checksum)
}

// loadPersistedRemoteConfigs restores the last known remote configuration.
// This makes remote-managed inputs available after restart even if N9E is
// temporarily unreachable.
func loadPersistedRemoteConfigs(configDir string) (*remoteConfigManifest, map[string]map[string]*cfg.ConfigWithFormat, error) {
	manifest, err := readRemoteConfigManifest(configDir)
	if err != nil {
		return nil, nil, err
	}

	configs := make(map[string]map[string]*cfg.ConfigWithFormat, len(manifest.Configs))
	for inputName, entries := range manifest.Configs {
		if !validRemoteInputName(inputName) {
			return nil, nil, fmt.Errorf("invalid input name in remote config manifest: %q", inputName)
		}
		for checksum, entry := range entries {
			if filepath.Base(entry.File) != entry.File || !strings.HasPrefix(entry.File, remoteConfigFilePrefix) {
				return nil, nil, fmt.Errorf("invalid remote config filename for input %q: %q", inputName, entry.File)
			}
			expectedName, err := remoteConfigFilename(checksum, entry.Format)
			if err != nil {
				return nil, nil, err
			}
			if entry.File != expectedName {
				return nil, nil, fmt.Errorf("remote config filename checksum mismatch for input %q: got %q, want %q", inputName, entry.File, expectedName)
			}
			configPath := filepath.Join(configDir, inputFilePrefix+inputName, entry.File)
			data, err := os.ReadFile(configPath)
			if err != nil {
				// Every cache-file read failure is treated as a cache miss, not as
				// a fatal Provider initialization error. This includes ENOENT when
				// the file/plugin directory was removed and ENOTDIR when a path
				// component was replaced or damaged. The manifest is retained so
				// managed/disabled tombstones survive; the integrity check below
				// invalidates the local version and requests a full N9E snapshot.
				log.Printf("W! N9E remote config cache cannot be read: %s: %v; skipping local cache and requesting full synchronization", configPath, err)
				continue
			}
			if (entry.ContentSHA256 != "" && sha256Hex(data) != entry.ContentSHA256) || !remoteConfigChecksumMatches(checksum, entry.Format, string(data)) {
				log.Printf("W! N9E remote config cache checksum mismatch: %s; requesting full synchronization", configPath)
				continue
			}
			c := &cfg.ConfigWithFormat{Config: string(data), Format: entry.Format}
			c.SetCheckSum(checksum)
			if configs[inputName] == nil {
				configs[inputName] = make(map[string]*cfg.ConfigWithFormat)
			}
			configs[inputName][checksum] = c
		}
	}
	return manifest, configs, nil
}

// persistRemoteConfigSnapshot writes a complete remote config snapshot under
// the normal conf/input.<plugin>/ directory. Only files with the reserved
// n9e-remote- prefix are managed/deleted by this code; unrelated local files
// are preserved. The manifest is replaced only after every new file is saved.
func persistRemoteConfigSnapshot(configDir, version string, configs map[string]map[string]*cfg.ConfigWithFormat) error {
	return persistRemoteConfigSnapshotWithDisabled(configDir, version, configs, nil)
}

// persistRemoteConfigSnapshotWithDisabled commits a full configuration
// snapshot and explicit plugin tombstones in one manifest. Explicit disabled
// plugin names are needed when a host connects for the first time after an
// administrator has already disabled a plugin in N9E.
func persistRemoteConfigSnapshotWithDisabled(configDir, version string, configs map[string]map[string]*cfg.ConfigWithFormat, disabledInputs []string) error {
	oldManifest, err := readRemoteConfigManifest(configDir)
	if err != nil {
		return err
	}

	next := &remoteConfigManifest{
		Version: version,
		Configs: make(map[string]map[string]remoteConfigFile, len(configs)),
	}
	managed := make(map[string]struct{}, len(oldManifest.ManagedInputs)+len(oldManifest.DisabledInputs)+len(configs))
	for _, name := range oldManifest.ManagedInputs {
		managed[name] = struct{}{}
	}
	for _, name := range oldManifest.DisabledInputs {
		managed[name] = struct{}{}
	}

	explicitDisabled := make(map[string]struct{}, len(disabledInputs))
	for _, name := range disabledInputs {
		name = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(name), inputFilePrefix))
		if !validRemoteInputName(name) {
			return fmt.Errorf("invalid disabled remote input name %q", name)
		}
		explicitDisabled[name] = struct{}{}
		managed[name] = struct{}{}
	}

	keepFiles := make(map[string]map[string]struct{})
	active := make(map[string]struct{}, len(configs))
	for inputName, entries := range configs {
		inputName = strings.ToLower(strings.TrimPrefix(inputName, inputFilePrefix))
		if !validRemoteInputName(inputName) {
			return fmt.Errorf("invalid remote input name %q", inputName)
		}
		if len(entries) == 0 {
			continue
		}
		active[inputName] = struct{}{}
		managed[inputName] = struct{}{}
		inputDir := filepath.Join(configDir, inputFilePrefix+inputName)
		if err := os.MkdirAll(inputDir, 0750); err != nil {
			return fmt.Errorf("create remote input directory %s: %w", inputDir, err)
		}

		next.Configs[inputName] = make(map[string]remoteConfigFile, len(entries))
		keepFiles[inputName] = make(map[string]struct{}, len(entries))
		for checksum, remoteConfig := range entries {
			if remoteConfig == nil {
				return fmt.Errorf("nil remote config for input %q checksum %q", inputName, checksum)
			}
			if checksum == "" {
				sum := sha256.Sum256([]byte(remoteConfig.Config))
				checksum = hex.EncodeToString(sum[:])
				remoteConfig.SetCheckSum(checksum)
			}
			filename, err := remoteConfigFilename(checksum, remoteConfig.Format)
			if err != nil {
				return fmt.Errorf("input %s checksum %s: %w", inputName, checksum, err)
			}
			configPath := filepath.Join(inputDir, filename)
			if err := writeRemoteConfigFile(configPath, []byte(remoteConfig.Config)); err != nil {
				return fmt.Errorf("write remote config %s: %w", configPath, err)
			}
			next.Configs[inputName][checksum] = remoteConfigFile{
				File: filename, Format: remoteConfig.Format,
				ContentSHA256: sha256Hex([]byte(remoteConfig.Config)),
			}
			keepFiles[inputName][filename] = struct{}{}
		}
	}

	for name := range managed {
		next.ManagedInputs = append(next.ManagedInputs, name)
		if _, enabled := active[name]; !enabled {
			next.DisabledInputs = append(next.DisabledInputs, name)
		}
	}
	// A plugin with at least one enabled config wins over any disabled rows
	// for the same plugin; otherwise preserve the explicit disabled tombstone.
	for name := range explicitDisabled {
		if _, enabled := active[name]; enabled {
			continue
		}
		found := false
		for _, disabled := range next.DisabledInputs {
			if disabled == name {
				found = true
				break
			}
		}
		if !found {
			next.DisabledInputs = append(next.DisabledInputs, name)
		}
	}
	sort.Strings(next.ManagedInputs)
	sort.Strings(next.DisabledInputs)

	manifestData, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return fmt.Errorf("encode remote config manifest: %w", err)
	}
	manifestDir := filepath.Dir(remoteManifestPath(configDir))
	if err := os.MkdirAll(manifestDir, 0700); err != nil {
		return fmt.Errorf("create remote config metadata directory: %w", err)
	}
	if err := writeAtomicReplace(remoteManifestPath(configDir), manifestData); err != nil {
		return fmt.Errorf("write remote config manifest: %w", err)
	}

	// Cleanup happens after the new manifest is committed. It is best-effort:
	// a stale file is not referenced by the manifest and must not turn an
	// already-committed snapshot into an apply failure (which would prevent
	// the running collectors from being updated).
	for inputName := range managed {
		inputDir := filepath.Join(configDir, inputFilePrefix+inputName)
		entries, err := os.ReadDir(inputDir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("list remote input directory %s: %w", inputDir, err)
		}
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasPrefix(entry.Name(), remoteConfigFilePrefix) {
				continue
			}
			if _, keep := keepFiles[inputName][entry.Name()]; keep {
				continue
			}
			stalePath := filepath.Join(inputDir, entry.Name())
			if err := os.Remove(stalePath); err != nil && !errors.Is(err, os.ErrNotExist) {
				log.Printf("W! failed to remove stale N9E remote config file %s: %v", stalePath, err)
			}
		}
	}
	return nil
}

func writeRemoteConfigFile(filename string, data []byte) error {
	if existing, err := os.ReadFile(filename); err == nil {
		if string(existing) == string(data) {
			return nil
		}
		// The remote snapshot is authoritative. A locally edited or damaged
		// file with the same checksum-derived name must be repaired atomically,
		// not treated as a permanent checksum collision.
		log.Printf("W! repairing modified N9E remote config cache file %s", filename)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	return writeAtomicReplace(filename, data)
}

func writeAtomicReplace(filename string, data []byte) error {
	dir := filepath.Dir(filename)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".n9e-remote-tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, filename)
}
