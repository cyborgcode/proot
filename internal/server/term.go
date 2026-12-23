package server

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gorilla/websocket"

	"phoned/internal/tmuxctl"
	"phoned/internal/view"
)

// Terminal protocol. Binary messages from the server start with one of
// these bytes; binary messages from the browser are keystrokes as they are.
const (
	frameOutput  = 0
	frameHistory = 1 // next byte: 1 if a full-screen program is showing
)

const historyLines = 3000

type termMsg struct {
	T    string `json:"t"` // resize | history
	Cols int    `json:"cols"`
	Rows int    `json:"rows"`
}

// handleTerm connects a browser terminal to a tmux window, given directly
// (?window=@5) or as the app that runs in it (?app=id).
func (s *Server) handleTerm(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	window := q.Get("window")
	if id := q.Get("app"); id != "" {
		var err error
		if window, err = s.sup.Window(id); err != nil {
			writeErr(w, 404, err)
			return
		}
	}
	if !tmuxctl.ValidWindow(window) {
		writeErr(w, 400, errBadWindow)
		return
	}
	cols, _ := strconv.Atoi(q.Get("cols"))
	rows, _ := strconv.Atoi(q.Get("rows"))
	cols, rows = clampSize(cols, rows)

	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer s.terms.add(conn)() // last of all, when the tmux client is gone
	defer conn.Close()
	conn.SetReadLimit(1 << 20)

	// Scrollback goes first, so it's there the moment the screen appears.
	out := make(chan []byte, 16)
	if h := historyFrame(window); h != nil {
		out <- h
	}
	v, err := view.Open(window, cols, rows)
	if err != nil {
		conn.WriteJSON(map[string]string{"t": "error", "error": err.Error()})
		return
	}
	defer v.Close()

	done := make(chan struct{}) // closed when the browser is gone
	defer close(done)
	put := func(b []byte) bool {
		select {
		case out <- b:
			return true
		case <-done:
			return false
		}
	}

	// tmux → out. When the browser can't keep up this blocks, tmux notices,
	// and skips to the current screen instead of replaying everything.
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		for {
			buf := make([]byte, 32<<10)
			buf[0] = frameOutput
			n, err := v.Read(buf[1:])
			if n > 0 && !put(buf[:n+1]) || err != nil {
				return
			}
		}
	}()

	// out → browser: the only goroutine that writes to the connection.
	go func() {
		defer conn.Close()
		ping := time.NewTicker(20 * time.Second)
		defer ping.Stop()
		send := func(kind int, b []byte) bool {
			conn.SetWriteDeadline(time.Now().Add(20 * time.Second))
			conn.EnableWriteCompression(len(b) > 1024)
			return conn.WriteMessage(kind, b) == nil
		}
		for {
			select {
			case <-done:
				return
			case b := <-out:
				if !send(websocket.BinaryMessage, b) {
					return
				}
			case <-ping.C:
				if !send(websocket.PingMessage, nil) {
					return
				}
			case <-ended:
				for len(out) > 0 {
					send(websocket.BinaryMessage, <-out)
				}
				send(websocket.TextMessage, []byte(`{"t":"exit"}`))
				return
			}
		}
	}()

	alive := func() { conn.SetReadDeadline(time.Now().Add(silence)) }
	conn.SetPongHandler(func(string) error { alive(); return nil })
	for {
		alive()
		kind, data, err := conn.ReadMessage()
		if err != nil {
			return
		}
		if kind == websocket.BinaryMessage {
			if _, err := v.Write(data); err != nil {
				return
			}
			continue
		}
		var m termMsg
		if json.Unmarshal(data, &m) != nil {
			continue
		}
		switch m.T {
		case "resize":
			v.Resize(clampSize(m.Cols, m.Rows))
		case "history":
			go func() {
				h := historyFrame(window)
				if h == nil {
					h = []byte{frameHistory, 0}
				}
				put(h)
			}()
		}
	}
}

func clampSize(cols, rows int) (int, int) {
	return min(max(cols, 10), 500), min(max(rows, 3), 300)
}

// historyFrame packs a window's scrollback, nil if there is none.
func historyFrame(window string) []byte {
	text, alt, err := tmuxctl.History(window, historyLines)
	if err != nil {
		return nil
	}
	if alt {
		return []byte{frameHistory, 1}
	}
	if text == "" {
		return nil
	}
	return append([]byte{frameHistory, 0}, strings.ReplaceAll(text, "\n", "\r\n")...)
}
