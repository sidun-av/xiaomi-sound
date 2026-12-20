// Package wyoming implements the Wyoming peer-to-peer voice protocol
// (https://github.com/OHF-Voice/wyoming): a JSONL header line, an optional
// JSON data block and an optional binary payload, over any byte stream.
//
// Wire format of one event:
//
//	{"type": "...", "version": "...", "data_length": N, "payload_length": M}\n
//	<N bytes of UTF-8 JSON object: the event data>
//	<M bytes of binary payload>
//
// data_length / payload_length are omitted when zero. Older writers put the data
// object inline in the header as "data"; readers accept both and merge them, as
// the Python implementation does.
package wyoming

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// Version is the protocol library version written in the "version" header field
// (informational; peers ignore it).
const Version = "1.12.0"

// Limits protecting the server from malformed or hostile peers.
const (
	MaxHeaderBytes  = 1 << 20  // header JSON line
	MaxDataBytes    = 4 << 20  // data JSON block
	MaxPayloadBytes = 16 << 20 // binary payload (audio chunk)
)

// Event is one Wyoming message.
type Event struct {
	Type string
	// Data is the (merged) JSON object of the event, or nil when empty.
	Data    json.RawMessage
	Payload []byte
}

// NewEvent builds an event whose data is the JSON encoding of v (nil for none).
func NewEvent(typ string, v any) (Event, error) {
	e := Event{Type: typ}
	if v == nil {
		return e, nil
	}
	b, err := marshal(v)
	if err != nil {
		return Event{}, err
	}
	if string(b) != "{}" && string(b) != "null" {
		e.Data = b
	}
	return e, nil
}

// Decode unmarshals the event data into v. An event without data decodes as {}.
func (e Event) Decode(v any) error {
	if len(e.Data) == 0 {
		return json.Unmarshal([]byte("{}"), v)
	}
	return json.Unmarshal(e.Data, v)
}

type header struct {
	Type          string          `json:"type"`
	Version       string          `json:"version,omitempty"`
	Data          json.RawMessage `json:"data,omitempty"`
	DataLength    int             `json:"data_length,omitempty"`
	PayloadLength int             `json:"payload_length,omitempty"`
}

// ErrMalformed marks a protocol violation (not a plain I/O error).
var ErrMalformed = errors.New("wyoming: malformed event")

// ReadEvent reads the next event. It returns io.EOF only on a clean end of
// stream between events; a stream that ends mid-event yields
// io.ErrUnexpectedEOF.
func ReadEvent(r *bufio.Reader) (Event, error) {
	line, err := readLine(r, MaxHeaderBytes)
	if err != nil {
		return Event{}, err
	}
	var h header
	if err := json.Unmarshal(line, &h); err != nil {
		return Event{}, fmt.Errorf("%w: header: %v", ErrMalformed, err)
	}
	if h.Type == "" {
		return Event{}, fmt.Errorf("%w: header without type", ErrMalformed)
	}
	if h.DataLength < 0 || h.PayloadLength < 0 {
		return Event{}, fmt.Errorf("%w: negative length", ErrMalformed)
	}
	if h.DataLength > MaxDataBytes || h.PayloadLength > MaxPayloadBytes {
		return Event{}, fmt.Errorf("%w: data/payload too large (%d/%d)", ErrMalformed, h.DataLength, h.PayloadLength)
	}
	ev := Event{Type: h.Type}
	if isNonEmptyObject(h.Data) {
		ev.Data = h.Data
	}
	if h.DataLength > 0 {
		buf := make([]byte, h.DataLength)
		if _, err := io.ReadFull(r, buf); err != nil {
			return Event{}, midEvent(err)
		}
		merged, err := mergeData(ev.Data, buf)
		if err != nil {
			return Event{}, err
		}
		ev.Data = merged
	}
	if h.PayloadLength > 0 {
		ev.Payload = make([]byte, h.PayloadLength)
		if _, err := io.ReadFull(r, ev.Payload); err != nil {
			return Event{}, midEvent(err)
		}
	}
	return ev, nil
}

func midEvent(err error) error {
	if errors.Is(err, io.EOF) {
		return io.ErrUnexpectedEOF
	}
	return err
}

func isNonEmptyObject(b json.RawMessage) bool {
	t := bytes.TrimSpace(b)
	return len(t) > 0 && string(t) != "null" && string(t) != "{}"
}

// mergeData overlays the data block on the inline header data (top-level keys
// of the data block win), like Python's dict.update.
func mergeData(inline json.RawMessage, block []byte) (json.RawMessage, error) {
	var blockMap map[string]json.RawMessage
	if err := json.Unmarshal(block, &blockMap); err != nil {
		return nil, fmt.Errorf("%w: data block: %v", ErrMalformed, err)
	}
	if !isNonEmptyObject(inline) {
		if len(blockMap) == 0 {
			return nil, nil
		}
		return json.RawMessage(block), nil
	}
	var inlineMap map[string]json.RawMessage
	if err := json.Unmarshal(inline, &inlineMap); err != nil {
		return nil, fmt.Errorf("%w: inline data: %v", ErrMalformed, err)
	}
	for k, v := range blockMap {
		inlineMap[k] = v
	}
	out, err := json.Marshal(inlineMap)
	if err != nil {
		return nil, err
	}
	return out, nil
}

// readLine reads up to and excluding '\n', rejecting lines over limit bytes.
func readLine(r *bufio.Reader, limit int) ([]byte, error) {
	var out []byte
	for {
		frag, err := r.ReadSlice('\n')
		out = append(out, frag...)
		if len(out) > limit+1 {
			return nil, fmt.Errorf("%w: header line longer than %d bytes", ErrMalformed, limit)
		}
		switch {
		case err == nil:
			return bytes.TrimRight(out[:len(out)-1], "\r"), nil
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		case errors.Is(err, io.EOF):
			if len(bytes.TrimSpace(out)) == 0 {
				return nil, io.EOF
			}
			return nil, io.ErrUnexpectedEOF
		default:
			return nil, err
		}
	}
}

// WriteEvent writes one event. The header is a single JSON line; data and
// payload follow as separate blocks, exactly like the Python implementation.
func WriteEvent(w io.Writer, e Event) error {
	h := header{Type: e.Type, Version: Version}
	if isNonEmptyObject(e.Data) {
		h.DataLength = len(e.Data)
	}
	h.PayloadLength = len(e.Payload)
	line, err := marshal(h)
	if err != nil {
		return err
	}
	// Single write per event keeps events atomic on the wire for writers that
	// share a connection behind a mutex.
	buf := make([]byte, 0, len(line)+1+h.DataLength+h.PayloadLength)
	buf = append(buf, line...)
	buf = append(buf, '\n')
	if h.DataLength > 0 {
		buf = append(buf, e.Data...)
	}
	buf = append(buf, e.Payload...)
	_, err = w.Write(buf)
	return err
}

// marshal is json.Marshal without HTML escaping and without the trailing newline.
func marshal(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(b.Bytes(), "\n"), nil
}
