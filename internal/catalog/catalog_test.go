package catalog

import (
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"

	"phoned/internal/gateway"
	"phoned/internal/state"
)

// Every app in the store has to be complete: people see all of this.
func TestEntries(t *testing.T) {
	ui, err := os.ReadFile("../../web/js/core.js")
	if err != nil {
		t.Fatal(err)
	}
	if len(All()) == 0 {
		t.Fatal("the store is empty")
	}
	for _, e := range All() {
		for field, v := range map[string]string{"name": e.Name, "version": e.Version, "category": e.Category, "tagline": e.Tagline,
			"about": e.About, "size": e.Size, "homepage": e.Homepage, "cmd": e.Cmd, "icon": e.Icon, "color": e.Color} {
			if v == "" {
				t.Errorf("%s: no %s", e.ID, field)
			}
		}
		if !state.ValidID(e.ID) || !regexp.MustCompile(`^#[0-9a-f]{6}$`).MatchString(e.Color) || !strings.HasPrefix(e.Homepage, "https://") {
			t.Errorf("%s: bad id, color or homepage", e.ID)
		}
		if !strings.Contains(string(ui), "\n  "+e.Icon+": '") {
			t.Errorf("%s: the UI has no icon named %s", e.ID, e.Icon)
		}
		app := e.App(e.ID)
		if (app.Kind == state.KindWeb) != (app.Web != "") {
			t.Errorf("%s: kind is %q but web is %q", e.ID, app.Kind, app.Web)
		}
		if err := gateway.Check(app); err != nil {
			t.Errorf("%s: %v", e.ID, err)
		}
		cmd := exec.Command("sh", "-n")
		cmd.Stdin = strings.NewReader(e.Script)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("%s: install.sh doesn't parse: %s", e.ID, out)
		}
		own, err := files.ReadFile("apps/" + e.ID + "/install.sh")
		if err != nil {
			t.Fatal(err)
		}
		// A download without checksums for both processors isn't pinned.
		if n := strings.Count(string(own), "fetch "); n > 0 && len(regexp.MustCompile(`\b[0-9a-f]{64}\b`).FindAll(own, -1)) != 2*n {
			t.Errorf("%s: downloads need one checksum each for arm64 and amd64", e.ID)
		}
	}
}
