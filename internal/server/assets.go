package server

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"regexp"
	"strings"
	"sync"
)

// assets serves the embedded web UI so that a second visit costs one tiny
// request: index.html names every file with its content hash, and files
// asked for by hash are cached forever.
type assets struct {
	files map[string]*asset
	page  string // changes whenever the page does
}

type asset struct {
	body  []byte
	ctype string
	hash  string
	once  sync.Once
	gz    []byte // compressed on first use; nil if not worth it
}

var assetRef = regexp.MustCompile(`(href|src)="([^":]+)"`)

func newAssets(web fs.FS) (*assets, error) {
	a := &assets{files: map[string]*asset{}}
	err := fs.WalkDir(web, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || name == "demo-mock.js" {
			return err
		}
		b, err := fs.ReadFile(web, name)
		if err != nil {
			return err
		}
		a.add(name, b)
		return nil
	})
	if err != nil {
		return nil, err
	}
	index := a.files["index.html"]
	if index == nil {
		return nil, fmt.Errorf("the web UI is missing from this build")
	}
	page := assetRef.ReplaceAllFunc(index.body, func(m []byte) []byte {
		p := assetRef.FindSubmatch(m)
		if f := a.files[string(p[2])]; f != nil {
			return fmt.Appendf(nil, `%s="%s?v=%s"`, p[1], p[2], f.hash)
		}
		return m
	})
	sum := sha256.New()
	sum.Write(page)
	sw := a.files["sw.js"]
	if sw != nil {
		sum.Write(sw.body)
	}
	a.page = hex.EncodeToString(sum.Sum(nil)[:6])
	own := func(b []byte) []byte { return bytes.ReplaceAll(b, []byte("__PAGE__"), []byte(a.page)) }
	if sw != nil {
		// Installed apps keep everything the page names. The part of the
		// terminal that only computers use follows when it's needed.
		var files []string
		for _, m := range assetRef.FindAllSubmatch(page, -1) {
			if ref := string(m[2]); strings.Contains(ref, "?v=") && !strings.Contains(ref, "webgl") {
				files = append(files, ref)
			}
		}
		a.add("sw.js", bytes.Replace(own(sw.body), []byte("__FILES__"), []byte(strings.Join(files, `", "`)), 1))
	}
	a.add("index.html", own(page))
	return a, nil
}

func (a *assets) add(name string, body []byte) {
	sum := sha256.Sum256(body)
	ctype := mime.TypeByExtension(path.Ext(name))
	switch path.Ext(name) { // don't depend on the system's mime table
	case ".js":
		ctype = "text/javascript; charset=utf-8"
	case ".css":
		ctype = "text/css; charset=utf-8"
	case ".html":
		ctype = "text/html; charset=utf-8"
	case ".svg":
		ctype = "image/svg+xml"
	}
	a.files[name] = &asset{body: body, ctype: ctype, hash: hex.EncodeToString(sum[:6])}
}

func (f *asset) compressed() []byte {
	f.once.Do(func() {
		if !strings.HasPrefix(f.ctype, "text/") && !strings.Contains(f.ctype, "svg") && !strings.Contains(f.ctype, "json") {
			return
		}
		var b bytes.Buffer
		w, _ := gzip.NewWriterLevel(&b, gzip.BestCompression)
		w.Write(f.body)
		w.Close()
		if b.Len() < len(f.body) {
			f.gz = b.Bytes()
		}
	})
	return f.gz
}

func (a *assets) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
	if name == "" {
		name = "index.html"
	}
	f := a.files[name]
	if f == nil {
		http.NotFound(w, r)
		return
	}
	h := w.Header()
	h.Set("Content-Type", f.ctype)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Vary", "Accept-Encoding")
	etag := `"` + f.hash + `"`
	h.Set("ETag", etag)
	if r.URL.Query().Get("v") == f.hash {
		h.Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		h.Set("Cache-Control", "no-cache")
	}
	if name == "index.html" {
		h.Set("Content-Security-Policy", policy(r.Host))
	}
	if strings.Contains(r.Header.Get("If-None-Match"), f.hash) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	body := f.body
	if gz := f.compressed(); gz != nil && strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
		h.Set("Content-Encoding", "gzip")
		body = gz
	}
	h.Set("Content-Length", fmt.Sprint(len(body)))
	w.Write(body)
}

var plainHost = regexp.MustCompile(`^(\[[0-9A-Fa-f:.]+\]|[A-Za-z0-9._-]+)(:\d+)?$`)

// policy limits what the home screen's page may load: its own files, and
// apps on other ports of the same host.
func policy(host string) string {
	apps := ""
	if m := plainHost.FindStringSubmatch(host); m != nil {
		apps = fmt.Sprintf(" http://%s:* https://%s:*", m[1], m[1])
	}
	return "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; " +
		"connect-src 'self' ws://" + host + " wss://" + host + apps + "; frame-src 'self'" + apps + "; " +
		"object-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"
}
