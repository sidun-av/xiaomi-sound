package ha

import "strconv"

// Entity is the state of one Home Assistant entity.
type Entity struct {
	ID    string         `json:"entity_id"`
	State string         `json:"state"`
	Attr  map[string]any `json:"attributes"`
}

// Str returns a string attribute ("" when missing or not a string).
func (e Entity) Str(k string) string {
	switch v := e.Attr[k].(type) {
	case string:
		return v
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	}
	return ""
}

// Float returns a number attribute.
func (e Entity) Float(k string) (float64, bool) {
	v, ok := e.Attr[k].(float64)
	return v, ok
}

// Bool returns a boolean attribute (false when missing).
func (e Entity) Bool(k string) bool {
	v, _ := e.Attr[k].(bool)
	return v
}

// Strings returns a list-of-strings attribute (group_members).
func (e Entity) Strings(k string) []string {
	l, _ := e.Attr[k].([]any)
	out := make([]string, 0, len(l))
	for _, x := range l {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// Available: the entity exists and is not unavailable/unknown.
func (e Entity) Available() bool {
	return e.ID != "" && e.State != "" && e.State != "unavailable" && e.State != "unknown"
}

// EntitiesEvent is a subscribe_entities event in HA's compressed form:
// "a" — added/full states, "c" — changes ("+" set, "-" removed attributes), "r" — removed.
type EntitiesEvent struct {
	Add    map[string]compressed `json:"a"`
	Change map[string]struct {
		Plus  *compressed `json:"+"`
		Minus *struct {
			A []string `json:"a"`
		} `json:"-,"` // "-," = the key "-" (a bare "-" tag would skip the field)
	} `json:"c"`
	Remove []string `json:"r"`
}

type compressed struct {
	S *string        `json:"s"`
	A map[string]any `json:"a"`
}

// Apply merges the event into states.
func (ev EntitiesEvent) Apply(states map[string]Entity) {
	for id, s := range ev.Add {
		e := Entity{ID: id, Attr: map[string]any{}}
		if s.S != nil {
			e.State = *s.S
		}
		for k, v := range s.A {
			e.Attr[k] = v
		}
		states[id] = e
	}
	for id, d := range ev.Change {
		e, ok := states[id]
		if !ok {
			e = Entity{ID: id}
		}
		attr := make(map[string]any, len(e.Attr))
		for k, v := range e.Attr {
			attr[k] = v
		}
		if d.Plus != nil {
			if d.Plus.S != nil {
				e.State = *d.Plus.S
			}
			for k, v := range d.Plus.A {
				attr[k] = v
			}
		}
		if d.Minus != nil {
			for _, k := range d.Minus.A {
				delete(attr, k)
			}
		}
		e.Attr = attr
		states[id] = e
	}
	for _, id := range ev.Remove {
		delete(states, id)
	}
}
