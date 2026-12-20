package hub

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// A typed question goes to HA's conversation agent with the configured agent/device, keeps the
// conversation between questions, shows both bubbles and speaks the reply via the satellite.
func TestAskConversationAndReply(t *testing.T) {
	var mu sync.Mutex
	var convs []map[string]any
	var announced []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok-ha" {
			http.Error(w, "no", 401)
			return
		}
		var b map[string]any
		_ = json.NewDecoder(r.Body).Decode(&b)
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/api/conversation/process":
			convs = append(convs, b)
			_, _ = w.Write([]byte(`{"conversation_id":"c-1","response":{"speech":{"plain":{"speech":"Привет! Чем помочь?"}}}}`))
		case "/api/services/assist_satellite/announce":
			announced = append(announced, b)
			_, _ = w.Write([]byte(`[]`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	r := newRig(t, func(c *Config) {
		c.HAURL, c.HAToken = srv.URL, "tok-ha"
		c.HASatellite, c.HAAgent, c.HADeviceID = "assist_satellite.x", "conversation.agent", "dev-1"
	})

	for i := 0; i < 2; i++ {
		if c, b := do(t, "POST", r.base+"/api/ask", `{"text":" Привет ","lang":"ru"}`, nil); c != 200 {
			t.Fatalf("ask %d: %d %s", i, c, b)
		}
	}
	waitFor(t, "reply spoken twice", 3*time.Second, func() bool { mu.Lock(); defer mu.Unlock(); return len(announced) == 2 })

	mu.Lock()
	defer mu.Unlock()
	if convs[0]["agent_id"] != "conversation.agent" || convs[0]["device_id"] != "dev-1" || convs[0]["language"] != "ru" || convs[0]["text"] != "Привет" {
		t.Fatalf("first request %v", convs[0])
	}
	if _, ok := convs[0]["conversation_id"]; ok {
		t.Fatalf("first question must start a new conversation: %v", convs[0])
	}
	if convs[1]["conversation_id"] != "c-1" {
		t.Fatalf("second question must continue the conversation: %v", convs[1])
	}
	if announced[0]["entity_id"] != "assist_satellite.x" || announced[0]["message"] != "Привет! Чем помочь?" || announced[0]["preannounce"] != false {
		t.Fatalf("announce %v", announced[0])
	}
	h := r.h
	h.mu.Lock()
	v := h.voiceSt
	h.mu.Unlock()
	if v.LastText != "Привет" || v.LastReply != "Привет! Чем помочь?" {
		t.Fatalf("voice status %+v", v)
	}
}
