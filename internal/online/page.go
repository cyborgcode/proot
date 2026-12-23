package online

import (
	"context"
	"embed"
	"encoding/json"
	"io/fs"
	"net/http"
	"time"
)

//go:embed page
var pageFiles embed.FS

// page is what the app shows in phoned. Only people who are signed in to
// phoned get this far.
func (o *online) page(w http.ResponseWriter, r *http.Request) {
	o.mu.Lock()
	o.seen = time.Now()
	o.mu.Unlock()
	h := w.Header()
	h.Set("Cache-Control", "no-cache")
	h.Set("Content-Security-Policy", "default-src 'self'; img-src data:")
	h.Set("Referrer-Policy", "no-referrer")
	switch r.Method + " " + r.URL.Path {
	case "GET /state":
		ctx, cancel := context.WithTimeout(r.Context(), 1500*time.Millisecond)
		defer cancel()
		o.do(ctx, nil) // or it shows how things were a moment ago
	case "POST /set":
		var ask struct {
			Claude, Send, Calls          *bool
			NewKey, NewCallsKey, SignOut bool
		}
		if err := json.NewDecoder(r.Body).Decode(&ask); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		err := o.do(r.Context(), func(ctx context.Context) error {
			if ask.SignOut {
				if err := o.ts.call(ctx, "POST", "logout", nil, nil); err != nil {
					return err
				}
			}
			return o.change(func(s *settings) {
				if ask.Claude != nil {
					s.Claude = *ask.Claude
				}
				if ask.Send != nil {
					s.Send = *ask.Send
				}
				if ask.NewKey {
					s.Key = ""
				}
				if ask.Calls != nil {
					s.Calls = *ask.Calls
				}
				if ask.NewCallsKey {
					s.CallsKey = ""
				}
			})
		})
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
	default:
		files, _ := fs.Sub(pageFiles, "page")
		http.FileServerFS(files).ServeHTTP(w, r)
		return
	}
	o.mu.Lock()
	v := o.view
	o.mu.Unlock()
	h.Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}
