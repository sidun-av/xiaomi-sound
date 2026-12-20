package stt

import (
	"context"
	"encoding/binary"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestWAVHeader(t *testing.T) {
	pcm := make([]byte, 3200)
	w := WAV(pcm, Audio{Rate: 16000, Width: 2, Channels: 1})
	if len(w) != 44+3200 {
		t.Fatalf("len %d", len(w))
	}
	if string(w[0:4]) != "RIFF" || string(w[8:16]) != "WAVEfmt " || string(w[36:40]) != "data" {
		t.Fatalf("bad header %q", w[:44])
	}
	le := binary.LittleEndian
	checks := map[string][2]uint32{
		"riff size":   {le.Uint32(w[4:]), 36 + 3200},
		"fmt size":    {le.Uint32(w[16:]), 16},
		"format":      {uint32(le.Uint16(w[20:])), 1},
		"channels":    {uint32(le.Uint16(w[22:])), 1},
		"rate":        {le.Uint32(w[24:]), 16000},
		"byte rate":   {le.Uint32(w[28:]), 32000},
		"block align": {uint32(le.Uint16(w[32:])), 2},
		"bits":        {uint32(le.Uint16(w[34:])), 16},
		"data size":   {le.Uint32(w[40:]), 3200},
	}
	for name, c := range checks {
		if c[0] != c[1] {
			t.Errorf("%s = %d, want %d", name, c[0], c[1])
		}
	}
}

func TestLanguageCode(t *testing.T) {
	for in, want := range map[string]string{"russian": "ru", "English": "en", "ru": "ru", "klingon": "", "": ""} {
		if got := LanguageCode(in); got != want {
			t.Errorf("LanguageCode(%q) = %q, want %q", in, got, want)
		}
	}
}

func newTestGroq(url string) *Groq {
	g := NewGroq("test-key", slog.New(slog.DiscardHandler))
	g.BaseURL = url
	g.Timeout = 2 * time.Second
	return g
}

func TestTranscribeRequestAndResponse(t *testing.T) {
	var gotAuth, gotCT string
	var form map[string]string
	var fileLen int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth, gotCT = r.Header.Get("Authorization"), r.Header.Get("Content-Type")
		if r.URL.Path != "/audio/transcriptions" {
			t.Errorf("path %s", r.URL.Path)
		}
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Error(err)
		}
		form = map[string]string{}
		for k, v := range r.MultipartForm.Value {
			form[k] = v[0]
		}
		f, _, err := r.FormFile("file")
		if err != nil {
			t.Error(err)
		} else {
			b, _ := io.ReadAll(f)
			fileLen = len(b)
		}
		_, _ = io.WriteString(w, `{"text":" Hello there. Привет.","language":"English","duration":1.5,
			"segments":[{"text":" Hello there.","no_speech_prob":0.01,"avg_logprob":-0.2},
			{"text":" Thanks for watching!","no_speech_prob":0.9,"avg_logprob":-1.5},
			{"text":" Привет.","no_speech_prob":0.1,"avg_logprob":-0.3}]}`)
	}))
	defer srv.Close()
	g := newTestGroq(srv.URL)
	g.Prompt = "Ava, Svetlana"
	res, err := g.Transcribe(context.Background(), make([]byte, 6400), Audio{16000, 2, 1})
	if err != nil {
		t.Fatal(err)
	}
	if gotAuth != "Bearer test-key" || !strings.HasPrefix(gotCT, "multipart/form-data") {
		t.Errorf("auth %q ct %q", gotAuth, gotCT)
	}
	if _, has := form["language"]; has {
		t.Error("language must not be sent (auto-detect)")
	}
	if form["model"] != "whisper-large-v3-turbo" || form["response_format"] != "verbose_json" || form["prompt"] != "Ava, Svetlana" {
		t.Errorf("form %v", form)
	}
	if fileLen != 44+6400 {
		t.Errorf("file %d bytes", fileLen)
	}
	if res.Text != "Hello there. Привет." || res.Language != "en" || res.Duration != 1.5 {
		t.Errorf("result %+v (hallucinated segment must be dropped)", res)
	}
}

func TestTranscribeRetriesTransientFailure(t *testing.T) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) == 1 {
			http.Error(w, `{"error":{"message":"overloaded"}}`, http.StatusServiceUnavailable)
			return
		}
		_, _ = io.WriteString(w, `{"text":"ok","language":"russian"}`)
	}))
	defer srv.Close()
	res, err := newTestGroq(srv.URL).Transcribe(context.Background(), make([]byte, 3200), Audio{16000, 2, 1})
	if err != nil || res.Text != "ok" || res.Language != "ru" {
		t.Fatalf("%+v %v", res, err)
	}
	if n.Load() != 2 {
		t.Errorf("attempts %d, want 2", n.Load())
	}
}

func TestTranscribeNoRetryOnClientError(t *testing.T) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		http.Error(w, `{"error":{"message":"invalid api key"}}`, http.StatusUnauthorized)
	}))
	defer srv.Close()
	_, err := newTestGroq(srv.URL).Transcribe(context.Background(), make([]byte, 3200), Audio{16000, 2, 1})
	if err == nil || !strings.Contains(err.Error(), "invalid api key") || strings.Contains(err.Error(), "test-key") {
		t.Fatalf("err %v", err)
	}
	if n.Load() != 1 {
		t.Errorf("attempts %d, want 1", n.Load())
	}
}

func TestTranscribeTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(1 * time.Second):
		}
	}))
	defer srv.Close()
	g := newTestGroq(srv.URL)
	g.Timeout = 100 * time.Millisecond
	start := time.Now()
	_, err := g.Transcribe(context.Background(), make([]byte, 3200), Audio{16000, 2, 1})
	if err == nil {
		t.Fatal("want timeout error")
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("took %v, expected ~2x100ms (one retry)", d)
	}
}

func TestTranscribeEmptyAndUnconfigured(t *testing.T) {
	g := NewGroq("", slog.New(slog.DiscardHandler))
	if _, err := g.Transcribe(context.Background(), []byte{1, 2}, Audio{16000, 2, 1}); err == nil {
		t.Error("unconfigured client must error")
	}
	g = newTestGroq("http://127.0.0.1:1")
	res, err := g.Transcribe(context.Background(), nil, Audio{16000, 2, 1})
	if err != nil || res.Text != "" {
		t.Errorf("empty audio: %+v %v", res, err)
	}
}
