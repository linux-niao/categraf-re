//go:build !no_ibex

package inputs

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"flashcat.cloud/categraf/config"
	"flashcat.cloud/categraf/pkg/cfg"
)

type grpcRemoteTestOp struct {
	registered   []string
	deregistered []string
}

func (o *grpcRemoteTestOp) RegisterInput(name string, _ []cfg.ConfigWithFormat) {
	o.registered = append(o.registered, name)
}

func (o *grpcRemoteTestOp) DeregisterInput(name, _ string) {
	o.deregistered = append(o.deregistered, name)
}

func TestApplyGRPCRemoteSnapshotPersistsAndDisables(t *testing.T) {
	oldConfig := config.Config
	config.Config = &config.ConfigType{}
	t.Cleanup(func() { config.Config = oldConfig })

	oldProvider := grpcProvider
	t.Cleanup(func() {
		grpcProviderMu.Lock()
		grpcProvider = oldProvider
		grpcProviderMu.Unlock()
	})

	configDir := t.TempDir()
	op := &grpcRemoteTestOp{}
	provider := &HTTPProvider{
		ConfigDir:    configDir,
		stopCh:       make(chan struct{}, 1),
		op:           op,
		providerName: "grpc",
		grpcManaged:  true,
		cache:        newInnerCache(),
	}
	grpcProviderMu.Lock()
	grpcProvider = provider
	grpcProviderMu.Unlock()

	content := "percpu = true\n"
	sum := sha256.Sum256([]byte("toml\x00" + content))
	checksum := hex.EncodeToString(sum[:])
	if err := ApplyGRPCRemoteSnapshot("version-1", []GRPCRemoteConfig{{
		Plugin: "cpu", Checksum: checksum, Format: "toml", Content: content,
	}}); err != nil {
		t.Fatalf("apply first snapshot: %v", err)
	}

	manifest, configs, err := loadPersistedRemoteConfigs(configDir)
	if err != nil {
		t.Fatalf("read persisted snapshot: %v", err)
	}
	if manifest.Version != "version-1" || configs["cpu"][checksum] == nil {
		t.Fatalf("unexpected persisted snapshot: manifest=%#v configs=%#v", manifest, configs)
	}
	remoteDir := filepath.Join(configDir, "input.cpu")
	files, err := os.ReadDir(remoteDir)
	if err != nil {
		t.Fatal(err)
	}
	foundRemote := false
	for _, entry := range files {
		if len(entry.Name()) >= len(remoteConfigFilePrefix) && entry.Name()[:len(remoteConfigFilePrefix)] == remoteConfigFilePrefix {
			foundRemote = true
		}
	}
	if !foundRemote {
		t.Fatal("remote config file was not created")
	}

	if err := ApplyGRPCRemoteSnapshot("version-2", nil); err != nil {
		t.Fatalf("apply empty/disabled snapshot: %v", err)
	}
	manifest, configs, err = loadPersistedRemoteConfigs(configDir)
	if err != nil {
		t.Fatal(err)
	}
	if manifest.Version != "version-2" || len(configs) != 0 {
		t.Fatalf("disabled snapshot was not persisted: %#v %#v", manifest, configs)
	}
	managed, err := remoteManagedInputNames(configDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := managed["cpu"]; !ok {
		t.Fatal("disabled CPU plugin lost its managed tombstone")
	}
	if len(op.deregistered) == 0 {
		t.Fatal("active remote input was not deregistered on disable")
	}
}

func TestApplyGRPCRemoteSnapshotDisablesPluginOnFirstConnection(t *testing.T) {
	oldConfig := config.Config
	config.Config = &config.ConfigType{}
	t.Cleanup(func() { config.Config = oldConfig })

	oldProvider := grpcProvider
	t.Cleanup(func() {
		grpcProviderMu.Lock()
		grpcProvider = oldProvider
		grpcProviderMu.Unlock()
	})
	configDir := t.TempDir()
	pluginDir := filepath.Join(configDir, "input.redis")
	if err := os.MkdirAll(pluginDir, 0755); err != nil {
		t.Fatal(err)
	}
	localFile := filepath.Join(pluginDir, "redis.local.toml")
	if err := os.WriteFile(localFile, []byte("address = \"127.0.0.1:6379\"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	op := &grpcRemoteTestOp{}
	provider := &HTTPProvider{ConfigDir: configDir, op: op, cache: newInnerCache(), providerName: "grpc", grpcManaged: true}
	grpcProviderMu.Lock()
	grpcProvider = provider
	grpcProviderMu.Unlock()

	if err := ApplyGRPCRemoteSnapshot("version-disabled-first", nil, []string{"redis"}); err != nil {
		t.Fatalf("apply initial disabled snapshot: %v", err)
	}
	if len(op.deregistered) != 1 || op.deregistered[0] != "local.redis" {
		t.Fatalf("local redis input was not stopped: %v", op.deregistered)
	}
	localProvider := &LocalProvider{configDir: configDir}
	if _, err := localProvider.LoadConfig(); err != nil {
		t.Fatal(err)
	}
	inputs, err := localProvider.GetInputs()
	if err != nil {
		t.Fatal(err)
	}
	for _, input := range inputs {
		if input == "redis" {
			t.Fatal("local redis config should remain disabled after first gRPC sync")
		}
	}
	if _, err := os.Stat(localFile); err != nil {
		t.Fatalf("unrelated local file should be preserved: %v", err)
	}
}

func TestApplyGRPCRemoteSnapshotRejectsInvalidChecksum(t *testing.T) {
	oldConfig := config.Config
	config.Config = &config.ConfigType{}
	t.Cleanup(func() { config.Config = oldConfig })

	oldProvider := grpcProvider
	t.Cleanup(func() {
		grpcProviderMu.Lock()
		grpcProvider = oldProvider
		grpcProviderMu.Unlock()
	})
	configDir := t.TempDir()
	provider := &HTTPProvider{ConfigDir: configDir, op: &grpcRemoteTestOp{}, cache: newInnerCache(), providerName: "grpc", grpcManaged: true}
	grpcProviderMu.Lock()
	grpcProvider = provider
	grpcProviderMu.Unlock()

	err := ApplyGRPCRemoteSnapshot("version-1", []GRPCRemoteConfig{{
		Plugin: "cpu", Checksum: "not-a-valid-checksum", Format: "toml", Content: "percpu = true\n",
	}})
	if err == nil {
		t.Fatal("expected checksum validation error")
	}
	if _, err := os.Stat(remoteManifestPath(configDir)); !os.IsNotExist(err) {
		t.Fatalf("manifest should not be committed for an invalid snapshot, stat err=%v", err)
	}
}
