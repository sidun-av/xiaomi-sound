// Package sys wraps the speaker's OpenWrt-style system facilities: ubus, procfs, init scripts.
package sys

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// Ubus calls `ubus -t 3 call path method json` and returns the raw JSON reply.
func Ubus(path, method string, args any) ([]byte, error) {
	payload := []byte("{}")
	if args != nil {
		var err error
		if payload, err = json.Marshal(args); err != nil {
			return nil, err
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ubus", "-t", "5", "call", path, method, string(payload))
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return out, fmt.Errorf("ubus call %s %s: %v: %s", path, method, err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

// UbusInfo calls ubus and returns the vendor-style "info" payload (a JSON string inside the reply).
// BTLinks counts the Bluetooth ACL links (`hcitool con`).
func BTLinks() (int, error) {
	out, err := exec.Command("hcitool", "con").Output()
	if err != nil {
		return 0, err
	}
	return strings.Count(string(out), " ACL "), nil
}

func UbusInfo(path, method string, args any) (map[string]any, error) {
	out, err := Ubus(path, method, args)
	if err != nil {
		return nil, err
	}
	var wrap struct {
		Code int    `json:"code"`
		Info string `json:"info"`
	}
	if err := json.Unmarshal(out, &wrap); err != nil {
		return nil, fmt.Errorf("ubus %s %s: bad reply %q", path, method, out)
	}
	if wrap.Code != 0 {
		return nil, fmt.Errorf("ubus %s %s: code %d", path, method, wrap.Code)
	}
	m := map[string]any{}
	if wrap.Info != "" {
		if err := json.Unmarshal([]byte(wrap.Info), &m); err != nil {
			return nil, fmt.Errorf("ubus %s %s: bad info %q", path, method, wrap.Info)
		}
	}
	return m, nil
}

// Service runs /etc/init.d/<name> <action>.
func Service(name, action string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/etc/init.d/"+name, action).CombinedOutput()
	if err != nil {
		return fmt.Errorf("init.d %s %s: %v: %s", name, action, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// MemAvailableKB reads /proc/meminfo (MemAvailable, falling back to MemFree).
func MemAvailableKB() int64 {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return 0
	}
	defer f.Close()
	var free, avail int64
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fl := strings.Fields(sc.Text())
		if len(fl) < 2 {
			continue
		}
		v, _ := strconv.ParseInt(fl[1], 10, 64)
		switch fl[0] {
		case "MemFree:":
			free = v
		case "MemAvailable:":
			avail = v
		}
	}
	if avail > 0 {
		return avail
	}
	return free
}

// UptimeS reads /proc/uptime.
func UptimeS() int64 {
	b, err := os.ReadFile("/proc/uptime")
	if err != nil {
		return 0
	}
	f := strings.Fields(string(b))
	if len(f) == 0 {
		return 0
	}
	v, _ := strconv.ParseFloat(f[0], 64)
	return int64(v)
}

// Firmware returns the vendor ROM version ("1.62.41").
func Firmware() string {
	b, err := os.ReadFile("/usr/share/mico/version")
	if err != nil {
		return ""
	}
	for _, l := range strings.Split(string(b), "\n") {
		l = strings.TrimSpace(l)
		if strings.HasPrefix(l, "option ROM") {
			return strings.Trim(strings.TrimSpace(strings.TrimPrefix(l, "option ROM")), "'\"")
		}
	}
	return ""
}

// XiaoAIServices are the voice-assistant services stopped at boot, in stop order.
// Everything else stays: Bluetooth (mibt, btplayer), ir_agent, mediaplayer, misound_service, miio,
// quickplayer, mico-helper, alarmd (cheap, and other services call into them over ubus).
var XiaoAIServices = []string{"voip", "mico_ai_crontab", "mibrain_service", "mico_aivs_lab", "pns", "pns_ubus_helper"}

// Pids returns the pids of processes whose comm matches name.
func Pids(name string) []int {
	out, err := exec.Command("pidof", name).Output()
	if err != nil {
		return nil
	}
	var pids []int
	for _, f := range strings.Fields(string(out)) {
		if p, err := strconv.Atoi(f); err == nil {
			pids = append(pids, p)
		}
	}
	return pids
}
