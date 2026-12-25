package protocol

// Version is the wire protocol version shared by the relay, agent shim and
// windows connector. Bump it when a frame changes incompatibly.
const Version = 1

const (
	TypeHello     = "hello"
	TypeRegister  = "register"
	TypeRun       = "run"
	TypeStarted   = "started"
	TypeStdout    = "stdout"
	TypeStderr    = "stderr"
	TypeDone      = "done"
	TypeCancel    = "cancel"
	TypeError     = "error"
	TypeFileRoot  = "file_root"
	TypeFilePut   = "file_put"
	TypeFileChunk = "file_chunk"
	TypeFileEnd   = "file_end"
	TypeFileGet   = "file_get"
	TypeFileMeta  = "file_meta"
	TypeFileData  = "file_data"
	TypeLive      = "live"
	TypeLiveInput = "live_input"
)

// Message is the only frame type on both WebSocket endpoints. []byte fields
// are base64-encoded by encoding/json; that keeps arbitrary JS and terminal
// output safe without a second framing layer.
type Message struct {
	Type    string `json:"type"`
	Version int    `json:"version,omitempty"`

	JobID     string       `json:"job_id,omitempty"`
	AgentID   string       `json:"agent_id,omitempty"`
	BrowserID string       `json:"browser_id,omitempty"`
	Args      []string     `json:"args,omitempty"`
	Stdin     []byte       `json:"stdin,omitempty"`
	Data      []byte       `json:"data,omitempty"`
	Name      string       `json:"name,omitempty"`
	Payload   string       `json:"payload,omitempty"`
	Size      int64        `json:"size,omitempty"`
	Code      int          `json:"code,omitempty"`
	Error     string       `json:"error,omitempty"`
	TimeoutMS int          `json:"timeout_ms,omitempty"`
	Browser   *BrowserInfo `json:"browser,omitempty"`
}

type BrowserInfo struct {
	Hostname         string   `json:"hostname,omitempty"`
	OS               string   `json:"os,omitempty"`
	Arch             string   `json:"arch,omitempty"`
	ConnectorVersion string   `json:"connector_version,omitempty"`
	EgoVersion       string   `json:"ego_version,omitempty"`
	FileRoot         string   `json:"file_root,omitempty"`
	Capabilities     []string `json:"capabilities,omitempty"`
}
