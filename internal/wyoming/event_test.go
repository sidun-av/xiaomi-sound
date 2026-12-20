package wyoming

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"os"
	"reflect"
	"strings"
	"testing"
)

// Fixtures in testdata/ are produced by the reference Python library
// (testdata/gen_fixtures.py, wyoming 1.12.0): stream.bin holds the bytes
// wyoming.event.write_event emits for the events listed in events.json.

type fixtureEvent struct {
	Type       string          `json:"type"`
	Data       json.RawMessage `json:"data"`
	PayloadB64 *string         `json:"payload_b64"`
}

func loadFixture(t *testing.T) []fixtureEvent {
	t.Helper()
	raw, err := os.ReadFile("testdata/events.json")
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Version string         `json:"wyoming_version"`
		Events  []fixtureEvent `json:"events"`
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	return f.Events
}

func jsonEqual(t *testing.T, a, b []byte) bool {
	t.Helper()
	var x, y any
	if len(bytes.TrimSpace(a)) == 0 {
		a = []byte("{}")
	}
	if len(bytes.TrimSpace(b)) == 0 {
		b = []byte("{}")
	}
	if err := json.Unmarshal(a, &x); err != nil {
		t.Fatalf("bad json %q: %v", a, err)
	}
	if err := json.Unmarshal(b, &y); err != nil {
		t.Fatalf("bad json %q: %v", b, err)
	}
	return reflect.DeepEqual(x, y)
}

func TestReadPythonStream(t *testing.T) {
	want := loadFixture(t)
	raw, err := os.ReadFile("testdata/stream.bin")
	if err != nil {
		t.Fatal(err)
	}
	r := bufio.NewReader(bytes.NewReader(raw))
	for i, w := range want {
		got, err := ReadEvent(r)
		if err != nil {
			t.Fatalf("event %d (%s): %v", i, w.Type, err)
		}
		if got.Type != w.Type {
			t.Fatalf("event %d: type %q, want %q", i, got.Type, w.Type)
		}
		if !jsonEqual(t, got.Data, w.Data) {
			t.Errorf("event %d (%s): data %s, want %s", i, w.Type, got.Data, w.Data)
		}
		var wantPayload []byte
		if w.PayloadB64 != nil {
			wantPayload, _ = base64.StdEncoding.DecodeString(*w.PayloadB64)
		}
		if !bytes.Equal(got.Payload, wantPayload) {
			t.Errorf("event %d (%s): payload %d bytes, want %d", i, w.Type, len(got.Payload), len(wantPayload))
		}
	}
	if _, err := ReadEvent(r); !errors.Is(err, io.EOF) {
		t.Fatalf("after last event: %v, want io.EOF", err)
	}
}

// Go -> bytes must have the same wire structure as Python's: a header line with
// the same keys (type, version, data_length, payload_length) followed by the
// data block and payload of the announced lengths.
func TestWriteMatchesPythonStructure(t *testing.T) {
	want := loadFixture(t)
	pyRaw, err := os.ReadFile("testdata/stream.bin")
	if err != nil {
		t.Fatal(err)
	}
	var goBuf bytes.Buffer
	for _, w := range want {
		e := Event{Type: w.Type}
		if isNonEmptyObject(w.Data) {
			var c bytes.Buffer
			if err := json.Compact(&c, w.Data); err != nil {
				t.Fatal(err)
			}
			e.Data = c.Bytes()
		}
		if w.PayloadB64 != nil {
			e.Payload, _ = base64.StdEncoding.DecodeString(*w.PayloadB64)
		}
		if err := WriteEvent(&goBuf, e); err != nil {
			t.Fatal(err)
		}
	}
	py := splitWire(t, pyRaw)
	gg := splitWire(t, goBuf.Bytes())
	if len(py) != len(gg) {
		t.Fatalf("event count %d vs python %d", len(gg), len(py))
	}
	for i := range py {
		ph, gh := withoutKey(py[i].header, "data_length"), withoutKey(gg[i].header, "data_length")
		if !reflect.DeepEqual(ph, gh) {
			t.Errorf("event %d header %v, python %v", i, gg[i].header, py[i].header)
		}
		if !jsonEqual(t, py[i].data, gg[i].data) {
			t.Errorf("event %d data %s, python %s", i, gg[i].data, py[i].data)
		}
		if !bytes.Equal(py[i].payload, gg[i].payload) {
			t.Errorf("event %d payload differs", i)
		}
	}
	// Header key order must match too (type, version, data_length, payload_length).
	pyLines, goLines := headerLines(pyRaw), headerLines(goBuf.Bytes())
	for i := range pyLines {
		if keyOrder(pyLines[i]) != keyOrder(goLines[i]) {
			t.Errorf("header line %d key order: %s vs python %s", i, goLines[i], pyLines[i])
		}
	}
}

// keyOrder returns the top-level keys of a JSON object line in document order.
func keyOrder(line string) string {
	dec := json.NewDecoder(strings.NewReader(line))
	var keys []string
	if _, err := dec.Token(); err != nil {
		return err.Error()
	}
	for dec.More() {
		k, _ := dec.Token()
		keys = append(keys, k.(string))
		var skip json.RawMessage
		_ = dec.Decode(&skip)
	}
	return strings.Join(keys, ",")
}

func withoutKey(m map[string]any, k string) map[string]any {
	out := map[string]any{}
	for kk, v := range m {
		if kk != k {
			out[kk] = v
		}
	}
	return out
}

type wireEvent struct {
	header  map[string]any
	data    []byte
	payload []byte
}

func headerLines(raw []byte) []string {
	r := bufio.NewReader(bytes.NewReader(raw))
	var lines []string
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return lines
		}
		line = strings.TrimSuffix(line, "\n")
		var h struct {
			DL int `json:"data_length"`
			PL int `json:"payload_length"`
		}
		_ = json.Unmarshal([]byte(line), &h)
		_, _ = r.Discard(h.DL + h.PL)
		lines = append(lines, line)
	}
}

func splitWire(t *testing.T, raw []byte) []wireEvent {
	t.Helper()
	r := bufio.NewReader(bytes.NewReader(raw))
	var out []wireEvent
	for {
		line, err := r.ReadBytes('\n')
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		var h map[string]any
		if err := json.Unmarshal(line, &h); err != nil {
			t.Fatalf("header %q: %v", line, err)
		}
		we := wireEvent{header: h}
		if dl, ok := h["data_length"].(float64); ok {
			we.data = make([]byte, int(dl))
			if _, err := io.ReadFull(r, we.data); err != nil {
				t.Fatal(err)
			}
		}
		if pl, ok := h["payload_length"].(float64); ok {
			we.payload = make([]byte, int(pl))
			if _, err := io.ReadFull(r, we.payload); err != nil {
				t.Fatal(err)
			}
		}
		out = append(out, we)
	}
}

func TestRoundTripGo(t *testing.T) {
	var buf bytes.Buffer
	in := []Event{
		{Type: "describe"},
		mustEvent(t, TypeTranscript, Transcript{Text: "Привет <b>&</b> \"x\"\n", Language: "ru"}),
		{Type: TypeAudioChunk, Data: json.RawMessage(`{"rate":16000,"width":2,"channels":1}`), Payload: []byte("\n{\x00\xff")},
	}
	for _, e := range in {
		if err := WriteEvent(&buf, e); err != nil {
			t.Fatal(err)
		}
	}
	r := bufio.NewReader(&buf)
	for i, want := range in {
		got, err := ReadEvent(r)
		if err != nil {
			t.Fatalf("%d: %v", i, err)
		}
		if got.Type != want.Type || !bytes.Equal(got.Payload, want.Payload) || !jsonEqual(t, got.Data, want.Data) {
			t.Errorf("%d: got %+v, want %+v", i, got, want)
		}
	}
}

func TestReadLegacyInlineData(t *testing.T) {
	// Pre-1.5 writers put data inline in the header; a data_length block overlays it.
	in := `{"type":"transcript","data":{"text":"old","language":"en"}}` + "\n" +
		`{"type":"audio-start","data":{"rate":1,"width":2},"data_length":16}` + "\n" + `{"rate":16000,"x"}` // truncated on purpose below
	r := bufio.NewReader(strings.NewReader(in))
	e, err := ReadEvent(r)
	if err != nil || e.Type != "transcript" {
		t.Fatalf("%v %+v", err, e)
	}
	var tr Transcript
	if err := e.Decode(&tr); err != nil || tr.Text != "old" || tr.Language != "en" {
		t.Fatalf("inline data: %+v %v", tr, err)
	}

	in2 := `{"type":"audio-start","data":{"rate":1,"width":2},"data_length":28}` + "\n" + `{"rate":16000,"channels":1}   `
	e, err = ReadEvent(bufio.NewReader(strings.NewReader(in2)))
	if err != nil {
		t.Fatal(err)
	}
	var af AudioFormat
	if err := e.Decode(&af); err != nil || af.Rate != 16000 || af.Width != 2 || af.Channels != 1 {
		t.Fatalf("merged data: %+v %v", af, err)
	}
}

func TestReadErrors(t *testing.T) {
	cases := []struct {
		name, in string
		want     error
	}{
		{"clean eof", "", io.EOF},
		{"truncated header", `{"type":"x"`, io.ErrUnexpectedEOF},
		{"truncated payload", `{"type":"x","payload_length":10}` + "\nabc", io.ErrUnexpectedEOF},
		{"truncated data", `{"type":"x","data_length":10}` + "\nabc", io.ErrUnexpectedEOF},
		{"not json", "hello\n", ErrMalformed},
		{"no type", `{"version":"1"}` + "\n", ErrMalformed},
		{"huge payload", `{"type":"x","payload_length":999999999}` + "\n", ErrMalformed},
		{"negative length", `{"type":"x","payload_length":-1}` + "\n", ErrMalformed},
		{"bad data block", `{"type":"x","data_length":3}` + "\nabc", ErrMalformed},
	}
	for _, c := range cases {
		_, err := ReadEvent(bufio.NewReader(strings.NewReader(c.in)))
		if !errors.Is(err, c.want) {
			t.Errorf("%s: err %v, want %v", c.name, err, c.want)
		}
	}
	long := `{"type":"x","pad":"` + strings.Repeat("a", MaxHeaderBytes) + `"}` + "\n"
	if _, err := ReadEvent(bufio.NewReader(strings.NewReader(long))); !errors.Is(err, ErrMalformed) {
		t.Errorf("long header: %v", err)
	}
}

func mustEvent(t *testing.T, typ string, v any) Event {
	t.Helper()
	e, err := NewEvent(typ, v)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

// The Info event we build must have exactly the shape Python's Info.event()
// produces (same keys at every level), because the Python reader (used by Home
// Assistant) indexes into it.
func TestInfoShapeMatchesPython(t *testing.T) {
	raw, err := os.ReadFile("testdata/info.bin")
	if err != nil {
		t.Fatal(err)
	}
	py, err := ReadEvent(bufio.NewReader(bytes.NewReader(raw)))
	if err != nil {
		t.Fatal(err)
	}
	art := func(name, desc, ver string, a Attribution) Artifact {
		return Artifact{Name: name, Attribution: a, Installed: true, Description: desc, Version: ver}
	}
	info := Info{
		Asr: []AsrProgram{{
			Artifact: art("groq-whisper", "d", "1", Attribution{"Groq", "https://groq.com"}),
			Models: []AsrModel{{
				Artifact:  art("m", "md", "1.0", Attribution{"x", "y"}),
				Languages: []string{"ru", "en"},
			}},
			RequiresExternalVAD:     true,
			PrefersAutoGainEnabled:  true,
			PrefersNoiseReductionOn: true,
		}},
		Tts: []TtsProgram{{
			Artifact: art("edge-tts", "d", "1", Attribution{"Microsoft", "u"}),
			Voices: []TtsVoice{{
				Artifact:  art("auto", "Auto", "2.0", Attribution{"a", "b"}),
				Languages: []string{"ru-RU", "en-US"},
			}},
			SupportsSynthesizeStreams: true,
		}},
	}
	info.Normalize()
	ev := mustEvent(t, TypeInfo, info)
	if !jsonEqual(t, ev.Data, py.Data) {
		t.Errorf("info differs from python:\n go: %s\n py: %s", ev.Data, py.Data)
	}
}
