package config

import (
	"os"
	"path/filepath"
	"testing"
)

func setTestMachineIdentityProvider() {
	machineIdentityProvider = func() (string, string, error) { return "11111111-2222-3333-4444-555555555555", "test_smbios", nil }
}

func TestEnsureAgentIdentityStable(t *testing.T) {
	setTestMachineIdentityProvider()
	dir := t.TempDir()
	first, err := EnsureAgentIdentity(dir)
	if err != nil {
		t.Fatalf("EnsureAgentIdentity first: %v", err)
	}
	if first == nil || first.AgentID == "" {
		t.Fatal("expected non-empty agent id")
	}
	second, err := EnsureAgentIdentity(dir)
	if err != nil {
		t.Fatalf("EnsureAgentIdentity second: %v", err)
	}
	if second.AgentID != first.AgentID {
		t.Fatalf("agent id changed: %q -> %q", first.AgentID, second.AgentID)
	}
}

func TestSaveAndLoadAgentCredential(t *testing.T) {
	setTestMachineIdentityProvider()
	dir := t.TempDir()
	identity, err := EnsureAgentIdentity(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := SaveAgentCredential(dir, identity.AgentID, "credential-123", 123456); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadAgentIdentity(dir)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Credential != "credential-123" || loaded.ExpiresAt != 123456 {
		t.Fatalf("unexpected identity: %+v", loaded)
	}
	if err := SaveAgentCredential(dir, "legacy-canonical-agent", "credential-456", 0); err != nil {
		t.Fatalf("expected authorized canonical AgentID adoption: %v", err)
	}
	loaded, err = LoadAgentIdentity(dir)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.AgentID != "legacy-canonical-agent" || loaded.Credential != "credential-456" {
		t.Fatalf("server canonical identity was not persisted: %+v", loaded)
	}
}

func TestAgentIdentityFileIsPrivate(t *testing.T) {
	setTestMachineIdentityProvider()
	dir := t.TempDir()
	identity, err := EnsureAgentIdentity(dir)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(AgentIdentityPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0077 != 0 {
		t.Fatalf("identity file permissions are too broad: %o", info.Mode().Perm())
	}
	if _, err := os.Stat(filepath.Dir(AgentIdentityPath(dir))); err != nil {
		t.Fatal(err)
	}
	if identity.AgentID == "" {
		t.Fatal("empty AgentID")
	}
}

func TestClearAgentCredentialPreservesIdentity(t *testing.T) {
	setTestMachineIdentityProvider()
	dir := t.TempDir()
	identity, err := EnsureAgentIdentity(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := SaveAgentCredential(dir, identity.AgentID, "credential-123", 0); err != nil {
		t.Fatal(err)
	}
	if err := ClearAgentCredential(dir); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadAgentIdentity(dir)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.AgentID != identity.AgentID {
		t.Fatalf("AgentID changed: %q != %q", loaded.AgentID, identity.AgentID)
	}
	if loaded.Credential != "" {
		t.Fatalf("credential was not cleared: %q", loaded.Credential)
	}
}

func TestCopiedCategrafDirectoryGetsNewAgentID(t *testing.T) {
	machineIdentityProvider = func() (string, string, error) { return "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee", "test_smbios", nil }
	source := t.TempDir()
	first, err := EnsureAgentIdentity(source)
	if err != nil {
		t.Fatal(err)
	}
	if err := SaveAgentCredential(source, first.AgentID, "copied-secret", 0); err != nil {
		t.Fatal(err)
	}

	// Simulate copying the complete Categraf config directory to another host.
	clone := t.TempDir()
	if err := os.MkdirAll(filepath.Dir(AgentIdentityPath(clone)), 0700); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(AgentIdentityPath(source))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(AgentIdentityPath(clone), data, 0600); err != nil {
		t.Fatal(err)
	}
	machineIdentityProvider = func() (string, string, error) { return "99999999-8888-7777-6666-555555555555", "test_smbios", nil }
	second, err := EnsureAgentIdentity(clone)
	if err != nil {
		t.Fatal(err)
	}
	if second.AgentID == first.AgentID {
		t.Fatalf("cloned host reused AgentID %q", second.AgentID)
	}
	if second.Credential != "" {
		t.Fatalf("cloned host retained copied credential %q", second.Credential)
	}
}

func TestSameMachineWithoutIdentityFileGetsSameAgentID(t *testing.T) {
	machineIdentityProvider = func() (string, string, error) { return "12345678-1234-1234-1234-123456789abc", "test_smbios", nil }
	firstDir := t.TempDir()
	first, err := EnsureAgentIdentity(firstDir)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate OS reinstall: config directory is recreated, hardware UUID stays.
	reinstalledDir := t.TempDir()
	second, err := EnsureAgentIdentity(reinstalledDir)
	if err != nil {
		t.Fatal(err)
	}
	if second.AgentID != first.AgentID {
		t.Fatalf("same machine changed AgentID: %s -> %s", first.AgentID, second.AgentID)
	}
}
