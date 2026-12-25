package relay

import (
	"encoding/json"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"ego-relay/internal/protocol"
)

const (
	writeWait      = 15 * time.Second
	pongWait       = 90 * time.Second
	pingPeriod     = 25 * time.Second
	maxMessageSize = 8 << 20
)

// liveWS wraps one WebSocket with a single writer goroutine. Gorilla allows
// one concurrent reader and one concurrent writer, so every frame produced by
// the hub goes through send and is serialized by writeLoop.
type liveWS struct {
	ws        *websocket.Conn
	send      chan outbound
	done      chan struct{}
	closeOnce sync.Once
}

type outbound struct {
	data []byte
	ack  chan struct{}
}

func newLiveWS(ws *websocket.Conn) *liveWS {
	l := &liveWS{
		ws:   ws,
		send: make(chan outbound, 64),
		done: make(chan struct{}),
	}
	go l.writeLoop()
	return l
}

func (l *liveWS) Send(msg protocol.Message) bool {
	b, err := json.Marshal(msg)
	if err != nil {
		return false
	}
	select {
	case l.send <- outbound{data: b}:
		return true
	case <-l.done:
		return false
	}
}

// SendSync enqueues a message and waits until the writer goroutine has written
// it (or the connection is closed). It is used for terminal errors just before
// ServeViewer returns, where an asynchronous Send would race with Close.
func (l *liveWS) SendSync(msg protocol.Message) bool {
	b, err := json.Marshal(msg)
	if err != nil {
		return false
	}
	ack := make(chan struct{})
	select {
	case l.send <- outbound{data: b, ack: ack}:
	case <-l.done:
		return false
	}
	select {
	case <-ack:
		return true
	case <-l.done:
		return false
	}
}

func (l *liveWS) Close() {
	l.closeOnce.Do(func() {
		close(l.done)
		_ = l.ws.Close()
	})
}

func (l *liveWS) writeLoop() {
	ticker := time.NewTicker(pingPeriod)
	defer ticker.Stop()
	for {
		select {
		case out := <-l.send:
			_ = l.ws.SetWriteDeadline(time.Now().Add(writeWait))
			err := l.ws.WriteMessage(websocket.TextMessage, out.data)
			if err != nil {
				l.Close()
				return
			}
			if out.ack != nil {
				close(out.ack)
			}
		case <-ticker.C:
			_ = l.ws.SetWriteDeadline(time.Now().Add(writeWait))
			if err := l.ws.WriteMessage(websocket.PingMessage, nil); err != nil {
				l.Close()
				return
			}
		case <-l.done:
			return
		}
	}
}
