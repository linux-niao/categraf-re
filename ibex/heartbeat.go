//go:build !no_ibex

package ibex

import (
	"context"
	"fmt"
	"log"
	"sync"
	"time"

	"flashcat.cloud/categraf/config"
	"flashcat.cloud/categraf/ibex/client"
	"flashcat.cloud/categraf/ibex/grpcclient"
	"flashcat.cloud/categraf/ibex/types"
	"flashcat.cloud/categraf/inputs"
)

const shutdownTimeout = 10 * time.Second

var lifecycle struct {
	sync.Mutex
	cancel context.CancelFunc
	done   chan struct{}
}

func heartbeatCron(ctx context.Context, ib *config.IbexConfig) {
	log.Println("I! ibex agent start rolling request Server.Report.")
	interval := time.Duration(ib.Interval)
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(interval):
			heartbeat(ctx)
		}
	}
}

func heartbeat(ctx context.Context) {
	ident := config.Config.GetHostname()
	req := types.ReportRequest{
		Ident:       ident,
		ReportTasks: Locals.ReportTasks(),
	}

	var resp types.ReportResponse

	err := client.Call("Server.Report", req, &resp)

	if err != nil {
		log.Println("E! rpc call Server.Report fail:", err)
		client.CloseCli()
		return
	}

	if resp.Message != "" {
		log.Println("E! error from server:", resp.Message)
		return
	}
	if ctx.Err() != nil {
		return
	}

	assigned := make(map[int64]struct{})

	if resp.AssignTasks != nil {
		count := len(resp.AssignTasks)
		for i := 0; i < count; i++ {
			at := resp.AssignTasks[i]
			assigned[at.Id] = struct{}{}
			Locals.AssignTask(at)
		}
	}

	if len(assigned) > 0 {
		log.Println("I! assigned tasks:", mapKeys(assigned))
	}

	Locals.Clean(assigned)
}

func grpcHeartbeatCron(ctx context.Context, ib *config.IbexConfig) {
	interval := time.Duration(ib.Interval)
	if interval <= 0 {
		interval = time.Second
	}
	log.Printf("I! ibex agent starting gRPC bidirectional control stream, interval=%s", interval)
	for {
		if ctx.Err() != nil {
			return
		}
		stream, initial, err := grpcclient.Connect(ctx, ib, config.Config.GetHostname())
		if err != nil {
			log.Printf("W! ibex gRPC connect failed: %v", err)
			if !waitContext(ctx, 5*time.Second) {
				return
			}
			continue
		}
		log.Printf("I! ibex gRPC connected to N9E control service")
		if err := handleGRPCResponse(stream, initial); err != nil {
			log.Printf("E! apply initial gRPC response: %v", err)
			stream.Close()
			if !waitContext(ctx, 3*time.Second) {
				return
			}
			continue
		}

		respCh := make(chan *grpcclient.ServerResponse, 8)
		errCh := make(chan error, 1)
		go func() {
			for {
				resp, recvErr := stream.Recv()
				if recvErr != nil {
					select {
					case errCh <- recvErr:
					default:
					}
					return
				}
				select {
				case respCh <- resp:
				case <-stream.Done():
					return
				}
			}
		}()

		ticker := time.NewTicker(interval)
		connected := true
		// Send one heartbeat immediately; following heartbeats keep task state
		// and existing IBEX scheduling semantics unchanged.
		if err := sendGRPCHeartbeat(stream); err != nil {
			log.Printf("W! send initial gRPC heartbeat failed: %v", err)
			connected = false
		}
		for connected {
			select {
			case <-ctx.Done():
				connected = false
			case err := <-errCh:
				log.Printf("W! ibex gRPC stream disconnected: %v", err)
				connected = false
			case resp := <-respCh:
				if err := handleGRPCResponse(stream, resp); err != nil {
					log.Printf("E! handle gRPC server response: %v", err)
					connected = false
				}
			case <-ticker.C:
				if err := sendGRPCHeartbeat(stream); err != nil {
					log.Printf("W! send gRPC heartbeat failed: %v", err)
					connected = false
				}
			}
		}
		ticker.Stop()
		stream.Close()
		if ctx.Err() != nil {
			return
		}
		if !waitContext(ctx, 2*time.Second) {
			return
		}
	}
}

func sendGRPCHeartbeat(stream *grpcclient.Client) error {
	reportTasks := Locals.ReportTasks()
	wireTasks := make([]grpcclient.ReportTask, 0, len(reportTasks))
	for _, task := range reportTasks {
		wireTasks = append(wireTasks, grpcclient.ReportTask{
			Id: task.Id, Clock: task.Clock, Status: task.Status,
			Stdout: task.Stdout, Stderr: task.Stderr,
		})
	}
	identity, err := config.EnsureAgentIdentity(config.Config.ConfigDir)
	if err != nil {
		return err
	}
	credential := identity.Credential
	agentID := identity.AgentID
	legacyToken := ""
	if credential == "" && config.Config.Ibex != nil && config.Config.Ibex.GRPCToken != "" {
		legacyToken = config.Config.Ibex.GRPCToken
		agentID = ""
	}
	return stream.Send(&grpcclient.AgentRequest{
		Type:          "heartbeat",
		AgentID:       agentID,
		Credential:    credential,
		Ident:         config.Config.GetHostname(),
		Token:         legacyToken,
		ReportTasks:   wireTasks,
		ConfigVersion: inputs.CurrentGRPCRemoteVersion(),
	})
}

func handleGRPCResponse(stream *grpcclient.Client, resp *grpcclient.ServerResponse) error {
	if resp == nil {
		return fmt.Errorf("empty gRPC server response")
	}
	switch resp.Type {
	case "config_snapshot":
		configs := make([]inputs.GRPCRemoteConfig, 0, len(resp.Configs))
		for _, item := range resp.Configs {
			configs = append(configs, inputs.GRPCRemoteConfig{
				Plugin: item.Plugin, Checksum: item.Checksum,
				Format: item.Format, Content: item.Content,
			})
		}
		err := inputs.ApplyGRPCRemoteSnapshot(resp.ConfigVersion, configs, resp.DisabledPlugins)
		ack := &grpcclient.AgentRequest{
			Type: "config_ack", AppliedVersion: resp.ConfigVersion,
			AckSuccess: err == nil,
		}
		if err != nil {
			ack.AckError = err.Error()
		}
		if sendErr := stream.Send(ack); sendErr != nil {
			if err != nil {
				return fmt.Errorf("apply config: %v; send ACK: %w", err, sendErr)
			}
			return fmt.Errorf("send config ACK: %w", sendErr)
		}
		return err
	case "heartbeat_response":
		if resp.Message != "" {
			log.Printf("W! error from IBEX server: %s", resp.Message)
			return nil
		}
		assigned := make(map[int64]struct{}, len(resp.AssignTasks))
		for _, task := range resp.AssignTasks {
			assigned[task.Id] = struct{}{}
			Locals.AssignTask(types.AssignTask{Id: task.Id, Clock: task.Clock, Action: task.Action})
		}
		if len(assigned) > 0 {
			log.Println("I! assigned tasks:", mapKeys(assigned))
		}
		Locals.Clean(assigned)
		return nil
	default:
		log.Printf("W! unknown IBEX gRPC message type %q", resp.Type)
		return nil
	}
}

func waitContext(ctx context.Context, duration time.Duration) bool {
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func mapKeys(m map[int64]struct{}) []int64 {
	lst := make([]int64, 0, len(m))
	for k := range m {
		lst = append(lst, k)
	}
	return lst
}

func Start() {
	lifecycle.Lock()
	if lifecycle.cancel != nil {
		lifecycle.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	lifecycle.cancel = cancel
	lifecycle.done = done
	lifecycle.Unlock()

	Locals.StartAccepting()
	go func() {
		defer close(done)
		if config.Config.Ibex.UseGRPC {
			grpcHeartbeatCron(ctx, config.Config.Ibex)
			return
		}
		heartbeatCron(ctx, config.Config.Ibex)
	}()
}

func Stop() {
	started := time.Now()
	lifecycle.Lock()
	cancel := lifecycle.cancel
	done := lifecycle.done
	lifecycle.cancel = nil
	lifecycle.done = nil
	lifecycle.Unlock()
	if cancel != nil {
		cancel()
	}

	Locals.StopAll(shutdownTimeout)
	if done == nil {
		return
	}
	remaining := shutdownTimeout - time.Since(started)
	if remaining <= 0 {
		return
	}
	timer := time.NewTimer(remaining)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
		log.Println("W! timed out waiting for ibex heartbeat worker during shutdown")
	}
}
