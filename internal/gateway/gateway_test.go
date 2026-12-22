package gateway

import (
	"context"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"phoned/internal/config"
	"phoned/internal/state"
)

type fixture struct {
	t    *testing.T
	g    *Gateway
	apps *state.Store
}

func setup(t *testing.T) *fixture {
	t.Setenv("PHONED_DIR", t.TempDir())
	if err := config.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	s := state.NewStore()
	return &fixture{t, New("127.0.0.1", 20000, 60000, "key", s), s}
}

// publish registers an app and returns the address of its page.
func (f *fixture) publish(app state.App) string {
	f.t.Helper()
	if err := f.apps.Upsert(app); err != nil {
		f.t.Fatal(err)
	}
	port, err := f.g.Publish(app)
	if err != nil {
		f.t.Fatal(err)
	}
	return "http://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
}

func browser() *http.Client {
	jar, _ := cookiejar.New(nil)
	return &http.Client{Jar: jar}
}

func (f *fixture) enter(c *http.Client, base, app, to string) *http.Response {
	f.t.Helper()
	k, err := f.g.Ticket(app)
	if err != nil {
		f.t.Fatal(err)
	}
	resp, err := c.Get(base + "/__phoned/enter?k=" + k + "&to=" + url.QueryEscape(to))
	if err != nil {
		f.t.Fatal(err)
	}
	return resp
}

func body(r *http.Response) string {
	defer r.Body.Close()
	b, _ := io.ReadAll(r.Body)
	return string(b)
}

func TestAccess(t *testing.T) {
	f := setup(t)
	var seen *http.Request
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Clone(context.Background())
		if r.URL.Path == "/away" {
			http.Redirect(w, r, "http://"+r.Host+"/there?x=1", http.StatusFound)
			return
		}
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'")
		http.SetCookie(w, &http.Cookie{Name: "session", Value: "abc", Domain: "127.0.0.1"})
		io.WriteString(w, "hello "+r.URL.Path)
	}))
	defer up.Close()
	port := up.URL[strings.LastIndex(up.URL, ":")+1:]
	base := f.publish(state.App{ID: "a", Name: "A", Cmd: "x", Web: port})
	other := f.publish(state.App{ID: "b", Name: "B", Cmd: "x", Web: port})

	// Without a ticket nobody gets through, and the app never hears of it.
	c := browser()
	if r, _ := c.Get(base + "/"); r.StatusCode != 401 || seen != nil {
		t.Fatalf("no cookie: status %d, reached app: %v", r.StatusCode, seen != nil)
	}
	// A ticket for one app doesn't open another.
	k, _ := f.g.Ticket("b")
	if r, _ := c.Get(base + "/__phoned/enter?k=" + k); r.StatusCode != 403 {
		t.Errorf("ticket of another app: status %d", r.StatusCode)
	}

	r := f.enter(c, base, "a", "/page")
	if got := body(r); got != "hello /page" {
		t.Fatalf("after entering: %d %q", r.StatusCode, got)
	}
	if r.Header.Get("X-Frame-Options") != "" || strings.Contains(r.Header.Values("Content-Security-Policy")[0], "frame-ancestors") {
		t.Errorf("app still forbids being framed: %v", r.Header)
	}
	if csp := r.Header.Values("Content-Security-Policy"); csp[len(csp)-1] != "frame-ancestors 'self' http://127.0.0.1:* https://127.0.0.1:*" {
		t.Errorf("anyone could frame it: %v", csp)
	}

	// Tickets work once.
	k, _ = f.g.Ticket("a")
	c.Get(base + "/__phoned/enter?k=" + k)
	if r, _ := browser().Get(base + "/__phoned/enter?k=" + k); r.StatusCode != 403 {
		t.Errorf("ticket used twice: status %d", r.StatusCode)
	}
	// The cookie of one app doesn't open another on the same host.
	if r, _ := c.Get(other + "/"); r.StatusCode != 401 {
		t.Errorf("cookie of app a on app b: status %d", r.StatusCode)
	}
	// The app sees a local visitor, its own cookies, and none of ours.
	c.Get(base + "/again")
	if seen.Host != "localhost:"+port {
		t.Errorf("host the app sees: %s", seen.Host)
	}
	if ck := seen.Header.Get("Cookie"); strings.Contains(ck, "phoned_") || !strings.Contains(ck, "session=abc") {
		t.Errorf("cookies the app sees: %q", ck)
	}
	// Redirects to its local address come back to where the browser is.
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	if r, _ := c.Get(base + "/away"); r.Header.Get("Location") != "/there?x=1" {
		t.Errorf("redirect goes to %q", r.Header.Get("Location"))
	}
	// Entering can't be used to send people elsewhere.
	for _, to := range []string{"//evil.example", "https://evil.example", `/\evil.example`} {
		if loc := f.enter(c, base, "a", to).Header.Get("Location"); loc != "/" {
			t.Errorf("enter with to=%s redirects to %q", to, loc)
		}
	}
}

// Cookies don't tell ports apart, so a page of one app could send requests
// to another with the visitor's cookie. Only plain reads may pass.
func TestCrossOrigin(t *testing.T) {
	f := setup(t)
	hits := 0
	var origin string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits++; origin = r.Header.Get("Origin") }))
	defer up.Close()
	base := f.publish(state.App{ID: "a", Name: "A", Cmd: "x", Web: up.URL})
	c := browser()
	f.enter(c, base, "a", "/")
	send := func(method, origin, upgrade string) int {
		req, _ := http.NewRequest(method, base+"/", nil)
		req.Header.Set("Origin", origin)
		if upgrade != "" {
			req.Header.Set("Connection", "Upgrade")
			req.Header.Set("Upgrade", upgrade)
		}
		r, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return r.StatusCode
	}
	hits = 0
	for _, o := range []string{"http://127.0.0.1:1", "https://evil.example", "null"} {
		if s := send("POST", o, ""); s != 403 {
			t.Errorf("POST from %s: status %d", o, s)
		}
		if s := send("GET", o, "websocket"); s != 403 {
			t.Errorf("websocket from %s: status %d", o, s)
		}
	}
	if hits != 0 {
		t.Errorf("%d foreign requests reached the app", hits)
	}
	if s := send("POST", base, ""); s != 200 || origin != up.URL {
		t.Errorf("own POST: status %d, app saw origin %q", s, origin)
	}
}

func TestSocketAndPassword(t *testing.T) {
	f := setup(t)
	sock := filepath.Join(t.TempDir(), "s")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	go http.Serve(ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "via socket") }))
	base := f.publish(state.App{ID: "s", Name: "S", Cmd: "x", Web: "unix:" + sock})
	if got := body(f.enter(browser(), base, "s", "/")); got != "via socket" {
		t.Errorf("unix socket: %q", got)
	}

	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, p, _ := r.BasicAuth(); u != "me" || p != "s3cret" {
			w.WriteHeader(401)
			return
		}
		io.WriteString(w, "let in")
	}))
	defer up.Close()
	app := state.App{ID: "p", Name: "P", Cmd: "x", Secret: "s3cret",
		Web: strings.Replace(up.URL, "http://", "http://me:$APP_SECRET@", 1)}
	if got := body(f.enter(browser(), f.publish(app), "p", "/")); got != "let in" {
		t.Errorf("app with a password: %q", got)
	}
	if !Ready(context.Background(), app) {
		t.Error("running app reported as not ready")
	}
	up.Close()
	if Ready(context.Background(), app) {
		t.Error("closed app reported as ready")
	}
}

// TestCaching: somebody who edits their page wants to see the new version.
func TestCaching(t *testing.T) {
	f := setup(t)
	send := http.Header{}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { maps.Copy(w.Header(), send) }))
	defer up.Close()
	base := f.publish(state.App{ID: "c", Name: "C", Cmd: "x", Web: up.URL})
	const day = "Mon, 07 Dec 2026 10:00:00 GMT"
	for _, c := range []struct {
		name string
		send http.Header
		want string
	}{
		{"only a date", http.Header{"Last-Modified": {day}}, "no-cache"},
		{"app decides", http.Header{"Last-Modified": {day}, "Cache-Control": {"max-age=60"}}, "max-age=60"},
		{"app decides, the old way", http.Header{"Last-Modified": {day}, "Expires": {day}}, ""},
		{"nothing to guess from", http.Header{}, ""},
	} {
		send = c.send
		r := f.enter(browser(), base, "c", "/")
		r.Body.Close()
		if got := r.Header.Get("Cache-Control"); got != c.want {
			t.Errorf("%s: Cache-Control %q, want %q", c.name, got, c.want)
		}
	}
}

func TestPortIsKept(t *testing.T) {
	f := setup(t)
	f.publish(state.App{ID: "a", Name: "A", Cmd: "x", Web: "3000"})
	a, _, _ := f.apps.Get("a")
	if a.GatePort == 0 {
		t.Fatal("port wasn't saved")
	}
	f.g.Sync(nil) // as if phoned stopped
	port, err := f.g.Publish(a)
	if err != nil || port != a.GatePort {
		t.Errorf("came back on port %d (%v), want %d", port, err, a.GatePort)
	}
}

func TestCheck(t *testing.T) {
	for web, ok := range map[string]bool{"": true, "3000": true, "http://localhost:3000": true, "unix:/run/x": true,
		"unix:$APP_SOCK": true, "99999": false, "ftp://x": false, "localhost:3000": false, "nonsense": false} {
		if err := Check(state.App{Web: web}); (err == nil) != ok {
			t.Errorf("%q: %v", web, err)
		}
	}
}
