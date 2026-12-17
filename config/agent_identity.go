package config

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// AgentIdentity is the stable local identity and the per-agent credential issued
// by Nightingale after an enrollment ticket has been accepted. It must never be
// copied as part of a machine image to another host.
type AgentIdentity struct {
	AgentID            string `json:"agent_id"`
	Credential         string `json:"credential,omitempty"`
	ExpiresAt          int64  `json:"expires_at,omitempty"`
	MachineFingerprint string `json:"machine_fingerprint,omitempty"`
	IdentitySource     string `json:"identity_source,omitempty"`
	UpdatedAt          int64  `json:"updated_at"`
}

var agentIdentityMu sync.Mutex

func AgentIdentityPath(configDir string) string {
	return filepath.Join(configDir, ".n9e-agent", "identity.json")
}

func LoadAgentIdentity(configDir string) (*AgentIdentity, error) {
	agentIdentityMu.Lock()
	defer agentIdentityMu.Unlock()
	return loadAgentIdentityLocked(configDir)
}

func loadAgentIdentityLocked(configDir string) (*AgentIdentity, error) {
	primary := AgentIdentityPath(configDir)
	data, err := os.ReadFile(primary)
	if err != nil {
		backup, backupErr := os.ReadFile(primary + ".bak")
		if backupErr == nil {
			data, err = backup, nil
		}
	}
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var identity AgentIdentity
	if err := json.Unmarshal(data, &identity); err != nil {
		return nil, fmt.Errorf("decode agent identity: %w", err)
	}
	if identity.AgentID == "" {
		return nil, errors.New("agent identity file has an empty agent_id")
	}
	return &identity, nil
}

// EnsureAgentIdentity derives AgentID from a stable platform/hardware identity.
// The identity file is only a cache: its AgentID is never trusted until the
// current machine fingerprint has been collected and compared.
func EnsureAgentIdentity(configDir string) (*AgentIdentity, error) {
	agentIdentityMu.Lock()
	defer agentIdentityMu.Unlock()

	fingerprint, source, err := machineFingerprint()
	if err != nil {
		return nil, fmt.Errorf("cannot establish stable machine identity: %w; automatic enrollment is disabled to avoid duplicate AgentID", err)
	}
	identity, err := loadAgentIdentityLocked(configDir)
	if err != nil {
		return nil, err
	}

	if identity != nil {
		// One-time compatibility migration: an older identity file has no
		// fingerprint. Preserve its AgentID/credential on this machine and bind
		// it to the detected hardware identity. After this write, copying the
		// directory to another machine is detected on the next start.
		if identity.MachineFingerprint == "" {
			identity.MachineFingerprint = fingerprint
			identity.IdentitySource = source
			identity.UpdatedAt = time.Now().Unix()
			if err := saveAgentIdentityLocked(configDir, identity); err != nil {
				return nil, err
			}
			return identity, nil
		}
		if identity.MachineFingerprint == fingerprint {
			// Keep a prior credential and AgentID stable across OS reinstall,
			// provided the platform instance identity itself remains stable.
			return identity, nil
		}
	}

	// New machine or copied Categraf directory: derive a deterministic UUID
	// from the machine fingerprint and discard credentials copied from the
	// previous machine. Server enrollment token remains mandatory.
	agentID := agentIDFromFingerprint(fingerprint)
	identity = &AgentIdentity{
		AgentID:            agentID,
		MachineFingerprint: fingerprint,
		IdentitySource:     source,
		UpdatedAt:          time.Now().Unix(),
	}
	if err := saveAgentIdentityLocked(configDir, identity); err != nil {
		return nil, err
	}
	return identity, nil
}

// machineFingerprint returns a stable identifier exposed by firmware or the
// hypervisor. It deliberately does not use machine-id, hostname, MAC, or disk
// serial: those can change on reinstall, network changes, or disk replacement.
var machineIdentityProvider = detectMachineIdentity

func machineFingerprint() (string, string, error) {
	raw, source, err := machineIdentityProvider()
	if err != nil {
		return "", "", err
	}
	raw = strings.ToLower(strings.TrimSpace(raw))
	compact := strings.NewReplacer("-", "", ":", "", " ", "", "{", "", "}", "").Replace(raw)
	if len(compact) != 32 {
		return "", "", fmt.Errorf("platform hardware UUID has invalid length %d (expected 32 hexadecimal characters)", len(compact))
	}
	if _, decodeErr := hex.DecodeString(compact); decodeErr != nil {
		return "", "", fmt.Errorf("platform hardware UUID is not hexadecimal: %w", decodeErr)
	}
	if compact == "00000000000000000000000000000000" || compact == "ffffffffffffffffffffffffffffffff" {
		return "", "", errors.New("platform returned a placeholder hardware UUID")
	}
	sum := sha256.Sum256([]byte("n9e-machine-identity-v1:" + source + ":" + compact))
	return hex.EncodeToString(sum[:]), source, nil
}

func agentIDFromFingerprint(fingerprint string) string {
	sum := sha256.Sum256([]byte("n9e-agent-id-v1:" + fingerprint))
	b := sum[:16]
	// UUID version 5 layout (SHA-256-derived namespace UUID).
	b[6] = (b[6] & 0x0f) | 0x50
	b[8] = (b[8] & 0x3f) | 0x80
	h := hex.EncodeToString(b)
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

func detectMachineIdentity() (string, string, error) {
	switch runtime.GOOS {
	case "linux":
		candidates := []string{"/sys/class/dmi/id/product_uuid", "/sys/devices/virtual/dmi/id/product_uuid"}
		for _, path := range candidates {
			b, err := os.ReadFile(path)
			if err == nil && strings.TrimSpace(string(b)) != "" {
				return string(b), "smbios_system_uuid", nil
			}
		}
		return "", "", errors.New("SMBIOS System UUID is unavailable; configure a unique platform UUID")
	case "windows":
		// Win32_ComputerSystemProduct.UUID is backed by SMBIOS and survives
		// Windows reinstall. PowerShell is used instead of deprecated WMIC.
		out, err := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", "(Get-CimInstance Win32_ComputerSystemProduct).UUID").Output()
		if err != nil {
			return "", "", fmt.Errorf("read SMBIOS UUID through PowerShell: %w", err)
		}
		return strings.TrimSpace(string(out)), "smbios_system_uuid", nil
	case "darwin":
		out, err := exec.Command("ioreg", "-rd1", "-c", "IOPlatformExpertDevice").Output()
		if err != nil {
			return "", "", fmt.Errorf("read IOPlatformUUID: %w", err)
		}
		for _, line := range strings.Split(string(out), "\n") {
			if strings.Contains(line, "IOPlatformUUID") {
				parts := strings.Split(line, "=")
				if len(parts) == 2 {
					return strings.Trim(strings.TrimSpace(parts[1]), `"`), "io_platform_uuid", nil
				}
			}
		}
		return "", "", errors.New("IOPlatformUUID is unavailable")
	default:
		return "", "", fmt.Errorf("unsupported operating system %q", runtime.GOOS)
	}
}

// ClearAgentCredential removes only the per-Agent credential while keeping the
// stable AgentID. The next heartbeat can then retry enrollment with a configured
// batch ticket after an explicit credential rejection, or after the server
// specifically identifies a retired Agent and requests a fresh enrollment ticket.
// The server still validates that ticket and denies revoked/quarantined Agents.
func ClearAgentCredential(configDir string) error {
	agentIdentityMu.Lock()
	defer agentIdentityMu.Unlock()
	identity, err := loadAgentIdentityLocked(configDir)
	if err != nil {
		return err
	}
	if identity == nil {
		return nil
	}
	identity.Credential = ""
	identity.ExpiresAt = 0
	identity.UpdatedAt = time.Now().Unix()
	return saveAgentIdentityLocked(configDir, identity)
}

func SaveAgentCredential(configDir, agentID, credential string, expiresAt int64) error {
	agentIdentityMu.Lock()
	defer agentIdentityMu.Unlock()
	identity, err := loadAgentIdentityLocked(configDir)
	if err != nil {
		return err
	}
	if identity == nil {
		identity = &AgentIdentity{AgentID: agentID}
	}
	if agentID != "" && identity.AgentID != agentID {
		// The registry may return the canonical legacy AgentID when a machine
		// with the same enrolled fingerprint is reinstalled. The response is
		// delivered only after the enrollment ticket has been validated. Keep
		// the server's canonical ID so subsequent heartbeats use the same row.
		if identity.MachineFingerprint == "" {
			return fmt.Errorf("cannot adopt server agent_id without a machine fingerprint")
		}
		identity.AgentID = agentID
	}
	if credential != "" {
		identity.Credential = credential
	}
	identity.ExpiresAt = expiresAt
	identity.UpdatedAt = time.Now().Unix()
	return saveAgentIdentityLocked(configDir, identity)
}

func saveAgentIdentityLocked(configDir string, identity *AgentIdentity) error {
	dir := filepath.Dir(AgentIdentityPath(configDir))
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(identity, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".identity-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	ok := false
	defer func() {
		_ = tmp.Close()
		if !ok {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0600); err != nil {
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	dest := AgentIdentityPath(configDir)
	// Unix rename atomically replaces an existing file. Windows may reject
	// rename-over-existing, so keep a backup and restore it if replacement fails.
	if err := os.Rename(tmpName, dest); err != nil {
		backup := dest + ".bak"
		_ = os.Remove(backup)
		if moveErr := os.Rename(dest, backup); moveErr != nil && !errors.Is(moveErr, os.ErrNotExist) {
			return fmt.Errorf("backup previous agent identity: %w (original replace error: %v)", moveErr, err)
		}
		if replaceErr := os.Rename(tmpName, dest); replaceErr != nil {
			_ = os.Rename(backup, dest)
			return fmt.Errorf("replace agent identity: %w", replaceErr)
		}
		_ = os.Remove(backup)
	}
	ok = true
	return nil
}
