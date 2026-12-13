package media

import (
	"encoding/json"
	"os"
	"testing"
)

// Release names, as both readers must read them: this one (the library, and the Downloads add-on picking an
// episode out of a pack) and the web app's (frontend/web/src/helpers/titles.js, tested on the same file).
func TestReleaseNamesShared(t *testing.T) {
	b, err := os.ReadFile("testdata/release-names.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name, Title, Year string
		Season, Episode   int
	}
	if err := json.Unmarshal(b, &cases); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		title, year, season, episode := ParseTitle(c.Name)
		if title != c.Title || year != c.Year || season != c.Season || episode != c.Episode {
			t.Errorf("%s: %q %q S%d E%d, want %q %q S%d E%d", c.Name, title, year, season, episode, c.Title, c.Year, c.Season, c.Episode)
		}
	}
}
