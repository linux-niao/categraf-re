package inputs

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"flashcat.cloud/categraf/pkg/cfg"
)

func remoteTestConfig(content string, format cfg.ConfigFormat) *cfg.ConfigWithFormat {
	return &cfg.ConfigWithFormat{Config: content, Format: format}
}

func TestPersistAndLoadRemoteConfigSnapshot(t *testing.T) {
	configDir := t.TempDir()
	localDir := filepath.Join(configDir, "input.mysql")
	if err := os.MkdirAll(localDir, 0755); err != nil {
		t.Fatal(err)
	}
	localFile := filepath.Join(localDir, "mysql.local.toml")
	localContent := "# local config must be preserved\n"
	if err := os.WriteFile(localFile, []byte(localContent), 0644); err != nil {
		t.Fatal(err)
	}

	remote := remoteTestConfig(`address = "127.0.0.1:3306"`+"\n", cfg.TomlFormat)
	remote.SetCheckSum("sum-mysql-1")
	configs := map[string]map[string]*cfg.ConfigWithFormat{
		"mysql": {"sum-mysql-1": remote},
	}
	if err := persistRemoteConfigSnapshot(configDir, "version-1", configs); err != nil {
		t.Fatalf("persist snapshot: %v", err)
	}

	manifest, loaded, err := loadPersistedRemoteConfigs(configDir)
	if err != nil {
		t.Fatalf("load persisted snapshot: %v", err)
	}
	if manifest.Version != "version-1" {
		t.Fatalf("manifest version = %q, want version-1", manifest.Version)
	}
	if got := loaded["mysql"]["sum-mysql-1"]; got == nil || got.Config != remote.Config || got.Format != cfg.TomlFormat {
		t.Fatalf("loaded remote config mismatch: %#v", got)
	}
	if _, err := os.Stat(localFile); err != nil {
		t.Fatalf("unrelated local config should be preserved: %v", err)
	}
	if data, _ := os.ReadFile(localFile); string(data) != localContent {
		t.Fatalf("local config was modified: %q", data)
	}

	managed, err := remoteManagedInputNames(configDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := managed["mysql"]; !ok {
		t.Fatal("mysql should be marked as remotely managed")
	}
}

func TestDisabledRemoteInputRemovesFilesAndLeavesTombstone(t *testing.T) {
	configDir := t.TempDir()
	remote := remoteTestConfig("interval = 15\n", cfg.TomlFormat)
	remote.SetCheckSum("sum-cpu-1")
	if err := persistRemoteConfigSnapshot(configDir, "version-1", map[string]map[string]*cfg.ConfigWithFormat{
		"cpu": {"sum-cpu-1": remote},
	}); err != nil {
		t.Fatal(err)
	}

	remoteDir := filepath.Join(configDir, "input.cpu")
	entries, err := os.ReadDir(remoteDir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("expected one remote file, entries=%v err=%v", entries, err)
	}

	// An empty full snapshot represents that N9E disabled/deleted the last
	// remote config for this plugin.
	if err := persistRemoteConfigSnapshot(configDir, "version-2", map[string]map[string]*cfg.ConfigWithFormat{}); err != nil {
		t.Fatal(err)
	}
	entries, err = os.ReadDir(remoteDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), remoteConfigFilePrefix) {
			t.Fatalf("remote file was not removed after disable: %s", entry.Name())
		}
	}

	// Even if an old local cpu config exists, the tombstone must keep this
	// plugin disabled after restart.
	if err := os.WriteFile(filepath.Join(remoteDir, "cpu.local.toml"), []byte("interval = 15\n"), 0644); err != nil {
		t.Fatal(err)
	}
	localProvider := &LocalProvider{configDir: configDir}
	if _, err := localProvider.LoadConfig(); err != nil {
		t.Fatal(err)
	}
	localInputs, err := localProvider.GetInputs()
	if err != nil {
		t.Fatal(err)
	}
	for _, inputName := range localInputs {
		if inputName == "cpu" {
			t.Fatal("disabled remote input was reactivated by local config")
		}
	}

	manifest, loaded, err := loadPersistedRemoteConfigs(configDir)
	if err != nil {
		t.Fatal(err)
	}
	if manifest.Version != "version-2" {
		t.Fatalf("manifest version=%q, want version-2", manifest.Version)
	}
	if len(loaded) != 0 {
		t.Fatalf("disabled plugin should not be loaded, got %#v", loaded)
	}
	managed, err := remoteManagedInputNames(configDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := managed["cpu"]; !ok {
		t.Fatal("disabled plugin tombstone should prevent local config from reactivating")
	}
}

func TestNewSnapshotRemovesPreviousRemoteFileOnly(t *testing.T) {
	configDir := t.TempDir()
	pluginDir := filepath.Join(configDir, "input.redis")
	if err := os.MkdirAll(pluginDir, 0755); err != nil {
		t.Fatal(err)
	}
	localFile := filepath.Join(pluginDir, "redis.toml")
	if err := os.WriteFile(localFile, []byte("# local file\n"), 0644); err != nil {
		t.Fatal(err)
	}

	first := remoteTestConfig(`address = "127.0.0.1:6379"`+"\n", cfg.TomlFormat)
	first.SetCheckSum("redis-old")
	if err := persistRemoteConfigSnapshot(configDir, "v1", map[string]map[string]*cfg.ConfigWithFormat{
		"redis": {"redis-old": first},
	}); err != nil {
		t.Fatal(err)
	}

	second := remoteTestConfig(`address = "127.0.0.1:6380"`+"\n", cfg.TomlFormat)
	second.SetCheckSum("redis-new")
	if err := persistRemoteConfigSnapshot(configDir, "v2", map[string]map[string]*cfg.ConfigWithFormat{
		"redis": {"redis-new": second},
	}); err != nil {
		t.Fatal(err)
	}

	entries, err := os.ReadDir(pluginDir)
	if err != nil {
		t.Fatal(err)
	}
	remoteFiles := 0
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), remoteConfigFilePrefix) {
			remoteFiles++
		}
	}
	if remoteFiles != 1 {
		t.Fatalf("expected only the new remote config file, got %d", remoteFiles)
	}
	if _, err := os.Stat(localFile); err != nil {
		t.Fatalf("local file should not be removed: %v", err)
	}
}

func TestLocalProviderSkipsRemoteManagedPlugin(t *testing.T) {
	configDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(configDir, "input.mysql"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(configDir, "input.cpu"), 0755); err != nil {
		t.Fatal(err)
	}
	remote := remoteTestConfig("interval = 15\n", cfg.TomlFormat)
	remote.SetCheckSum("mysql-remote")
	if err := persistRemoteConfigSnapshot(configDir, "v1", map[string]map[string]*cfg.ConfigWithFormat{
		"mysql": {"mysql-remote": remote},
	}); err != nil {
		t.Fatal(err)
	}

	provider := &LocalProvider{configDir: configDir}
	if _, err := provider.LoadConfig(); err != nil {
		t.Fatal(err)
	}
	got, err := provider.GetInputs()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != "cpu" {
		t.Fatalf("local provider inputs=%v, want [cpu]", got)
	}
}

func TestRemoteInputNameValidation(t *testing.T) {
	valid := []string{"mysql", "input.redis", "snmp_zabbix", "windows-exporter"}
	for _, name := range valid {
		if !validRemoteInputName(name) {
			t.Errorf("expected %q to be valid", name)
		}
	}
	invalid := []string{"../etc", "mysql/../../tmp", "", ".", "input."}
	for _, name := range invalid {
		if validRemoteInputName(name) {
			t.Errorf("expected %q to be invalid", name)
		}
	}
}
