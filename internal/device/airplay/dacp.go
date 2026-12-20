package airplay

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"
)

// DACP remote control of the AirPlay sender (iPhone/Mac/iTunes). shairport-sync tells us the
// sender's DACP-ID (`daid`), the Active-Remote token (`acre`) and its IP (`clip`); the sender
// advertises its DACP HTTP port as the mDNS service "iTunes_Ctrl_<DACP-ID>._dacp._tcp".

// ErrNoRemote is returned when the sender did not give us DACP handles.
var ErrNoRemote = errors.New("airplay: sender gave no DACP handles (nothing playing, or a client without remote control)")

// buildSRVQuery builds a one-shot mDNS query for an SRV record. The QU bit asks for a unicast reply.
func buildSRVQuery(name string) []byte {
	b := make([]byte, 12, 64)
	binary.BigEndian.PutUint16(b[4:], 1) // QDCOUNT
	for _, l := range strings.Split(strings.TrimSuffix(name, "."), ".") {
		b = append(b, byte(len(l)))
		b = append(b, l...)
	}
	b = append(b, 0)
	b = binary.BigEndian.AppendUint16(b, 33)     // SRV
	b = binary.BigEndian.AppendUint16(b, 0x8001) // IN + unicast-response
	return b
}

func readName(msg []byte, off int) (string, int, error) {
	var parts []string
	end := -1
	for hops := 0; hops < 32; hops++ {
		if off >= len(msg) {
			return "", 0, errors.New("short name")
		}
		l := int(msg[off])
		switch {
		case l == 0:
			if end < 0 {
				end = off + 1
			}
			return strings.Join(parts, "."), end, nil
		case l&0xC0 == 0xC0:
			if off+1 >= len(msg) {
				return "", 0, errors.New("short pointer")
			}
			if end < 0 {
				end = off + 2
			}
			off = int(binary.BigEndian.Uint16(msg[off:]) & 0x3FFF)
		default:
			if off+1+l > len(msg) {
				return "", 0, errors.New("short label")
			}
			parts = append(parts, string(msg[off+1:off+1+l]))
			off += 1 + l
		}
	}
	return "", 0, errors.New("name loop")
}

// parseSRVPort returns the port of the first SRV record in an mDNS response whose owner name
// equals want (case-insensitive).
func parseSRVPort(msg []byte, want string) (int, bool) {
	if len(msg) < 12 {
		return 0, false
	}
	qd := int(binary.BigEndian.Uint16(msg[4:]))
	rrs := int(binary.BigEndian.Uint16(msg[6:])) + int(binary.BigEndian.Uint16(msg[8:])) + int(binary.BigEndian.Uint16(msg[10:]))
	off := 12
	for i := 0; i < qd; i++ {
		_, n, err := readName(msg, off)
		if err != nil {
			return 0, false
		}
		off = n + 4
	}
	for i := 0; i < rrs; i++ {
		name, n, err := readName(msg, off)
		if err != nil || n+10 > len(msg) {
			return 0, false
		}
		typ := binary.BigEndian.Uint16(msg[n:])
		rdlen := int(binary.BigEndian.Uint16(msg[n+8:]))
		rd := n + 10
		if rd+rdlen > len(msg) {
			return 0, false
		}
		if typ == 33 && rdlen >= 6 && strings.EqualFold(name, want) {
			return int(binary.BigEndian.Uint16(msg[rd+4:])), true
		}
		off = rd + rdlen
	}
	return 0, false
}

// ResolveDACPPort asks the local network for the sender's DACP port.
func ResolveDACPPort(daid string) (int, error) {
	name := "iTunes_Ctrl_" + strings.ToUpper(daid) + "._dacp._tcp.local"
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{})
	if err != nil {
		return 0, err
	}
	defer conn.Close()
	q := buildSRVQuery(name)
	dst := &net.UDPAddr{IP: net.IPv4(224, 0, 0, 251), Port: 5353}
	buf := make([]byte, 2048)
	for try := 0; try < 3; try++ {
		if _, err := conn.WriteToUDP(q, dst); err != nil {
			return 0, err
		}
		conn.SetReadDeadline(time.Now().Add(800 * time.Millisecond))
		for {
			n, _, err := conn.ReadFromUDP(buf)
			if err != nil {
				break
			}
			if p, ok := parseSRVPort(buf[:n], name); ok {
				return p, nil
			}
		}
	}
	return 0, fmt.Errorf("airplay: no mDNS answer for %s", name)
}

var dacpCommands = map[string]string{
	"play":      "playresume",
	"pause":     "pause",
	"playpause": "playpause",
	"next":      "nextitem",
	"prev":      "previtem",
	"stop":      "stop",
}

// Control sends a transport command to the sender via DACP.
func Control(info Info, action string) error {
	cmd, ok := dacpCommands[action]
	if !ok {
		return fmt.Errorf("airplay: unknown action %q", action)
	}
	if info.DACPID == "" || info.Remote == "" || info.ClientIP == "" {
		return ErrNoRemote
	}
	port, err := ResolveDACPPort(info.DACPID)
	if err != nil {
		return err
	}
	req, _ := http.NewRequest("GET", fmt.Sprintf("http://%s:%d/ctrl-int/1/%s", info.ClientIP, port, cmd), nil)
	req.Header.Set("Active-Remote", info.Remote)
	req.Header.Set("Host", fmt.Sprintf("%s:%d", info.ClientIP, port))
	cl := &http.Client{Timeout: 3 * time.Second}
	resp, err := cl.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("airplay: DACP %s -> HTTP %d", cmd, resp.StatusCode)
	}
	return nil
}
