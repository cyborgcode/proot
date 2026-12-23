package update

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNewer(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{{"0.8.0", "0.7.0", true}, {"0.10.0", "0.9.9", true}, {"1.0", "0.9.9", true}, {"0.8.0", "0.8.0", false}, {"0.8", "0.8.0", false}, {"0.7.9", "0.8.0", false}} {
		if got := Newer(c.a, c.b); got != c.want {
			t.Errorf("Newer(%s, %s) = %v", c.a, c.b, got)
		}
	}
}

// The new phoned is a script here, because all it has to do is say its version.
func TestInstall(t *testing.T) {
	name, err := fileName()
	if err != nil {
		t.Skip(err)
	}
	good := "#!/bin/sh\necho phoned 9.1.0\n"
	for _, c := range []struct {
		what, body, sum, wrong string
	}{
		{"a good one", good, good, ""},
		{"a damaged one", good[:20], good, "damaged"},
		{"one that doesn't run", "#!/bin/sh\nexit 1\n", "", "old one stays"},
		{"another version", "#!/bin/sh\necho phoned 9.0.0\n", "", "instead of version 9.1.0"},
		{"one without a checksum", good, "none", "no checksum"},
	} {
		t.Run(c.what, func(t *testing.T) {
			if c.sum == "" {
				c.sum = c.body
			}
			sums := fmt.Sprintf("%x  %s\n", sha256.Sum256([]byte(c.sum)), name)
			if c.sum == "none" {
				sums = ""
			}
			web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, ok := map[string]string{"/site/version.txt": "9.1.0\n", "/site/checksums.txt": sums, "/site/" + name: c.body}[r.URL.Path]
				if !ok {
					http.NotFound(w, r)
					return
				}
				w.Write([]byte(body))
			}))
			defer web.Close()
			dir := t.TempDir()
			exe := filepath.Join(dir, "phoned")
			os.WriteFile(exe, []byte("old"), 0o755)

			r, err := Latest(context.Background(), []string{web.URL + "/releases", web.URL + "/site"})
			if err != nil || r.Version != "9.1.0" {
				t.Fatal(r, err)
			}
			part := 0.0
			err = Install(context.Background(), r, exe, func(p float64) { part = p })
			now, _ := os.ReadFile(exe)
			if c.wrong == "" {
				if err != nil || string(now) != good || part != 1 {
					t.Errorf("%v, %q, %v", err, now, part)
				}
			} else if err == nil || !strings.Contains(err.Error(), c.wrong) || string(now) != "old" {
				t.Errorf("%v, %q", err, now)
			}
			if left, _ := os.ReadDir(dir); len(left) != 1 {
				t.Errorf("left behind: %v", left)
			}
		})
	}
}

func TestLatestFails(t *testing.T) {
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("<html>sign in to this wifi</html>")) }))
	defer web.Close()
	if r, err := Latest(context.Background(), []string{web.URL}); err == nil {
		t.Error("took a page for a version:", r)
	}
}
