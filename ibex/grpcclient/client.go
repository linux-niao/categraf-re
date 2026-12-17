//go:build !no_ibex

package grpcclient

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"flashcat.cloud/categraf/config"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
)

const (
	serviceName       = "n9e.ibex.v1.AgentControl"
	connectMethod     = "/n9e.ibex.v1.AgentControl/Connect"
	getTaskMetaMethod = "/n9e.ibex.v1.AgentControl/GetTaskMeta"
)

var streamDesc = &grpc.StreamDesc{StreamName: "Connect", ServerStreams: true, ClientStreams: true}

type Client struct {
	conn      *grpc.ClientConn
	stream    grpc.ClientStream
	streamCtx context.Context
	cancel    context.CancelFunc
	sendMu    sync.Mutex
}

func dialOptions(cfg *config.IbexConfig) ([]grpc.DialOption, error) {
	var creds credentials.TransportCredentials
	if cfg.GRPCUseTLS {
		tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: cfg.GRPCServerName}
		if cfg.GRPCCAFile != "" {
			caData, err := os.ReadFile(cfg.GRPCCAFile)
			if err != nil {
				return nil, fmt.Errorf("read gRPC CA file: %w", err)
			}
			roots := x509.NewCertPool()
			if !roots.AppendCertsFromPEM(caData) {
				return nil, fmt.Errorf("gRPC CA file %s contains no valid certificates", cfg.GRPCCAFile)
			}
			tlsConfig.RootCAs = roots
		}
		creds = credentials.NewTLS(tlsConfig)
	} else {
		creds = insecure.NewCredentials()
	}
	return []grpc.DialOption{
		grpc.WithTransportCredentials(creds),
		grpc.WithBlock(),
		grpc.WithDefaultCallOptions(
			grpc.MaxCallRecvMsgSize(16*1024*1024),
			grpc.MaxCallSendMsgSize(16*1024*1024),
		),
	}, nil
}

func Connect(ctx context.Context, cfg *config.IbexConfig, ident string) (*Client, *ServerResponse, error) {
	if cfg == nil {
		return nil, nil, fmt.Errorf("ibex config is nil")
	}
	identity, identityErr := config.EnsureAgentIdentity(config.Config.ConfigDir)
	if identityErr != nil {
		return nil, nil, fmt.Errorf("load agent identity: %w", identityErr)
	}
	credential := strings.TrimSpace(identity.Credential)
	agentID := identity.AgentID
	legacyToken := ""
	// GRPCToken remains a migration fallback for manually provisioned legacy agents.
	if credential == "" && strings.TrimSpace(cfg.GRPCToken) != "" {
		legacyToken = strings.TrimSpace(cfg.GRPCToken)
		agentID = ""
	}
	if credential == "" && legacyToken == "" {
		return nil, nil, fmt.Errorf("agent credential is not enrolled yet; waiting for HTTP heartbeat enrollment")
	}
	var lastErr error
	for _, addr := range cfg.Servers {
		dialCtx, dialCancel := context.WithTimeout(ctx, 6*time.Second)
		opts, err := dialOptions(cfg)
		if err != nil {
			dialCancel()
			lastErr = err
			continue
		}
		conn, err := grpc.DialContext(dialCtx, addr, opts...)
		if err != nil {
			dialCancel()
			lastErr = err
			continue
		}
		streamCtx, streamCancel := context.WithCancel(ctx)
		stream, err := conn.NewStream(streamCtx, streamDesc, connectMethod, grpc.ForceCodec(jsonCodec{}))
		if err != nil {
			streamCancel()
			_ = conn.Close()
			dialCancel()
			lastErr = err
			continue
		}
		client := &Client{conn: conn, stream: stream, streamCtx: streamCtx, cancel: streamCancel}
		if err = client.Send(&AgentRequest{Type: "hello", AgentID: agentID, Credential: credential, Ident: ident, Token: legacyToken}); err != nil {
			client.Close()
			dialCancel()
			lastErr = err
			continue
		}
		initial := new(ServerResponse)
		got := make(chan error, 1)
		go func() { got <- stream.RecvMsg(initial) }()
		select {
		case err = <-got:
		case <-dialCtx.Done():
			err = dialCtx.Err()
		}
		dialCancel()
		if err == nil {
			return client, initial, nil
		}
		client.Close()
		lastErr = err
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("no IBEX gRPC server configured")
	}
	return nil, nil, lastErr
}

func (c *Client) Send(req *AgentRequest) error {
	c.sendMu.Lock()
	defer c.sendMu.Unlock()
	return c.stream.SendMsg(req)
}

func (c *Client) Done() <-chan struct{} {
	if c == nil || c.streamCtx == nil {
		return nil
	}
	return c.streamCtx.Done()
}

func (c *Client) Recv() (*ServerResponse, error) {
	resp := new(ServerResponse)
	if err := c.stream.RecvMsg(resp); err != nil {
		return nil, err
	}
	return resp, nil
}

func (c *Client) Close() {
	if c == nil {
		return
	}
	if c.cancel != nil {
		c.cancel()
	}
	if c.conn != nil {
		_ = c.conn.Close()
	}
}

func GetTaskMeta(ctx context.Context, cfg *config.IbexConfig, ident string, taskID int64) (*TaskMetaResponse, error) {
	if cfg == nil {
		return nil, fmt.Errorf("ibex config is nil")
	}
	identity, identityErr := config.EnsureAgentIdentity(config.Config.ConfigDir)
	if identityErr != nil {
		return nil, fmt.Errorf("load agent identity: %w", identityErr)
	}
	credential := strings.TrimSpace(identity.Credential)
	agentID := identity.AgentID
	legacyToken := ""
	if credential == "" && strings.TrimSpace(cfg.GRPCToken) != "" {
		legacyToken = strings.TrimSpace(cfg.GRPCToken)
		agentID = ""
	}
	if credential == "" && legacyToken == "" {
		return nil, fmt.Errorf("agent credential is not enrolled yet")
	}
	var lastErr error
	for _, addr := range cfg.Servers {
		dialCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
		opts, err := dialOptions(cfg)
		if err == nil {
			var conn *grpc.ClientConn
			conn, err = grpc.DialContext(dialCtx, addr, opts...)
			if err == nil {
				request := &TaskMetaRequest{AgentID: agentID, Credential: credential, Ident: ident, Token: legacyToken, TaskID: taskID}
				response := new(TaskMetaResponse)
				err = conn.Invoke(dialCtx, getTaskMetaMethod, request, response, grpc.ForceCodec(jsonCodec{}))
				_ = conn.Close()
				if err == nil {
					cancel()
					return response, nil
				}
			}
		}
		cancel()
		lastErr = err
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("no IBEX gRPC server configured")
	}
	return nil, lastErr
}
