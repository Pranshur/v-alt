// Package statefile names the files in V-alt's state folder (/var/lib/vault) that more than one program reads: the
// owner's V-alt, each person's V-alt, `vault users` (run as root), the nightly backup, and the Downloads add-on. Each
// is typed once here, as a Doc: read with Load, changed with Update under a lock all of them respect. A file only
// one program reads stays beside that program.
package statefile

import (
	"path/filepath"
	"slices"

	"vault/helpers"
)

// Users is users.json, in the owner's state folder: the people on this NAS, the folders shared with them, and those
// removed lately. The owner's V-alt writes it; `vault users` reads it to set up each person's V-alt; the backup
// reads who's left out of it.
type Users struct {
	Members []Member  `json:"members"`
	Shares  []Share   `json:"shares"`
	Removed []Removed `json:"removed,omitempty"`
}

func UsersFile(dir string) helpers.Doc[Users] {
	return helpers.Doc[Users]{Path: filepath.Join(dir, "users.json"), Perm: 0o644}
}

// Member is someone the owner added. Each has their own V-alt, on their own port, and their own space on the drive.
type Member struct {
	ID    string `json:"id"`
	Login string `json:"login"`
	Name  string `json:"name"`
	Port  int    `json:"port"`
	Quota int64  `json:"quota"` // bytes; 0 for no limit
	Added int64  `json:"added"`
	Media bool   `json:"media,omitempty"` // can watch the film and series library, and add to it
	Home  bool   `json:"home,omitempty"`  // can use the house's lights, AC and remotes
	// NoBackup leaves their space out of the nightly backup (it's in by default).
	NoBackup bool `json:"noBackup,omitempty"`
}

// Owner is the NAS owner, as someone a person shares with.
const Owner = "owner"

// Share is a folder shared with people.
type Share struct {
	Name    string   `json:"name"`
	Owner   string   `json:"owner,omitempty"`   // who shares it: a person's id, or empty for the NAS owner
	Members []string `json:"members"`           // their ids; Owner for the NAS owner, in a person's share
	Editors []string `json:"editors,omitempty"` // those of them who can change it; the rest only open it
	Path    string   `json:"path,omitempty"`    // what's shared; empty for a new Shared/<name> of the owner's
}

// Source is the folder on the drive a share shows.
func (sh Share) Source() string {
	if sh.Path != "" {
		return sh.Path
	}
	return "Shared/" + sh.Name
}

// Editor says whether someone can change what's in the share.
func (sh Share) Editor(id string) bool { return slices.Contains(sh.Editors, id) }

// By is who shares it: a person's id, or Owner.
func (sh Share) By() string {
	if sh.Owner == "" {
		return Owner
	}
	return sh.Owner
}

// Removed is someone removed: their space is kept, in .nas_users/Removed, for 30 days in case they're wanted back,
// then deleted.
type Removed struct {
	Member
	Folder    string `json:"folder"` // their space, now in the removed folder
	RemovedAt int64  `json:"removedAt"`
	Warned    bool   `json:"warned,omitempty"` // the owner was told it's about to go
}

// Access is access.json, in a person's state folder: what the owner gave them. `vault users` writes it; their V-alt
// reads it.
type Access struct {
	Media     bool `json:"media"`
	Home      bool `json:"home"`
	Downloads bool `json:"downloads"`
}

func AccessFile(dir string) helpers.Doc[Access] {
	return helpers.Doc[Access]{Path: filepath.Join(dir, "access.json"), Perm: 0o600}
}

// Search is search.json: where the Torznab search service (Jackett) listens, and its key. Written by hand when it's
// installed (vault-downloads/README.md); the add-on searches with it; V-alt says whether it's set up.
type Search struct {
	URL string `json:"url"`
	Key string `json:"key"`
}

func SearchFile(dir string) helpers.Doc[Search] {
	return helpers.Doc[Search]{Path: filepath.Join(dir, "search.json"), Perm: 0o600}
}

// Torrents is torrents.json: how to reach Transmission's control port. Written by hand when it's installed
// (vault-downloads/README.md); the add-on downloads with it; V-alt says whether it's set up.
type Torrents struct {
	URL  string `json:"url"`
	User string `json:"user"`
	Pass string `json:"pass"`
}

func TorrentsFile(dir string) helpers.Doc[Torrents] {
	return helpers.Doc[Torrents]{Path: filepath.Join(dir, "torrents.json"), Perm: 0o600}
}
