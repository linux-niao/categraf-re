//go:build !no_ibex

package inputs

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"flashcat.cloud/categraf/config"
	"flashcat.cloud/categraf/pkg/cfg"
)

// GRPCRemoteConfig mirrors the N9E AgentControl config snapshot payload.
type GRPCRemoteConfig struct {
	Plugin   string
	Checksum string
	Format   string
	Content  string
}

var grpcProviderMu sync.RWMutex
var grpcProvider *HTTPProvider

const grpcRemoteConfigIntegrityCheckInterval = 5 * time.Second

func newGRPCProvider(c *config.ConfigType, op InputOperation) (*HTTPProvider, error) {
	provider := &HTTPProvider{
		ConfigDir:    c.ConfigDir,
		stopCh:       make(chan struct{}, 1),
		op:           op,
		providerName: "grpc",
		grpcManaged:  true,
		cache:        newInnerCache(),
	}
	manifest, persisted, err := loadPersistedRemoteConfigs(provider.ConfigDir)
	if err != nil {
		return nil, fmt.Errorf("load persisted gRPC remote configs: %w", err)
	}
	provider.configMap = persisted
	// The manifest version is trusted only when every referenced cache file
	// has been restored and verified. Keep the manifest on disk (it carries
	// managed/disabled tombstones), but clear the in-memory version when the
	// snapshot is incomplete so the next heartbeat can never advertise a
	// version that the local cache cannot actually serve.
	manifestVersion := manifest.Version
	provider.version = manifestVersion
	provider.cacheIntegrityOK, err = remoteConfigSnapshotIntact(provider.ConfigDir, provider.version, provider.configMap)
	provider.lastIntegrityCheck = time.Now()
	if err != nil || !provider.cacheIntegrityOK {
		provider.version = ""
		log.Printf("W! gRPC remote config provider: persisted cache is incomplete; local version invalidated (manifest_version=%s); requesting full sync (err=%v)", manifestVersion, err)
	}
	for inputName, entries := range persisted {
		for _, remoteConfig := range entries {
			provider.cache.put(inputName, *remoteConfig)
		}
	}
	grpcProviderMu.Lock()
	grpcProvider = provider
	grpcProviderMu.Unlock()
	log.Printf("I! gRPC remote config provider initialized manifest_version=%s active_version=%s managed_plugins=%d", manifestVersion, provider.version, len(manifest.ManagedInputs)+len(manifest.DisabledInputs))
	return provider, nil
}

// CurrentGRPCRemoteVersion is included in heartbeat messages for server-side
// reconciliation. An empty version explicitly asks N9E to resend the complete
// snapshot when the local persisted cache is missing or damaged.
func CurrentGRPCRemoteVersion() string {
	grpcProviderMu.RLock()
	provider := grpcProvider
	grpcProviderMu.RUnlock()
	if provider == nil {
		return ""
	}

	provider.reloadMu.Lock()
	defer provider.reloadMu.Unlock()
	if time.Since(provider.lastIntegrityCheck) >= grpcRemoteConfigIntegrityCheckInterval {
		provider.RLock()
		version := provider.version
		configs := provider.configMap
		provider.RUnlock()
		healthy, err := remoteConfigSnapshotIntact(provider.ConfigDir, version, configs)
		provider.cacheIntegrityOK = err == nil && healthy
		provider.lastIntegrityCheck = time.Now()
		if err != nil {
			log.Printf("W! gRPC remote config integrity check failed: %v", err)
		} else if !healthy {
			log.Printf("W! gRPC remote config cache is incomplete; requesting full snapshot")
		}
	}

	if !provider.cacheIntegrityOK {
		return ""
	}
	provider.RLock()
	defer provider.RUnlock()
	return provider.version
}

// ApplyGRPCRemoteSnapshot validates and persists a complete authoritative
// snapshot before mutating running collectors. Omitted plugins are removed
// from the gRPC-managed manifest and marked disabled so local files cannot
// restart them after an agent restart.
func ApplyGRPCRemoteSnapshot(version string, configs []GRPCRemoteConfig, disabledPlugins ...[]string) error {
	grpcProviderMu.RLock()
	provider := grpcProvider
	grpcProviderMu.RUnlock()
	if provider == nil {
		return fmt.Errorf("gRPC remote config provider is not initialized")
	}
	if strings.TrimSpace(version) == "" {
		return fmt.Errorf("gRPC config snapshot version is empty")
	}

	snapshot := make(map[string]map[string]*cfg.ConfigWithFormat)
	for _, remote := range configs {
		plugin := strings.ToLower(strings.TrimSpace(remote.Plugin))
		format := cfg.ConfigFormat(strings.ToLower(strings.TrimSpace(remote.Format)))
		if !validRemoteInputName(plugin) {
			return fmt.Errorf("invalid remote plugin name %q", remote.Plugin)
		}
		var ext string
		switch format {
		case cfg.TomlFormat:
			ext = ".toml"
		case cfg.YamlFormat:
			ext = ".yaml"
		case cfg.JsonFormat:
			ext = ".json"
		default:
			return fmt.Errorf("unsupported remote plugin config format %q", remote.Format)
		}
		if strings.TrimSpace(remote.Content) == "" {
			return fmt.Errorf("empty config content for plugin %s", plugin)
		}
		expected := sha256.Sum256([]byte(string(format) + "\x00" + remote.Content))
		if !strings.EqualFold(hex.EncodeToString(expected[:]), strings.TrimSpace(remote.Checksum)) {
			return fmt.Errorf("checksum mismatch for plugin %s", plugin)
		}
		if snapshot[plugin] == nil {
			snapshot[plugin] = make(map[string]*cfg.ConfigWithFormat)
		}
		item := &cfg.ConfigWithFormat{Config: remote.Content, Format: format}
		item.SetCheckSum(remote.Checksum)
		snapshot[plugin][remote.Checksum] = item
		_ = ext // extension is validated here; persistRemoteConfigSnapshot derives it from format.
	}

	provider.reloadMu.Lock()
	defer provider.reloadMu.Unlock()
	provider.RLock()
	oldVersion := provider.version
	currentConfigs := provider.configMap
	provider.RUnlock()
	cacheHealthy, integrityErr := remoteConfigSnapshotIntact(provider.ConfigDir, oldVersion, currentConfigs)
	if oldVersion == version && integrityErr == nil && cacheHealthy {
		provider.cacheIntegrityOK = true
		provider.lastIntegrityCheck = time.Now()
		return nil
	}
	if oldVersion == version {
		log.Printf("W! gRPC remote config version %s is unchanged but local cache is incomplete; rebuilding files (err=%v)", version, integrityErr)
	}
	var disabled []string
	if len(disabledPlugins) > 0 {
		disabled = disabledPlugins[0]
	}
	if err := persistRemoteConfigSnapshotWithDisabled(provider.ConfigDir, version, snapshot, disabled); err != nil {
		return fmt.Errorf("persist gRPC config snapshot: %w", err)
	}
	provider.caculateDiff(snapshot)
	changed := provider.add.len()+provider.del.len() > 0
	provider.Lock()
	provider.configMap = snapshot
	provider.version = version
	provider.cacheIntegrityOK = true
	provider.lastIntegrityCheck = time.Now()
	provider.Unlock()
	if changed {
		provider.applyDiff()
	}
	// A plugin may be disabled before this agent's first gRPC connection. In
	// that case there is no previous remote cache entry to create a diff, so
	// explicitly stop any local instance for each server-provided tombstone.
	for _, plugin := range disabled {
		plugin = strings.ToLower(strings.TrimSpace(plugin))
		if validRemoteInputName(plugin) {
			provider.op.DeregisterInput(FormatInputName("local", plugin), "")
		}
	}
	log.Printf("I! gRPC remote config snapshot applied version=%s plugins=%d", version, len(snapshot))
	return nil
}
