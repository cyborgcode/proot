// Package online is the store app Online. It makes phoned reachable from
// anywhere, through a private Tailscale network that it joins as a machine of
// its own. There are two ways in, on ports of their own:
//
//   - phoned itself, at the same port numbers as at home but with https. Only
//     the owner's own devices get there, the ones signed in to that network.
//   - The door, on port 443. When the owner says so, the whole internet can
//     knock on it, because that's where Claude comes from. It leads to the
//     MCP servers of Beeper and of Ringback, each with a key and a switch of
//     its own, and to nothing else.
//
// Both exist only as long as this program runs.
package online

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	qrcode "github.com/skip2/go-qrcode"

	"phoned/internal/config"
)

const (
	// The name ends up in public lists of certificates, so it says nothing
	// about whose machine this is.
	hostname = "phoned"

	machines = "https://login.tailscale.com/admin/machines"
)

// Main runs the app, in the environment that phoned gives to its apps.
func Main() int {
	dir, sock := os.Getenv("APP_DIR"), os.Getenv("APP_SOCK")
	if dir == "" || sock == "" {
		fmt.Fprintln(os.Stderr, "This is what the app Online runs. Get it from phoned's store.")
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	if err := serve(ctx, dir, sock); err != nil {
		fmt.Fprintln(os.Stderr, "\nOnline stopped:", err)
		return 1
	}
	return 0
}

func serve(ctx context.Context, dir, sock string) error {
	state := filepath.Join(dir, "state")
	if err := os.MkdirAll(state, 0o700); err != nil {
		return err
	}
	o, err := newOnline(filepath.Join(state, "online.json"), newTailscale(filepath.Join(dir, "ts.sock")))
	if err != nil {
		return err
	}
	// Other programs on this machine can reach the door too, which gives them
	// nothing they couldn't have from outside.
	door, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	o.door = door.Addr().String()
	os.Remove(sock)
	page, err := net.Listen("unix", sock)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithCancel(ctx)
	ended := make(chan error, 1)
	fail := make(chan error, 3)
	go func() { ended <- o.ts.run(ctx, filepath.Join(dir, "bin", "tailscaled"), state) }()
	quiet := log.New(io.Discard, "", 0)
	for ln, handler := range map[net.Listener]http.HandlerFunc{door: o.answer, page: o.page} {
		srv := &http.Server{Handler: handler, ReadHeaderTimeout: 20 * time.Second, ErrorLog: quiet}
		go func() { fail <- srv.Serve(ln) }()
	}
	go func() { fail <- o.follow(ctx) }()

	select {
	case err = <-ended:
		cancel()
		return err
	case err = <-fail:
	case <-ctx.Done():
		err = nil
	}
	cancel()
	<-ended
	return err
}

// settings are what the owner chose on the page.
type settings struct {
	Claude bool   `json:"claude"` // the door is open for the chats
	Send   bool   `json:"send"`   // Claude may do more than read
	Key    string `json:"key,omitempty"`

	Calls    bool   `json:"calls"` // the door is open for calls to the owner
	CallsKey string `json:"callsKey,omitempty"`
}

// view is what the page shows.
type view struct {
	State   string     `json:"state"`             // starting, signin, approve or on
	Note    string     `json:"note,omitempty"`    // what Tailscale isn't happy about
	URL     string     `json:"url,omitempty"`     // where to sign in, or approve
	Account string     `json:"account,omitempty"` // whose network this is
	Name    string     `json:"name,omitempty"`    // this machine's, in that network
	Expires *time.Time `json:"expires,omitempty"` // when the sign-in ends

	Home struct {
		Ask  *consent `json:"ask,omitempty"`
		Link string   `json:"link,omitempty"` // set as soon as it works
		QR   string   `json:"qr,omitempty"`
		Note string   `json:"note,omitempty"`
	} `json:"home"`

	Claude struct {
		settings
		Ask    *consent   `json:"ask,omitempty"`
		URL    string     `json:"url,omitempty"`
		Ready  bool       `json:"ready"` // a visit from the internet got through
		Note   string     `json:"note,omitempty"`
		Beeper string     `json:"beeper,omitempty"` // what's wrong with it, or "ok"
		Used   *time.Time `json:"used,omitempty"`

		CallsURL string     `json:"callsUrl,omitempty"`
		Ringback string     `json:"ringback,omitempty"` // like Beeper
		Called   *time.Time `json:"called,omitempty"`
	} `json:"claude"`
}

type online struct {
	ts     *tailscale
	file   string // where the settings are kept
	server string // a login server other than Tailscale's
	door   string // our own address that port 443 leads to
	knock  string // the page there that only our own visitor knows
	visit  func(ctx context.Context, host, page string) error
	todo   chan func(context.Context)

	// These belong to follow, which does one thing at a time.
	session   string
	published string
	since     time.Time // when that was
	asked     time.Time // when we last wanted a link to sign in
	consents  map[string]*consent
	errands   map[string]*errand
	said      map[string]string
	link      string
	code      string // the link as a QR code

	mu   sync.Mutex
	set  settings
	view view
	home string    // where the owner's own devices find phoned
	seen time.Time // when somebody last looked at the page
	used time.Time // when Claude last came by for the chats

	called time.Time // and for calls
}

func newOnline(file string, ts *tailscale) (*online, error) {
	o := &online{ts: ts, file: file, server: os.Getenv("ONLINE_LOGIN_SERVER"), knock: "/" + rand.Text(), visit: visit,
		todo: make(chan func(context.Context)), consents: map[string]*consent{}, errands: map[string]*errand{}, said: map[string]string{}}
	o.view.State = "starting"
	b, err := os.ReadFile(file)
	if err == nil {
		err = json.Unmarshal(b, &o.set)
	}
	if errors.Is(err, os.ErrNotExist) {
		err = nil
	}
	return o, err
}

// follow keeps everything in line with what Tailscale says and what the owner
// wants, until ctx ends.
func (o *online) follow(ctx context.Context) error {
	minute := time.NewTicker(time.Minute)
	defer minute.Stop()
	for started := time.Now(); ; {
		session, news, err := o.ts.watch(ctx)
		switch {
		case ctx.Err() != nil:
			return nil
		case err != nil && time.Since(started) > time.Minute:
			return err
		case err != nil: // it takes a moment to start
			time.Sleep(100 * time.Millisecond)
			continue
		}
		o.session, o.published = session, ""
		o.look(ctx)
		for open := true; open; {
			select {
			case <-ctx.Done():
				return nil
			case fn := <-o.todo:
				fn(ctx)
			case <-minute.C:
				o.look(ctx)
			case _, open = <-news:
				o.look(ctx)
			}
		}
		started = time.Now()
	}
}

// do has follow run fn and look again. fn may be nil.
func (o *online) do(ctx context.Context, fn func(context.Context) error) error {
	done := make(chan error, 1)
	task := func(ctx context.Context) {
		var err error
		if fn != nil {
			err = fn(ctx)
		}
		o.look(ctx)
		done <- err
	}
	select {
	case o.todo <- task:
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// errand is work that takes a while.
type errand struct {
	about   string
	running bool
	done    time.Time
	err     error
}

// errand has fn done in the background, again when the last result is older
// than every, or than a tenth of it after a failure. It returns that result,
// if there is one that is about the same thing.
func (o *online) errand(ctx context.Context, name, about string, every time.Duration, fn func(context.Context) error) (done bool, err error) {
	e := o.errands[name]
	if e == nil || e.about != about {
		e = &errand{about: about}
		o.errands[name] = e
	}
	if e.err != nil {
		every /= 10
	}
	if !e.running && time.Since(e.done) > every {
		e.running = true
		free := context.WithoutCancel(ctx) // look has less time than this may take
		go func() {
			ctx, cancel := context.WithTimeout(free, 3*time.Minute)
			defer cancel()
			err := fn(ctx)
			o.do(free, func(context.Context) error {
				e.running, e.done, e.err = false, time.Now(), err
				return nil
			})
		}()
	}
	return !e.done.IsZero(), e.err
}

// say prints a line for the app's log, unless it's what was said last.
func (o *online) say(about, line string) {
	if o.said[about] != line {
		o.said[about] = line
		fmt.Println(line)
	}
}

func (o *online) look(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	v, home := o.survey(ctx)
	o.mu.Lock()
	defer o.mu.Unlock()
	o.view, o.home = v, home
}

func (o *online) survey(ctx context.Context) (v view, home string) {
	o.mu.Lock()
	watched := time.Since(o.seen) < 20*time.Second
	v.Claude.settings = o.set
	if used := o.used; !used.IsZero() {
		v.Claude.Used = &used
	}
	if called := o.called; !called.IsZero() {
		v.Claude.Called = &called
	}
	o.mu.Unlock()

	v.State = "starting"
	st, err := o.ts.status(ctx)
	if err != nil {
		v.Note = err.Error()
		return v, ""
	}
	v.Note = strings.Join(st.Health, " ")
	if st.BackendState != "Running" {
		o.published = "" // Tailscale forgets it together with the account
	}
	switch st.BackendState {
	case "Running":
	case "NeedsLogin", "NoState", "Stopped":
		if st.BackendState == "NeedsLogin" {
			v.State, v.URL = "signin", st.AuthURL
			o.say("account", "Not signed in to Tailscale. This app's page has the link.")
		}
		if st.AuthURL == "" && watched && time.Since(o.asked) > 5*time.Second {
			o.asked = time.Now()
			if err := o.ts.signIn(ctx, st.BackendState, o.server); err != nil {
				v.Note = err.Error()
			}
		}
		return v, ""
	case "NeedsMachineAuth":
		v.State, v.URL = "approve", machines
		return v, ""
	default:
		return v, ""
	}

	host := strings.TrimSuffix(st.Self.DNSName, ".")
	v.State, v.Expires, v.Account = "on", st.Self.KeyExpiry, st.User[st.Self.UserID.String()].LoginName
	v.Name, _, _ = strings.Cut(host, ".")
	o.say("account", "Signed in to Tailscale as "+v.Account+".")

	https := st.can("https") && host != ""
	public := https && st.can("funnel") && (v.Claude.Claude || v.Claude.Calls)
	at := listening()
	var plan any = struct{}{}
	if https {
		plan, home = layout(host, at, o.door, public)
	}
	if err := o.publish(ctx, plan); err != nil {
		v.Home.Note, v.Claude.Note = err.Error(), err.Error()
		return v, home
	}

	// Tailscale gets the certificate by itself, but doesn't hurry to try again
	// when that fails.
	var cert struct{ Valid bool }
	switch {
	case !https:
		v.Home.Ask = o.consent(ctx, "serve", watched)
	case o.ts.call(ctx, "GET", "cert-status/"+host, nil, &cert) != nil:
	case cert.Valid:
		o.say("home", "Your own devices reach this server at "+home)
		v.Home.Link = home + "#t=" + token()
		if o.link != v.Home.Link {
			o.link, o.code = v.Home.Link, qr(v.Home.Link)
		}
		v.Home.QR = o.code
	case watched && time.Since(o.since) > 45*time.Second:
		_, err := o.errand(ctx, "certificate", host, 5*time.Minute, func(ctx context.Context) error {
			return o.ts.call(ctx, "GET", "cert/"+host, nil, nil)
		})
		if err != nil {
			v.Home.Note = err.Error()
		}
	}

	switch {
	case !v.Claude.Claude && !v.Claude.Calls:
		o.say("door", "Nothing is open to the internet.")
	case !https || !st.can("funnel"):
		v.Claude.Ask = o.consent(ctx, "funnel", watched)
	default:
		var open []string
		if v.Claude.Claude {
			v.Claude.URL = "https://" + host + "/mcp"
			open = append(open, v.Claude.URL)
		}
		if v.Claude.Calls {
			v.Claude.CallsURL = "https://" + host + "/calls"
			open = append(open, v.Claude.CallsURL)
		}
		o.say("door", "Open to the internet, for those who have the key: "+strings.Join(open, " and "))
	}
	if !public {
		delete(o.errands, "visit")
	} else if cert.Valid && watched {
		done, err := o.errand(ctx, "visit", host, time.Minute, func(ctx context.Context) error {
			return o.visit(ctx, host, o.knock)
		})
		v.Claude.Ready = done && err == nil
		if err != nil {
			v.Claude.Note = err.Error()
		}
	}
	if watched {
		for _, it := range []struct {
			name  string
			check func(context.Context) error
			says  *string
		}{{"beeper", checkBeeper, &v.Claude.Beeper}, {ringback, checkRingback, &v.Claude.Ringback}} {
			done, err := o.errand(ctx, it.name, "", 10*time.Second, it.check)
			switch {
			case err != nil:
				*it.says = err.Error()
			case done:
				*it.says = "ok"
			}
		}
	}
	return v, home
}

// consent returns what the owner still has to allow. The answer comes from
// Tailscale's servers, so it's only asked for when somebody is there to see it.
func (o *online) consent(ctx context.Context, feature string, watched bool) *consent {
	c := o.consents[feature]
	if !watched || c != nil && time.Since(c.at) < 30*time.Second {
		return c
	}
	c, err := o.ts.consent(ctx, feature)
	if err != nil {
		c.Text = err.Error()
	}
	c.at = time.Now()
	o.consents[feature] = c
	return c
}

// publish tells Tailscale what to offer, if that's something new.
func (o *online) publish(ctx context.Context, plan any) error {
	b, err := json.Marshal(plan)
	if err != nil || string(b) == o.published {
		return err
	}
	err = o.ts.call(ctx, "POST", "serve-config", map[string]any{"Foreground": map[string]any{o.session: plan}}, nil)
	if err != nil {
		return err
	}
	o.published, o.since = string(b), time.Now()
	return nil
}

// layout says what answers where, in Tailscale's words, and where phoned ends
// up. Only the ports under AllowFunnel can be reached from the internet, the
// others only from the owner's network.
func layout(host string, at config.Listening, door string, public bool) (plan map[string]any, home string) {
	type m = map[string]any
	tcp, web := m{}, m{}
	https := func(port int, to string) {
		tcp[strconv.Itoa(port)] = m{"HTTPS": true}
		web[net.JoinHostPort(host, strconv.Itoa(port))] = m{"Handlers": m{"/": m{"Proxy": "http://" + to}}}
	}
	local := func(port int) string { return net.JoinHostPort(at.Host, strconv.Itoa(port)) }

	port := at.Port
	if port == 80 || port == 443 {
		port = 8689 // those two have a job of their own here
	}
	https(port, local(at.Port))
	home = "https://" + net.JoinHostPort(host, strconv.Itoa(port)) + "/"
	for p := at.Apps[0]; p <= min(at.Apps[1], at.Apps[0]+199); p++ {
		https(p, local(p))
	}
	tcp["80"] = m{"HTTP": true}
	web[host+":80"] = m{"Handlers": m{"/": m{"Redirect": "302:" + home}}}
	// Last, so that nothing else can be on the port that may be public.
	https(443, door)
	plan = m{"TCP": tcp, "Web": web}
	if public {
		plan["AllowFunnel"] = m{host + ":443": true}
	}
	return plan, home
}

// listening is where phoned can be reached from here.
func listening() config.Listening {
	at, err := config.ReadListening()
	if err != nil {
		at = config.Listening{Host: "127.0.0.1", Port: 8689, Apps: [2]int{8700, 8799}}
	}
	return at
}

func token() string {
	b, _ := os.ReadFile(config.TokenFile())
	return strings.TrimSpace(string(b))
}

func qr(link string) string {
	png, err := qrcode.Encode(link, qrcode.Low, -8)
	if err != nil {
		return ""
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(png)
}

// change applies what the owner chose, first of all to those who come in now.
func (o *online) change(fn func(*settings)) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	fn(&o.set)
	if o.set.Claude && o.set.Key == "" {
		o.set.Key = rand.Text()
	}
	if o.set.Calls && o.set.CallsKey == "" {
		o.set.CallsKey = rand.Text()
	}
	return config.WriteJSON(o.file, o.set)
}
