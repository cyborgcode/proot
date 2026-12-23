// Package update replaces phoned's own program with a newer one. It looks in
// the same places as install.sh, in the same order, and like that script it
// takes nothing that doesn't match its checksum.
package update

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Release is a version of phoned that can be downloaded.
type Release struct {
	Version string
	from    string // URL of the folder with its files
}

const maxSize = 200 << 20

var versionRE = regexp.MustCompile(`^\d+(\.\d+){1,3}$`)

// client gives up on servers that don't answer, but not on slow downloads.
var client = func() *http.Client {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.ResponseHeaderTimeout = 20 * time.Second
	return &http.Client{Transport: t}
}()

// Sources are the folders to look in. The variables are install.sh's.
func Sources() []string {
	repo := os.Getenv("PHONED_REPO")
	if repo == "" {
		repo = "cyborgcode/proot"
	}
	site := os.Getenv("PHONED_SITE")
	if site == "" {
		owner, name, _ := strings.Cut(repo, "/")
		site = "https://" + owner + ".github.io/" + name
	}
	return []string{"https://github.com/" + repo + "/releases/latest/download", site + "/bin"}
}

// Latest finds the version that's on offer: the first folder that has one.
func Latest(ctx context.Context, sources []string) (Release, error) {
	ctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	var last error
	for _, from := range sources {
		b, err := small(ctx, from+"/version.txt")
		if err != nil {
			last = err
			continue
		}
		v := strings.TrimSpace(string(b))
		if !versionRE.MatchString(v) {
			last = errors.New("the answer isn't a version")
			continue
		}
		return Release{Version: v, from: from}, nil
	}
	return Release{}, fmt.Errorf("couldn't look for a newer version: %w", last)
}

// Newer reports whether version a comes after b.
func Newer(a, b string) bool {
	x, y := strings.Split(a, "."), strings.Split(b, ".")
	for i := range max(len(x), len(y)) {
		var n, m int
		if i < len(x) {
			n, _ = strconv.Atoi(x[i])
		}
		if i < len(y) {
			m, _ = strconv.Atoi(y[i])
		}
		if n != m {
			return n > m
		}
	}
	return false
}

// Install downloads r and puts it in place of the program exe. Until the last
// step, which can't stop halfway, nothing is changed. progress is called with
// the part that's done, from 0 to 1.
func Install(ctx context.Context, r Release, exe string, progress func(float64)) error {
	name, err := fileName()
	if err != nil {
		return err
	}
	// Caches on the way keep files for a while. With the version in the
	// address, none of them can hand out a file of the version before.
	sums, err := small(ctx, r.from+"/checksums.txt?v="+r.Version)
	if err != nil {
		return fmt.Errorf("couldn't get the update: %w", err)
	}
	want, err := sumOf(sums, name)
	if err != nil {
		return err
	}

	// In the same folder, because only then can it be swapped in one step.
	tmp, err := os.CreateTemp(filepath.Dir(exe), ".phoned.new-*")
	if errors.Is(err, fs.ErrPermission) || errors.Is(err, syscall.EROFS) {
		return fmt.Errorf("phoned isn't allowed to change %s; update it with the installer, as the user who installed it", exe)
	}
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	got, err := download(ctx, r.from+"/"+name+"?v="+r.Version, tmp, progress)
	if err == nil {
		err = tmp.Chmod(0o755)
	}
	if err == nil {
		err = tmp.Sync() // a phone can switch off at any time
	}
	if e := tmp.Close(); err == nil {
		err = e
	}
	if err != nil {
		return fmt.Errorf("couldn't get the update: %w", err)
	}
	if got != want {
		return errors.New("the download is damaged; try again in a few minutes")
	}
	if err := try(ctx, tmp.Name(), r.Version); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), exe)
}

// try makes sure that the new program runs here. Afterwards would be too
// late: whoever is far away couldn't get back in.
func try(ctx context.Context, path, version string) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	for n := 0; ; n++ {
		out, err := exec.CommandContext(ctx, path, "version").CombinedOutput()
		if errors.Is(err, syscall.ETXTBSY) && n < 20 {
			// Something else was started while the file was being written,
			// and has it open for another moment.
			time.Sleep(50 * time.Millisecond)
			continue
		}
		if err != nil {
			return fmt.Errorf("the new version doesn't run here, so the old one stays: %w", err)
		}
		if s := strings.TrimSpace(string(out)); s != "phoned "+version {
			return fmt.Errorf("the download is %q instead of version %s; try again in a few minutes", s, version)
		}
		return nil
	}
}

func fileName() (string, error) {
	switch runtime.GOARCH {
	case "arm64", "amd64":
		return "phoned-linux-" + runtime.GOARCH, nil
	case "arm":
		return "phoned-linux-armv7", nil
	}
	return "", fmt.Errorf("there's no ready-made phoned for this processor (%s); run the installer to build it", runtime.GOARCH)
}

func sumOf(sums []byte, name string) (string, error) {
	for sc := bufio.NewScanner(strings.NewReader(string(sums))); sc.Scan(); {
		if f := strings.Fields(sc.Text()); len(f) == 2 && strings.TrimPrefix(f[1], "*") == name && len(f[0]) == 64 {
			return strings.ToLower(f[0]), nil
		}
	}
	return "", fmt.Errorf("the update has no checksum for %s", name)
}

func open(ctx context.Context, url string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, err
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if res.StatusCode != http.StatusOK {
		res.Body.Close()
		return nil, fmt.Errorf("%s answered %s", req.URL.Host, res.Status)
	}
	return res, nil
}

func small(ctx context.Context, url string) ([]byte, error) {
	res, err := open(ctx, url)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	return io.ReadAll(io.LimitReader(res.Body, 64<<10))
}

// download writes url to w and returns its checksum. It gives up when nothing
// arrives for a minute.
func download(ctx context.Context, url string, w io.Writer, progress func(float64)) (string, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stuck := time.AfterFunc(time.Minute, cancel)
	defer stuck.Stop()
	res, err := open(ctx, url)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	sum, done, buf := sha256.New(), int64(0), make([]byte, 64<<10)
	for {
		n, err := res.Body.Read(buf)
		stuck.Reset(time.Minute)
		sum.Write(buf[:n])
		if _, err := w.Write(buf[:n]); err != nil {
			return "", err
		}
		if done += int64(n); done > maxSize {
			return "", errors.New("it's far too big")
		}
		if res.ContentLength > 0 {
			progress(float64(done) / float64(res.ContentLength))
		}
		if err == io.EOF {
			return hex.EncodeToString(sum.Sum(nil)), nil
		}
		if err != nil {
			return "", err
		}
	}
}
