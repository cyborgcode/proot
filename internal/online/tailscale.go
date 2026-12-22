package online

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os/exec"
	"runtime"
	"strings"
	"syscall"
	"time"
)

// tailscale is Tailscale's own program, which runs as a child of this one and
// takes its orders on a socket. It keeps its network to itself, so it needs
// neither root nor Android's VPN, and leaves the machine's settings alone.
type tailscale struct {
	sock string
	http *http.Client
}

const localAPI = "http://local-tailscaled.sock/localapi/v0/"

func newTailscale(sock string) *tailscale {
	dial := func(ctx context.Context, _, _ string) (net.Conn, error) {
		return new(net.Dialer).DialContext(ctx, "unix", sock)
	}
	return &tailscale{sock, &http.Client{Transport: &http.Transport{DialContext: dial}}}
}

// run starts the program and returns when it has ended, with an error unless
// ctx asked for that.
func (t *tailscale) run(ctx context.Context, bin, state string) error {
	// The child is told when the thread that started it is gone. This one
	// stays for as long as the child does.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	var out tail
	cmd := exec.CommandContext(ctx, bin, "--tun=userspace-networking", "--statedir="+state,
		"--socket="+t.sock, "--port=0", "--no-logs-no-support")
	cmd.Stdout, cmd.Stderr = &out, &out
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGTERM}
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 3 * time.Second
	err := cmd.Run()
	select {
	case <-ctx.Done():
		return nil
	case <-time.After(300 * time.Millisecond): // when phoned stops an app, it signals every process
	}
	if err == nil {
		err = errors.New("no error")
	}
	return fmt.Errorf("Tailscale ended (%w). The last it said:\n%s", err, out)
}

// tail keeps the end of what a program prints.
type tail []byte

func (t *tail) Write(p []byte) (int, error) {
	*t = append(*t, p...)
	if extra := len(*t) - 3000; extra > 0 {
		*t = append((*t)[:0], (*t)[extra:]...)
	}
	return len(p), nil
}

// call makes one request; in and out may be nil.
func (t *tailscale) call(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, localAPI+path, body)
	if err != nil {
		return err
	}
	res, err := t.http.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		return err
	}
	if res.StatusCode/100 != 2 {
		var e struct{ Error string }
		if json.Unmarshal(b, &e) != nil {
			e.Error = strings.TrimSpace(string(b))
		}
		return errors.New(cmp.Or(e.Error, res.Status))
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(b, out)
}

// watch opens a session. What is published in its name is gone the moment the
// connection ends, and that happens with this program, however it ends. news
// gets a message when something changed, and is closed with the session.
func (t *tailscale) watch(ctx context.Context) (session string, news <-chan struct{}, err error) {
	req, err := http.NewRequestWithContext(ctx, "GET", localAPI+"watch-ipn-bus?mask=2", nil)
	if err != nil {
		return "", nil, err
	}
	res, err := t.http.Do(req)
	if err != nil {
		return "", nil, err
	}
	dec := json.NewDecoder(res.Body)
	var first struct{ SessionID string }
	if err := dec.Decode(&first); err != nil || first.SessionID == "" {
		res.Body.Close()
		return "", nil, fmt.Errorf("Tailscale opened no session (%s, %v)", res.Status, err)
	}
	ch := make(chan struct{}, 1)
	go func() {
		defer close(ch)
		defer res.Body.Close()
		for {
			var any json.RawMessage
			if dec.Decode(&any) != nil {
				return
			}
			select {
			case ch <- struct{}{}:
			default: // one is waiting already
			}
		}
	}()
	return first.SessionID, ch, nil
}

// status is the part of Tailscale's answer that matters here.
type status struct {
	BackendState string
	AuthURL      string
	Health       []string
	Self         struct {
		UserID    json.Number
		DNSName   string
		KeyExpiry *time.Time
		CapMap    map[string]json.RawMessage // what the account allows this machine
	}
	User map[string]struct{ LoginName string }
}

func (t *tailscale) status(ctx context.Context) (st status, err error) {
	return st, t.call(ctx, "GET", "status?peers=false", nil, &st)
}

func (st status) can(what string) bool {
	_, ok := st.Self.CapMap[what]
	return ok
}

// signIn gets a link to sign in with. The program first has to be told who it
// is and that it's wanted; the link then shows up in its status.
func (t *tailscale) signIn(ctx context.Context, state, server string) error {
	var prefs map[string]json.RawMessage
	if err := t.call(ctx, "GET", "prefs", nil, &prefs); err != nil {
		return err
	}
	want := map[string]any{"WantRunning": true, "Hostname": hostname, "CorpDNS": false,
		"AutoUpdate": map[string]bool{"Apply": false, "Check": false}} // phoned's store does that
	if server != "" {
		want["ControlURL"] = server
	}
	changed := false
	for k, v := range want {
		var have any
		json.Unmarshal(prefs[k], &have)
		b, _ := json.Marshal(v)
		if old, _ := json.Marshal(have); !bytes.Equal(old, b) {
			prefs[k], changed = b, true
		}
	}
	if changed {
		if err := t.call(ctx, "POST", "start", map[string]any{"UpdatePrefs": prefs}, nil); err != nil {
			return err
		}
	}
	if state != "NeedsLogin" && string(prefs["LoggedOut"]) != "true" {
		return nil // it still knows the account, and connects by itself
	}
	return t.call(ctx, "POST", "login-interactive", nil, nil)
}

// consent is what the owner has to allow on Tailscale's site first. Without an
// address, only somebody else can: the network's admin.
type consent struct {
	Text string `json:"text"`
	URL  string `json:"url"`

	at time.Time
}

func (t *tailscale) consent(ctx context.Context, feature string) (*consent, error) {
	c := new(consent)
	return c, t.call(ctx, "POST", "query-feature?feature="+feature, nil, c)
}
