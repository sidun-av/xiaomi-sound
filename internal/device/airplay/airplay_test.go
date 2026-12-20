package airplay

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"testing"
)

func item(typ, code string, data []byte) string {
	s := fmt.Sprintf("<item><type>%s</type><code>%s</code><length>%d</length>", hex.EncodeToString([]byte(typ)), hex.EncodeToString([]byte(code)), len(data))
	if data != nil {
		enc := base64.StdEncoding.EncodeToString(data)
		// shairport wraps nothing, but be tolerant to newlines
		s += "\n<data encoding=\"base64\">\n" + enc[:len(enc)/2] + "\n" + enc[len(enc)/2:] + "</data>"
	}
	return s + "</item>\n"
}

func TestParserSplitAcrossReads(t *testing.T) {
	stream := item("ssnc", "pbeg", nil) + item("core", "minm", []byte("Подземелья")) + item("core", "asar", []byte("Artist")) + item("ssnc", "PICT", []byte{0xff, 0xd8, 1, 2, 3, 0xff, 0xd9})
	var p Parser
	var got []Item
	for i := 0; i < len(stream); i += 7 {
		j := i + 7
		if j > len(stream) {
			j = len(stream)
		}
		got = append(got, p.Feed([]byte(stream[i:j]))...)
	}
	if len(got) != 4 {
		t.Fatalf("want 4 items, got %d: %+v", len(got), got)
	}
	if got[0].Type != "ssnc" || got[0].Code != "pbeg" || len(got[0].Data) != 0 {
		t.Errorf("bad first item %+v", got[0])
	}
	if got[1].Code != "minm" || string(got[1].Data) != "Подземелья" {
		t.Errorf("bad title %+v", got[1])
	}
	if got[3].Code != "PICT" || len(got[3].Data) != 7 || got[3].Data[0] != 0xff {
		t.Errorf("bad PICT %+v", got[3])
	}
}

func TestParserSkipsGarbage(t *testing.T) {
	var p Parser
	got := p.Feed([]byte("junk<item><type>zz</type></item>" + item("core", "asal", []byte("Alb"))))
	if len(got) != 1 || got[0].Code != "asal" || string(got[0].Data) != "Alb" {
		t.Fatalf("got %+v", got)
	}
}

func TestParseVolume(t *testing.T) {
	cases := []struct {
		in   string
		want int
		ok   bool
	}{
		{"0.00,-30.00,0.00,0.00", 100, true},
		{"-30.00,-30.00,0.00,0.00", 0, true},
		{"-15.00,-30.00,0.00,0.00", 50, true},
		{"-144.00,-30.00,0.00,0.00", 0, true},
		{"-24.00,-34.20,-60.00,0.00", 20, true}, // real payload from the speaker (slider at 20 %)
		{"junk", 0, false},
	}
	for _, c := range cases {
		v, ok := ParseVolume(c.in)
		if v != c.want || ok != c.ok {
			t.Errorf("%q: got %d,%v want %d,%v", c.in, v, ok, c.want, c.ok)
		}
	}
}

func TestTracker(t *testing.T) {
	var last Info
	covers := 0
	tr := NewTracker(func(i Info, c bool) {
		last = i
		if c {
			covers++
		}
	})
	feed := func(s string) {
		var p Parser
		for _, it := range p.Feed([]byte(s)) {
			tr.Handle(it)
		}
	}
	feed(item("ssnc", "snam", []byte("iPhone")) + item("ssnc", "daid", []byte("ABCD")) + item("ssnc", "acre", []byte("123")) + item("ssnc", "clip", []byte("192.0.2.50")))
	feed(item("ssnc", "pbeg", nil))
	if !last.Active || !last.Playing || last.Client != "iPhone" || last.DACPID != "ABCD" || last.Remote != "123" {
		t.Fatalf("after pbeg: %+v", last)
	}
	feed(item("core", "minm", []byte("Song")) + item("core", "asar", []byte("Art")) + item("core", "asal", []byte("Alb")) + item("ssnc", "pvol", []byte("-15.00,-30.00,0.00,0.00")))
	if last.Title != "Song" || last.Artist != "Art" || last.Album != "Alb" || last.Volume != 50 {
		t.Fatalf("metadata: %+v", last)
	}
	feed(item("ssnc", "PICT", []byte{1, 2, 3}))
	feed(item("ssnc", "PICT", []byte{1, 2, 3})) // same cover again: no second change
	if covers != 2 /* pbeg reset + first PICT */ || last.CoverID == "" {
		t.Fatalf("covers=%d id=%q", covers, last.CoverID)
	}
	feed(item("ssnc", "pfls", nil))
	if last.Playing || !last.Active {
		t.Fatalf("after pfls: %+v", last)
	}
	feed(item("ssnc", "prsm", nil))
	if !last.Playing {
		t.Fatalf("after prsm: %+v", last)
	}
	feed(item("ssnc", "pend", nil))
	if last.Active || last.Title != "" || last.Cover != nil {
		t.Fatalf("after pend: %+v", last)
	}
}

func TestDNSSRV(t *testing.T) {
	name := "iTunes_Ctrl_ABCD._dacp._tcp.local"
	q := buildSRVQuery(name)
	if binary.BigEndian.Uint16(q[4:]) != 1 {
		t.Fatal("qdcount")
	}
	// build a response: echo the question, then an SRV answer using a compression pointer to the question name
	resp := append([]byte{}, q...)
	binary.BigEndian.PutUint16(resp[2:], 0x8400)
	binary.BigEndian.PutUint16(resp[6:], 1) // ANCOUNT
	resp = append(resp, 0xC0, 12)           // name pointer to question name
	resp = binary.BigEndian.AppendUint16(resp, 33)
	resp = binary.BigEndian.AppendUint16(resp, 1)
	resp = binary.BigEndian.AppendUint32(resp, 120)
	target := []byte{4, 'h', 'o', 's', 't', 5, 'l', 'o', 'c', 'a', 'l', 0}
	resp = binary.BigEndian.AppendUint16(resp, uint16(6+len(target)))
	resp = binary.BigEndian.AppendUint16(resp, 0)
	resp = binary.BigEndian.AppendUint16(resp, 0)
	resp = binary.BigEndian.AppendUint16(resp, 3689)
	resp = append(resp, target...)
	port, ok := parseSRVPort(resp, name)
	if !ok || port != 3689 {
		t.Fatalf("port=%d ok=%v", port, ok)
	}
	if _, ok := parseSRVPort(resp, "other._dacp._tcp.local"); ok {
		t.Fatal("matched wrong name")
	}
}
