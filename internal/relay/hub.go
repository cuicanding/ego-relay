package relay

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"ego-relay/internal/protocol"
)

type BrowserLive struct {
	ID          string
	Conn        *liveWS
	Meta        protocol.BrowserInfo
	ConnectedAt time.Time
	LastSeen    time.Time
	jobID       string
}

type AgentLive struct {
	ID          string
	Conn        *liveWS
	ConnectedAt time.Time
}

type ViewerLive struct {
	ID          string
	Conn        *liveWS
	BrowserID   string
	ConnectedAt time.Time
}

type Job struct {
	ID        string
	AgentID   string
	BrowserID string
	agent     *AgentLive
	viewer    *ViewerLive
	browser   *BrowserLive
	kind      string
	name      string
	started   time.Time
	timer     *time.Timer
}

type JobRecord struct {
	ID         string    `json:"id"`
	AgentID    string    `json:"agent_id"`
	BrowserID  string    `json:"browser_id"`
	StartedAt  time.Time `json:"started_at"`
	DurationMS int64     `json:"duration_ms"`
	Code       int       `json:"code"`
	Error      string    `json:"error,omitempty"`
	Status     string    `json:"status"`
	Kind       string    `json:"kind,omitempty"`
	Name       string    `json:"name,omitempty"`
}

type BrowserRuntime struct {
	ID               string    `json:"id"`
	Online           bool      `json:"online"`
	Hostname         string    `json:"hostname,omitempty"`
	OS               string    `json:"os,omitempty"`
	Arch             string    `json:"arch,omitempty"`
	ConnectorVersion string    `json:"connector_version,omitempty"`
	EgoVersion       string    `json:"ego_version,omitempty"`
	FileRoot         string    `json:"file_root,omitempty"`
	Capabilities     []string  `json:"capabilities,omitempty"`
	ConnectedAt      time.Time `json:"connected_at,omitempty"`
	LastSeen         time.Time `json:"last_seen,omitempty"`
	ActiveJob        string    `json:"active_job,omitempty"`
}

type AgentRuntime struct {
	ID          string    `json:"id"`
	Online      bool      `json:"online"`
	Connections int       `json:"connections"`
	LastSeen    time.Time `json:"last_seen,omitempty"`
	ActiveJobs  int       `json:"active_jobs"`
}

type RuntimeSnapshot struct {
	Browsers map[string]BrowserRuntime `json:"browsers"`
	Agents   map[string]AgentRuntime   `json:"agents"`
	Running  []JobRecord               `json:"running"`
	Recent   []JobRecord               `json:"recent"`
}

type Hub struct {
	state          *StateStore
	defaultTimeout time.Duration

	mu              sync.Mutex
	browsers        map[string]*BrowserLive
	agents          map[string]map[*AgentLive]struct{}
	jobs            map[string]*Job
	recent          []JobRecord
	browserLastSeen map[string]time.Time
	browserMeta     map[string]protocol.BrowserInfo
	agentLastSeen   map[string]time.Time
}

func NewHub(state *StateStore, defaultTimeout time.Duration) *Hub {
	if defaultTimeout <= 0 {
		defaultTimeout = 15 * time.Minute
	}
	return &Hub{
		state:           state,
		defaultTimeout:  defaultTimeout,
		browsers:        map[string]*BrowserLive{},
		agents:          map[string]map[*AgentLive]struct{}{},
		jobs:            map[string]*Job{},
		browserLastSeen: map[string]time.Time{},
		browserMeta:     map[string]protocol.BrowserInfo{},
		agentLastSeen:   map[string]time.Time{},
	}
}

func newJobID() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("job-%d", time.Now().UnixNano())
	}
	return "job-" + hex.EncodeToString(b)
}

func (h *Hub) addBrowser(b *BrowserLive) *BrowserLive {
	now := time.Now().UTC()
	b.ConnectedAt = now
	b.LastSeen = now
	h.mu.Lock()
	old := h.browsers[b.ID]
	h.browsers[b.ID] = b
	h.browserLastSeen[b.ID] = now
	h.browserMeta[b.ID] = b.Meta
	h.mu.Unlock()
	return old
}

func (h *Hub) addAgent(a *AgentLive) {
	now := time.Now().UTC()
	h.mu.Lock()
	set := h.agents[a.ID]
	if set == nil {
		set = map[*AgentLive]struct{}{}
		h.agents[a.ID] = set
	}
	set[a] = struct{}{}
	h.agentLastSeen[a.ID] = now
	h.mu.Unlock()
}

func (h *Hub) dropBrowser(b *BrowserLive, reason string) {
	now := time.Now().UTC()
	h.mu.Lock()
	if h.browsers[b.ID] == b {
		delete(h.browsers, b.ID)
	}
	h.browserLastSeen[b.ID] = now
	jobID := b.jobID
	if jobID != "" {
		b.jobID = ""
	}
	h.mu.Unlock()
	if jobID != "" {
		h.finishJob(jobID, -1, reason)
	}
}

func (h *Hub) dropAgent(a *AgentLive) {
	h.mu.Lock()
	if set := h.agents[a.ID]; set != nil {
		delete(set, a)
		if len(set) == 0 {
			delete(h.agents, a.ID)
		}
	}
	h.agentLastSeen[a.ID] = time.Now().UTC()
	var jobIDs []string
	for id, j := range h.jobs {
		if j.agent == a {
			jobIDs = append(jobIDs, id)
		}
	}
	h.mu.Unlock()
	for _, id := range jobIDs {
		h.cancelJob(id, "agent disconnected")
	}
}

func (h *Hub) finishJob(jobID string, code int, errMsg string) bool {
	h.mu.Lock()
	job, ok := h.jobs[jobID]
	if !ok {
		h.mu.Unlock()
		return false
	}
	delete(h.jobs, jobID)
	if job.browser != nil && job.browser.jobID == jobID {
		job.browser.jobID = ""
	}
	if job.timer != nil {
		job.timer.Stop()
	}
	status := "ok"
	if errMsg != "" || code != 0 {
		status = "failed"
	}
	rec := JobRecord{
		ID:         job.ID,
		AgentID:    job.AgentID,
		BrowserID:  job.BrowserID,
		StartedAt:  job.started,
		DurationMS: time.Since(job.started).Milliseconds(),
		Code:       code,
		Error:      errMsg,
		Status:     status,
		Kind:       job.kind,
		Name:       job.name,
	}
	h.recent = append(h.recent, rec)
	if len(h.recent) > 100 {
		h.recent = h.recent[len(h.recent)-100:]
	}
	h.mu.Unlock()

	if job.agent != nil {
		job.agent.Conn.Send(protocol.Message{
			Type:  protocol.TypeDone,
			JobID: jobID,
			Code:  code,
			Error: errMsg,
		})
	} else if job.viewer != nil {
		job.viewer.Conn.Send(protocol.Message{
			Type:  protocol.TypeDone,
			JobID: jobID,
			Code:  code,
			Error: errMsg,
		})
	}
	return true
}

func (h *Hub) cancelJob(jobID, reason string) {
	h.mu.Lock()
	job := h.jobs[jobID]
	var browser *BrowserLive
	if job != nil {
		browser = job.browser
	}
	h.mu.Unlock()
	if job == nil {
		return
	}
	if !h.finishJob(jobID, -1, reason) {
		return
	}
	if browser != nil {
		browser.Conn.Send(protocol.Message{Type: protocol.TypeCancel, JobID: jobID})
	}
}

func (h *Hub) cancelAgentJob(a *AgentLive, jobID string) {
	h.mu.Lock()
	job := h.jobs[jobID]
	ok := job != nil && job.agent == a
	h.mu.Unlock()
	if ok {
		h.cancelJob(jobID, "cancelled by agent")
	}
}

func (h *Hub) StartJob(a *AgentLive, args []string, stdin []byte, timeoutMS int) (*Job, error) {
	if len(stdin) > maxMessageSize {
		return nil, fmt.Errorf("script is larger than %d bytes", maxMessageSize)
	}
	return h.startJob(a, nil, "", "ego", protocol.Message{
		Type:  protocol.TypeRun,
		Args:  args,
		Stdin: stdin,
	}, timeoutMS)
}

func (h *Hub) StartFilePut(a *AgentLive, name string, size int64, timeoutMS int) (*Job, error) {
	if name == "" {
		return nil, fmt.Errorf("file name is required")
	}
	return h.startJob(a, nil, "", "file-put", protocol.Message{
		Type: protocol.TypeFilePut,
		Name: name,
		Size: size,
	}, timeoutMS)
}

func (h *Hub) StartFileGet(a *AgentLive, name string, timeoutMS int) (*Job, error) {
	if name == "" {
		return nil, fmt.Errorf("file name is required")
	}
	return h.startJob(a, nil, "", "file-get", protocol.Message{
		Type: protocol.TypeFileGet,
		Name: name,
	}, timeoutMS)
}

func (h *Hub) StartLiveJob(v *ViewerLive, browserID, space string, timeoutMS int) (*Job, error) {
	if browserID == "" {
		return nil, fmt.Errorf("browser is required")
	}
	return h.startJob(nil, v, browserID, "live", protocol.Message{
		Type: protocol.TypeLive,
		Name: space,
	}, timeoutMS)
}

func browserSupports(b *BrowserLive, capability string) bool {
	for _, c := range b.Meta.Capabilities {
		if c == capability {
			return true
		}
	}
	return false
}

func (h *Hub) startJob(a *AgentLive, v *ViewerLive, browserID, kind string, req protocol.Message, timeoutMS int) (*Job, error) {
	if a != nil {
		routed, ok := h.state.Route(a.ID)
		if !ok {
			return nil, fmt.Errorf("agent %q has no browser route", a.ID)
		}
		browserID = routed
	}
	if browserID == "" {
		return nil, fmt.Errorf("browser is required")
	}
	timeout := time.Duration(timeoutMS) * time.Millisecond
	if timeoutMS <= 0 {
		timeout = h.defaultTimeout
	}
	if timeout < time.Second {
		timeout = time.Second
	}
	if timeout > time.Hour {
		timeout = time.Hour
	}

	h.mu.Lock()
	b := h.browsers[browserID]
	if b == nil {
		h.mu.Unlock()
		return nil, fmt.Errorf("browser %q is offline", browserID)
	}
	if b.jobID != "" {
		busy := b.jobID
		h.mu.Unlock()
		return nil, fmt.Errorf("browser %q is busy with job %s", browserID, busy)
	}
	if (kind == "file-put" || kind == "file-get") && !browserSupports(b, "file") {
		h.mu.Unlock()
		return nil, fmt.Errorf("browser %q connector does not support file transfer; upgrade the connector", browserID)
	}
	if kind == "live" && !browserSupports(b, "live") {
		h.mu.Unlock()
		return nil, fmt.Errorf("browser %q connector does not support live view; upgrade the connector", browserID)
	}
	jobID := newJobID()
	now := time.Now().UTC()
	agentID := "admin"
	if a != nil {
		agentID = a.ID
	}
	job := &Job{
		ID:        jobID,
		AgentID:   agentID,
		BrowserID: browserID,
		agent:     a,
		viewer:    v,
		browser:   b,
		kind:      kind,
		name:      req.Name,
		started:   now,
	}
	b.jobID = jobID
	b.LastSeen = now
	h.jobs[jobID] = job
	if a != nil {
		h.agentLastSeen[a.ID] = now
	}
	job.timer = time.AfterFunc(timeout, func() {
		h.cancelJob(jobID, "job timed out")
	})
	h.mu.Unlock()

	started := protocol.Message{
		Type:      protocol.TypeStarted,
		JobID:     jobID,
		AgentID:   agentID,
		BrowserID: browserID,
	}
	if a != nil {
		if !a.Conn.Send(started) {
			h.cancelJob(jobID, "agent connection closed")
			return job, nil
		}
	} else if v != nil {
		if !v.Conn.Send(started) {
			h.cancelJob(jobID, "viewer connection closed")
			return job, nil
		}
	}
	req.JobID = jobID
	req.BrowserID = browserID
	req.TimeoutMS = int(timeout / time.Millisecond)
	if !b.Conn.Send(req) {
		h.cancelJob(jobID, "browser connection closed before job started")
		return job, nil
	}
	return job, nil
}

func (h *Hub) handleAgentMessage(a *AgentLive, msg protocol.Message) {
	switch msg.Type {
	case protocol.TypeRun:
		if _, err := h.StartJob(a, msg.Args, msg.Stdin, msg.TimeoutMS); err != nil {
			log.Printf("agent %s run rejected: %v", a.ID, err)
			a.Conn.Send(protocol.Message{Type: protocol.TypeError, Error: err.Error()})
		}
	case protocol.TypeFilePut:
		if _, err := h.StartFilePut(a, msg.Name, msg.Size, msg.TimeoutMS); err != nil {
			log.Printf("agent %s file put rejected: %v", a.ID, err)
			a.Conn.Send(protocol.Message{Type: protocol.TypeError, Error: err.Error()})
		}
	case protocol.TypeFileGet:
		if _, err := h.StartFileGet(a, msg.Name, msg.TimeoutMS); err != nil {
			log.Printf("agent %s file get rejected: %v", a.ID, err)
			a.Conn.Send(protocol.Message{Type: protocol.TypeError, Error: err.Error()})
		}
	case protocol.TypeFileChunk, protocol.TypeFileEnd:
		h.forwardAgentFile(a, msg)
	case protocol.TypeFileRoot:
		h.handleFileRoot(a)
	case protocol.TypeCancel:
		h.cancelAgentJob(a, msg.JobID)
	default:
		a.Conn.Send(protocol.Message{Type: protocol.TypeError, Error: "unknown message type " + msg.Type})
	}
}

func (h *Hub) forwardAgentFile(a *AgentLive, msg protocol.Message) {
	h.mu.Lock()
	job := h.jobs[msg.JobID]
	var browser *BrowserLive
	if job != nil && job.agent == a && job.kind == "file-put" {
		browser = job.browser
	}
	h.mu.Unlock()
	if browser == nil {
		return
	}
	browser.Conn.Send(protocol.Message{
		Type:  msg.Type,
		JobID: msg.JobID,
		Data:  msg.Data,
	})
}

func (h *Hub) handleFileRoot(a *AgentLive) {
	browserID, ok := h.state.Route(a.ID)
	if !ok {
		a.Conn.Send(protocol.Message{Type: protocol.TypeError, Error: fmt.Sprintf("agent %q has no browser route", a.ID)})
		return
	}
	h.mu.Lock()
	b := h.browsers[browserID]
	var root string
	supported := b != nil && browserSupports(b, "file")
	if supported {
		root = b.Meta.FileRoot
	}
	h.mu.Unlock()
	if b == nil {
		a.Conn.Send(protocol.Message{Type: protocol.TypeError, Error: fmt.Sprintf("browser %q is offline", browserID)})
		return
	}
	if !supported || root == "" {
		a.Conn.Send(protocol.Message{Type: protocol.TypeError, Error: fmt.Sprintf("browser %q connector does not expose a file root; upgrade the connector", browserID)})
		return
	}
	a.Conn.Send(protocol.Message{Type: protocol.TypeFileRoot, Name: root})
}

func (h *Hub) handleBrowserMessage(b *BrowserLive, msg protocol.Message) {
	now := time.Now().UTC()
	h.mu.Lock()
	b.LastSeen = now
	h.browserLastSeen[b.ID] = now
	if msg.Type == protocol.TypeRegister {
		if msg.Browser != nil {
			b.Meta = *msg.Browser
			h.browserMeta[b.ID] = *msg.Browser
		}
		h.mu.Unlock()
		return
	}
	job := h.jobs[msg.JobID]
	owned := job != nil && job.browser == b
	var agent *AgentLive
	var viewer *ViewerLive
	if owned {
		agent = job.agent
		viewer = job.viewer
	}
	h.mu.Unlock()

	switch msg.Type {
	case protocol.TypeStdout, protocol.TypeStderr, protocol.TypeFileMeta, protocol.TypeFileData:
		if !owned {
			return
		}
		if agent != nil {
			agent.Conn.Send(msg)
		} else if viewer != nil {
			viewer.Conn.Send(msg)
		}
	case protocol.TypeDone:
		if owned {
			h.finishJob(msg.JobID, msg.Code, msg.Error)
		}
	case protocol.TypeError:
		if owned {
			errMsg := msg.Error
			if errMsg == "" {
				errMsg = "connector error"
			}
			h.finishJob(msg.JobID, -1, errMsg)
		} else {
			log.Printf("browser %s error: %s", b.ID, msg.Error)
		}
	default:
		log.Printf("browser %s unknown message type %q", b.ID, msg.Type)
	}
}

// ServeConnector owns the lifecycle of one browser-side WebSocket.
func (h *Hub) ServeConnector(ws *websocket.Conn, browserID string) {
	lw := newLiveWS(ws)
	b := &BrowserLive{ID: browserID, Conn: lw, ConnectedAt: time.Now().UTC(), LastSeen: time.Now().UTC()}
	// Replace first, then retire the previous connection. dropBrowser checks
	// pointer identity, so the old handler cannot remove the new browser.
	old := h.addBrowser(b)
	if old != nil {
		old.Conn.Close()
		h.dropBrowser(old, "browser reconnected")
	}
	defer func() {
		lw.Close()
		h.dropBrowser(b, "browser disconnected")
		log.Printf("browser %s disconnected", browserID)
	}()

	lw.Send(protocol.Message{
		Type:      protocol.TypeHello,
		Version:   protocol.Version,
		BrowserID: browserID,
	})
	log.Printf("browser %s connected", browserID)

	ws.SetReadLimit(maxMessageSize)
	_ = ws.SetReadDeadline(time.Now().Add(pongWait))
	ws.SetPongHandler(func(string) error {
		return ws.SetReadDeadline(time.Now().Add(pongWait))
	})
	for {
		var msg protocol.Message
		if err := ws.ReadJSON(&msg); err != nil {
			return
		}
		_ = ws.SetReadDeadline(time.Now().Add(pongWait))
		h.handleBrowserMessage(b, msg)
	}
}

// ServeAgent owns one transient agent-shim connection.
func (h *Hub) ServeAgent(ws *websocket.Conn, agentID string) {
	lw := newLiveWS(ws)
	a := &AgentLive{ID: agentID, Conn: lw, ConnectedAt: time.Now().UTC()}
	h.addAgent(a)
	defer func() {
		lw.Close()
		h.dropAgent(a)
		log.Printf("agent %s disconnected", agentID)
	}()

	lw.Send(protocol.Message{
		Type:    protocol.TypeHello,
		Version: protocol.Version,
		AgentID: agentID,
	})
	log.Printf("agent %s connected", agentID)

	ws.SetReadLimit(maxMessageSize)
	_ = ws.SetReadDeadline(time.Now().Add(pongWait))
	ws.SetPongHandler(func(string) error {
		return ws.SetReadDeadline(time.Now().Add(pongWait))
	})
	for {
		var msg protocol.Message
		if err := ws.ReadJSON(&msg); err != nil {
			return
		}
		_ = ws.SetReadDeadline(time.Now().Add(pongWait))
		h.handleAgentMessage(a, msg)
	}
}

func (h *Hub) dropViewer(v *ViewerLive) {
	h.mu.Lock()
	var ids []string
	for id, job := range h.jobs {
		if job.viewer == v {
			ids = append(ids, id)
		}
	}
	h.mu.Unlock()
	for _, id := range ids {
		h.cancelJob(id, "viewer disconnected")
	}
}

func (h *Hub) forwardViewerInput(v *ViewerLive, msg protocol.Message) {
	h.mu.Lock()
	job := h.jobs[msg.JobID]
	if job == nil {
		// The admin viewer has only one job; allow it to omit the job id.
		for _, j := range h.jobs {
			if j.viewer == v {
				job = j
				break
			}
		}
	}
	var browser *BrowserLive
	if job != nil && job.viewer == v && job.kind == "live" {
		browser = job.browser
	}
	jobID := ""
	if job != nil {
		jobID = job.ID
	}
	h.mu.Unlock()
	if browser == nil {
		return
	}
	browser.Conn.Send(protocol.Message{
		Type:    protocol.TypeLiveInput,
		JobID:   jobID,
		Payload: msg.Payload,
	})
}

func (h *Hub) cancelViewerJob(v *ViewerLive) {
	h.mu.Lock()
	var id string
	for jobID, job := range h.jobs {
		if job.viewer == v {
			id = jobID
			break
		}
	}
	h.mu.Unlock()
	if id != "" {
		h.cancelJob(id, "cancelled by viewer")
	}
}

// ServeViewer owns the admin live-view WebSocket. It starts a "live" job on
// the requested browser and proxies browser frames plus human input through the
// same connector channel used by agent jobs.
func (h *Hub) ServeViewer(ws *websocket.Conn, browserID, space string) {
	lw := newLiveWS(ws)
	v := &ViewerLive{ID: "admin", Conn: lw, BrowserID: browserID, ConnectedAt: time.Now().UTC()}
	defer func() {
		lw.Close()
		h.dropViewer(v)
		log.Printf("viewer disconnected from browser %s", browserID)
	}()

	if _, err := h.StartLiveJob(v, browserID, space, 0); err != nil {
		lw.SendSync(protocol.Message{Type: protocol.TypeError, Error: err.Error()})
		return
	}
	log.Printf("viewer attached to browser %s", browserID)

	ws.SetReadLimit(maxMessageSize)
	_ = ws.SetReadDeadline(time.Now().Add(pongWait))
	ws.SetPongHandler(func(string) error {
		return ws.SetReadDeadline(time.Now().Add(pongWait))
	})
	for {
		var msg protocol.Message
		if err := ws.ReadJSON(&msg); err != nil {
			return
		}
		_ = ws.SetReadDeadline(time.Now().Add(pongWait))
		switch msg.Type {
		case protocol.TypeLiveInput:
			h.forwardViewerInput(v, msg)
		case protocol.TypeCancel:
			h.cancelViewerJob(v)
		default:
			log.Printf("viewer unknown message type %q", msg.Type)
		}
	}
}

func (h *Hub) Snapshot() RuntimeSnapshot {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := RuntimeSnapshot{
		Browsers: map[string]BrowserRuntime{},
		Agents:   map[string]AgentRuntime{},
	}
	for id, t := range h.browserLastSeen {
		meta := h.browserMeta[id]
		br := BrowserRuntime{
			ID:               id,
			Hostname:         meta.Hostname,
			OS:               meta.OS,
			Arch:             meta.Arch,
			ConnectorVersion: meta.ConnectorVersion,
			EgoVersion:       meta.EgoVersion,
			FileRoot:         meta.FileRoot,
			Capabilities:     meta.Capabilities,
			LastSeen:         t,
		}
		if b := h.browsers[id]; b != nil {
			br.Online = true
			br.Hostname = b.Meta.Hostname
			br.OS = b.Meta.OS
			br.Arch = b.Meta.Arch
			br.ConnectorVersion = b.Meta.ConnectorVersion
			br.EgoVersion = b.Meta.EgoVersion
			br.FileRoot = b.Meta.FileRoot
			br.Capabilities = b.Meta.Capabilities
			br.ConnectedAt = b.ConnectedAt
			br.LastSeen = b.LastSeen
			br.ActiveJob = b.jobID
		}
		out.Browsers[id] = br
	}
	for id, set := range h.agents {
		out.Agents[id] = AgentRuntime{
			ID:          id,
			Online:      len(set) > 0,
			Connections: len(set),
			LastSeen:    h.agentLastSeen[id],
		}
	}
	for id, t := range h.agentLastSeen {
		if _, ok := out.Agents[id]; !ok {
			out.Agents[id] = AgentRuntime{ID: id, LastSeen: t}
		}
	}
	for _, job := range h.jobs {
		rec := JobRecord{
			ID:         job.ID,
			AgentID:    job.AgentID,
			BrowserID:  job.BrowserID,
			StartedAt:  job.started,
			DurationMS: time.Since(job.started).Milliseconds(),
			Status:     "running",
			Kind:       job.kind,
			Name:       job.name,
		}
		out.Running = append(out.Running, rec)
		ar := out.Agents[job.AgentID]
		ar.ID = job.AgentID
		ar.ActiveJobs++
		out.Agents[job.AgentID] = ar
	}
	out.Recent = append([]JobRecord(nil), h.recent...)
	return out
}

func (h *Hub) Shutdown() {
	h.mu.Lock()
	browsers := make([]*BrowserLive, 0, len(h.browsers))
	for _, b := range h.browsers {
		browsers = append(browsers, b)
	}
	agents := make([]*AgentLive, 0)
	for _, set := range h.agents {
		for a := range set {
			agents = append(agents, a)
		}
	}
	h.mu.Unlock()
	for _, b := range browsers {
		b.Conn.Close()
	}
	for _, a := range agents {
		a.Conn.Close()
	}
}
