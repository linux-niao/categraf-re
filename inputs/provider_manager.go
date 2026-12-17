package inputs

import (
	"fmt"
	"log"
	"strings"

	"flashcat.cloud/categraf/config"
	"flashcat.cloud/categraf/pkg/cfg"
)

const inputFilePrefix = "input."

type InputOperation interface {
	RegisterInput(string, []cfg.ConfigWithFormat)
	DeregisterInput(string, string)
}

// FormatInputName providerName + '.' + inputKey
func FormatInputName(provider, inputKey string) string {
	return provider + "." + inputKey
}

// ParseInputName parse name into providerName and inputName
func ParseInputName(name string) (string, string) {
	data := strings.SplitN(name, ".", 2)
	if len(data) == 0 {
		return "", ""
	}
	if len(data) == 1 {
		return "", data[0]
	}
	return data[0], data[1]
}

// Provider InputProvider的抽象，可以实现此抽象来提供个性化的插件配置能力，如从远端定时读取配置等
type Provider interface {
	// Name 用于给input加前缀使用
	Name() string

	// StartReloader Provider初始化后会调用此方法
	// 可以根据需求实现定时加载配置的逻辑
	StartReloader()

	StopReloader()

	// LoadConfig 加载配置的方法，如果配置改变，返回true；提供给 StartReloader 以及 HUP信号的Reload使用
	LoadConfig() (bool, error)

	// GetInputs 获取当前Provider提供了哪些插件
	GetInputs() ([]string, error)

	// GetInputConfig 获取input的配置，注意处理时先判断配置是否在provider中，如果在provider并且读取错误再返回error
	GetInputConfig(inputName string) ([]cfg.ConfigWithFormat, error)

	// 加载 input 的配置
	LoadInputConfig([]cfg.ConfigWithFormat, Input) (map[string]Input, error)
}

func NewProvider(c *config.ConfigType, op InputOperation) ([]Provider, error) {
	if c.Ibex != nil && c.Ibex.UseGRPC {
		if !c.Ibex.Enable {
			return nil, fmt.Errorf("ibex.use_grpc=true requires ibex.enable=true")
		}
		identity, identityErr := config.LoadAgentIdentity(c.ConfigDir)
		hasCredential := identityErr == nil && identity != nil && strings.TrimSpace(identity.Credential) != ""
		hasBootstrap := strings.TrimSpace(c.Ibex.EnrollmentToken) != ""
		hasLegacyToken := strings.TrimSpace(c.Ibex.GRPCToken) != ""
		if identityErr != nil {
			return nil, fmt.Errorf("load local agent identity: %w", identityErr)
		}
		if !hasCredential && !hasBootstrap && !hasLegacyToken {
			return nil, fmt.Errorf("ibex.use_grpc=true requires ibex.enrollment_token on first install, or an existing agent credential")
		}
		if c.Heartbeat == nil || !c.Heartbeat.Enable {
			if !hasCredential && !hasLegacyToken {
				return nil, fmt.Errorf("HTTP heartbeat must be enabled for automatic Agent enrollment")
			}
		}
		if len(c.Ibex.Servers) == 0 {
			return nil, fmt.Errorf("ibex.servers must contain at least one address when ibex.use_grpc=true")
		}
	}
	log.Println("I! use input provider:", c.Global.Providers)
	// 不添加provider配置 则默认使用local
	// 兼容老版本
	if len(c.Global.Providers) == 0 {
		c.Global.Providers = append(c.Global.Providers, "local")
	}
	providers := make([]Provider, 0, len(c.Global.Providers))
	record := make(map[string]struct{})
	for _, p := range c.Global.Providers {
		name := strings.ToLower(p)
		if _, ok := record[name]; ok {
			log.Println("W! duplicate input provider:", name)
			continue
		} else {
			record[name] = struct{}{}
		}
		switch name {
		case "http":
			if c.Ibex != nil && c.Ibex.UseGRPC {
				log.Println("I! skip HTTP Provider because IBEX gRPC mode replaces N9E HTTP config polling")
				continue
			}
			provider, err := newHTTPProvider(c, op)
			if err != nil {
				return nil, err
			}
			providers = append(providers, provider)
		case "local":
			provider, err := newLocalProvider(c)
			if err != nil {
				return nil, err
			}
			providers = append(providers, provider)
		default:
			panic("unsupported input provider: " + name)
		}
	}

	if c.Ibex != nil && c.Ibex.Enable && c.Ibex.UseGRPC {
		provider, err := newGRPCProvider(c, op)
		if err != nil {
			return nil, err
		}
		providers = append(providers, provider)
	}

	return providers, nil
}
