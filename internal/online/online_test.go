package online

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"phoned/internal/config"
)

type m = map[string]any

const host = "phoned.example.ts.net"

// The door is the only thing the internet can ever get to, whatever ports
// phoned and its apps use.
func TestLayout(t *testing.T) {
	const door = "127.0.0.1:4444"
	for _, c := range []struct {
		at   config.Listening
		home string
	}{
		{config.Listening{Host: "127.0.0.1", Port: 8689, Apps: [2]int{8700, 8799}}, "https://" + host + ":8689/"},
		{config.Listening{Host: "::1", Port: 9000, Apps: [2]int{1, 60000}}, "https://" + host + ":9000/"},
		{config.Listening{Host: "192.168.1.5", Port: 443, Apps: [2]int{400, 500}}, "https://" + host + ":8689/"},
		{config.Listening{Host: "127.0.0.1", Port: 80, Apps: [2]int{443, 443}}, "https://" + host + ":8689/"},
	} {
		for _, public := range []bool{false, true} {
			plan, home := layout(host, c.at, door, public)
			if home != c.home {
				t.Errorf("%+v: home is %s", c.at, home)
			}
			web := plan["Web"].(m)
			for at, handlers := range web {
				to := fmt.Sprint(handlers)
				if (at == host+":443") != strings.Contains(to, "http://"+door+"]") {
					t.Errorf("%+v: %s leads to %s", c.at, at, to)
				}
			}
			if to := fmt.Sprint(web[strings.TrimSuffix(strings.TrimPrefix(home, "https://"), "/")]); !strings.Contains(to, "http://"+net.JoinHostPort(c.at.Host, fmt.Sprint(c.at.Port))+"]") {
				t.Errorf("%+v: home leads to %s", c.at, to)
			}
			if len(web) > 203 {
				t.Errorf("%+v: %d addresses", c.at, len(web))
			}
			want := "map[" + host + ":443:true]"
			if !public {
				want = "<nil>"
			}
			if got := fmt.Sprint(plan["AllowFunnel"]); got != want {
				t.Errorf("%+v, public %v: the internet gets %s", c.at, public, got)
			}
		}
	}
}

// door opens the door to a stand-in for Beeper, whose answers are what it got.
func door(t *testing.T) (o *online, url string, sign func(token string)) {
	dir := t.TempDir()
	t.Setenv("BEEPER_CLI_CONFIG_DIR", dir)
	os.Mkdir(filepath.Join(dir, "targets"), 0o700)
	beeper := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret" {
			http.Error(w, "who are you?", http.StatusUnauthorized)
			return
		}
		b, _ := io.ReadAll(r.Body)
		w.Header().Set("Mcp-Session-Id", "7")
		w.Header().Set("Set-Cookie", "a=b")
		json.NewEncoder(w).Encode(m{"got": string(b), "path": r.Method + " " + r.URL.Path, "headers": r.Header})
	}))
	t.Cleanup(beeper.Close)
	sign = func(token string) {
		b, _ := json.Marshal(m{"baseURL": beeper.URL, "auth": m{"accessToken": token}})
		if err := os.WriteFile(filepath.Join(dir, "targets", "server.json"), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	o, err := newOnline(filepath.Join(dir, "online.json"), nil)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(o.answer))
	t.Cleanup(srv.Close)
	return o, srv.URL, sign
}

// calls is a stand-in for Ringback, on the socket that phoned gives it. It
// answers the same way.
func calls(t *testing.T) (install, stop func()) {
	dir, err := os.MkdirTemp("", "on") // short: socket paths have a limit
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	t.Setenv("PHONED_DIR", dir)
	if err := config.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", config.SockFile("ringback"))
	if err != nil {
		t.Fatal(err)
	}
	states := []m{{"user": ""}, {"user": "me", "key": false}, {"user": "me", "key": true}, {"user": "me"}} // what those who look find
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/state" {
			json.NewEncoder(w).Encode(states[0])
			if len(states) > 1 {
				states = states[1:]
			}
			return
		}
		b, _ := io.ReadAll(r.Body)
		json.NewEncoder(w).Encode(m{"rang": string(b), "path": r.Method + " " + r.URL.Path, "headers": r.Header})
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return func() {
		os.MkdirAll(config.AppDir("ringback"), 0o700)
		os.WriteFile(config.InstallMark("ringback"), []byte("1\n"), 0o600)
	}, func() { srv.Close() }
}

// Calls have an address, a key and a switch of their own.
func TestDoorForCalls(t *testing.T) {
	o, url, sign := door(t)
	sign("secret")
	install, stop := calls(t)
	const call = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"call_start","arguments":{"opening_line":"hi"}}}`
	if err := o.change(func(s *settings) { s.Claude, s.Send = true, true }); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := send(t, "POST", url+"/calls", call, "Authorization", "Bearer "+o.set.Key); code != 404 {
		t.Errorf("open before the owner said so: %d", code)
	}
	if err := o.change(func(s *settings) { s.Calls = true }); err != nil {
		t.Fatal(err)
	}
	chats, key := "Bearer "+o.set.Key, "Bearer "+o.set.CallsKey
	if len(o.set.CallsKey) < 26 || chats == key {
		t.Fatalf("the keys are %q and %q", chats, key)
	}
	for _, c := range []struct {
		path, key string
		code      int
	}{{"/calls", "", 401}, {"/calls", chats, 401}, {"/mcp", key, 401}, {"/calls", key, 200}, {"/mcp", chats, 200}, {"/calls/state", key, 404}, {"/state", key, 404}} {
		if code, _, _ := send(t, "POST", url+c.path, call, "Authorization", c.key); code != c.code {
			t.Errorf("%s with %q: %d", c.path, c.key, code)
		}
	}
	if o.called.IsZero() || o.used.IsZero() {
		t.Error("nobody noticed the visits")
	}

	ring := func() string {
		_, body, _ := send(t, "POST", url+"/calls", call, "Authorization", key, "Accept", "text/event-stream", "Cookie", "a=b")
		return body
	}
	if s := ring(); !strings.Contains(s, "isn't installed") || !strings.Contains(s, `"isError":true`) {
		t.Errorf("without Ringback: %s", s)
	}
	if err := checkRingback(t.Context()); err != errMissing {
		t.Errorf("without Ringback: %v", err)
	}
	install()
	s := ring()
	for _, want := range []string{`"path":"POST /mcp"`, "call_start", "opening_line", `"Accept":["text/event-stream"]`} {
		if !strings.Contains(s, want) {
			t.Errorf("Ringback got %s, without %s", s, want)
		}
	}
	for _, secret := range []string{"Bearer", "Cookie", o.set.CallsKey} {
		if strings.Contains(s, secret) {
			t.Errorf("Ringback got %q: %s", secret, s)
		}
	}
	if err := checkRingback(t.Context()); err != errSignedOut {
		t.Errorf("before signing in: %v", err)
	}
	if err := checkRingback(t.Context()); err != errNoKey {
		t.Errorf("without a key for Gemini: %v", err)
	}
	for _, which := range []string{"ready", "an older one"} {
		if err := checkRingback(t.Context()); err != nil {
			t.Errorf("%s: %v", which, err)
		}
	}
	stop()
	if s := ring(); !strings.Contains(s, "isn't running") {
		t.Errorf("without a running Ringback: %s", s)
	}
	if err := o.change(func(s *settings) { s.Calls = false }); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := send(t, "POST", url+"/calls", call, "Authorization", key); code != 404 {
		t.Errorf("still open: %d", code)
	}
}

func send(t *testing.T, method, url, body string, headers ...string) (int, string, http.Header) {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	res, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b), res.Header
}

func TestDoor(t *testing.T) {
	o, url, sign := door(t)
	sign("secret")
	const list = `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
	if code, _, _ := send(t, "POST", url+"/mcp", list); code != 404 {
		t.Errorf("open before the owner said so: %d", code)
	}
	turn := func(fn func(*settings)) string {
		if err := o.change(fn); err != nil {
			t.Fatal(err)
		}
		return o.set.Key
	}
	key := turn(func(s *settings) { s.Claude = true })
	if len(key) < 26 {
		t.Fatalf("the key is %q", key)
	}

	for _, c := range []struct {
		given string
		code  int
	}{
		{"", 401}, {"Bearer", 401}, {"Bearer ", 401}, {"Bearer secret", 401}, {"Bearer " + key + "x", 401}, {"Basic " + key, 401},
		{"Bearer " + key, 200}, {"bearer  " + key, 200}, {key, 200},
	} {
		if code, _, _ := send(t, "POST", url+"/mcp", list, "Authorization", c.given); code != c.code {
			t.Errorf("Authorization %q: %d", c.given, code)
		}
	}

	auth := []string{"Authorization", "Bearer " + key}
	_, body, h := send(t, "POST", url+"/mcp", list, append(auth, "Mcp-Protocol-Version", "2025-11-25", "Cookie", "c=d", "Tailscale-User-Login", "me", "X-Forwarded-For", "1.2.3.4")...)
	for _, want := range []string{`"path":"POST /v0/mcp"`, `tools/list`, `"Mcp-Protocol-Version":["2025-11-25"]`, `"Authorization":["Bearer secret"]`} {
		if !strings.Contains(body, want) {
			t.Errorf("no %s in what Beeper got: %s", want, body)
		}
	}
	if strings.Contains(body, "Cookie") || strings.Contains(body, "Tailscale") || strings.Contains(body, "Forwarded") || strings.Contains(body, key) {
		t.Errorf("Beeper got too much: %s", body)
	}
	if h.Get("Mcp-Session-Id") != "7" || h.Get("Set-Cookie") != "" {
		t.Errorf("Claude got %v", h)
	}

	use := func(tool string) string {
		_, body, _ := send(t, "POST", url+"/mcp", `{"jsonrpc":"2.0","id":"a","method":"tools/call","params":{"name":"`+tool+`","arguments":{"n":12345678901234567890}}}`, auth...)
		return body
	}
	for _, tool := range []string{"search", "search_chats", "get_accounts", "list_messages"} {
		if got := use(tool); !strings.Contains(got, `12345678901234567890`) {
			t.Errorf("%s: %s", tool, got)
		}
	}
	others := []string{"send_message", "archive_chat", "set_chat_reminder", "clear_chat_reminder", "focus_app", "Search", "searching", "", "delete_get"}
	for _, tool := range others {
		if got := use(tool); !strings.Contains(got, "Nothing was done") || !strings.Contains(got, `"id":"a"`) || !strings.Contains(got, `"isError":true`) {
			t.Errorf("%s: %s", tool, got)
		}
	}
	turn(func(s *settings) { s.Send = true })
	for _, tool := range others {
		if got := use(tool); !strings.Contains(got, `"path":"POST /v0/mcp"`) {
			t.Errorf("%s, once it's allowed: %s", tool, got)
		}
	}
	turn(func(s *settings) { s.Send = false })

	// What is checked has to be what is sent on.
	for body, code := range map[string]int{
		`[{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"send_message"}}]`: 400,
		`{"method":["tools/call"],"params":{"name":"send_message"}}`:                        400,
		`{"method":"tools/call","params":{"name":{"a":"send_message"}}}`:                    400,
		`{"method":"tools/call","params":[]}`:                                               400,
		`{"method":"tools/call"}`:                                                           400,
		`null`:                                                                              400,
		`{"a":`:                                                                             400,
		``:                                                                                  400,
		`{"id":1,"id":2,"method":"ping","method":"tools/call","params":{"name":"search","name":"send_message"}}`: 200,
	} {
		got, answer, _ := send(t, "POST", url+"/mcp", body, auth...)
		if got != code || strings.Contains(answer, "/v0/mcp") {
			t.Errorf("%s: %d %s", body, got, answer)
		}
	}
	twoFaced := `{"id":1,"method":"tools/call","method":"ping","params":{"name":"send_message"}}`
	if _, got, _ := send(t, "POST", url+"/mcp", twoFaced, auth...); !strings.Contains(got, "ping") || strings.Contains(got, "tools/call") {
		t.Errorf("Beeper got a message that reads differently from what was checked: %s", got)
	}
	if code, _, _ := send(t, "PUT", url+"/mcp", list, auth...); code != 405 {
		t.Errorf("PUT: %d", code)
	}
	if code, _, _ := send(t, "POST", url+"/mcp", `{"a":"`+strings.Repeat("a", 5<<20)+`"}`, auth...); code != 400 {
		t.Errorf("a giant message: %d", code)
	}

	for _, c := range []struct {
		change func()
		says   string
	}{
		{func() { sign("old") }, "isn't signed in"},
		{func() { sign("") }, "isn't signed in"},
		{func() { os.Setenv("BEEPER_CLI_CONFIG_DIR", t.TempDir()) }, "isn't installed"},
	} {
		c.change()
		if got := use("search_chats"); !strings.Contains(got, c.says) || !strings.Contains(got, `"isError":true`) {
			t.Errorf("want %q: %s", c.says, got)
		}
		if code, got, _ := send(t, "POST", url+"/mcp", list, auth...); code != 502 || !strings.Contains(got, c.says) {
			t.Errorf("want %q: %d %s", c.says, code, got)
		}
	}

	if again := turn(func(s *settings) { s.Key = "" }); again == key || len(again) < 26 {
		t.Errorf("the new key is %q", again)
	}
	if code, _, _ := send(t, "POST", url+"/mcp", list, auth...); code != 401 {
		t.Errorf("the old key still works: %d", code)
	}
	turn(func(s *settings) { s.Claude = false })
	if code, _, _ := send(t, "POST", url+"/mcp", list, "Authorization", "Bearer "+o.set.Key); code != 404 {
		t.Errorf("still open: %d", code)
	}
	kept, err := newOnline(o.file, nil)
	if err != nil || kept.set != o.set {
		t.Errorf("after a restart: %+v, %v", kept.set, err)
	}
}

func TestDoorForOthers(t *testing.T) {
	o, url, _ := door(t)
	o.home = "https://" + host + ":8689/"
	for _, path := range []string{"/", "/mcp/", "/mcp", "/state", "/page.js", "/v1/accounts", "/v0/mcp", "/api/status", "//mcp", "/.well-known/oauth-protected-resource"} {
		if code, _, _ := send(t, "GET", url+path, ""); code != 404 {
			t.Errorf("%s: %d", path, code)
		}
	}
	if code, _, h := send(t, "GET", url+"/", "", "Tailscale-User-Login", "me@example.com"); code != 302 || h.Get("Location") != o.home {
		t.Errorf("the owner gets %d %v", code, h)
	}
	if code, _, _ := send(t, "GET", url+o.knock, ""); code != 204 {
		t.Errorf("our own visitor gets %d", code)
	}
}

// Long answers come in pieces, and one that breaks off must not look complete.
func TestDoorStreams(t *testing.T) {
	o, url, _ := door(t)
	next := make(chan bool)
	beeper := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for i := 0; ; i++ {
			fmt.Fprintf(w, "data: %d\n\n", i)
			w.(http.Flusher).Flush()
			if !<-next {
				panic(http.ErrAbortHandler)
			}
		}
	}))
	defer beeper.Close()
	defer close(next)
	os.WriteFile(filepath.Join(os.Getenv("BEEPER_CLI_CONFIG_DIR"), "targets", "server.json"), fmt.Appendf(nil, `{"baseURL": %q, "auth": {"accessToken": "a"}}`, beeper.URL), 0o600)
	o.change(func(s *settings) { s.Claude = true })
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", url+"/mcp", nil)
	req.Header.Set("Authorization", o.set.Key)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	buf := make([]byte, 100)
	for i := range 3 {
		if n, err := res.Body.Read(buf); err != nil || string(buf[:n]) != fmt.Sprintf("data: %d\n\n", i) {
			t.Fatalf("piece %d: %q, %v", i, buf[:n], err)
		}
		next <- i < 2
	}
	if _, err := io.ReadAll(res.Body); err == nil {
		t.Error("it looks complete")
	}
}

// daemon plays Tailscale's program, as far as Online talks to it.
type daemon struct {
	mu    sync.Mutex
	state string
	link  string
	caps  m
	cert  bool
	prefs m
	serve m // what is published
	news  chan bool
}

func (d *daemon) set(fn func()) {
	d.mu.Lock()
	fn()
	d.mu.Unlock()
	d.news <- true
}

func (d *daemon) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/localapi/v0/")
	if path == "watch-ipn-bus" {
		fmt.Fprintln(w, `{"SessionID": "s"}`)
		for {
			w.(http.Flusher).Flush()
			select {
			case <-d.news:
				fmt.Fprintln(w, `{"SelfChange": {}}`)
			case <-r.Context().Done():
				return
			}
		}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	var out any = m{}
	switch r.Method + " " + path {
	case "GET status":
		out = m{"BackendState": d.state, "AuthURL": d.link, "Self": m{"UserID": 5, "DNSName": host + ".", "CapMap": d.caps},
			"User": m{"5": m{"LoginName": "me@example.com"}, "6": m{"LoginName": "you@example.com"}}}
	case "GET prefs":
		out = d.prefs
	case "POST start":
		var ask struct{ UpdatePrefs m }
		json.NewDecoder(r.Body).Decode(&ask)
		d.prefs = ask.UpdatePrefs
	case "POST login-interactive":
		d.link = "https://login.example.com/a/1"
	case "POST logout":
		d.state, d.link, d.serve = "NeedsLogin", "", nil
	case "POST query-feature":
		out = m{"Text": "Please", "URL": "https://login.example.com/f/" + r.FormValue("feature")}
	case "POST serve-config":
		var ask struct{ Foreground map[string]m }
		json.NewDecoder(r.Body).Decode(&ask)
		d.serve = ask.Foreground["s"]
	case "GET cert-status/" + host:
		out = m{"Valid": d.cert}
	default:
		http.Error(w, `{"error": "unexpected"}`, http.StatusBadRequest)
		return
	}
	json.NewEncoder(w).Encode(out)
}

// From installing the app to Claude's first visit, and back.
func TestSetup(t *testing.T) {
	t.Setenv("PHONED_DIR", t.TempDir())
	t.Setenv("BEEPER_CLI_CONFIG_DIR", t.TempDir())
	os.WriteFile(config.TokenFile(), []byte("token\n"), 0o600)
	config.WriteJSON(config.ListenFile(), config.Listening{Host: "127.0.0.1", Port: 9000, Apps: [2]int{9001, 9002}})
	dir, err := os.MkdirTemp("", "on") // short: socket paths have a limit
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	d := &daemon{state: "NeedsLogin", prefs: m{"WantRunning": false, "LoggedOut": true, "NoSNAT": true}, news: make(chan bool)}
	ln, err := net.Listen("unix", dir+"/ts.sock")
	if err != nil {
		t.Fatal(err)
	}
	go http.Serve(ln, d)
	defer ln.Close()

	o, err := newOnline(dir+"/online.json", newTailscale(dir+"/ts.sock"))
	if err != nil {
		t.Fatal(err)
	}
	o.door = "127.0.0.1:4444"
	outside := errors.New("nobody there")
	var visits sync.Mutex
	o.visit = func(_ context.Context, h, page string) error {
		visits.Lock()
		defer visits.Unlock()
		if h != host || page != o.knock {
			t.Errorf("a visit to %s%s", h, page)
		}
		return outside
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go o.follow(ctx)
	page := httptest.NewServer(http.HandlerFunc(o.page))
	defer page.Close()

	ask := func(method, path, body string) (v view) {
		t.Helper()
		code, b, _ := send(t, method, page.URL+path, body)
		if err := json.Unmarshal([]byte(b), &v); err != nil || code != 200 {
			t.Fatalf("%s %s: %d %s", method, path, code, b)
		}
		return v
	}
	until := func(what string, ok func(view) bool) view {
		t.Helper()
		for end := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			v := ask("GET", "/state", "")
			if ok(v) {
				return v
			}
			if time.Now().After(end) {
				t.Fatalf("no %s: %+v", what, v)
			}
		}
	}
	published := func() string {
		d.mu.Lock()
		defer d.mu.Unlock()
		b, _ := json.Marshal(d.serve)
		return string(b)
	}
	const home, public = `"` + host + `:9000":{"Handlers":{"/":{"Proxy":"http://127.0.0.1:9000"}}}`, `"AllowFunnel":{"` + host + `:443":true}`

	until("link to sign in", func(v view) bool { return v.State == "signin" && v.URL == "https://login.example.com/a/1" })
	if d.prefs["Hostname"] != "phoned" || d.prefs["WantRunning"] != true || d.prefs["NoSNAT"] != true {
		t.Errorf("preferences: %v", d.prefs)
	}
	if s := published(); s != "null" {
		t.Errorf("published before signing in: %s", s)
	}

	d.set(func() { d.state, d.link = "Running", "" })
	v := until("question about https", func(v view) bool { return v.Home.Ask != nil })
	if v.State != "on" || v.Account != "me@example.com" || v.Name != "phoned" || v.Home.Ask.URL != "https://login.example.com/f/serve" || v.Home.Link != "" {
		t.Errorf("signed in: %+v", v)
	}

	d.set(func() { d.caps = m{"https": nil} })
	until("wait for the certificate", func(v view) bool { return v.Home.Ask == nil && v.Home.Link == "" })
	if s := published(); !strings.Contains(s, home) || strings.Contains(s, "AllowFunnel") {
		t.Errorf("published: %s", s)
	}
	d.set(func() { d.cert = true })
	until("link home", func(v view) bool {
		return v.Home.Link == "https://"+host+":9000/#t=token" && strings.HasPrefix(v.Home.QR, "data:image/png;base64,")
	})

	v = ask("POST", "/set", `{"claude": true}`)
	key := v.Claude.Key
	if !v.Claude.Claude || v.Claude.Send || len(key) < 26 || v.Claude.Ask == nil || v.Claude.Ask.URL != "https://login.example.com/f/funnel" || v.Claude.URL != "" {
		t.Errorf("Claude, before the internet is allowed: %+v", v.Claude)
	}
	if s := published(); strings.Contains(s, "AllowFunnel") {
		t.Errorf("open to the internet too early: %s", s)
	}
	d.set(func() { d.caps = m{"https": nil, "funnel": nil} })
	v = until("answer from outside", func(v view) bool { return v.Claude.Note != "" })
	if v.Claude.Ready || v.Claude.Note != "nobody there" || v.Claude.URL != "https://"+host+"/mcp" || v.Claude.Beeper == "ok" {
		t.Errorf("Claude, while nobody gets through: %+v", v.Claude)
	}
	if s := published(); !strings.Contains(s, public) || !strings.Contains(s, home) || !strings.Contains(s, `"`+host+`:443":{"Handlers":{"/":{"Proxy":"http://127.0.0.1:4444"}}}`) {
		t.Errorf("published: %s", s)
	}
	visits.Lock()
	outside = nil
	visits.Unlock()
	o.do(ctx, func(context.Context) error { o.errands["visit"].done = time.Time{}; return nil }) // as if time had passed
	until("way in", func(v view) bool { return v.Claude.Ready && v.Claude.Beeper == "missing" })

	if v = ask("POST", "/set", `{"send": true}`); !v.Claude.Send || !v.Claude.Claude || v.Claude.Key != key {
		t.Errorf("allowed to send: %+v", v.Claude)
	}
	if v = ask("POST", "/set", `{"newKey": true}`); v.Claude.Key == key || len(v.Claude.Key) < 26 {
		t.Errorf("a new key: %+v", v.Claude)
	}
	key = v.Claude.Key
	if v = ask("POST", "/set", `{"claude": false}`); v.Claude.Claude || v.Claude.Key != key || v.Claude.URL != "" || v.Home.Link == "" {
		t.Errorf("disconnected: %+v", v)
	}
	if s := published(); strings.Contains(s, "AllowFunnel") || !strings.Contains(s, home) {
		t.Errorf("published after that: %s", s)
	}

	// Calls open the same door, without the chats.
	v = ask("POST", "/set", `{"calls": true}`)
	if v.Claude.Claude || v.Claude.URL != "" || !v.Claude.Calls || v.Claude.CallsURL != "https://"+host+"/calls" || len(v.Claude.CallsKey) < 26 || v.Claude.CallsKey == key {
		t.Errorf("calls: %+v", v.Claude)
	}
	if s := published(); !strings.Contains(s, public) {
		t.Errorf("published for calls: %s", s)
	}
	until("look at Ringback", func(v view) bool { return v.Claude.Ringback == "missing" })
	callsKey := v.Claude.CallsKey
	if v = ask("POST", "/set", `{"newCallsKey": true}`); v.Claude.CallsKey == callsKey || len(v.Claude.CallsKey) < 26 || v.Claude.Key != key {
		t.Errorf("a new key for calls: %+v", v.Claude)
	}
	if v = ask("POST", "/set", `{"calls": false}`); v.Claude.Calls || v.Claude.CallsURL != "" {
		t.Errorf("no more calls: %+v", v.Claude)
	}
	if s := published(); strings.Contains(s, "AllowFunnel") {
		t.Errorf("published after calls: %s", s)
	}

	if v = ask("POST", "/set", `{"signOut": true}`); v.State != "signin" || v.Home.Link != "" {
		t.Errorf("signed out: %+v", v)
	}
	d.set(func() { d.state = "Running" })
	until("way back", func(v view) bool { return v.Home.Link != "" })
	if s := published(); !strings.Contains(s, home) {
		t.Errorf("published after signing in again: %s", s)
	}

	if code, b, h := send(t, "GET", page.URL+"/", ""); code != 200 || !strings.Contains(b, "<title>Online</title>") || !strings.HasPrefix(h.Get("Content-Security-Policy"), "default-src 'self'") {
		t.Errorf("the page: %d %s %v", code, b, h)
	}
	if code, _, _ := send(t, "POST", page.URL+"/set", "{"); code != 400 {
		t.Errorf("nonsense: %d", code)
	}
}

// If Tailscale's program ends, the app does too, with the reason. phoned then
// starts both again.
func TestDaemonEnds(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "tailscaled")
	os.WriteFile(bin, []byte("#!/bin/sh\necho no room left; exit 3\n"), 0o700)
	err := newTailscale(filepath.Join(dir, "s")).run(t.Context(), bin, dir)
	if err == nil || !strings.Contains(err.Error(), "no room left") || !strings.Contains(err.Error(), "exit status 3") {
		t.Errorf("got %v", err)
	}
	os.WriteFile(bin, []byte("#!/bin/sh\nexec sleep 60\n"), 0o700)
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	began := time.Now()
	if err := newTailscale(filepath.Join(dir, "s")).run(ctx, bin, dir); err != nil || time.Since(began) > 2*time.Second {
		t.Errorf("when asked to stop: %v, after %s", err, time.Since(began))
	}
}

func TestTail(t *testing.T) {
	var out tail
	for i := range 1000 {
		fmt.Fprintf(&out, "line %d\n", i)
	}
	if s := string(out); len(s) != 3000 || !strings.HasSuffix(s, "line 998\nline 999\n") {
		t.Errorf("%d bytes, %q", len(s), s[max(0, len(s)-40):])
	}
}
