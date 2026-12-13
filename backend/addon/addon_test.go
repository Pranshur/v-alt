package addon

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestTokenAndTell(t *testing.T) {
	state := t.TempDir()
	r := httptest.NewRequest("POST", "/", nil)
	if Verify(r, state) {
		t.Fatal("with no secret yet, nothing passes")
	}
	tok := MakeToken(state)
	if len(tok) < 32 || MakeToken(state) != tok || Token(state) != tok {
		t.Fatal("the secret is made once and kept")
	}
	r.Header.Set(Header, tok[:len(tok)-1]+"x")
	if Verify(r, state) {
		t.Fatal("a wrong secret passed")
	}
	got := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if Verify(r, state) {
			got = r.URL.Path
		}
	}))
	defer srv.Close()
	if err := Tell(srv.Listener.Addr().String(), state, "/internal/changed", nil); err != nil || got != "/internal/changed" {
		t.Fatalf("tell: %v %q", err, got)
	}
}
