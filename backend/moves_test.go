package main

import (
	"maps"
	"testing"
)

// A film's queue, Mac and subtitle records follow it when it's renamed or its folder moves, and go when it's gone.
func TestFilmRecordsFollowMoves(t *testing.T) {
	m := map[string]string{
		".nas_movies/Film 2020/Film.2020.mkv":   "waiting",
		".nas_movies/Other 2021/Other.2021.mkv": "done",
		".nas_movies/Gone 2019/Gone.2019.mkv":   "waiting",
	}
	changed := followMoves(m, []move{
		{From: ".nas_movies/Film 2020", To: ".nas_movies/Film (2020)"},
		{From: ".nas_movies/Gone 2019/Gone.2019.mkv", To: ""},
	})
	want := map[string]string{
		".nas_movies/Film (2020)/Film.2020.mkv": "waiting",
		".nas_movies/Other 2021/Other.2021.mkv": "done",
	}
	if !changed || !maps.Equal(m, want) {
		t.Errorf("after the moves: %v", m)
	}
	if followMoves(m, []move{{From: ".nas_movies/Elsewhere", To: ".nas_movies/There"}}) {
		t.Error("a move of something else changes nothing")
	}
}
