package inputs

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"flashcat.cloud/categraf/config"
	"flashcat.cloud/categraf/pkg/cfg"
	"flashcat.cloud/categraf/pkg/netx"
	"flashcat.cloud/categraf/pkg/set"
	"flashcat.cloud/categraf/pkg/tls"
)

// HTTPProvider provider a mechanism to get config from remote http server at a fixed interval
// If input config is changed, the provider will reload the input without reload whole agent
type (
	HTTPProvider struct {
		sync.RWMutex

		RemoteUrl    string
		ConfigDir    string
		Headers      []string
		AuthUsername string
		AuthPassword string

		Timeout        int
		ReloadInterval int

		tls.ClientConfig
		client       *http.Client
		stopCh       chan struct{}
		op           InputOperation
		providerName string
		grpcManaged  bool

		configMap map[string]map[string]*cfg.ConfigWithFormat
		version   string

		// forceFullSync is set whenever the local persisted snapshot is missing
		// or differs from the in-memory snapshot. The next HTTP request omits
		// the version so N9E returns a complete authoritative snapshot.
		forceFullSync bool

		// gRPC heartbeat integrity checks are throttled to avoid reading every
		// remote config file on every heartbeat.
		cacheIntegrityOK   bool
		lastIntegrityCheck time.Time

		cache    *innerCache
		add      *innerCache
		del      *innerCache
		reloadMu sync.Mutex
	}
	innerCache struct {
		lock   *sync.RWMutex
		record map[string]map[string]cfg.ConfigWithFormat
	}
)

func newInnerCache() *innerCache {
	return &innerCache{
		lock:   &sync.RWMutex{},
		record: make(map[string]map[string]cfg.ConfigWithFormat),
	}
}

func (ic *innerCache) get(inputName string) (map[string]cfg.ConfigWithFormat, bool) {
	var ret map[string]cfg.ConfigWithFormat
	ic.lock.RLock()
	defer ic.lock.RUnlock()

	if m, has := ic.record[inputName]; has {
		ret = make(map[string]cfg.ConfigWithFormat, len(m))
		for ik, iv := range m {
			ret[ik] = iv
		}
		return ret, true
	}
	return ret, false
}

func (ic innerCache) put(inputName string, config cfg.ConfigWithFormat) {
	ic.lock.Lock()
	defer ic.lock.Unlock()
	if ic.record[inputName] == nil {
		ic.record[inputName] = make(map[string]cfg.ConfigWithFormat)
	}
	ic.record[inputName][config.CheckSum()] = config
}

func (ic *innerCache) del(inputName string, sum string) {
	ic.lock.Lock()
	defer ic.lock.Unlock()
	if len(sum) == 0 {
		delete(ic.record, inputName)
		return
	}
	if _, ok := ic.record[inputName]; ok {
		delete(ic.record[inputName], sum)
	}
}

func (ic *innerCache) snapshot() map[string]map[string]cfg.ConfigWithFormat {
	ic.lock.RLock()
	defer ic.lock.RUnlock()
	clone := make(map[string]map[string]cfg.ConfigWithFormat, len(ic.record))
	for k, v := range ic.record {
		innerClone := make(map[string]cfg.ConfigWithFormat, len(v))
		for ik, iv := range v {
			innerClone[ik] = iv
		}
		clone[k] = innerClone
	}
	return clone
}

func (ic *innerCache) len() int {
	ic.lock.Lock()
	defer ic.lock.Unlock()
	return len(ic.record)
}

type httpProviderResponse struct {
	// version is signature of the current effective config set.
	Version string `json:"version"`

	// ConfigMap (InputName -> Config), if version is identical, server side can set Config to nil.
	Configs map[string]map[string]*cfg.ConfigWithFormat `json:"configs"`

	// DisabledPlugins carries authoritative tombstones for plugins disabled
	// before this Agent's first sync or while its local cache was lost.
	DisabledPlugins []string `json:"disabled_plugins,omitempty"`
}

func (hrp *HTTPProvider) Name() string {
	if hrp.providerName != "" {
		return hrp.providerName
	}
	return "http"
}

func newHTTPProvider(c *config.ConfigType, op InputOperation) (*HTTPProvider, error) {
	if c.HTTPProviderConfig == nil {
		return nil, fmt.Errorf("no http provider config found")
	}

	provider := &HTTPProvider{
		RemoteUrl:      c.HTTPProviderConfig.RemoteUrl,
		ConfigDir:      c.ConfigDir,
		Headers:        c.HTTPProviderConfig.Headers,
		AuthUsername:   c.HTTPProviderConfig.AuthUsername,
		AuthPassword:   c.HTTPProviderConfig.AuthPassword,
		ClientConfig:   c.HTTPProviderConfig.ClientConfig,
		Timeout:        c.HTTPProviderConfig.Timeout,
		ReloadInterval: c.HTTPProviderConfig.ReloadInterval,
		stopCh:         make(chan struct{}, 1),
		op:             op,
		cache:          newInnerCache(),
	}

	if err := provider.check(); err != nil {
		return nil, err
	}

	// Restore the last known remote snapshot before contacting N9E. This keeps
	// remote-managed inputs running across agent restarts during a controller
	// outage and lets LocalProvider see which plugins are remotely managed.
	manifest, persisted, err := loadPersistedRemoteConfigs(provider.ConfigDir)
	if err != nil {
		return nil, fmt.Errorf("load persisted remote configs: %w", err)
	}
	provider.configMap = persisted
	provider.version = manifest.Version
	healthy, integrityErr := remoteConfigSnapshotIntact(provider.ConfigDir, provider.version, provider.configMap)
	provider.forceFullSync = integrityErr != nil || !healthy
	if provider.forceFullSync {
		// Do not advertise a manifest version when one or more of its local
		// files could not be restored. The HTTP request below will omit this
		// version and demand a full snapshot, including for an unchanged N9E
		// version. The manifest remains on disk to preserve managed tombstones.
		manifestVersion := provider.version
		provider.version = ""
		log.Printf("W! http provider: persisted remote config cache is incomplete; local version invalidated (manifest_version=%s); next request will force a full sync (err=%v)", manifestVersion, integrityErr)
	}
	provider.cache = newInnerCache()
	for inputName, entries := range persisted {
		for _, remoteConfig := range entries {
			provider.cache.put(inputName, *remoteConfig)
		}
	}

	return provider, nil
}

func (hrp *HTTPProvider) check() error {
	if hrp.Timeout <= 0 {
		hrp.Timeout = 5
	}

	if hrp.ReloadInterval <= 0 {
		hrp.ReloadInterval = 120
	}

	if !strings.HasPrefix(hrp.RemoteUrl, "http") {
		return fmt.Errorf("http provider: bad remote url config: %s", hrp.RemoteUrl)
	}

	tlsc, err := hrp.TLSConfig()
	if err != nil {
		return err
	}

	hrp.client = netx.HTTPClientFromEnv(&http.Client{
		Timeout: time.Duration(hrp.Timeout) * time.Second,
		Transport: &http.Transport{
			TLSClientConfig: tlsc,
		},
	})

	return nil
}

func (hrp *HTTPProvider) doReq() (*httpProviderResponse, error) {
	req, err := http.NewRequest("GET", hrp.RemoteUrl, nil)
	if err != nil {
		log.Println("E! http provider: build reload config request error:", err)
		return nil, err
	}

	for i := 0; i < len(hrp.Headers); i += 2 {
		req.Header.Add(hrp.Headers[i], hrp.Headers[i+1])
		if hrp.Headers[i] == "Host" {
			req.Host = hrp.Headers[i+1]
		}
	}

	if hrp.AuthUsername != "" || hrp.AuthPassword != "" {
		req.SetBasicAuth(hrp.AuthUsername, hrp.AuthPassword)
	}

	// build query parameters
	q := req.URL.Query()
	for k, v := range config.GlobalLabels() {
		q.Add(k, v)
	}
	q.Add("timestamp", fmt.Sprint(time.Now().Unix()))
	requestVersion := hrp.version
	if hrp.forceFullSync {
		requestVersion = ""
	}
	q.Add("version", requestVersion)
	q.Add("agent_hostname", config.Config.GetHostname())
	req.URL.RawQuery = q.Encode()

	resp, err := hrp.client.Do(req)
	if err != nil {
		log.Println("E! http provider: request reload config error:", err)
		return nil, err
	}
	defer resp.Body.Close()
	respData, err := io.ReadAll(resp.Body)
	if err != nil {
		log.Println("E! http provider: request reload config error:", err)
		return nil, err
	}

	confResp := &httpProviderResponse{}
	err = json.Unmarshal(respData, confResp)
	if err != nil {
		log.Println("E! http provider: unmarshal result error:", err)
		return nil, err
	}

	// Preserve nil to distinguish an omitted/unchanged payload from an
	// explicit empty snapshot. A changed version with no configs map must not
	// accidentally delete every persisted input.
	if confResp.Configs == nil {
		return confResp, nil
	}

	// set checksum for each config
	newCfg := make(map[string]map[string]*cfg.ConfigWithFormat)
	for k := range confResp.Configs {
		lk := strings.TrimPrefix(strings.ToLower(k), "input.")
		if _, ok := newCfg[lk]; !ok {
			newCfg[lk] = make(map[string]*cfg.ConfigWithFormat)
		}
		for kk, vv := range confResp.Configs[k] {
			if vv == nil {
				return nil, fmt.Errorf("http provider: nil config for input %s checksum %s", lk, kk)
			}
			vv.SetCheckSum(kk)
			newCfg[lk][kk] = vv
		}
	}
	confResp.Configs = newCfg

	return confResp, nil
}

func (hrp *HTTPProvider) LoadConfig() (bool, error) {
	if hrp.grpcManaged {
		// gRPC snapshots are applied by the IBEX stream handler, not polled.
		return false, nil
	}
	hrp.reloadMu.Lock()
	defer hrp.reloadMu.Unlock()

	log.Println("I! http provider: start reload config from remote:", hrp.RemoteUrl)

	// Check the disk snapshot before sending its version. A version match is
	// only a valid optimization when every manifest-referenced file still
	// exists and matches the in-memory authoritative snapshot.
	healthy, integrityErr := remoteConfigSnapshotIntact(hrp.ConfigDir, hrp.version, hrp.configMap)
	if integrityErr != nil || !healthy {
		hrp.forceFullSync = true
		log.Printf("W! http provider: remote config cache is incomplete; forcing full sync (err=%v)", integrityErr)
	}

	confResp, err := hrp.doReq()
	if err != nil {
		log.Printf("W! http provider: request remote err: [%+v]", err)
		return false, err
	}

	// An unchanged version is safe to skip only when the local disk cache is
	// intact. When forceFullSync is set, the same remote version still needs
	// to be persisted again to recreate deleted or modified files.
	if confResp.Version == "" {
		return false, fmt.Errorf("http provider: remote response has an empty config version")
	}
	if confResp.Version == hrp.version && !hrp.forceFullSync {
		return false, nil
	}
	if confResp.Configs == nil {
		return false, fmt.Errorf("http provider: remote version %q returned no configs map; full snapshot required", confResp.Version)
	}
	log.Printf("I! remote version:%s, current version:%s", confResp.Version, hrp.version)

	// Delete empty entries before persisting. A plugin omitted from the full
	// snapshot is a remote disable/delete and is removed from the local files.
	for k, v := range confResp.Configs {
		if len(v) == 0 {
			delete(confResp.Configs, k)
		}
	}

	// Persist first. If disk write fails, do not update the in-memory version
	// or deregister the currently running inputs; the next poll will retry.
	if err := persistRemoteConfigSnapshotWithDisabled(hrp.ConfigDir, confResp.Version, confResp.Configs, confResp.DisabledPlugins); err != nil {
		return false, fmt.Errorf("http provider: persist remote config snapshot: %w", err)
	}
	configCount := 0
	for _, entries := range confResp.Configs {
		configCount += len(entries)
	}
	log.Printf("I! http provider: persisted remote snapshot version=%s plugins=%d configs=%d dir=%s", confResp.Version, len(confResp.Configs), configCount, hrp.ConfigDir)

	hrp.caculateDiff(confResp.Configs)
	changed := hrp.add.len()+hrp.del.len() > 0

	hrp.Lock()
	hrp.configMap = confResp.Configs
	hrp.version = confResp.Version
	hrp.forceFullSync = false
	hrp.Unlock()

	// A plugin may already be disabled before this Agent's first HTTP sync,
	// in which case there is no previous remote cache entry to produce a diff.
	// Explicitly stop any local instance for server-provided tombstones.
	if hrp.op != nil {
		for _, plugin := range confResp.DisabledPlugins {
			plugin = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(plugin), inputFilePrefix))
			if validRemoteInputName(plugin) {
				hrp.op.DeregisterInput(FormatInputName("local", plugin), "")
			}
		}
	}

	return changed, nil
}

func (hrp *HTTPProvider) serviceInput(inputKey string) bool {
	switch inputKey {
	case "zabbix":
		return true
	}
	return false
}

func (hrp *HTTPProvider) preStop(inputKey string) error {
	if hrp.serviceInput(inputKey) {
		if dcm, ok := hrp.del.get(inputKey); ok {
			for sum := range dcm {
				hrp.op.DeregisterInput(FormatInputName(hrp.Name(), inputKey), sum)
			}
			time.Sleep(time.Duration(1) * time.Second)
		}
	}
	return nil
}

func (hrp *HTTPProvider) applyDiff() {
	if hrp.add.len() > 0 {
		log.Printf("I! %s provider: new or updated inputs: %v", hrp.Name(), hrp.add)
		for inputKey, cm := range hrp.add.snapshot() {
			// Remote configuration has precedence over local files. Stop an
			// existing local instance before registering a remote-managed one.
			hrp.op.DeregisterInput(FormatInputName("local", inputKey), "")
			hrp.preStop(inputKey)
			for _, conf := range cm {
				hrp.op.RegisterInput(FormatInputName(hrp.Name(), inputKey), []cfg.ConfigWithFormat{conf})
			}
		}
	}
	if hrp.del.len() > 0 {
		log.Printf("I! %s provider: deleted inputs: %v", hrp.Name(), hrp.del)
		for inputKey, cm := range hrp.del.snapshot() {
			if hrp.serviceInput(inputKey) {
				if _, hasReplacement := hrp.add.get(inputKey); hasReplacement {
					continue
				}
			}
			for sum := range cm {
				hrp.op.DeregisterInput(FormatInputName(hrp.Name(), inputKey), sum)
			}
		}
	}
}

func (hrp *HTTPProvider) StartReloader() {
	if hrp.grpcManaged {
		return
	}
	go func() {
		for {
			select {
			case <-time.After(time.Duration(hrp.ReloadInterval) * time.Second):
				changed, err := hrp.LoadConfig()
				if err != nil {
					continue
				}
				if changed {
					hrp.applyDiff()
				}
			case <-hrp.stopCh:
				return
			}
		}
	}()
}

func (hrp *HTTPProvider) StopReloader() {
	if hrp.grpcManaged {
		return
	}
	select {
	case hrp.stopCh <- struct{}{}:
	default:
	}
}

func (hrp *HTTPProvider) GetInputs() ([]string, error) {
	hrp.RLock()
	defer hrp.RUnlock()

	inputs := make([]string, 0, len(hrp.configMap))
	for k := range hrp.configMap {
		inputs = append(inputs, k)
	}

	return inputs, nil
}

func (hrp *HTTPProvider) GetInputConfig(inputKey string) ([]cfg.ConfigWithFormat, error) {
	hrp.RLock()
	defer hrp.RUnlock()

	cfgs := make([]cfg.ConfigWithFormat, 0, len(hrp.configMap[inputKey]))
	if configs, has := hrp.configMap[inputKey]; has {
		for _, v := range configs {
			cfgs = append(cfgs, *v)
		}
		return cfgs, nil
	}

	return nil, nil
}

func (hrp *HTTPProvider) caculateDiff(newConfigs map[string]map[string]*cfg.ConfigWithFormat) {
	hrp.add = newInnerCache()
	hrp.del = newInnerCache()
	cache := newInnerCache()
	for inputKey, configs := range newConfigs {
		for _, inputConfig := range configs {
			if config.Config.DebugMode {
				log.Println("D!: inputKey:", inputKey, "config sum:", inputConfig.CheckSum())
			}
			cache.put(inputKey, *inputConfig)
		}
	}
	// cache map[string]map[string]cfg.ConfigWithFormat
	// the second string is config's checksum , compute by n9e server
	// trust server compute result and agent only executes changes
	for inputKey, configMap := range cache.snapshot() {
		if oldConfigMap, has := hrp.cache.get(inputKey); has {
			newConfig := set.NewWithLoad[string, cfg.ConfigWithFormat](configMap)
			oldConfig := set.NewWithLoad[string, cfg.ConfigWithFormat](oldConfigMap)
			add, _, del := newConfig.Diff(oldConfig)
			for sum := range add {
				if config.Config.DebugMode {
					log.Println("D!: add config:", inputKey, "config sum:", sum)
				}
				hrp.add.put(inputKey, configMap[sum])
			}
			for sum := range del {
				if config.Config.DebugMode {
					log.Println("D!: delete config:", inputKey, "config sum:", sum)
				}
				hrp.del.put(inputKey, oldConfigMap[sum])
			}
		} else {
			for _, inputConfig := range configMap {
				if config.Config.DebugMode {
					log.Println("D!: add config:", inputKey, "config sum:", inputConfig.CheckSum())
				}
				hrp.add.put(inputKey, inputConfig)
			}
		}
	}

	for inputKey, configMap := range hrp.cache.snapshot() {
		if _, has := cache.get(inputKey); !has {
			for _, inputConfig := range configMap {
				if config.Config.DebugMode {
					log.Println("D!: delete config:", inputKey, "config sum:", inputConfig.CheckSum())
				}
				hrp.del.put(inputKey, inputConfig)
			}
		}
	}
	if hrp.add.len()+hrp.del.len() > 0 {
		hrp.Lock()
		hrp.cache = cache
		hrp.Unlock()
	}

}

func (hrp *HTTPProvider) LoadInputConfig(configs []cfg.ConfigWithFormat, input Input) (map[string]Input, error) {
	inputs := make(map[string]Input)
	for _, c := range configs {
		nInput := input.Clone()
		err := cfg.LoadSingleConfig(c, nInput)
		if err != nil {
			log.Println("E! load http config error:", err)
			if config.Config.DebugMode {
				log.Printf("D! config:%+v load error:%s", c, err)
			}
			continue
		}
		inputs[c.CheckSum()] = nInput
	}
	return inputs, nil
}
