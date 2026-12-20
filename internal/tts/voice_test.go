package tts

import (
	"reflect"
	"strings"
	"testing"
)

func TestVoicePick(t *testing.T) {
	v := NewVoices("", "")
	cases := []struct {
		name, requested, lang, text, want string
	}{
		{"russian text", "", "", "Включи свет на кухне", DefaultVoiceRU},
		{"english text", "", "", "Turn on the kitchen light", DefaultVoiceEN},
		{"auto voice russian", "auto", "ru", "Привет", DefaultVoiceRU},
		{"auto voice english in ru pipeline", "auto", "ru-RU", "It is sunny", DefaultVoiceEN},
		{"AUTO case-insensitive", "AUTO", "", "Hello", DefaultVoiceEN},
		{"mixed text with cyrillic", "auto", "", "Включаю Spotify", DefaultVoiceRU},
		{"digits follow language hint ru", "", "ru", "21:30", DefaultVoiceRU},
		{"digits follow language hint en", "", "en-US", "21:30", DefaultVoiceEN},
		{"digits no hint", "", "", "42", DefaultVoiceEN},
		{"explicit voice wins over script", "en-GB-SoniaNeural", "", "Привет", "en-GB-SoniaNeural"},
		{"explicit ru voice", "ru-RU-DmitryNeural", "", "Hello", "ru-RU-DmitryNeural"},
		{"unknown voice falls back to auto", "kristin", "", "Привет", DefaultVoiceRU},
		{"unknown voice falls back to auto en", "kristin", "", "Hello", DefaultVoiceEN},
		{"ukrainian is cyrillic", "", "", "Привіт, світе", DefaultVoiceRU},
	}
	for _, c := range cases {
		if got := v.Pick(c.requested, c.lang, c.text); got != c.want {
			t.Errorf("%s: Pick(%q,%q,%q) = %q, want %q", c.name, c.requested, c.lang, c.text, got, c.want)
		}
	}
	custom := NewVoices("ru-RU-DmitryNeural", "en-US-AndrewNeural")
	if custom.Pick("", "", "Привет") != "ru-RU-DmitryNeural" || custom.Pick("", "", "Hi") != "en-US-AndrewNeural" {
		t.Error("custom voices ignored")
	}
}

func TestVoiceElementName(t *testing.T) {
	cases := map[string]string{
		"ru-RU-SvetlanaNeural":         "Microsoft Server Speech Text to Speech Voice (ru-RU, SvetlanaNeural)",
		"en-US-AvaNeural":              "Microsoft Server Speech Text to Speech Voice (en-US, AvaNeural)",
		"iu-Latn-CA-TaqqiqNeural":      "Microsoft Server Speech Text to Speech Voice (iu-Latn-CA, TaqqiqNeural)",
		"zh-CN-liaoning-XiaobeiNeural": "Microsoft Server Speech Text to Speech Voice (zh-CN-liaoning, XiaobeiNeural)",
		"Microsoft Server Speech Text to Speech Voice (de-DE, KatjaNeural)": "Microsoft Server Speech Text to Speech Voice (de-DE, KatjaNeural)",
	}
	for in, want := range cases {
		got, err := voiceElementName(in)
		if err != nil || got != want {
			t.Errorf("voiceElementName(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "auto", "kristin", "ru-RU", "en-US-Ava"} {
		if _, err := voiceElementName(bad); err == nil {
			t.Errorf("voiceElementName(%q) should fail", bad)
		}
	}
}

func TestSplitter(t *testing.T) {
	cases := []struct {
		name   string
		chunks []string
		want   []string
	}{
		{"one sentence per chunk", []string{"Привет. ", "Как дела? ", "Хорошо"}, []string{"Привет.", "Как дела?", "Хорошо"}},
		{"token stream", []string{"Сегодня", " хорошая", " погода.", " Завтра", " будет", " дождь", "."}, []string{"Сегодня хорошая погода.", "Завтра будет дождь."}},
		{"decimal not split", []string{"Температура 3.5 градуса. Ветер."}, []string{"Температура 3.5 градуса.", "Ветер."}},
		{"decimal across chunks", []string{"Это 3.", "5 градуса. Всё."}, []string{"Это 3.5 градуса.", "Всё."}},
		{"newline splits", []string{"Первый пункт\nВторой пункт\n"}, []string{"Первый пункт", "Второй пункт"}},
		{"quote stays with sentence", []string{"Он сказал: «Привет.» Потом ушёл."}, []string{"Он сказал: «Привет.»", "Потом ушёл."}},
		{"ellipsis", []string{"Ну... ладно. Пока"}, []string{"Ну...", "ладно.", "Пока"}},
		{"no speakable junk", []string{"... \n . \n"}, nil},
		{"no terminator", []string{"просто текст без точки"}, []string{"просто текст без точки"}},
	}
	for _, c := range cases {
		var s Splitter
		var got []string
		for _, ch := range c.chunks {
			got = append(got, s.Push(ch)...)
		}
		if rest := s.Flush(); rest != "" {
			got = append(got, rest)
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

func TestSplitByBytes(t *testing.T) {
	text := strings.Repeat("слово ", 1000) // 2 bytes/char in Cyrillic
	chunks := splitByBytes([]byte(text), 4096)
	if len(chunks) < 2 {
		t.Fatalf("expected several chunks, got %d", len(chunks))
	}
	var joined []string
	for _, c := range chunks {
		if len(c) > 4096 {
			t.Errorf("chunk of %d bytes", len(c))
		}
		if !strings.HasPrefix(string(c), "слово") || !strings.HasSuffix(string(c), "слово") {
			t.Errorf("chunk cut mid-word: %q...%q", c[:12], c[len(c)-12:])
		}
		joined = append(joined, string(c))
	}
	if got := strings.Join(joined, " "); got != strings.TrimSpace(text) {
		t.Error("chunks do not reassemble to the input")
	}
	// XML entities are never cut.
	esc := strings.Repeat("a &amp; ", 700)
	for _, c := range splitByBytes([]byte(esc), 4096) {
		if strings.Count(string(c), "&") != strings.Count(string(c), "&amp;") {
			t.Errorf("entity cut in %q", c[len(c)-10:])
		}
	}
}

func TestBuildSSML(t *testing.T) {
	got, err := BuildSSML("ru-RU-SvetlanaNeural", "+0%", "+0Hz", "+0%", xmlEscaper.Replace("a < b & c"))
	if err != nil {
		t.Fatal(err)
	}
	want := "<speak version='1.0' xmlns='http://www.w3.org/2001/10/synthesis' xml:lang='en-US'>" +
		"<voice name='Microsoft Server Speech Text to Speech Voice (ru-RU, SvetlanaNeural)'>" +
		"<prosody pitch='+0Hz' rate='+0%' volume='+0%'>a &lt; b &amp; c</prosody></voice></speak>"
	if got != want {
		t.Errorf("ssml:\n got %s\nwant %s", got, want)
	}
}
