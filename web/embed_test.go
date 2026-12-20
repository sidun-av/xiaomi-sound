package web

import (
	"io/fs"
	"strings"
	"testing"
)

func TestEmbedHasPanelAndNoDevFiles(t *testing.T) {
	for _, want := range []string{"index.html", "assets/js/main.js", "assets/css/app.css", "vendor/three/three.bundle.min.js", "vendor/three/LICENSE"} {
		if _, err := fs.Stat(FS, want); err != nil {
			t.Errorf("missing %s: %v", want, err)
		}
	}
	_ = fs.WalkDir(FS, ".", func(p string, d fs.DirEntry, err error) error {
		if strings.HasPrefix(p, "dev") || strings.HasSuffix(p, ".go") {
			t.Errorf("dev/source file embedded: %s", p)
		}
		return nil
	})
}
