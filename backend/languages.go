package main

import (
	"path/filepath"
	"sync"
	"time"

	"vault/helpers"
	"vault/lang"
)

// The languages wanted, first first: the owner's subtitle languages (NAS → Services → Subtitles), or lang.Default.
// The first is the one played and turned on by itself: its sound track first when a film is repackaged, its
// subtitles on when a film starts (on the phone, the TV and the Mac helper's copies alike), and an unlabelled
// subtitle file is taken to be in it. Every V-alt (a person's too) reads the owner's choice.
var languages struct {
	mu   sync.Mutex
	file string    // the owner's languages.json
	read time.Time // when they were last read; read again a minute later, or at once after a change
	list []string
}

// languagesFile is the languages on their own, readable by everyone's V-alt: the subtitle settings beside them hold
// a password, so only the owner's may read those.
const languagesFile = "languages.json"

// useLanguagesOf sets the owner's state folder, where languagesFile is.
func useLanguagesOf(ownerState string) {
	languages.mu.Lock()
	defer languages.mu.Unlock()
	languages.file, languages.read = filepath.Join(ownerState, languagesFile), time.Time{}
}

// saveLanguages writes the owner's choice (nil for none: lang.Default) where everyone's V-alt reads it.
func saveLanguages(state string, list []string) error {
	languages.mu.Lock()
	languages.read = time.Time{}
	languages.mu.Unlock()
	if list == nil {
		list = []string{}
	}
	return helpers.WriteJSONFile(filepath.Join(state, languagesFile), list, 0o644)
}

func preferredLangs() []string {
	languages.mu.Lock()
	defer languages.mu.Unlock()
	if time.Since(languages.read) > time.Minute {
		languages.list = nil
		if languages.file != "" {
			helpers.ReadJSONFile(languages.file, &languages.list)
		}
		languages.read = time.Now()
	}
	if len(languages.list) == 0 {
		return lang.Default
	}
	return languages.list
}

func preferredLang() string { return preferredLangs()[0] }

// ownerState is the owner's state folder: this V-alt's own, or for a person's V-alt, the owner's above it.
func (s *server) ownerState() string {
	if s.cfg.member {
		return filepath.Dir(filepath.Dir(s.cfg.state))
	}
	return s.cfg.state
}
