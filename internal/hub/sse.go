package hub

import (
	"encoding/json"
	"sync"
)

type sseMsg struct {
	event string
	data  []byte
}

// broker fans SSE messages out to panel clients. Slow clients drop messages.
type broker struct {
	mu   sync.Mutex
	subs map[chan sseMsg]struct{}
}

func newBroker() *broker { return &broker{subs: map[chan sseMsg]struct{}{}} }

func (b *broker) subscribe() (chan sseMsg, func()) {
	ch := make(chan sseMsg, 64)
	b.mu.Lock()
	b.subs[ch] = struct{}{}
	b.mu.Unlock()
	return ch, func() {
		b.mu.Lock()
		delete(b.subs, ch)
		b.mu.Unlock()
	}
}

func (b *broker) count() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.subs)
}

func (b *broker) publish(event string, v any) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.subs) == 0 {
		return
	}
	data, err := json.Marshal(v)
	if err != nil {
		return
	}
	m := sseMsg{event, data}
	for ch := range b.subs {
		select {
		case ch <- m:
		default:
		}
	}
}
