package agent

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gorilla/websocket"

	"ego-relay/internal/protocol"
)

type Config struct {
	RelayURL           string `json:"relay_url"`
	Token              string `json:"token"`
	TimeoutSeconds     int    `json:"timeout_seconds"`
	CAFile             string `json:"ca_file"`
	InsecureSkipVerify bool   `json:"insecure_skip_verify"`
}

func ConfigPath() string {
	if p := os.Getenv("EGO_RELAY_AGENT_CONFIG"); p != "" {
		return p
	}
	if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" {
		return filepath.Join(xdg, "ego-relay", "agent.json")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "agent.json"
	}
	return filepath.Join(home, ".config", "ego-relay", "agent.json")
}

func LoadConfig(path string) (Config, error) {
	var cfg Config
	b, err := os.ReadFile(path)
	if err != nil {
		return cfg, err
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		return cfg, fmt.Errorf("parse %s: %w", path, err)
	}
	if v := os.Getenv("EGO_RELAY_URL"); v != "" {
		cfg.RelayURL = v
	}
	if v := os.Getenv("EGO_RELAY_TOKEN"); v != "" {
		cfg.Token = v
	}
	if cfg.RelayURL == "" {
		return cfg, fmt.Errorf("relay_url is required")
	}
	if cfg.Token == "" {
		return cfg, fmt.Errorf("token is required")
	}
	if cfg.TimeoutSeconds <= 0 {
		cfg.TimeoutSeconds = 900
	}
	return cfg, nil
}

func Run(ctx context.Context, args []string) int {
	cfg, err := LoadConfig(ConfigPath())
	if err != nil {
		fmt.Fprintf(os.Stderr, "ego-browser relay: %v\n", err)
		return 1
	}
	if isFileCommand(args) {
		return runFileCommand(ctx, cfg, args)
	}
	var script []byte
	if needsStdin(args) {
		var err error
		script, err = io.ReadAll(os.Stdin)
		if err != nil {
			fmt.Fprintf(os.Stderr, "ego-browser relay: read stdin: %v\n", err)
			return 1
		}
	}
	if len(script) > 8<<20 {
		fmt.Fprintln(os.Stderr, "ego-browser relay: stdin is larger than 8 MiB")
		return 1
	}
	conn, err := dialAgent(ctx, cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ego-browser relay: %v\n", err)
		return 1
	}
	defer conn.Close()
	stopWatch := watchConn(ctx, conn)
	defer stopWatch()

	run := protocol.Message{
		Type:      protocol.TypeRun,
		Args:      args,
		Stdin:     script,
		TimeoutMS: cfg.TimeoutSeconds * 1000,
	}
	b, err := json.Marshal(run)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ego-browser relay: encode run: %v\n", err)
		return 1
	}
	_ = conn.SetWriteDeadline(time.Now().Add(15 * time.Second))
	if err := conn.WriteMessage(websocket.TextMessage, b); err != nil {
		fmt.Fprintf(os.Stderr, "ego-browser relay: send run: %v\n", err)
		return 1
	}

	for {
		var msg protocol.Message
		if err := conn.ReadJSON(&msg); err != nil {
			if ctx.Err() != nil {
				return 130
			}
			fmt.Fprintf(os.Stderr, "ego-browser relay: read relay: %v\n", err)
			return 1
		}
		switch msg.Type {
		case protocol.TypeStdout:
			if _, err := os.Stdout.Write(msg.Data); err != nil {
				return 1
			}
		case protocol.TypeStderr:
			if _, err := os.Stderr.Write(msg.Data); err != nil {
				return 1
			}
		case protocol.TypeStarted:
			// The job has been accepted by a browser connector.
		case protocol.TypeDone:
			if msg.Error != "" {
				fmt.Fprintf(os.Stderr, "ego-browser relay: %s\n", msg.Error)
			}
			if msg.Code < 0 {
				return 1
			}
			if msg.Code > 255 {
				return 1
			}
			return msg.Code
		case protocol.TypeError:
			if msg.Error == "" {
				msg.Error = "relay rejected the request"
			}
			fmt.Fprintf(os.Stderr, "ego-browser relay: %s\n", msg.Error)
			return 1
		}
	}
}

func dialAgent(ctx context.Context, cfg Config) (*websocket.Conn, error) {
	endpoint, err := websocketEndpoint(cfg.RelayURL, "/ws/agent")
	if err != nil {
		return nil, err
	}
	tlsCfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if cfg.InsecureSkipVerify {
		tlsCfg.InsecureSkipVerify = true
	}
	if cfg.CAFile != "" {
		pem, err := os.ReadFile(cfg.CAFile)
		if err != nil {
			return nil, fmt.Errorf("read ca_file: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("ca_file contains no certificates")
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
	headers.Set("User-Agent", "ego-relay-agent/0.2.0")
	conn, resp, err := dialer.DialContext(ctx, endpoint, headers)
	if err != nil {
		if resp != nil {
			return nil, fmt.Errorf("%w (HTTP %s)", err, resp.Status)
		}
		return nil, err
	}
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	var hello protocol.Message
	if err := conn.ReadJSON(&hello); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("read hello: %w", err)
	}
	if hello.Type != protocol.TypeHello || hello.Version != protocol.Version {
		_ = conn.Close()
		return nil, fmt.Errorf("protocol mismatch (relay %q v%d)", hello.Type, hello.Version)
	}
	conn.SetReadLimit(8 << 20)
	_ = conn.SetReadDeadline(time.Now().Add(90 * time.Second))
	conn.SetPingHandler(func(appData string) error {
		_ = conn.SetReadDeadline(time.Now().Add(90 * time.Second))
		_ = conn.WriteControl(websocket.PongMessage, []byte(appData), time.Now().Add(15*time.Second))
		return nil
	})
	return conn, nil
}

func watchConn(ctx context.Context, conn *websocket.Conn) func() {
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-done:
		}
	}()
	return func() { close(done) }
}

func writeMessage(conn *websocket.Conn, msg protocol.Message) error {
	b, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	_ = conn.SetWriteDeadline(time.Now().Add(15 * time.Second))
	return conn.WriteMessage(websocket.TextMessage, b)
}

func isFileCommand(args []string) bool {
	if len(args) == 0 {
		return false
	}
	switch strings.ToLower(args[0]) {
	case "put", "get", "file-root":
		return true
	}
	return false
}

func runFileCommand(ctx context.Context, cfg Config, args []string) int {
	switch strings.ToLower(args[0]) {
	case "file-root":
		return runFileRoot(ctx, cfg, args)
	case "put":
		return runFilePut(ctx, cfg, args)
	case "get":
		return runFileGet(ctx, cfg, args)
	}
	fmt.Fprintln(os.Stderr, "ego-browser relay: unknown file command")
	return 2
}

func runFileRoot(ctx context.Context, cfg Config, args []string) int {
	if len(args) != 1 {
		fmt.Fprintln(os.Stderr, "usage: ego-browser file-root")
		return 2
	}
	conn, err := dialAgent(ctx, cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ego-browser relay: %v\n", err)
		return 1
	}
	defer conn.Close()
	stop := watchConn(ctx, conn)
	defer stop()
	if err := writeMessage(conn, protocol.Message{Type: protocol.TypeFileRoot}); err != nil {
		fmt.Fprintf(os.Stderr, "ego-browser relay: send file_root: %v\n", err)
		return 1
	}
	for {
		var msg protocol.Message
		if err := conn.ReadJSON(&msg); err != nil {
			if ctx.Err() != nil {
				return 130
			}
			fmt.Fprintf(os.Stderr, "ego-browser relay: read relay: %v\n", err)
			return 1
		}
		switch msg.Type {
		case protocol.TypeFileRoot:
			if msg.Name == "" {
				fmt.Fprintln(os.Stderr, "ego-browser relay: browser reported an empty file root")
				return 1
			}
			fmt.Println(msg.Name)
			return 0
		case protocol.TypeError:
			if msg.Error == "" {
				msg.Error = "relay rejected the request"
			}
			fmt.Fprintf(os.Stderr, "ego-browser relay: %s\n", msg.Error)
			return 1
		}
	}
}

func runFilePut(ctx context.Context, cfg Config, args []string) int {
	if len(args) < 2 || len(args) > 3 {
		fmt.Fprintln(os.Stderr, "usage: ego-browser put <local-file> [remote-name]")
		return 2
	}
	localPath := args[1]
	remoteName := filepath.Base(localPath)
	if len(args) == 3 {
		remoteName = args[2]
	}
	info, err := os.Stat(localPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ego-browser relay: stat %s: %v\n", localPath, err)
		return 1
	}
	if info.IsDir() {
		fmt.Fprintf(os.Stderr, "ego-browser relay: %s is a directory\n", localPath)
		return 1
	}
	f, err := os.Open(localPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ego-browser relay: open %s: %v\n", localPath, err)
		return 1
	}
	defer f.Close()
	conn, err := dialAgent(ctx, cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ego-browser relay: %v\n", err)
		return 1
	}
	defer conn.Close()
	stop := watchConn(ctx, conn)
	defer stop()
	timeoutMS := cfg.TimeoutSeconds * 1000
	if err := writeMessage(conn, protocol.Message{
		Type:      protocol.TypeFilePut,
		Name:      remoteName,
		Size:      info.Size(),
		TimeoutMS: timeoutMS,
	}); err != nil {
		fmt.Fprintf(os.Stderr, "ego-browser relay: send file_put: %v\n", err)
		return 1
	}
	var jobID, remotePath string
	for jobID == "" || remotePath == "" {
		var msg protocol.Message
		if err := conn.ReadJSON(&msg); err != nil {
			if ctx.Err() != nil {
				return 130
			}
			fmt.Fprintf(os.Stderr, "ego-browser relay: read relay: %v\n", err)
			return 1
		}
		switch msg.Type {
		case protocol.TypeStarted:
			jobID = msg.JobID
		case protocol.TypeFileMeta:
			remotePath = msg.Name
		case protocol.TypeStderr:
			_, _ = os.Stderr.Write(msg.Data)
		case protocol.TypeStdout:
			_, _ = os.Stdout.Write(msg.Data)
		case protocol.TypeDone:
			if msg.Error != "" {
				fmt.Fprintf(os.Stderr, "ego-browser relay: %s\n", msg.Error)
			}
			if msg.Code < 0 || msg.Code > 255 {
				return 1
			}
			return msg.Code
		case protocol.TypeError:
			if msg.Error == "" {
				msg.Error = "relay rejected the request"
			}
			fmt.Fprintf(os.Stderr, "ego-browser relay: %s\n", msg.Error)
			return 1
		}
	}
	buf := make([]byte, 256<<10)
	for {
		n, readErr := f.Read(buf)
		if n > 0 {
			chunk := append([]byte(nil), buf[:n]...)
			if err := writeMessage(conn, protocol.Message{
				Type:  protocol.TypeFileChunk,
				JobID: jobID,
				Data:  chunk,
			}); err != nil {
				fmt.Fprintf(os.Stderr, "ego-browser relay: send file chunk: %v\n", err)
				return 1
			}
		}
		if readErr != nil {
			if readErr == io.EOF {
				break
			}
			fmt.Fprintf(os.Stderr, "ego-browser relay: read %s: %v\n", localPath, readErr)
			return 1
		}
	}
	if err := writeMessage(conn, protocol.Message{Type: protocol.TypeFileEnd, JobID: jobID}); err != nil {
		fmt.Fprintf(os.Stderr, "ego-browser relay: send file_end: %v\n", err)
		return 1
	}
	// The upload loop does not read the socket; restore a fresh read deadline
	// so any pings queued during a long upload are processed instead of
	// immediately timing out the final status read.
	_ = conn.SetReadDeadline(time.Now().Add(90 * time.Second))
	for {
		var msg protocol.Message
		if err := conn.ReadJSON(&msg); err != nil {
			if ctx.Err() != nil {
				return 130
			}
			fmt.Fprintf(os.Stderr, "ego-browser relay: read relay: %v\n", err)
			return 1
		}
		switch msg.Type {
		case protocol.TypeDone:
			if msg.Error != "" {
				fmt.Fprintf(os.Stderr, "ego-browser relay: %s\n", msg.Error)
			}
			if msg.Code < 0 || msg.Code > 255 {
				return 1
			}
			if msg.Code == 0 && remotePath != "" {
				fmt.Println(remotePath)
			}
			return msg.Code
		case protocol.TypeFileMeta:
			if msg.Name != "" {
				remotePath = msg.Name
			}
		case protocol.TypeStderr:
			_, _ = os.Stderr.Write(msg.Data)
		case protocol.TypeStdout:
			_, _ = os.Stdout.Write(msg.Data)
		case protocol.TypeError:
			if msg.Error == "" {
				msg.Error = "relay rejected the request"
			}
			fmt.Fprintf(os.Stderr, "ego-browser relay: %s\n", msg.Error)
			return 1
		}
	}
}

func runFileGet(ctx context.Context, cfg Config, args []string) int {
	if len(args) < 2 || len(args) > 3 {
		fmt.Fprintln(os.Stderr, "usage: ego-browser get <remote-name> [local-file]")
		return 2
	}
	remoteName := args[1]
	localPath := remoteBase(remoteName)
	if len(args) == 3 {
		localPath = args[2]
	}
	var localFile *os.File
	var tempPath, finalPath string
	cleanup := func() {
		if localFile != nil {
			_ = localFile.Close()
			localFile = nil
		}
		if tempPath != "" {
			_ = os.Remove(tempPath)
			tempPath = ""
		}
	}
	if localPath != "-" {
		finalPath = localPath
		if err := os.MkdirAll(filepath.Dir(finalPath), 0o755); err != nil {
			fmt.Fprintf(os.Stderr, "ego-browser relay: create %s: %v\n", filepath.Dir(finalPath), err)
			return 1
		}
		f, err := os.CreateTemp(filepath.Dir(finalPath), ".ego-relay-get-*")
		if err != nil {
			fmt.Fprintf(os.Stderr, "ego-browser relay: create local file: %v\n", err)
			return 1
		}
		localFile = f
		tempPath = f.Name()
	}
	defer cleanup()
	conn, err := dialAgent(ctx, cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ego-browser relay: %v\n", err)
		return 1
	}
	defer conn.Close()
	stop := watchConn(ctx, conn)
	defer stop()
	if err := writeMessage(conn, protocol.Message{
		Type:      protocol.TypeFileGet,
		Name:      remoteName,
		TimeoutMS: cfg.TimeoutSeconds * 1000,
	}); err != nil {
		fmt.Fprintf(os.Stderr, "ego-browser relay: send file_get: %v\n", err)
		return 1
	}
	for {
		var msg protocol.Message
		if err := conn.ReadJSON(&msg); err != nil {
			if ctx.Err() != nil {
				return 130
			}
			fmt.Fprintf(os.Stderr, "ego-browser relay: read relay: %v\n", err)
			return 1
		}
		switch msg.Type {
		case protocol.TypeFileData:
			var dst io.Writer = os.Stdout
			if localFile != nil {
				dst = localFile
			}
			if _, err := dst.Write(msg.Data); err != nil {
				fmt.Fprintf(os.Stderr, "ego-browser relay: write local file: %v\n", err)
				return 1
			}
		case protocol.TypeStderr:
			_, _ = os.Stderr.Write(msg.Data)
		case protocol.TypeDone:
			if msg.Error != "" {
				fmt.Fprintf(os.Stderr, "ego-browser relay: %s\n", msg.Error)
			}
			if msg.Code < 0 || msg.Code > 255 {
				return 1
			}
			if msg.Code != 0 {
				return msg.Code
			}
			if localFile != nil {
				if err := localFile.Close(); err != nil {
					fmt.Fprintf(os.Stderr, "ego-browser relay: close local file: %v\n", err)
					return 1
				}
				localFile = nil
				if err := os.Rename(tempPath, finalPath); err != nil {
					fmt.Fprintf(os.Stderr, "ego-browser relay: install local file: %v\n", err)
					return 1
				}
				tempPath = ""
			}
			return 0
		case protocol.TypeError:
			if msg.Error == "" {
				msg.Error = "relay rejected the request"
			}
			fmt.Fprintf(os.Stderr, "ego-browser relay: %s\n", msg.Error)
			return 1
		}
	}
}

func remoteBase(name string) string {
	name = strings.TrimRight(name, `/\`)
	if i := strings.LastIndexAny(name, `/\`); i >= 0 {
		return name[i+1:]
	}
	return name
}

// The CLI's metadata subcommands print a guide/version and never read a
// script. Avoid blocking on an open stdin when the agent runs them from a
// terminal or a long-lived shell.
func needsStdin(args []string) bool {
	if len(args) == 0 {
		return true
	}
	switch strings.ToLower(args[0]) {
	case "nodejs", "run", "exec":
		return true
	case "skill", "help", "--help", "-h", "version", "--version", "-v":
		return false
	default:
		return true
	}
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
