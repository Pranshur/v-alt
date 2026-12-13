package media

import (
	"bufio"
	"bytes"
	"compress/gzip"
	_ "embed"
	"strings"
	"sync"
)

// Vague searches: sites match words literally, so "sunfox" misses "Sun-Fox". Each search also tries the
// spellings people write the same name in: joined-up words split ("sun fox", "sun-fox") and split words joined.
// The word list is a plain English dictionary, so a name made of real words splits and anything else is left alone.

//go:embed words.txt.gz
var wordsGz []byte

var (
	wordsOnce sync.Once
	words     map[string]bool
)

func isWord(w string) bool {
	wordsOnce.Do(func() {
		words = map[string]bool{}
		zr, err := gzip.NewReader(bytes.NewReader(wordsGz))
		if err != nil {
			return
		}
		sc := bufio.NewScanner(zr)
		for sc.Scan() {
			words[sc.Text()] = true
		}
	})
	return words[w] || (len(w) > 4 && strings.HasSuffix(w, "s") && words[w[:len(w)-1]])
}

// split breaks a joined-up word into the fewest real words of 3+ letters, at most three; nil when it can't.
func split(token string) []string {
	n := len(token)
	if n < 6 || n > 30 {
		return nil
	}
	best := make([][]string, n+1)
	best[0] = []string{}
	for end := 3; end <= n; end++ {
		for start := 0; start <= end-3; start++ {
			// The whole token as one piece isn't a split, even when it's a word itself ("moonman").
			if best[start] == nil || (start == 0 && end == n) || !isWord(token[start:end]) {
				continue
			}
			cand := append(append([]string{}, best[start]...), token[start:end])
			if best[end] == nil || len(cand) < len(best[end]) {
				best[end] = cand
			}
		}
	}
	if len(best[n]) < 2 || len(best[n]) > 3 {
		return nil
	}
	return best[n]
}

// squash lowercases and drops everything but letters and digits: "Sun-Fox: No Way Back" -> "sunfoxnowayback".
func squash(s string) string {
	var b strings.Builder
	for _, r := range fold(strings.ToLower(s)) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r > 127 {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// Relevant: a result found by another spelling only counts if its title holds every word typed, ignoring spaces and
// hyphens, so a split like "net flix" can't bring in noise.
func Relevant(title, query string) bool {
	t := squash(title)
	for _, w := range strings.Fields(strings.NewReplacer("-", "", ".", "", "'", "").Replace(strings.ToLower(query))) {
		if !strings.Contains(t, squash(w)) {
			return false
		}
	}
	return true
}

// fold writes accented letters plainly ("Pokémon" as "Pokemon", "Shippūden" as "Shippuden"): sites spell names
// both ways, and some match only one.
func fold(s string) string {
	if !strings.ContainsFunc(s, func(r rune) bool { return r > 127 }) {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		if p, ok := plainLetters[r]; ok {
			b.WriteString(p)
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

var plainLetters = func() map[rune]string {
	m := map[rune]string{'ß': "ss", 'æ': "ae", 'Æ': "AE", 'œ': "oe", 'Œ': "OE", 'ø': "o", 'Ø': "O", 'ł': "l", 'Ł': "L", 'đ': "d", 'Đ': "D"}
	for base, accented := range map[string]string{
		"a": "àáâãäåāăą", "A": "ÀÁÂÃÄÅĀĂĄ", "c": "çćč", "C": "ÇĆČ", "e": "èéêëēėęě", "E": "ÈÉÊËĒĖĘĚ", "i": "ìíîïīį", "I": "ÌÍÎÏĪĮ",
		"n": "ñńň", "N": "ÑŃŇ", "o": "òóôõöōő", "O": "ÒÓÔÕÖŌŐ", "s": "śšş", "S": "ŚŠŞ", "u": "ùúûüūůű", "U": "ÙÚÛÜŪŮŰ",
		"y": "ýÿ", "Y": "ÝŸ", "z": "źżž", "Z": "ŹŻŽ", "r": "ř", "R": "Ř", "t": "ť", "T": "Ť", "g": "ğ", "G": "Ğ",
	} {
		for _, r := range accented {
			m[r] = base
		}
	}
	return m
}()

// QueryVariants returns the search as typed plus up to two other spellings of it: written plainly when it has
// accents, apart, joined or hyphenated.
func QueryVariants(q string) []string {
	q = strings.Join(strings.Fields(strings.ToLower(q)), " ")
	out := []string{q}
	if p := fold(q); p != q {
		out = append(out, p)
	}
	add := func(v string) {
		v = strings.TrimSpace(v)
		for _, have := range out {
			if have == v {
				return
			}
		}
		if v != "" && len(out) < 3 {
			out = append(out, v)
		}
	}
	if strings.Contains(q, "-") {
		add(strings.ReplaceAll(q, "-", " "))
		add(strings.ReplaceAll(q, "-", ""))
		return out
	}
	spaced, hyphened, changed := []string{}, []string{}, false
	for _, tok := range strings.Fields(q) {
		if parts := split(tok); parts != nil {
			spaced = append(spaced, strings.Join(parts, " "))
			hyphened = append(hyphened, strings.Join(parts, "-"))
			changed = true
			continue
		}
		spaced = append(spaced, tok)
		hyphened = append(hyphened, tok)
	}
	if changed {
		add(strings.Join(hyphened, " "))
		add(strings.Join(spaced, " "))
	} else if f := strings.Fields(q); len(f) == 2 && len(f[0]) >= 3 && len(f[1]) >= 3 {
		// "sun fox" written apart: also as one word and hyphenated.
		add(f[0] + "-" + f[1])
		add(f[0] + f[1])
	}
	return out
}
