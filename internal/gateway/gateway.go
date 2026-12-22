// Package gateway publishes the web pages of apps running on this machine.
//
// Each web app gets a port of its own on phoned's address and is reached
// only through it, so apps can stay on localhost (or better, a private unix
// socket) and still be opened from anywhere phoned can.
//
// A port rather than a path, for two reasons: almost no web app works when
// it's moved under a sub-path, and a different port is a different origin,
// so a page served by an app can't read phoned's token.
//
// Getting in takes a single-use ticket, which phoned's authenticated API
// hands out and which is traded for a cookie that opens this one app.
package gateway

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"html"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"phoned/internal/state"
)

const (
	cookiePrefix = "phoned_"
	reserved     = "/__phoned/"
	ticketLife   = time.Minute
)

type Gateway struct {
	host   string // address to bind, "" for all
	lo, hi int    // port range
	key    []byte
	store  *state.Store

	mu      sync.Mutex
	apps    map[string]*published
	tickets map[string]ticket
}

type ticket struct {
	app     string
	expires time.Time
}

// published is one app's listener.
type published struct {
	id   string
	name atomic.Value // string
	port int
	ln   net.Listener
	srv  *http.Server
	up   atomic.Pointer[upstream]
}

// New prepares a gateway on host using ports lo to hi. key signs cookies;
// changing it signs everyone out.
func New(host string, lo, hi int, key string, store *state.Store) *Gateway {
	return &Gateway{host: host, lo: lo, hi: hi, key: []byte(key), store: store,
		apps: map[string]*published{}, tickets: map[string]ticket{}}
}

// upstream is where an app really listens.
type upstream struct {
	spec      string
	url       *url.URL // what the app thinks it is being asked for
	basic     *url.Userinfo
	transport *http.Transport
}

func parseUpstream(app state.App) (*upstream, error) {
	vars := app.Vars()
	spec := strings.TrimSpace(os.Expand(app.Web, func(k string) string { return vars[k] }))
	dial := (&net.Dialer{Timeout: 5 * time.Second}).DialContext
	u := &upstream{spec: spec}
	switch {
	case spec == "":
		return nil, errors.New("this app has no web page")
	case strings.HasPrefix(spec, "unix:"):
		path := strings.TrimPrefix(spec, "unix:")
		u.url = &url.URL{Scheme: "http", Host: "localhost"}
		d := dial
		dial = func(ctx context.Context, _, _ string) (net.Conn, error) { return d(ctx, "unix", path) }
	default:
		if _, err := strconv.ParseUint(spec, 10, 16); err == nil {
			spec = "http://localhost:" + spec
		}
		parsed, err := url.Parse(spec)
		if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
			return nil, fmt.Errorf("%q is not a port, an address or unix:/path", app.Web)
		}
		u.basic = parsed.User
		u.url = &url.URL{Scheme: parsed.Scheme, Host: parsed.Host}
	}
	u.transport = &http.Transport{
		DialContext:         dial,
		MaxIdleConnsPerHost: 32,
		IdleConnTimeout:     90 * time.Second,
		DisableCompression:  true, // pass bytes through as the app sent them
	}
	return u, nil
}

// Check reports whether app's web address makes sense.
func Check(app state.App) error {
	if app.Web == "" {
		return nil
	}
	if app.Path != "" && !strings.HasPrefix(app.Path, "/") {
		return errors.New("the page must start with /")
	}
	_, err := parseUpstream(app)
	return err
}

// Publish makes sure app has a listener and returns its port. The port is
// remembered so that bookmarks and sign-ins inside the app survive.
func (g *Gateway) Publish(app state.App) (int, error) {
	up, err := parseUpstream(app)
	if err != nil {
		return 0, err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if p := g.apps[app.ID]; p != nil {
		p.name.Store(app.Name)
		if p.up.Load().spec != up.spec {
			p.up.Store(up)
		}
		return p.port, nil
	}
	ln, port, err := g.listen(app)
	if err != nil {
		return 0, err
	}
	if port != app.GatePort {
		if _, err := g.store.Update(app.ID, func(a *state.App) error { a.GatePort = port; return nil }); err != nil {
			ln.Close()
			return 0, err
		}
	}
	p := &published{id: app.ID, port: port, ln: ln}
	p.name.Store(app.Name)
	p.up.Store(up)
	p.srv = &http.Server{Handler: g.handler(p), ReadHeaderTimeout: 20 * time.Second,
		ErrorLog: log.New(discard{}, "", 0)}
	g.apps[app.ID] = p
	go p.srv.Serve(ln)
	return port, nil
}

type discard struct{}

func (discard) Write(b []byte) (int, error) { return len(b), nil }

func (g *Gateway) listen(app state.App) (net.Listener, int, error) {
	try := func(port int) net.Listener {
		ln, err := net.Listen("tcp", net.JoinHostPort(g.host, strconv.Itoa(port)))
		if err != nil {
			return nil
		}
		return ln
	}
	if app.GatePort >= g.lo && app.GatePort <= g.hi {
		if ln := try(app.GatePort); ln != nil {
			return ln, app.GatePort, nil
		}
	}
	// Leave ports alone that belong to other apps, running or not.
	used := map[int]bool{}
	if apps, err := g.store.Load(); err == nil {
		for _, a := range apps {
			used[a.GatePort] = true
		}
	}
	for port := g.lo; port <= g.hi; port++ {
		if used[port] {
			continue
		}
		if ln := try(port); ln != nil {
			return ln, port, nil
		}
	}
	return nil, 0, fmt.Errorf("no free port between %d and %d", g.lo, g.hi)
}

// Sync publishes every web app and closes the listeners of apps that are
// gone or no longer have a page.
func (g *Gateway) Sync(apps []state.App) {
	keep := map[string]bool{}
	for _, a := range apps {
		if a.Web != "" {
			keep[a.ID] = true
			if _, err := g.Publish(a); err != nil {
				log.Printf("%s: %v", a.ID, err)
			}
		}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	for id, p := range g.apps {
		if !keep[id] {
			p.srv.Close()
			p.ln.Close() // the server may not have picked it up yet
			delete(g.apps, id)
		}
	}
}

// Ticket admits one browser to app, once, within the next minute.
func (g *Gateway) Ticket(app string) (string, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	k := hex.EncodeToString(b)
	g.mu.Lock()
	defer g.mu.Unlock()
	now := time.Now()
	for old, t := range g.tickets {
		if now.After(t.expires) {
			delete(g.tickets, old)
		}
	}
	g.tickets[k] = ticket{app, now.Add(ticketLife)}
	return k, nil
}

func (g *Gateway) redeem(k, app string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	t, ok := g.tickets[k]
	if !ok || t.app != app {
		return false
	}
	delete(g.tickets, k)
	return time.Now().Before(t.expires)
}

// Ready reports whether the app answers requests yet.
func Ready(ctx context.Context, app state.App) bool {
	up, err := parseUpstream(app)
	if err != nil {
		return false
	}
	defer up.transport.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", up.url.String()+"/", nil)
	if err != nil {
		return false
	}
	up.sign(req)
	resp, err := up.transport.RoundTrip(req)
	if err != nil {
		// Accepting connections but slow to answer is ready enough: the
		// browser can wait for the page itself.
		return errors.Is(err, context.DeadlineExceeded)
	}
	resp.Body.Close()
	return true
}

func (u *upstream) sign(r *http.Request) {
	if u.basic != nil {
		pass, _ := u.basic.Password()
		r.SetBasicAuth(u.basic.Username(), pass)
	}
}

func (g *Gateway) cookie(p *published) (name, value string) {
	mac := hmac.New(sha256.New, g.key)
	mac.Write([]byte("gateway\x00" + p.id))
	return cookiePrefix + strconv.Itoa(p.port), hex.EncodeToString(mac.Sum(nil))
}

func (g *Gateway) handler(p *published) http.Handler {
	proxy := &httputil.ReverseProxy{
		FlushInterval: -1, // stream: logs, chat and progress shouldn't wait for a buffer
		ErrorLog:      log.New(discard{}, "", 0),
		Transport:     roundTripper{p},
		Rewrite: func(r *httputil.ProxyRequest) {
			// The app is told it's being visited locally. Many refuse
			// other host names, and everything about the request has to
			// agree or their own cross-site checks fail.
			up := p.up.Load()
			r.Out.URL.Scheme, r.Out.URL.Host = up.url.Scheme, up.url.Host
			r.Out.Host = up.url.Host
			self := up.url.String()
			if r.In.Header.Get("Origin") != "" {
				r.Out.Header.Set("Origin", self)
			}
			if ref, err := url.Parse(r.In.Header.Get("Referer")); err == nil && ref.Host == r.In.Host {
				r.Out.Header.Set("Referer", self+ref.RequestURI())
			}
			stripCookies(r.Out)
			up.sign(r.Out)
		},
		ModifyResponse: func(resp *http.Response) error {
			rewriteResponse(resp, p.up.Load().url.Host)
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			page(w, http.StatusBadGateway, p.name.Load().(string)+" isn't answering",
				"It may still be starting, or it stopped. This page tries again by itself.", true)
		},
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name, want := g.cookie(p)
		switch r.URL.Path {
		case reserved + "ping":
			// Lets the home screen find out whether this port is reachable
			// from where the browser is. Says nothing else.
			w.Header().Set("Access-Control-Allow-Origin", "*")
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(http.StatusNoContent)
			return
		case reserved + "enter":
			w.Header().Set("Referrer-Policy", "no-referrer")
			if !g.redeem(r.URL.Query().Get("k"), p.id) {
				page(w, http.StatusForbidden, "This link has expired", "Open the app from your home screen again.", false)
				return
			}
			http.SetCookie(w, &http.Cookie{Name: name, Value: want, Path: "/", HttpOnly: true,
				SameSite: http.SameSiteLaxMode, MaxAge: 180 * 24 * 3600})
			to := r.URL.Query().Get("to")
			if !strings.HasPrefix(to, "/") || strings.HasPrefix(to, "//") || strings.HasPrefix(to, "/\\") {
				to = "/"
			}
			http.Redirect(w, r, to, http.StatusSeeOther)
			return
		}
		c, err := r.Cookie(name)
		if err != nil || subtle.ConstantTimeCompare([]byte(c.Value), []byte(want)) != 1 {
			page(w, http.StatusUnauthorized, "Open this from your home screen", "This address only works after opening the app in phoned once on this device.", false)
			return
		}
		// Cookies are shared by all ports of a host, so another app's page
		// could make the browser send this app's cookie along. Only this
		// app's own pages may do more than plain GETs.
		if o := r.Header.Get("Origin"); o != "" && !sameHost(o, r.Host) &&
			(r.Method != http.MethodGet && r.Method != http.MethodHead || r.Header.Get("Upgrade") != "") {
			page(w, http.StatusForbidden, "Blocked", "Another site tried to use this app.", false)
			return
		}
		proxy.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), publicHost{}, hostname(r.Host))))
	})
}

// publicHost is the context key for the host name the browser used.
type publicHost struct{}

var plainHost = regexp.MustCompile(`^[A-Za-z0-9._-]+$|^\[[0-9A-Fa-f:.]+\]$`)

// hostname strips the port, and returns "" for anything unfit for a header.
func hostname(hostport string) string {
	h := hostport
	if i := strings.LastIndexByte(h, ':'); i > strings.LastIndexByte(h, ']') {
		h = h[:i]
	}
	if !plainHost.MatchString(h) {
		return ""
	}
	return h
}

// roundTripper follows changes to the app's address.
type roundTripper struct{ p *published }

func (t roundTripper) RoundTrip(r *http.Request) (*http.Response, error) {
	return t.p.up.Load().transport.RoundTrip(r)
}

func sameHost(origin, host string) bool {
	u, err := url.Parse(origin)
	return err == nil && strings.EqualFold(u.Host, host)
}

// stripCookies keeps phoned's own cookies away from apps.
func stripCookies(r *http.Request) {
	cookies := r.Cookies()
	r.Header.Del("Cookie")
	for _, c := range cookies {
		if !strings.HasPrefix(c.Name, cookiePrefix) {
			r.AddCookie(c)
		}
	}
}

var frameAncestors = regexp.MustCompile(`(?i)(^|;)\s*frame-ancestors[^;]*`)

// rewriteResponse makes the app's answer fit the address it's seen under.
func rewriteResponse(resp *http.Response, upstream string) {
	h := resp.Header
	if loc, err := url.Parse(h.Get("Location")); err == nil && loc.Host != "" && loc.Host == upstream {
		loc.Scheme, loc.Host, loc.User = "", "", nil
		if loc.Path == "" {
			loc.Path = "/"
		}
		h.Set("Location", loc.String())
	}
	// Apps often forbid being framed, which is how the home screen shows
	// them. Allow that, and only that: frames on this same host.
	h.Del("X-Frame-Options")
	for i, csp := range h["Content-Security-Policy"] {
		h["Content-Security-Policy"][i] = strings.Trim(frameAncestors.ReplaceAllString(csp, ""), "; ")
	}
	if host, _ := resp.Request.Context().Value(publicHost{}).(string); host != "" {
		h.Add("Content-Security-Policy", fmt.Sprintf("frame-ancestors 'self' http://%s:* https://%s:*", host, host))
	}
	h.Del("Strict-Transport-Security") // would apply to every port of this host
	// Simple servers send a file's date but don't say how long it may be
	// kept. Then browsers guess, and show the old version for hours after
	// somebody edited it. Make them ask.
	if h.Get("Last-Modified") != "" && h.Get("Cache-Control") == "" && h.Get("Expires") == "" {
		h.Set("Cache-Control", "no-cache")
	}
	if cookies := h["Set-Cookie"]; len(cookies) > 0 {
		kept := cookies[:0]
		for _, c := range cookies {
			if !strings.HasPrefix(c, cookiePrefix) {
				kept = append(kept, cookieDomain.ReplaceAllString(c, ""))
			}
		}
		h["Set-Cookie"] = kept
	}
}

var cookieDomain = regexp.MustCompile(`(?i);\s*domain=[^;]*`)

func page(w http.ResponseWriter, code int, title, text string, retry bool) {
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	if retry {
		h.Set("Refresh", "2")
	}
	w.WriteHeader(code)
	fmt.Fprintf(w, `<!doctype html><meta name="viewport" content="width=device-width,initial-scale=1"><title>%[1]s</title>
<style>body{background:#0d1018;color:#e9ecf4;font:16px/1.5 system-ui,sans-serif;display:grid;place-content:center;min-height:90vh;margin:0;padding:24px;text-align:center}
h1{font-size:20px;margin:0 0 6px}p{color:#99a2b6;margin:0;max-width:34ch}</style>
<h1>%[1]s</h1><p>%[2]s</p>`, html.EscapeString(title), html.EscapeString(text))
}
