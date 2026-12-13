package install

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Every value is set, and the unit files take paths and ports from the profile rather than writing them out.
func TestProfile(t *testing.T) {
	for k, v := range map[string]string{"STATE": State, "HOME_STATE": HomeState, "LINKS_STATE": LinksState, "ROOT": Root, "APP_ADDR": AppAddr,
		"LINKS_ADDR": LinksAddr, "LINKS_PORT": LinksPort, "HOME_ADDR": HomeAddr, "DOWNLOADS_ADDR": DownloadsAddr, "MAC_ADDR": MacAddr,
		"UNITS": Units, "NET_CREDS": NetCreds, "TAILSCALE_CERTS": TailscaleCerts} {
		if v == "" {
			t.Errorf("%s isn't in profile.env", k)
		}
	}
	known := Values()
	for _, k := range []string{"OWNER", "HOST", "USER"} { // from deploy.env or the installer
		known[k] = "x"
	}
	units, _ := filepath.Glob("../systemd/*")
	more, _ := filepath.Glob("../../vault-downloads/systemd/*.service")
	written := regexp.MustCompile(`/var/lib/vault|/mnt/nas|127\.0\.0\.1:\d+`)
	for _, u := range append(units, more...) {
		b, _ := os.ReadFile(u)
		for _, line := range strings.Split(string(b), "\n") {
			if strings.HasPrefix(line, "#") {
				continue
			}
			if m := written.FindString(line); m != "" {
				t.Errorf("%s: %q is written out; use its @KEY@ from profile.env", filepath.Base(u), m)
			}
			for _, m := range regexp.MustCompile(`@([A-Z_]+)@`).FindAllStringSubmatch(line, -1) {
				if known[m[1]] == "" {
					t.Errorf("%s: @%s@ isn't in profile.env", filepath.Base(u), m[1])
				}
			}
		}
	}
}
