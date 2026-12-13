// Package lang reads languages as files and tracks name them ("en", "eng", "English") and says them one way: a
// two-letter code and an English name.
package lang

import "strings"

// Default is the languages wanted when the owner hasn't chosen: subtitles and sound in English first.
var Default = []string{"en"}

// Of reads a token (a file-name part, or a track's language tag) as a language: its code and name.
func Of(token string) (code, name string, ok bool) {
	l, ok := names[strings.ToLower(strings.TrimSpace(token))]
	return l[0], l[1], ok
}

// Is says whether a token names the language with this code.
func Is(token, code string) bool {
	c, _, ok := Of(token)
	return ok && c == code
}

// Words are the ways a language is written in a track's name, lower case: its codes and its name ("en", "eng",
// "english"), for a player that only has names to go by.
func Words(code string) []string {
	out := []string{code}
	if c := Code3(code); c != "" {
		out = append(out, c)
	}
	if _, name, ok := Of(code); ok {
		out = append(out, strings.ToLower(name))
	}
	return out
}

// Code3 is the three-letter code players expect in a track's language tag (ISO 639-2), for a two-letter one. Where
// a language has two (fre and fra), it's the one players most often write.
func Code3(code string) string {
	if c, ok := code3[code]; ok {
		return c
	}
	for token, l := range names {
		if len(token) == 3 && l[0] == code {
			return token
		}
	}
	return ""
}

var code3 = map[string]string{"fr": "fre", "de": "ger", "zh": "chi", "nl": "dut", "no": "nor"}

var names = map[string][2]string{ // a name's token: code, name
	"en": {"en", "English"}, "eng": {"en", "English"}, "english": {"en", "English"},
	"hi": {"hi", "Hindi"}, "hin": {"hi", "Hindi"}, "hindi": {"hi", "Hindi"},
	"es": {"es", "Spanish"}, "spa": {"es", "Spanish"}, "spanish": {"es", "Spanish"},
	"fr": {"fr", "French"}, "fre": {"fr", "French"}, "fra": {"fr", "French"}, "french": {"fr", "French"},
	"de": {"de", "German"}, "ger": {"de", "German"}, "deu": {"de", "German"}, "german": {"de", "German"},
	"it": {"it", "Italian"}, "ita": {"it", "Italian"}, "italian": {"it", "Italian"},
	"pt": {"pt", "Portuguese"}, "por": {"pt", "Portuguese"}, "portuguese": {"pt", "Portuguese"},
	"ja": {"ja", "Japanese"}, "jpn": {"ja", "Japanese"}, "japanese": {"ja", "Japanese"},
	"ko": {"ko", "Korean"}, "kor": {"ko", "Korean"}, "korean": {"ko", "Korean"},
	"zh": {"zh", "Chinese"}, "chi": {"zh", "Chinese"}, "zho": {"zh", "Chinese"}, "chinese": {"zh", "Chinese"}, "mandarin": {"zh", "Chinese"},
	"ar": {"ar", "Arabic"}, "ara": {"ar", "Arabic"}, "arabic": {"ar", "Arabic"},
	"ru": {"ru", "Russian"}, "rus": {"ru", "Russian"}, "russian": {"ru", "Russian"},
	"ta": {"ta", "Tamil"}, "tam": {"ta", "Tamil"}, "tamil": {"ta", "Tamil"},
	"te": {"te", "Telugu"}, "tel": {"te", "Telugu"}, "telugu": {"te", "Telugu"},
	"ml": {"ml", "Malayalam"}, "mal": {"ml", "Malayalam"}, "malayalam": {"ml", "Malayalam"},
	"kn": {"kn", "Kannada"}, "kan": {"kn", "Kannada"}, "kannada": {"kn", "Kannada"},
	"nl": {"nl", "Dutch"}, "dut": {"nl", "Dutch"}, "nld": {"nl", "Dutch"}, "dutch": {"nl", "Dutch"},
	"sv": {"sv", "Swedish"}, "swe": {"sv", "Swedish"}, "swedish": {"sv", "Swedish"},
	"no": {"no", "Norwegian"}, "nor": {"no", "Norwegian"}, "nob": {"no", "Norwegian"}, "norwegian": {"no", "Norwegian"},
	"da": {"da", "Danish"}, "dan": {"da", "Danish"}, "danish": {"da", "Danish"},
	"fi": {"fi", "Finnish"}, "fin": {"fi", "Finnish"}, "finnish": {"fi", "Finnish"},
	"pl": {"pl", "Polish"}, "pol": {"pl", "Polish"}, "polish": {"pl", "Polish"},
	"tr": {"tr", "Turkish"}, "tur": {"tr", "Turkish"}, "turkish": {"tr", "Turkish"},
	"he": {"he", "Hebrew"}, "heb": {"he", "Hebrew"}, "hebrew": {"he", "Hebrew"},
	"el": {"el", "Greek"}, "gre": {"el", "Greek"}, "ell": {"el", "Greek"}, "greek": {"el", "Greek"},
	"hu": {"hu", "Hungarian"}, "hun": {"hu", "Hungarian"}, "hungarian": {"hu", "Hungarian"},
	"cs": {"cs", "Czech"}, "cze": {"cs", "Czech"}, "ces": {"cs", "Czech"}, "czech": {"cs", "Czech"},
	"ro": {"ro", "Romanian"}, "rum": {"ro", "Romanian"}, "ron": {"ro", "Romanian"}, "romanian": {"ro", "Romanian"},
	"th": {"th", "Thai"}, "tha": {"th", "Thai"}, "thai": {"th", "Thai"},
	"vi": {"vi", "Vietnamese"}, "vie": {"vi", "Vietnamese"}, "vietnamese": {"vi", "Vietnamese"},
	"id": {"id", "Indonesian"}, "ind": {"id", "Indonesian"}, "indonesian": {"id", "Indonesian"},
	"ms": {"ms", "Malay"}, "may": {"ms", "Malay"}, "msa": {"ms", "Malay"}, "malay": {"ms", "Malay"},
	"fil": {"fil", "Filipino"}, "filipino": {"fil", "Filipino"},
	"bn": {"bn", "Bengali"}, "ben": {"bn", "Bengali"}, "bengali": {"bn", "Bengali"},
	"mr": {"mr", "Marathi"}, "mar": {"mr", "Marathi"}, "marathi": {"mr", "Marathi"},
	"ur": {"ur", "Urdu"}, "urd": {"ur", "Urdu"}, "urdu": {"ur", "Urdu"},
}
