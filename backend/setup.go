package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"syscall"
	"vault/statefile"

	"vault/helpers"
	"vault/install"
	"vault/media"
	"vault/nas"
)

// runUsers is `vault users`, run as root whenever users.json changes: it gives each person their folders and their
// own Vault, and stops the Vault of anyone removed. Their files are never deleted here.
func runUsers(args []string) {
	fl := flag.NewFlagSet("users", flag.ExitOnError)
	state := fl.String("state", install.State, "V-alt's state folder")
	root := fl.String("root", install.Root, "the storage drive")
	units := fl.String("units", install.Units, "where each person's shared-folder settings are written")
	_ = fl.Parse(args)
	if !helpers.IsMounted(*root) {
		log.Print("users: the drive isn't mounted; nothing to do until it is")
		return
	}
	// Files belong to the user Vault runs as, the owner of its state folder.
	st, err := os.Stat(*state)
	if err != nil {
		log.Fatal(err)
	}
	sys := st.Sys().(*syscall.Stat_t)
	uid, gid := int(sys.Uid), int(sys.Gid)
	mk := func(p string, mode os.FileMode) {
		if err := os.MkdirAll(p, mode); err != nil {
			log.Printf("users: %v", err)
		}
		_ = os.Chown(p, uid, gid)
	}
	// The parents too: made by root they'd be root's, and a person's Vault couldn't get through to its own folders.
	mk(filepath.Join(*root, "Shared"), 0o755)
	mk(filepath.Join(*root, usersDir), 0o755)
	mk(filepath.Join(*state, "users"), 0o755)
	mk(filepath.Join(*root, media.MoviesDir), 0o755)
	mk(filepath.Join(*root, media.ShowsDir), 0o755)
	doc := loadUsers(*state)
	list := doc.Members
	for _, sh := range doc.Shares {
		if validShare(sh.Name) && sh.Path == "" {
			mk(filepath.Join(*root, "Shared", sh.Name), 0o755)
		}
	}
	reloaded := false
	want := map[string]bool{}
	for _, m := range list {
		if !regexp.MustCompile(`^[a-z0-9-]{1,24}$`).MatchString(m.ID) || m.Port < firstPort || m.Port > 65535 {
			log.Printf("users: skipping a bad entry %q", m.ID)
			continue
		}
		want[m.ID] = true
		mk(filepath.Join(*root, usersDir, m.ID), 0o755)
		mk(filepath.Join(*root, usersDir, m.ID, "Shared"), 0o755) // where their shared folders appear in their space
		// Their shared folders: a mount point for each they're in; empty ones they've left are tidied away.
		in := map[string]bool{}
		for _, sh := range doc.Shares {
			for _, id := range sh.Members {
				if id == m.ID && validShare(sh.Name) {
					in[sh.Name] = true
					mount := filepath.Join(*root, usersDir, m.ID, "Shared", sh.Name)
					if st, err := os.Stat(filepath.Join(*root, sh.Source())); err == nil && st.Mode().IsRegular() {
						// A shared file is plugged in over an empty file of its own.
						if f, err := os.OpenFile(mount, os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
							f.Close()
							_ = os.Chown(mount, uid, gid)
						}
					} else {
						mk(mount, 0o755)
					}
				}
			}
		}
		if old, err := os.ReadDir(filepath.Join(*root, usersDir, m.ID, "Shared")); err == nil {
			for _, e := range old {
				if in[e.Name()] {
					continue
				}
				// Only empty mount points: a folder with nothing in it, or a file of nothing.
				if info, err := e.Info(); err == nil && (e.IsDir() || (info.Mode().IsRegular() && info.Size() == 0)) {
					_ = os.Remove(filepath.Join(*root, usersDir, m.ID, "Shared", e.Name()))
				}
			}
		}
		// Where the media library appears in their space, with media access; tidied away without.
		for _, d := range []string{media.MoviesDir, media.ShowsDir} {
			if p := filepath.Join(*root, usersDir, m.ID, d); m.Media {
				mk(p, 0o755)
			} else {
				_ = os.Remove(p) // only if empty
			}
		}
		dropDir := filepath.Join(*units, "vault@"+m.ID+".service.d")
		drop := shareDropIn(*root, m, doc.Shares)
		dropChanged := false
		if have, _ := os.ReadFile(filepath.Join(dropDir, "shares.conf")); string(have) != drop {
			_ = os.MkdirAll(dropDir, 0o755)
			if err := helpers.WriteFileAtomic(filepath.Join(dropDir, "shares.conf"), []byte(drop), 0o644); err != nil {
				log.Printf("users: %v", err)
				continue
			}
			dropChanged = true
			if !reloaded {
				systemctl("daemon-reload")
				reloaded = true
			}
		}
		dir := filepath.Join(*state, "users", m.ID)
		mk(dir, 0o700)
		// Their shared folders, for their Vault to show, and the film database key, so their library has posters too.
		access, want := statefile.AccessFile(dir), statefile.Access{Media: m.Media, Home: m.Home, Downloads: m.Media && addonsOf(*state).Downloads}
		if have, ok := access.Load(); !ok || have != want {
			if err := helpers.WriteJSONFile(access.Path, want, access.Perm); err != nil {
				log.Printf("users: %v", err)
			}
			_ = os.Chown(access.Path, uid, gid)
		}
		if b, err := json.Marshal(memberShares(m.ID, doc)); err == nil {
			if have, _ := os.ReadFile(filepath.Join(dir, "shares.json")); string(have) != string(b) {
				_ = helpers.WriteFileAtomic(filepath.Join(dir, "shares.json"), b, 0o600)
				_ = os.Chown(filepath.Join(dir, "shares.json"), uid, gid)
			}
		}
		if b, err := os.ReadFile(filepath.Join(*state, "tmdb.json")); err == nil {
			_ = helpers.WriteFileAtomic(filepath.Join(dir, "tmdb.json"), b, 0o600)
			_ = os.Chown(filepath.Join(dir, "tmdb.json"), uid, gid)
		} else {
			_ = os.Remove(filepath.Join(dir, "tmdb.json")) // the owner removed the key
		}
		env := fmt.Sprintf("VAULT_LOGIN=%s\nVAULT_NAME=\"%s\"\nVAULT_PORT=%d\nVAULT_QUOTA=%d\n", m.Login, m.Name, m.Port, m.Quota)
		envPath := filepath.Join(dir, "env")
		old, _ := os.ReadFile(envPath)
		if string(old) != env || dropChanged {
			if err := helpers.WriteFileAtomic(envPath, []byte(env), 0o644); err != nil {
				log.Printf("users: %v", err)
				continue
			}
			systemctl("enable", "vault@"+m.ID+".service")
			systemctl("restart", "vault@"+m.ID+".service")
		} else {
			systemctl("start", "vault@"+m.ID+".service")
		}
	}
	// Stop the Vaults of people who were removed.
	entries, _ := os.ReadDir(filepath.Join(*state, "users"))
	var gone []string
	for _, e := range entries {
		if e.IsDir() && !want[e.Name()] {
			gone = append(gone, e.Name())
		}
	}
	sort.Strings(gone)
	for _, id := range gone {
		if _, err := os.Stat(filepath.Join(*state, "users", id, "env")); err != nil {
			continue
		}
		systemctl("disable", "--now", "vault@"+id+".service")
		_ = os.Remove(filepath.Join(*state, "users", id, "env"))
		_ = os.RemoveAll(filepath.Join(*units, "vault@"+id+".service.d"))
	}
}

func systemctl(args ...string) {
	if err := nas.Systemctl(args...); err != nil {
		log.Printf("%v", err)
	}
}
