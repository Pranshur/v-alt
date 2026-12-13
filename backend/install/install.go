// Package install is V-alt's install profile: where it keeps things on the Pi and the ports its parts use. The
// values are in profile.env, which deploy.sh, install.sh and the systemd units read too, so each lives in one place.
package install

import (
	_ "embed"
	"strings"
)

//go:embed profile.env
var profile string

// Values reads profile.env: KEY=value lines, # comments.
func Values() map[string]string {
	v := map[string]string{}
	for _, line := range strings.Split(profile, "\n") {
		if k, val, ok := strings.Cut(strings.TrimSpace(line), "="); ok && !strings.HasPrefix(k, "#") {
			v[k] = val
		}
	}
	return v
}

var p = Values()

var (
	State         = p["STATE"]          // V-alt's settings and what its parts share
	HomeState     = p["HOME_STATE"]     // the house's (lights, AC, remotes)
	LinksState    = p["LINKS_STATE"]    // how often each share link was opened
	Root          = p["ROOT"]           // where the drive is mounted
	AppAddr       = p["APP_ADDR"]       // V-alt, behind Tailscale
	LinksAddr     = p["LINKS_ADDR"]     // share links, behind Tailscale Funnel
	LinksPort     = p["LINKS_PORT"]     // the public port Funnel serves them on
	HomeAddr      = p["HOME_ADDR"]      // the house
	DownloadsAddr = p["DOWNLOADS_ADDR"] // the Downloads add-on
	MacAddr       = p["MAC_ADDR"]       // the Mac helper's port

	Units          = p["UNITS"]           // systemd's units: each person's V-alt, the network drives' mounts
	NetCreds       = p["NET_CREDS"]       // each network drive's sign-in, for root only
	TailscaleCerts = p["TAILSCALE_CERTS"] // the HTTPS certificate Tailscale keeps for the NAS
)

// Set when a release is built (-ldflags "-X vault/install.Version=v1.2.3 -X vault/install.Repo=owner/name"): which
// V-alt this is, and the GitHub repository its updates come from. A build from source says "dev".
var (
	Version = "dev"
	Repo    = "Pranshur/v-alt"
)
