package lang

import (
	"slices"
	"testing"
)

func TestLang(t *testing.T) {
	for _, tok := range []string{"en", "eng", "English", " ENG "} {
		if !Is(tok, "en") {
			t.Errorf("%q is English", tok)
		}
	}
	if Is("hin", "en") || !Is("hin", "hi") {
		t.Error("Hindi")
	}
	if Code3("fr") != "fre" || Code3("hi") != "hin" || Code3("en") != "eng" {
		t.Errorf("Code3: %s %s %s", Code3("fr"), Code3("hi"), Code3("en"))
	}
	if got := Words("hi"); !slices.Equal(got, []string{"hi", "hin", "hindi"}) {
		t.Errorf("Words: %v", got)
	}
}
