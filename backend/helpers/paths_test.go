package helpers

import "testing"

func TestSafePath(t *testing.T) {
	for p, want := range map[string]string{
		"": ".", "/": ".", "Photos/a.jpg": "Photos/a.jpg", "/Photos/": "Photos", ".nas_movies/Film.mkv": ".nas_movies/Film.mkv",
		"../etc": "", "a/../b": "", ".vault/x": "", ".nas_users/ana": "", "Photos/.hidden": "", "lost+found/x": "",
		"Photos/.nas_movies": "", "a//b": "", "\xff": "",
	} {
		got, ok := SafePath(p)
		if (want == "") == ok || got != want {
			t.Errorf("SafePath(%q) = %q, %v; want %q", p, got, ok, want)
		}
	}
}
