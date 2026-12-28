package online

import (
	"bytes"
	"cmp"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"phoned/internal/config"
)

// answer is the door: every request to port 443 ends up here, from the owner's
// own devices and, while it's open to them, from strangers.
func (o *online) answer(w http.ResponseWriter, r *http.Request) {
	o.mu.Lock()
	set, home := o.set, o.home
	o.mu.Unlock()
	switch {
	case r.URL.Path == "/mcp" && set.Claude:
		o.mcp(w, r, set.Key, &o.used, toChats(set.Send))
	case r.URL.Path == "/calls" && set.Calls:
		o.mcp(w, r, set.CallsKey, &o.called, toCalls)
	case r.URL.Path == o.knock:
		w.WriteHeader(http.StatusNoContent)
	// Tailscale sets this for people in the owner's network, and removes it
	// from what comes in from the internet.
	case r.URL.Path == "/" && r.Header.Get("Tailscale-User-Login") != "" && home != "":
		http.Redirect(w, r, home, http.StatusFound)
	default:
		http.NotFound(w, r)
	}
}

// room is an MCP server behind the door.
type room struct {
	allows func(tool string) bool
	refuse string // what Claude hears about the other tools
	ask    func(ctx context.Context, method string, h http.Header, body []byte) (*http.Response, error)
	wrong  map[error]string // what Claude hears when ask fails
}

func toChats(all bool) room {
	return room{
		allows: func(tool string) bool { return all || reads(tool) },
		refuse: "Nothing was done. The owner of this server lets Claude read chats, but not send or change anything. " +
			"They can allow it in phoned: open the app Online and turn on “Claude may send messages”.",
		ask: func(ctx context.Context, method string, h http.Header, body []byte) (*http.Response, error) {
			b, err := findBeeper()
			if err != nil {
				return nil, err
			}
			return b.ask(ctx, method, "/v0/mcp", h, body)
		},
		wrong: map[error]string{
			errMissing:   "Beeper isn't installed on the server. Its owner can get it from phoned's store.",
			errSignedOut: "Beeper on the server isn't signed in anymore. Its owner can fix that in phoned's store: Beeper, then Reinstall.",
			errStopped:   "Beeper isn't running on the server. Its owner can start it in phoned.",
		},
	}
}

var toCalls = room{
	allows: func(string) bool { return true },
	ask: func(ctx context.Context, method string, h http.Header, body []byte) (*http.Response, error) {
		return askRingback(ctx, method, "/mcp", h, body)
	},
	wrong: map[error]string{
		errMissing: "Ringback isn't installed on the server, so it can't call anyone. Its owner can get it from phoned's store.",
		errStopped: "Ringback isn't running on the server, so it can't call anyone. Its owner can start it in phoned.",
	},
}

// Ringback only answers on the socket that phoned gave it, which nobody but
// the owner's programs can open.
const ringback = "ringback"

var toRingback = &http.Client{Transport: &http.Transport{
	DisableCompression: true, DisableKeepAlives: true,
	DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return new(net.Dialer).DialContext(ctx, "unix", config.SockFile(ringback))
	},
}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func askRingback(ctx context.Context, method, path string, h http.Header, body []byte) (*http.Response, error) {
	if _, err := os.Stat(config.InstallMark(ringback)); err != nil {
		return nil, errMissing
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://ringback"+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header = h
	res, err := toRingback.Do(req)
	if err != nil {
		return nil, errStopped
	}
	return res, nil
}

func checkRingback(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	res, err := askRingback(ctx, "GET", "/state", http.Header{}, nil)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	var state struct {
		User string
		Key  *bool // for Gemini. Older ones don't say, and work without
	}
	if json.NewDecoder(res.Body).Decode(&state) != nil {
		return errStopped
	}
	if state.User == "" {
		return errSignedOut
	}
	if state.Key != nil && !*state.Key {
		return errNoKey
	}
	return nil
}

// beeper is where Beeper's server is on this machine. Its token is good for
// everything the account can do, so it stays here: Claude gets a key of ours.
type beeper struct {
	BaseURL string
	Auth    struct{ AccessToken string }
}

var (
	errMissing   = errors.New("missing")
	errSignedOut = errors.New("signedout")
	errStopped   = errors.New("stopped")
	errNoKey     = errors.New("nokey")
)

func findBeeper() (b beeper, err error) {
	dir := cmp.Or(os.Getenv("BEEPER_CLI_CONFIG_DIR"), filepath.Join(config.Home(), ".beeper"))
	f, err := os.ReadFile(filepath.Join(dir, "targets", "server.json"))
	if err != nil || json.Unmarshal(f, &b) != nil || b.BaseURL == "" {
		return b, errMissing
	}
	if b.Auth.AccessToken == "" {
		return b, errSignedOut
	}
	return b, nil
}

// toBeeper follows no redirects, which could lead the token elsewhere.
var toBeeper = &http.Client{
	Transport:     &http.Transport{DisableCompression: true, DisableKeepAlives: true},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// ask sends a request to Beeper with its token.
func (b beeper) ask(ctx context.Context, method, path string, h http.Header, body []byte) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimSuffix(b.BaseURL, "/")+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header = h
	req.Header.Set("Authorization", "Bearer "+b.Auth.AccessToken)
	res, err := toBeeper.Do(req)
	if err != nil {
		return nil, errStopped
	}
	if res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden {
		res.Body.Close()
		return nil, errSignedOut
	}
	return res, nil
}

func checkBeeper(ctx context.Context) error {
	b, err := findBeeper()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	res, err := b.ask(ctx, "GET", "/v1/accounts", http.Header{}, nil)
	if err != nil {
		return err
	}
	return res.Body.Close()
}

// mcp passes messages between Claude and the MCP server in a room, for those
// who have its key. It notes in used when that was.
func (o *online) mcp(w http.ResponseWriter, r *http.Request, key string, used *time.Time, to room) {
	given := strings.TrimSpace(r.Header.Get("Authorization"))
	if scheme, rest, ok := strings.Cut(given, " "); ok && strings.EqualFold(scheme, "Bearer") {
		given = strings.TrimSpace(rest)
	}
	if key == "" || subtle.ConstantTimeCompare([]byte(given), []byte(key)) != 1 {
		http.Error(w, "This needs the key.", http.StatusUnauthorized)
		return
	}
	o.mu.Lock()
	*used = time.Now()
	o.mu.Unlock()

	var m message
	switch r.Method {
	case http.MethodGet, http.MethodDelete:
	case http.MethodPost:
		b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4<<20))
		if err == nil {
			m, err = parse(b)
		}
		if err != nil {
			m.fail(w, http.StatusBadRequest, -32600, err.Error())
			return
		}
	default:
		w.Header().Set("Allow", "GET, POST, DELETE")
		http.Error(w, "Only GET, POST and DELETE work here.", http.StatusMethodNotAllowed)
		return
	}
	if m.call {
		allowed := to.allows(m.tool)
		fmt.Printf("%s  Claude: %.60q%s\n", time.Now().Format("Jan 2 15:04"), m.tool, map[bool]string{false: ", refused"}[allowed])
		if !allowed {
			m.refuse(w, to.refuse)
			return
		}
	}

	h := http.Header{}
	for name, v := range r.Header {
		if name == "Accept" || name == "Content-Type" || name == "Last-Event-Id" || strings.HasPrefix(name, "Mcp-") {
			h[name] = v
		}
	}
	res, err := to.ask(r.Context(), r.Method, h, m.body)
	if err != nil {
		text := cmp.Or(to.wrong[err], err.Error())
		if m.call {
			m.refuse(w, text)
		} else {
			m.fail(w, http.StatusBadGateway, -32000, text)
		}
		return
	}
	defer res.Body.Close()
	for name, v := range res.Header {
		if name == "Content-Type" || strings.HasPrefix(name, "Mcp-") {
			w.Header()[name] = v
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(res.StatusCode)
	out := http.NewResponseController(w)
	for buf := make([]byte, 32<<10); ; {
		n, err := res.Body.Read(buf)
		if n > 0 {
			if _, err := w.Write(buf[:n]); err != nil {
				return
			}
			out.Flush() // answers may come in pieces, with long pauses
		}
		if err == io.EOF {
			return
		}
		if err != nil {
			panic(http.ErrAbortHandler) // so that it doesn't look complete
		}
	}
}

// reads tells whether a tool only looks something up, going by the first word
// of its name. Beeper's others are send_message, archive_chat and the like.
func reads(tool string) bool {
	word, _, _ := strings.Cut(tool, "_")
	return slices.Contains([]string{"search", "get", "list", "read", "find", "fetch"}, word)
}

// message is one JSON-RPC message, taken apart and put together again, so that
// what was checked is what gets sent on, however it was written.
type message struct {
	body []byte
	id   json.RawMessage
	call bool // it uses a tool
	tool string
}

func parse(b []byte) (m message, err error) {
	var msg map[string]json.RawMessage
	if json.Unmarshal(b, &msg) != nil || msg == nil {
		return m, errors.New("This isn't a JSON-RPC message.")
	}
	m.id = msg["id"]
	var method string // answers have none
	if raw := msg["method"]; raw != nil && json.Unmarshal(raw, &method) != nil {
		return m, errors.New("The method has to be a text.")
	}
	if m.call = method == "tools/call"; m.call {
		var params map[string]json.RawMessage
		if json.Unmarshal(msg["params"], &params) != nil || json.Unmarshal(params["name"], &m.tool) != nil {
			return m, errors.New("Which tool?")
		}
		if msg["params"], err = json.Marshal(params); err != nil {
			return m, err
		}
	}
	m.body, err = json.Marshal(msg)
	return m, err
}

// refuse answers the use of a tool with a text, which Claude can pass on.
func (m message) refuse(w http.ResponseWriter, text string) {
	m.reply(w, http.StatusOK, "result", map[string]any{
		"content": []any{map[string]string{"type": "text", "text": text}}, "isError": true})
}

func (m message) fail(w http.ResponseWriter, status, code int, text string) {
	m.reply(w, status, "error", map[string]any{"code": code, "message": text})
}

func (m message) reply(w http.ResponseWriter, status int, kind string, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": m.id, kind: v})
}

// visit comes to the door like a stranger would: it looks the name up in the
// public address book, and goes there through the internet.
func visit(ctx context.Context, host, page string) error {
	ips, err := lookup(ctx, host)
	if err != nil {
		return err
	}
	c := &http.Client{Timeout: 20 * time.Second, Transport: &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, network, _ string) (conn net.Conn, err error) {
			for _, ip := range ips {
				conn, err = (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, netip.AddrPortFrom(ip, 443).String())
				if err == nil {
					break
				}
			}
			return conn, err
		},
	}}
	req, err := http.NewRequestWithContext(ctx, "GET", "https://"+host+page, nil)
	if err != nil {
		return err
	}
	res, err := c.Do(req)
	if err != nil {
		return err
	}
	res.Body.Close()
	if res.StatusCode != http.StatusNoContent {
		return fmt.Errorf("something else answers there (%s)", res.Status)
	}
	return nil
}

// lookup asks well-known servers, because the ones this machine uses may know
// the name from the inside. Without those, it's better than nothing.
func lookup(ctx context.Context, host string) (ips []netip.Addr, err error) {
	for _, server := range []string{"1.1.1.1:53", "8.8.8.8:53", ""} {
		r := &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, addr string) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, network, cmp.Or(server, addr))
		}}
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		ips, err = r.LookupNetIP(ctx, "ip", host)
		cancel()
		ips = slices.DeleteFunc(ips, inside)
		if len(ips) > 0 {
			slices.SortFunc(ips, func(a, b netip.Addr) int { return a.BitLen() - b.BitLen() }) // IPv4 is more likely to work
			return ips, nil
		}
	}
	if err == nil {
		err = errors.New("the address isn't known on the internet yet")
	}
	return nil, err
}

// inside tells whether an address only works in a Tailscale network.
func inside(ip netip.Addr) bool {
	return netip.MustParsePrefix("100.64.0.0/10").Contains(ip.Unmap()) || netip.MustParsePrefix("fd7a:115c:a1e0::/48").Contains(ip)
}
