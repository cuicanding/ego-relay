package connector

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"ego-relay/internal/protocol"
)

const Version = "0.2.0"

type Config struct {
	RelayURL           string `json:"relay_url"`
	Token              string `json:"token"`
	EgoBrowser         string `json:"ego_browser"`
	EgoVersion         string `json:"ego_version"`
	WorkingDir         string `json:"working_dir"`
	CAFile             string `json:"ca_file"`
	InsecureSkipVerify bool   `json:"insecure_skip_verify"`
	JobTimeoutSeconds  int    `json:"job_timeout_seconds"`
	LogFile            string `json:"log_file"`
	FileRoot           string `json:"file_root"`
	MaxFileBytes       int64  `json:"max_file_bytes"`
}

func LoadConfig(path string) (Config, error) {
	var cfg Config
	b, err := os.ReadFile(path)
	if err != nil {
		return cfg, err
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		return cfg, fmt.Errorf("parse config: %w", err)
	}
	if cfg.RelayURL == "" {
		return cfg, fmt.Errorf("relay_url is required")
	}
	if cfg.Token == "" {
		return cfg, fmt.Errorf("token is required")
	}
	if cfg.JobTimeoutSeconds <= 0 {
		cfg.JobTimeoutSeconds = 900
	}
	if cfg.MaxFileBytes <= 0 {
		cfg.MaxFileBytes = 512 << 20
	}
	if cfg.FileRoot == "" {
		cfg.FileRoot = defaultFileRoot()
	}
	absRoot, err := filepath.Abs(cfg.FileRoot)
	if err != nil {
		return cfg, fmt.Errorf("resolve file_root: %w", err)
	}
	cfg.FileRoot = absRoot
	return cfg, nil
}

func defaultFileRoot() string {
	cache, err := os.UserCacheDir()
	if err != nil {
		cache = os.TempDir()
	}
	return filepath.Join(cache, "ego-relay", "files")
}

func Run(ctx context.Context, cfg Config) error {
	if err := os.MkdirAll(cfg.FileRoot, 0o700); err != nil {
		return fmt.Errorf("create file_root %s: %w", cfg.FileRoot, err)
	}
	if cfg.LogFile != "" {
		f, err := os.OpenFile(cfg.LogFile, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return fmt.Errorf("open log_file: %w", err)
		}
		defer f.Close()
		log.SetOutput(io.MultiWriter(os.Stderr, f))
	}
	backoff := time.Second
	for {
		start := time.Now()
		err := runOnce(ctx, cfg)
		if ctx.Err() != nil {
			return nil
		}
		if time.Since(start) > 30*time.Second {
			backoff = time.Second
		}
		log.Printf("connector disconnected: %v; reconnecting in %s", err, backoff)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(backoff):
		}
		backoff *= 2
		if backoff > 30*time.Second {
			backoff = 30 * time.Second
		}
	}
}

type client struct {
	cfg         Config
	conn        *websocket.Conn
	writeMu     sync.Mutex
	jobsMu      sync.Mutex
	jobs        map[string]context.CancelFunc
	uploadsMu   sync.Mutex
	uploads     map[string]*uploadFile
	liveMu      sync.Mutex
	live        map[string]*liveSession
	liveWriteMu sync.Mutex
}

type uploadFile struct {
	file    *os.File
	temp    string
	target  string
	size    int64
	written int64
}

type liveSession struct {
	cmdPath   string
	eventPath string
}

func runOnce(ctx context.Context, cfg Config) error {
	endpoint, err := websocketEndpoint(cfg.RelayURL, "/ws/connector")
	if err != nil {
		return err
	}
	tlsCfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if cfg.InsecureSkipVerify {
		tlsCfg.InsecureSkipVerify = true
	}
	if cfg.CAFile != "" {
		pem, err := os.ReadFile(cfg.CAFile)
		if err != nil {
			return fmt.Errorf("read ca_file: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return fmt.Errorf("ca_file contains no certificates")
		}
		tlsCfg.RootCAs = pool
	}
	dialer := websocket.Dialer{
		Proxy:            http.ProxyFromEnvironment,
		HandshakeTimeout: 15 * time.Second,
		TLSClientConfig:  tlsCfg,
	}
	headers := http.Header{}
	headers.Set("Authorization", "Bearer "+cfg.Token)
	headers.Set("User-Agent", "ego-relay-connector/"+Version)
	conn, resp, err := dialer.DialContext(ctx, endpoint, headers)
	if err != nil {
		if resp != nil {
			return fmt.Errorf("dial relay: %w (HTTP %s)", err, resp.Status)
		}
		return fmt.Errorf("dial relay: %w", err)
	}
	defer conn.Close()

	c := &client{
		cfg:     cfg,
		conn:    conn,
		jobs:    map[string]context.CancelFunc{},
		uploads: map[string]*uploadFile{},
		live:    map[string]*liveSession{},
	}
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	var hello protocol.Message
	if err := conn.ReadJSON(&hello); err != nil {
		return fmt.Errorf("read hello: %w", err)
	}
	if hello.Type != protocol.TypeHello || hello.Version != protocol.Version {
		return fmt.Errorf("unexpected relay hello: type=%q version=%d (want %d)", hello.Type, hello.Version, protocol.Version)
	}
	log.Printf("connected to relay %s as browser %s", endpoint, hello.BrowserID)

	if !c.send(protocol.Message{
		Type:    protocol.TypeRegister,
		Version: protocol.Version,
		Browser: &protocol.BrowserInfo{
			Hostname:         hostname(),
			OS:               runtime.GOOS,
			Arch:             runtime.GOARCH,
			ConnectorVersion: Version,
			EgoVersion:       cfg.EgoVersion,
			FileRoot:         filepath.ToSlash(cfg.FileRoot),
			Capabilities:     []string{"file", "live"},
		},
	}) {
		return fmt.Errorf("send register")
	}

	conn.SetReadLimit(8 << 20)
	_ = conn.SetReadDeadline(time.Now().Add(90 * time.Second))
	conn.SetPingHandler(func(appData string) error {
		_ = conn.SetReadDeadline(time.Now().Add(90 * time.Second))
		_ = conn.WriteControl(websocket.PongMessage, []byte(appData), time.Now().Add(15*time.Second))
		return nil
	})

	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-done:
		}
	}()

	for {
		var msg protocol.Message
		if err := conn.ReadJSON(&msg); err != nil {
			c.cancelAll()
			return fmt.Errorf("read relay: %w", err)
		}
		switch msg.Type {
		case protocol.TypeRun:
			c.startJob(msg)
		case protocol.TypeFilePut:
			c.startFilePut(msg)
		case protocol.TypeFileChunk:
			c.writeFileChunk(msg)
		case protocol.TypeFileEnd:
			c.finishFilePut(msg)
		case protocol.TypeFileGet:
			c.startFileGet(msg)
		case protocol.TypeLive:
			c.startLive(msg)
		case protocol.TypeLiveInput:
			c.handleLiveInput(msg)
		case protocol.TypeCancel:
			c.cancelJob(msg.JobID)
		default:
			log.Printf("ignoring relay message type %q", msg.Type)
		}
	}
}

func (c *client) send(msg protocol.Message) bool {
	b, err := json.Marshal(msg)
	if err != nil {
		log.Printf("marshal message: %v", err)
		return false
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	_ = c.conn.SetWriteDeadline(time.Now().Add(15 * time.Second))
	if err := c.conn.WriteMessage(websocket.TextMessage, b); err != nil {
		_ = c.conn.Close()
		return false
	}
	return true
}

func (c *client) startJob(msg protocol.Message) {
	timeoutMS := msg.TimeoutMS
	if timeoutMS <= 0 {
		timeoutMS = c.cfg.JobTimeoutSeconds * 1000
	}
	timeout := time.Duration(timeoutMS) * time.Millisecond
	if timeout < time.Second {
		timeout = time.Second
	}
	if timeout > time.Hour {
		timeout = time.Hour
	}
	jobCtx, cancel := context.WithTimeout(context.Background(), timeout)
	c.jobsMu.Lock()
	c.jobs[msg.JobID] = cancel
	c.jobsMu.Unlock()
	go c.execute(jobCtx, cancel, msg)
}

func (c *client) cancelJob(jobID string) {
	c.liveMu.Lock()
	_, isLive := c.live[jobID]
	c.liveMu.Unlock()
	if isLive {
		// Let the live script run its finally block so the TaskSpace is handed
		// back instead of killing ego-browser abruptly. If it does not exit,
		// cancel the process after a short grace period.
		c.handleLiveInput(protocol.Message{JobID: jobID, Payload: `{"op":"stop"}`})
		time.AfterFunc(5*time.Second, func() {
			c.jobsMu.Lock()
			cancel := c.jobs[jobID]
			c.jobsMu.Unlock()
			if cancel != nil {
				cancel()
			}
		})
		return
	}
	c.jobsMu.Lock()
	cancel := c.jobs[jobID]
	c.jobsMu.Unlock()
	if cancel != nil {
		cancel()
	}
	c.removeUpload(jobID)
}

func (c *client) cancelAll() {
	c.jobsMu.Lock()
	cancels := make([]context.CancelFunc, 0, len(c.jobs))
	for _, cancel := range c.jobs {
		cancels = append(cancels, cancel)
	}
	c.jobsMu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
	c.uploadsMu.Lock()
	uploads := make([]*uploadFile, 0, len(c.uploads))
	for _, u := range c.uploads {
		uploads = append(uploads, u)
	}
	c.uploads = map[string]*uploadFile{}
	c.uploadsMu.Unlock()
	for _, u := range uploads {
		_ = u.file.Close()
		_ = os.Remove(u.temp)
	}
	c.liveMu.Lock()
	for _, session := range c.live {
		_ = os.Remove(session.cmdPath)
		_ = os.Remove(session.eventPath)
	}
	c.live = map[string]*liveSession{}
	c.liveMu.Unlock()
}

func (c *client) execute(ctx context.Context, cancel context.CancelFunc, msg protocol.Message) {
	defer cancel()
	defer func() {
		c.jobsMu.Lock()
		delete(c.jobs, msg.JobID)
		c.jobsMu.Unlock()
	}()
	c.runEgo(ctx, cancel, msg.JobID, msg.Args, msg.Stdin, nil)
}

func (c *client) runEgo(ctx context.Context, cancel context.CancelFunc, jobID string, args []string, stdin []byte, beforeDone func()) {
	started := time.Now()
	binary := c.cfg.EgoBrowser
	if binary == "" {
		found, err := resolveEgoBrowser()
		if err != nil {
			if beforeDone != nil {
				beforeDone()
			}
			c.fail(jobID, 127, err.Error())
			return
		}
		binary = found
	}
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Stdin = bytes.NewReader(stdin)
	cmd.Env = os.Environ()
	if c.cfg.WorkingDir != "" {
		cmd.Dir = c.cfg.WorkingDir
	}
	cmd.Stdout = &streamWriter{c: c, jobID: jobID, typ: protocol.TypeStdout, cancel: cancel}
	cmd.Stderr = &streamWriter{c: c, jobID: jobID, typ: protocol.TypeStderr, cancel: cancel}
	log.Printf("job %s started: %s %v", jobID, binary, args)

	waitErr := cmd.Run()

	code := 0
	errMsg := ""
	if waitErr != nil {
		code = 1
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) && exitErr.ExitCode() >= 0 {
			code = exitErr.ExitCode()
		} else if ctx.Err() == nil {
			code = 127
			errMsg = waitErr.Error()
		}
		switch ctx.Err() {
		case context.DeadlineExceeded:
			code = -1
			errMsg = "job timed out"
		case context.Canceled:
			code = -1
			errMsg = "job cancelled"
		}
	}
	if beforeDone != nil {
		beforeDone()
	}
	log.Printf("job %s finished in %s with code %d", jobID, time.Since(started).Round(time.Millisecond), code)
	c.send(protocol.Message{Type: protocol.TypeDone, JobID: jobID, Code: code, Error: errMsg})
}

func (c *client) startFilePut(msg protocol.Message) {
	if msg.Size < 0 || msg.Size > c.cfg.MaxFileBytes {
		c.fail(msg.JobID, 1, fmt.Sprintf("file size %d is outside the allowed range", msg.Size))
		return
	}
	target, err := resolveFilePath(c.cfg.FileRoot, msg.Name)
	if err != nil {
		c.fail(msg.JobID, 1, err.Error())
		return
	}
	if info, err := os.Stat(target); err == nil && info.IsDir() {
		c.fail(msg.JobID, 1, fmt.Sprintf("%s is a directory", target))
		return
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		c.fail(msg.JobID, 1, fmt.Sprintf("create parent directory: %v", err))
		return
	}
	tmp, err := os.CreateTemp(filepath.Dir(target), ".ego-relay-upload-*")
	if err != nil {
		c.fail(msg.JobID, 1, fmt.Sprintf("create temp file: %v", err))
		return
	}
	u := &uploadFile{file: tmp, temp: tmp.Name(), target: target, size: msg.Size}
	c.uploadsMu.Lock()
	c.uploads[msg.JobID] = u
	c.uploadsMu.Unlock()
	if !c.send(protocol.Message{Type: protocol.TypeFileMeta, JobID: msg.JobID, Name: filepath.ToSlash(target), Size: msg.Size}) {
		c.removeUpload(msg.JobID)
	}
}

func (c *client) writeFileChunk(msg protocol.Message) {
	c.uploadsMu.Lock()
	u := c.uploads[msg.JobID]
	c.uploadsMu.Unlock()
	if u == nil {
		return
	}
	if u.written+int64(len(msg.Data)) > u.size {
		c.abortUpload(msg.JobID, "upload exceeds declared file size")
		return
	}
	n, err := u.file.Write(msg.Data)
	if err != nil || n != len(msg.Data) {
		if err == nil {
			err = io.ErrShortWrite
		}
		c.abortUpload(msg.JobID, fmt.Sprintf("write upload: %v", err))
		return
	}
	u.written += int64(n)
}

func (c *client) finishFilePut(msg protocol.Message) {
	c.uploadsMu.Lock()
	u := c.uploads[msg.JobID]
	delete(c.uploads, msg.JobID)
	c.uploadsMu.Unlock()
	if u == nil {
		c.fail(msg.JobID, 1, "upload state not found")
		return
	}
	if u.written != u.size {
		_ = u.file.Close()
		_ = os.Remove(u.temp)
		c.fail(msg.JobID, 1, fmt.Sprintf("upload size mismatch: got %d bytes, want %d", u.written, u.size))
		return
	}
	if err := u.file.Close(); err != nil {
		_ = os.Remove(u.temp)
		c.fail(msg.JobID, 1, fmt.Sprintf("close upload: %v", err))
		return
	}
	if err := replaceFile(u.temp, u.target); err != nil {
		_ = os.Remove(u.temp)
		c.fail(msg.JobID, 1, fmt.Sprintf("install upload: %v", err))
		return
	}
	c.send(protocol.Message{Type: protocol.TypeDone, JobID: msg.JobID, Code: 0, Name: filepath.ToSlash(u.target)})
}

func (c *client) abortUpload(jobID, reason string) {
	c.removeUpload(jobID)
	c.fail(jobID, 1, reason)
}

func (c *client) removeUpload(jobID string) {
	c.uploadsMu.Lock()
	u := c.uploads[jobID]
	delete(c.uploads, jobID)
	c.uploadsMu.Unlock()
	if u != nil {
		_ = u.file.Close()
		_ = os.Remove(u.temp)
	}
}

func (c *client) startFileGet(msg protocol.Message) {
	timeoutMS := msg.TimeoutMS
	if timeoutMS <= 0 {
		timeoutMS = c.cfg.JobTimeoutSeconds * 1000
	}
	timeout := time.Duration(timeoutMS) * time.Millisecond
	if timeout < time.Second {
		timeout = time.Second
	}
	if timeout > time.Hour {
		timeout = time.Hour
	}
	jobCtx, cancel := context.WithTimeout(context.Background(), timeout)
	c.jobsMu.Lock()
	c.jobs[msg.JobID] = cancel
	c.jobsMu.Unlock()
	go c.executeFileGet(jobCtx, cancel, msg)
}

func (c *client) executeFileGet(ctx context.Context, cancel context.CancelFunc, msg protocol.Message) {
	defer cancel()
	defer func() {
		c.jobsMu.Lock()
		delete(c.jobs, msg.JobID)
		c.jobsMu.Unlock()
	}()
	target, err := resolveFilePath(c.cfg.FileRoot, msg.Name)
	if err != nil {
		c.fail(msg.JobID, 1, err.Error())
		return
	}
	info, err := os.Stat(target)
	if err != nil {
		c.fail(msg.JobID, 1, fmt.Sprintf("stat file: %v", err))
		return
	}
	if info.IsDir() {
		c.fail(msg.JobID, 1, fmt.Sprintf("%s is a directory", target))
		return
	}
	if info.Size() > c.cfg.MaxFileBytes {
		c.fail(msg.JobID, 1, fmt.Sprintf("file is larger than %d bytes", c.cfg.MaxFileBytes))
		return
	}
	f, err := os.Open(target)
	if err != nil {
		c.fail(msg.JobID, 1, fmt.Sprintf("open file: %v", err))
		return
	}
	defer f.Close()
	if !c.send(protocol.Message{Type: protocol.TypeFileMeta, JobID: msg.JobID, Name: filepath.ToSlash(target), Size: info.Size()}) {
		return
	}
	buf := make([]byte, 256<<10)
	for {
		if ctx.Err() != nil {
			return
		}
		n, readErr := f.Read(buf)
		if n > 0 {
			chunk := append([]byte(nil), buf[:n]...)
			if !c.send(protocol.Message{Type: protocol.TypeFileData, JobID: msg.JobID, Data: chunk}) {
				return
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				c.send(protocol.Message{Type: protocol.TypeDone, JobID: msg.JobID, Code: 0, Name: filepath.ToSlash(target)})
				return
			}
			c.fail(msg.JobID, 1, fmt.Sprintf("read file: %v", readErr))
			return
		}
	}
}

func replaceFile(temp, target string) error {
	if err := os.Rename(temp, target); err == nil {
		return nil
	}
	if err := os.Remove(target); err != nil && !os.IsNotExist(err) {
		return err
	}
	return os.Rename(temp, target)
}

func resolveFilePath(root, name string) (string, error) {
	if strings.TrimSpace(name) == "" {
		return "", fmt.Errorf("file name is required")
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return "", fmt.Errorf("resolve file root: %w", err)
	}
	candidate := name
	if !filepath.IsAbs(candidate) {
		candidate = filepath.Join(absRoot, candidate)
	}
	candidate, err = filepath.Abs(candidate)
	if err != nil {
		return "", fmt.Errorf("resolve file path: %w", err)
	}
	rel, err := filepath.Rel(absRoot, candidate)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) || filepath.IsAbs(rel) {
		return "", fmt.Errorf("path %q is outside the connector file root %s", name, absRoot)
	}
	return candidate, nil
}

func (c *client) startLive(msg protocol.Message) {
	timeoutMS := msg.TimeoutMS
	if timeoutMS <= 0 {
		timeoutMS = c.cfg.JobTimeoutSeconds * 1000
	}
	timeout := time.Duration(timeoutMS) * time.Millisecond
	if timeout < time.Second {
		timeout = time.Second
	}
	if timeout > time.Hour {
		timeout = time.Hour
	}
	cmdFile, err := os.CreateTemp("", "ego-relay-live-*")
	if err != nil {
		c.fail(msg.JobID, 1, fmt.Sprintf("create live command file: %v", err))
		return
	}
	cmdPath := cmdFile.Name()
	_ = cmdFile.Close()
	eventFile, err := os.CreateTemp("", "ego-relay-live-events-*")
	if err != nil {
		_ = os.Remove(cmdPath)
		c.fail(msg.JobID, 1, fmt.Sprintf("create live event file: %v", err))
		return
	}
	eventPath := eventFile.Name()
	_ = eventFile.Close()
	script := strings.ReplaceAll(liveScript, "__LIVE_CMD_FILE__", jsString(cmdPath))
	script = strings.ReplaceAll(script, "__LIVE_EVENT_FILE__", jsString(eventPath))
	script = strings.ReplaceAll(script, "__LIVE_SPACE__", jsString(msg.Name))
	jobCtx, cancel := context.WithTimeout(context.Background(), timeout)
	c.jobsMu.Lock()
	c.jobs[msg.JobID] = cancel
	c.jobsMu.Unlock()
	c.liveMu.Lock()
	c.live[msg.JobID] = &liveSession{cmdPath: cmdPath, eventPath: eventPath}
	c.liveMu.Unlock()
	go c.executeLive(jobCtx, cancel, msg, script, cmdPath, eventPath)
}

func (c *client) executeLive(ctx context.Context, cancel context.CancelFunc, msg protocol.Message, script, cmdPath, eventPath string) {
	defer cancel()
	defer func() {
		c.jobsMu.Lock()
		delete(c.jobs, msg.JobID)
		c.jobsMu.Unlock()
		c.liveMu.Lock()
		delete(c.live, msg.JobID)
		c.liveMu.Unlock()
		_ = os.Remove(cmdPath)
		_ = os.Remove(eventPath)
	}()
	stopTail := make(chan struct{})
	tailDone := make(chan struct{})
	go c.tailLiveEvents(msg.JobID, eventPath, stopTail, tailDone)
	var once sync.Once
	beforeDone := func() {
		once.Do(func() {
			close(stopTail)
			<-tailDone
		})
	}
	c.runEgo(ctx, cancel, msg.JobID, []string{"nodejs"}, []byte(script), beforeDone)
}

// tailLiveEvents follows the sidecar file written by live.js. The official
// ego-browser CLI buffers stdout until the script exits, so live frames cannot
// be streamed through the child's stdout in real time.
func (c *client) tailLiveEvents(jobID, eventPath string, stop <-chan struct{}, done chan<- struct{}) {
	defer close(done)
	var offset int64
	var pending []byte
	read := func() bool {
		f, err := os.Open(eventPath)
		if err != nil {
			return true
		}
		defer f.Close()
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			return true
		}
		buf := make([]byte, 256<<10)
		for {
			n, err := f.Read(buf)
			if n > 0 {
				offset += int64(n)
				pending = append(pending, buf[:n]...)
				for {
					i := bytes.IndexByte(pending, '\n')
					if i < 0 {
						break
					}
					line := pending[:i]
					pending = pending[i+1:]
					if len(line) > 0 {
						data := append(append([]byte(nil), line...), '\n')
						if !c.send(protocol.Message{Type: protocol.TypeStdout, JobID: jobID, Data: data}) {
							return false
						}
					}
				}
				if len(pending) == 0 {
					pending = nil
				} else {
					pending = append([]byte(nil), pending...)
				}
			}
			if err != nil || n == 0 {
				break
			}
		}
		return true
	}
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			if read() && len(pending) > 0 {
				data := append(append([]byte(nil), pending...), '\n')
				c.send(protocol.Message{Type: protocol.TypeStdout, JobID: jobID, Data: data})
			}
			return
		case <-ticker.C:
			if !read() {
				return
			}
		}
	}
}

func (c *client) handleLiveInput(msg protocol.Message) {
	c.liveMu.Lock()
	session := c.live[msg.JobID]
	c.liveMu.Unlock()
	if session == nil {
		return
	}
	c.liveWriteMu.Lock()
	defer c.liveWriteMu.Unlock()
	f, err := os.OpenFile(session.cmdPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		log.Printf("open live command file: %v", err)
		return
	}
	_, writeErr := f.WriteString(msg.Payload + "\n")
	closeErr := f.Close()
	if writeErr != nil || closeErr != nil {
		log.Printf("append live command: write=%v close=%v", writeErr, closeErr)
	}
}

func jsString(s string) string {
	b, err := json.Marshal(s)
	if err != nil {
		return `""`
	}
	return string(b)
}

func (c *client) fail(jobID string, code int, errMsg string) {
	if !c.send(protocol.Message{Type: protocol.TypeStderr, JobID: jobID, Data: []byte("ego-relay connector: " + errMsg + "\n")}) {
		return
	}
	c.send(protocol.Message{Type: protocol.TypeDone, JobID: jobID, Code: code, Error: errMsg})
}

type streamWriter struct {
	c      *client
	jobID  string
	typ    string
	cancel context.CancelFunc
}

func (w *streamWriter) Write(p []byte) (int, error) {
	data := append([]byte(nil), p...)
	if !w.c.send(protocol.Message{Type: w.typ, JobID: w.jobID, Data: data}) {
		w.cancel()
		return 0, io.ErrClosedPipe
	}
	return len(p), nil
}

func hostname() string {
	h, err := os.Hostname()
	if err != nil {
		return ""
	}
	return h
}

func resolveEgoBrowser() (string, error) {
	if found, err := exec.LookPath("ego-browser"); err == nil {
		return found, nil
	}
	if runtime.GOOS == "windows" {
		var candidates []string
		for _, root := range []string{
			os.Getenv("LOCALAPPDATA"),
			os.Getenv("PROGRAMFILES"),
			os.Getenv("PROGRAMFILES(X86)"),
		} {
			if root == "" {
				continue
			}
			candidates = append(candidates,
				filepath.Join(root, "Programs", "Citro Labs", "ego lite", "Application", "ego-browser.exe"),
				filepath.Join(root, "Programs", "Citro Labs", "ego lite", "ego-browser.exe"),
				filepath.Join(root, "Programs", "ego lite", "ego-browser.exe"),
				filepath.Join(root, "Citro Labs", "ego lite", "Application", "ego-browser.exe"),
				filepath.Join(root, "ego lite", "ego-browser.exe"),
			)
		}
		for _, candidate := range candidates {
			if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
				return candidate, nil
			}
		}
	}
	if runtime.GOOS == "darwin" {
		var candidates []string
		if home, err := os.UserHomeDir(); err == nil {
			candidates = append(candidates,
				filepath.Join(home, ".local", "bin", "ego-browser"),
			)
		}
		candidates = append(candidates,
			"/opt/homebrew/bin/ego-browser",
			"/usr/local/bin/ego-browser",
		)
		for _, candidate := range candidates {
			if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
				return candidate, nil
			}
		}
	}
	return "", fmt.Errorf("ego-browser not found; install ego lite and finish onboarding (check `command -v ego-browser`), or set ego_browser in connector.json to the full path")
}

func websocketEndpoint(base, path string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(base))
	if err != nil {
		return "", fmt.Errorf("parse relay_url: %w", err)
	}
	switch u.Scheme {
	case "http":
		u.Scheme = "ws"
	case "https":
		u.Scheme = "wss"
	case "ws", "wss":
	default:
		return "", fmt.Errorf("relay_url scheme must be http, https, ws or wss")
	}
	if u.Host == "" {
		return "", fmt.Errorf("relay_url has no host")
	}
	prefix := strings.TrimRight(u.Path, "/")
	if prefix != "" {
		path = prefix + path
	}
	u.Path = path
	u.RawQuery = ""
	u.Fragment = ""
	return u.String(), nil
}
