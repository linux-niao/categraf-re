//go:build !no_ibex

package grpcclient

import "encoding/json"

// JSON is used as the gRPC content codec so the initial migration does not
// require generated protobuf code in both repositories. Transport remains
// standard gRPC over HTTP/2; both ends must keep these wire structs compatible.
type jsonCodec struct{}

func (jsonCodec) Name() string                               { return "n9e-json" }
func (jsonCodec) Marshal(v interface{}) ([]byte, error)      { return json.Marshal(v) }
func (jsonCodec) Unmarshal(data []byte, v interface{}) error { return json.Unmarshal(data, v) }

type ReportTask struct {
	Id     int64  `json:"Id"`
	Clock  int64  `json:"Clock"`
	Status string `json:"Status"`
	Stdout string `json:"Stdout"`
	Stderr string `json:"Stderr"`
}
type AgentRequest struct {
	Type           string       `json:"type"`
	AgentID        string       `json:"agent_id,omitempty"`
	Credential     string       `json:"credential,omitempty"`
	Ident          string       `json:"ident,omitempty"`
	Token          string       `json:"token,omitempty"`
	ReportTasks    []ReportTask `json:"report_tasks,omitempty"`
	ConfigVersion  string       `json:"config_version,omitempty"`
	AppliedVersion string       `json:"applied_version,omitempty"`
	AckSuccess     bool         `json:"ack_success,omitempty"`
	AckError       string       `json:"ack_error,omitempty"`
}
type AssignTask struct {
	Id     int64  `json:"Id"`
	Clock  int64  `json:"Clock"`
	Action string `json:"Action"`
}
type RemoteConfig struct {
	Plugin   string `json:"plugin"`
	Checksum string `json:"checksum"`
	Format   string `json:"format"`
	Content  string `json:"content"`
}
type ServerResponse struct {
	Type            string         `json:"type"`
	Message         string         `json:"message,omitempty"`
	AssignTasks     []AssignTask   `json:"assign_tasks,omitempty"`
	ConfigVersion   string         `json:"config_version,omitempty"`
	FullSync        bool           `json:"full_sync,omitempty"`
	Configs         []RemoteConfig `json:"configs,omitempty"`
	DisabledPlugins []string       `json:"disabled_plugins,omitempty"`
}
type TaskMetaRequest struct {
	AgentID    string `json:"agent_id,omitempty"`
	Credential string `json:"credential,omitempty"`
	Ident      string `json:"ident"`
	Token      string `json:"token"`
	TaskID     int64  `json:"task_id"`
}
type TaskMetaResponse struct {
	Message string `json:"Message"`
	Script  string `json:"Script"`
	Args    string `json:"Args"`
	Account string `json:"Account"`
	Stdin   string `json:"Stdin"`
}
