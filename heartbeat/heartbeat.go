package heartbeat

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	osExec "os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"

	keyset "flashcat.cloud/categraf/set/key"

	cpuUtil "github.com/shirou/gopsutil/v4/cpu"

	"flashcat.cloud/categraf/config"
	"flashcat.cloud/categraf/inputs/system"
	"flashcat.cloud/categraf/pkg/cmdx"
	"flashcat.cloud/categraf/pkg/netx"
)

const collinterval = 3

var lastPendingLogAt int64

type (
	HeartbeatResponse struct {
		Data UpdateInfo `json:"dat"`
		Msg  string     `json:"err"`
	}
	UpdateInfo struct {
		NewVersion          string `json:"new_version"`
		UpdateURL           string `json:"download_url"`
		AgentID             string `json:"agent_id"`
		AgentStatus         string `json:"agent_status"`
		AgentCredential     string `json:"agent_credential"`
		CredentialExpiresAt int64  `json:"credential_expires_at"`
		Message             string `json:"message"`
	}
)

func Work() {
	conf := config.Config.Heartbeat

	if conf == nil || !conf.Enable {
		return
	}

	ps := system.NewSystemPS()

	interval := conf.Interval
	if interval <= 4 {
		interval = 4
	}

	client, err := newHTTPClient()
	if err != nil {
		log.Println("E! failed to create heartbeat client:", err)
		return
	}

	duration := time.Second * time.Duration(interval-collinterval)

	for {
		work(ps, client)
		time.Sleep(duration)
	}
}

func newHTTPClient() (*http.Client, error) {
	proxy, err := config.Config.Heartbeat.Proxy()
	if err != nil {
		return nil, err
	}

	timeout := time.Duration(config.Config.Heartbeat.Timeout) * time.Millisecond

	trans := &http.Transport{
		Proxy: proxy,
		DialContext: netx.DialContextFromEnv(&net.Dialer{
			Timeout: time.Duration(config.Config.Heartbeat.DialTimeout) * time.Millisecond,
		}),
		ResponseHeaderTimeout: timeout,
		MaxIdleConnsPerHost:   config.Config.Heartbeat.MaxIdleConnsPerHost,
	}

	heartbeatURL := config.Config.Heartbeat.Url
	if config.Config.Ibex != nil && config.Config.Ibex.UseGRPC {
		if agentURL := strings.TrimSpace(config.Config.Heartbeat.AgentURL); agentURL != "" {
			heartbeatURL = agentURL
		} else {
			heartbeatURL = enrollmentHeartbeatURL(heartbeatURL)
		}
	}
	parsedURL, parseErr := url.Parse(heartbeatURL)
	if parseErr != nil {
		return nil, fmt.Errorf("invalid heartbeat URL: %w", parseErr)
	}
	if config.Config.Ibex != nil && config.Config.Ibex.UseGRPC && parsedURL.Scheme != "https" && !config.Config.Heartbeat.AllowInsecureAgentAuth {
		return nil, fmt.Errorf("gRPC auto-enrollment sends an agent credential; heartbeat agent_url must use HTTPS (or explicitly set allow_insecure_agent_auth=true for an isolated test environment)")
	}
	if strings.EqualFold(parsedURL.Scheme, "https") {
		config.Config.Heartbeat.UseTLS = true
		tlsCfg, err := config.Config.Heartbeat.TLSConfig()
		if err != nil {
			log.Println("E! failed to init tls:", err)
			return nil, err
		}

		trans.TLSClientConfig = tlsCfg
	}

	client := &http.Client{
		Transport: trans,
		Timeout:   timeout,
	}

	return client, nil
}

func version() string {
	components := strings.Split(config.Version, "-")
	switch len(components) {
	case 2:
		return components[0]
	case 3, 4:
		return components[0] + "-" + components[1]
	}
	return config.Version
}

func debug() bool {
	return config.Config.DebugMode && strings.Contains(config.Config.InputFilters, keyset.HeartbeatAgent)
}

func work(ps *system.SystemPS, client *http.Client) {
	cpuUsagePercent := cpuUsage(ps)
	hostname := config.Config.GetHostname()
	memUsagePercent := memUsage(ps)

	shortVersion := version()
	hostIP := config.Config.GetHostIP()
	useGRPCEnrollment := config.Config.Ibex != nil && config.Config.Ibex.UseGRPC
	var identity *config.AgentIdentity
	if useGRPCEnrollment {
		var identityErr error
		identity, identityErr = config.EnsureAgentIdentity(config.Config.ConfigDir)
		if identityErr != nil {
			log.Println("E! failed to load/create agent identity:", identityErr)
			return
		}
	}
	data := map[string]interface{}{
		"agent_version": shortVersion,
		"os":            runtime.GOOS,
		"arch":          runtime.GOARCH,
		"hostname":      hostname,
		"cpu_num":       runtime.NumCPU(),
		"cpu_util":      cpuUsagePercent,
		"mem_util":      memUsagePercent,
		"global_labels": config.GlobalLabels(),
		"host_ip":       hostIP,
	}
	if useGRPCEnrollment {
		enrollmentToken := ""
		if identity.Credential == "" || (identity.ExpiresAt > 0 && identity.ExpiresAt <= time.Now().Unix()) {
			enrollmentToken = config.Config.Ibex.EnrollmentToken
		}
		data["agent_id"] = identity.AgentID
		data["machine_fingerprint"] = identity.MachineFingerprint
		data["identity_source"] = identity.IdentitySource
		data["agent_credential"] = identity.Credential
		data["enrollment_token"] = enrollmentToken
	}

	if ext, err := collectSystemInfo(); err == nil {
		data["extend_info"] = ext
		if cpuInfo, ok := ext.CPU.(map[string]string); ok {
			cpuNum := cpuInfo["cpu_logical_processors"]
			if num, err := strconv.Atoi(cpuNum); err == nil {
				data["cpu_num"] = num
			}
		}
	} else {
		log.Println("E! failed to collect system info:", err)
	}

	data["unixtime"] = time.Now().UnixMilli()
	bs, err := json.Marshal(data)
	if err != nil {
		log.Println("E! failed to marshal heartbeat request:", err)
		return
	}

	var buf bytes.Buffer
	g := gzip.NewWriter(&buf)
	if _, err = g.Write(bs); err != nil {
		log.Println("E! failed to write gzip buffer:", err)
	}

	if err = g.Close(); err != nil {
		log.Println("E! failed to close gzip buffer:", err)
		return
	}
	if debug() {
		// Never write enrollment tickets or long-lived Agent credentials to logs.
		safePayload := make(map[string]interface{}, len(data))
		for key, value := range data {
			safePayload[key] = value
		}
		if safePayload["agent_credential"] != nil && safePayload["agent_credential"] != "" {
			safePayload["agent_credential"] = "[REDACTED]"
		}
		if safePayload["enrollment_token"] != nil && safePayload["enrollment_token"] != "" {
			safePayload["enrollment_token"] = "[REDACTED]"
		}
		safeBytes, marshalErr := json.Marshal(safePayload)
		if marshalErr == nil {
			log.Printf("D! heartbeat request: %s", string(safeBytes))
		}
	}

	req, err := http.NewRequest("POST", heartbeatURLForRequest(), &buf)
	if err != nil {
		log.Println("E! failed to new heartbeat request:", err)
		return
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Content-Encoding", "gzip")
	req.Header.Set("User-Agent", "categraf/"+hostIP)

	for i := 0; i < len(config.Config.Heartbeat.Headers); i += 2 {
		req.Header.Add(config.Config.Heartbeat.Headers[i], config.Config.Heartbeat.Headers[i+1])
		if config.Config.Heartbeat.Headers[i] == "Host" {
			req.Host = config.Config.Heartbeat.Headers[i+1]
		}
	}

	if config.Config.Heartbeat.BasicAuthPass != "" {
		req.SetBasicAuth(config.Config.Heartbeat.BasicAuthUser, config.Config.Heartbeat.BasicAuthPass)
	}

	res, err := client.Do(req)
	if err != nil {
		log.Println("E! failed to do heartbeat:", err)
		return
	}

	defer res.Body.Close()
	bs, err = io.ReadAll(res.Body)
	if err != nil {
		log.Println("E! failed to read heartbeat response body:", err, " status code:", res.StatusCode)
		return
	}

	if res.StatusCode/100 != 2 {
		// An explicit 401 credential rejection can retry with the configured
		// EnrollmentToken. A 403 only triggers this for the precise retired state;
		// revoked/quarantined identities remain hard-denied. The server accepts
		// that new ticket only when it differs from the retired agent's old ticket.
		if useGRPCEnrollment && identity != nil && identity.Credential != "" && strings.TrimSpace(config.Config.Ibex.EnrollmentToken) != "" {
			credentialRejected := shouldClearCredentialForRejection(res.StatusCode, bs)
			retiredReenrollment := shouldClearCredentialForRetiredReenrollment(res.StatusCode, bs)
			if credentialRejected || retiredReenrollment {
				if clearErr := config.ClearAgentCredential(config.Config.ConfigDir); clearErr != nil {
					log.Println("E! failed to clear rejected Agent credential:", clearErr)
				} else if retiredReenrollment {
					log.Println("W! retired Agent credential cleared; retrying enrollment with the newly configured ticket")
				} else {
					log.Println("W! Agent credential was explicitly rejected; the next heartbeat will retry enrollment")
				}
			}
		}
		// The enrollment endpoint should not echo credentials, but avoid
		// dumping an arbitrary response body into logs in case a proxy does.
		log.Println("E! heartbeat status code:", res.StatusCode, " response:", truncateLogBody(bs, 512))
		return
	}

	hr := HeartbeatResponse{}
	err = json.Unmarshal(bs, &hr)
	if err != nil {
		log.Println("W! failed to unmarshal heartbeat response:", err)
		return
	}
	if debug() {
		safeResponse := hr
		if safeResponse.Data.AgentCredential != "" {
			safeResponse.Data.AgentCredential = "[REDACTED]"
		}
		safeBytes, marshalErr := json.Marshal(safeResponse)
		if marshalErr == nil {
			log.Printf("D! heartbeat response: %s status_code=%d", string(safeBytes), res.StatusCode)
		}
	}
	if useGRPCEnrollment && (hr.Data.AgentStatus == "retired" || hr.Data.AgentStatus == "revoked" || hr.Data.AgentStatus == "quarantined") {
		log.Printf("E! this Categraf agent is %s and has been denied by Nightingale", hr.Data.AgentStatus)
		return
	}
	if useGRPCEnrollment && hr.Data.AgentStatus == "pending" && time.Now().Unix()-lastPendingLogAt >= 60 {
		log.Printf("W! Categraf enrollment is pending administrator approval: agent_id=%s message=%s", identity.AgentID, hr.Data.Message)
		lastPendingLogAt = time.Now().Unix()
	}
	if useGRPCEnrollment && hr.Data.AgentCredential != "" {
		if err := config.SaveAgentCredential(config.Config.ConfigDir, hr.Data.AgentID, hr.Data.AgentCredential, hr.Data.CredentialExpiresAt); err != nil {
			log.Println("E! failed to save renewed agent credential:", err)
			return
		}
		log.Printf("I! Nightingale agent credential saved agent_id=%s expires_at=%d", hr.Data.AgentID, hr.Data.CredentialExpiresAt)
	}
	if len(hr.Data.NewVersion) != 0 && len(hr.Data.UpdateURL) != 0 && hr.Data.NewVersion != shortVersion && hr.Data.NewVersion != config.Version {
		var (
			out    bytes.Buffer
			stderr bytes.Buffer
		)
		exe, err := os.Executable()
		if err != nil {
			log.Println("E! failed to get current executable:", err)
			return
		}
		cmd := osExec.Command(exe, "-update", "-update_url", hr.Data.UpdateURL)
		cmd.Stdout = &out
		cmd.Stderr = &stderr
		err, timeout := cmdx.RunTimeout(cmd, time.Second*300)
		if timeout {
			log.Printf("E! exec %s timeout", cmd.String())
			return
		}
		if err != nil {
			log.Println("E! failed to update categraf:", err, "stderr:", stderr.String(), "stdout:",
				out.String(), "command:", cmd.String())
			return
		}
		log.Printf("update categraf(%s) from %s success, new version: %s", version(), hr.Data.UpdateURL, hr.Data.NewVersion)
	}
}

func memUsage(ps *system.SystemPS) float64 {
	vm, err := ps.VMStat()
	if err != nil {
		log.Println("E! failed to get vmstat:", err)
		return 0
	}

	return vm.UsedPercent
}

func cpuUsage(ps system.PS) float64 {
	var (
		lastTotal  float64
		lastActive float64
		total      float64
		active     float64
	)

	// first
	times, err := ps.CPUTimes(false, true)
	if err != nil {
		log.Println("E! failed to collect cpu_util:", err)
		return 0
	}

	for _, cts := range times {
		lastTotal = totalCPUTime(cts)
		lastActive = activeCPUTime(cts)
		break
	}

	// sleep
	time.Sleep(time.Second * collinterval)

	// sencond
	times, err = ps.CPUTimes(false, true)
	if err != nil {
		log.Println("E! failed to collect cpu_util:", err)
		return 0
	}

	for _, cts := range times {
		total = totalCPUTime(cts)
		active = activeCPUTime(cts)
		break
	}

	// compute
	totalDelta := total - lastTotal
	if totalDelta < 0 {
		log.Println("W! current total CPU time is less than previous total CPU time")
		return 0
	}

	if totalDelta == 0 {
		return 0
	}

	return 100 * (active - lastActive) / totalDelta
}

func totalCPUTime(t cpuUtil.TimesStat) float64 {
	return system.TotalCPUTime(t)
}

func activeCPUTime(t cpuUtil.TimesStat) float64 {
	active := totalCPUTime(t) - t.Idle
	return active
}

func truncateLogBody(body []byte, max int) string {
	if max <= 0 || len(body) <= max {
		return string(body)
	}
	return string(body[:max]) + "...[truncated]"
}

func heartbeatURLForRequest() string {
	if config.Config.Ibex == nil || !config.Config.Ibex.UseGRPC {
		return config.Config.Heartbeat.Url
	}
	if agentURL := strings.TrimSpace(config.Config.Heartbeat.AgentURL); agentURL != "" {
		return agentURL
	}
	return enrollmentHeartbeatURL(config.Config.Heartbeat.Url)
}

// enrollmentHeartbeatURL upgrades only the standard legacy heartbeat path.
// Custom deployments should set [heartbeat].agent_url explicitly.
// shouldClearCredentialForRejection clears a persisted credential only when
// Center explicitly identifies it as rejected. Generic 401 responses can be
// caused by an invalid enrollment ticket or other request errors; 5xx/SQLite
// lock errors are transient and must never trigger credential rotation.
func shouldClearCredentialForRejection(statusCode int, body []byte) bool {
	return statusCode == http.StatusUnauthorized && bytes.Contains(
		bytes.ToLower(body),
		[]byte("agent_credential_rejected:"),
	)
}

// shouldClearCredentialForRetiredReenrollment only clears the local credential
// for a retired response that explicitly requests a fresh enrollment ticket.
// Revoked and quarantined agents remain hard-denied.
func shouldClearCredentialForRetiredReenrollment(statusCode int, body []byte) bool {
	return statusCode == http.StatusForbidden && bytes.Contains(
		bytes.ToLower(body),
		[]byte("agent is retired; a fresh enrollment token is required"),
	)
}

func enrollmentHeartbeatURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	switch strings.TrimRight(u.Path, "/") {
	case "/v1/n9e/heartbeat":
		u.Path = "/v1/n9e/agent/heartbeat"
		return u.String()
	default:
		return raw
	}
}
