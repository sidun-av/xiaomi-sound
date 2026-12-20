package tts

import (
	"encoding/json"
	"os"
	"testing"
	"time"
)

// Fixtures in testdata/gec_fixtures.json were produced by the Python edge-tts
// implementation (edge_tts.drm.generate_sec_ms_gec_v2); see docs/voicebridge.md
// for the one-liner that regenerates them.
func TestGenerateSecMSGECMatchesPython(t *testing.T) {
	raw, err := os.ReadFile("testdata/gec_fixtures.json")
	if err != nil {
		t.Fatal(err)
	}
	var fx struct {
		Version string `json:"version"`
		Token   string `json:"token"`
		Cases   []struct {
			Unix float64 `json:"unix"`
			GEC  string  `json:"gec"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &fx); err != nil {
		t.Fatal(err)
	}
	if fx.Token != TrustedClientToken {
		t.Fatalf("token constant drifted: fixture %q, code %q", fx.Token, TrustedClientToken)
	}
	if fx.Version != secMSGECVersion {
		t.Logf("note: fixture generated with Sec-MS-GEC-Version %q, code uses %q", fx.Version, secMSGECVersion)
	}
	if len(fx.Cases) == 0 {
		t.Fatal("no fixtures")
	}
	for _, c := range fx.Cases {
		if got := GenerateSecMSGEC(c.Unix); got != c.GEC {
			t.Errorf("GenerateSecMSGEC(%v) = %s, want %s", c.Unix, got, c.GEC)
		}
	}
}

func TestClockSkewAdjust(t *testing.T) {
	var c clock
	server := time.Now().Add(10 * time.Minute)
	c.adjust(server)
	got := time.Duration((c.now() - float64(time.Now().UnixNano())/1e9) * float64(time.Second))
	if got < 9*time.Minute+59*time.Second || got > 10*time.Minute+time.Second {
		t.Errorf("skew = %v, want ~10m", got)
	}
}
