package selfupdate

import (
	"os"
	"strings"
	"testing"
)

// The fork's manifest is edited by hand on each release, so make sure it still
// parses into a download link that names the release it advertises.
func TestForkManifest(t *testing.T) {
	data, err := os.ReadFile("../../../docs/fork-manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := ParseManifest(data)
	if err != nil {
		t.Fatal(err)
	}

	want := "https://github.com/west3436/StrongDMM/releases/download/" + manifest.Version +
		"/strongdmm-" + manifest.Version + "-x86_64-pc-windows-gnu.exe"
	if manifest.DownloadLinks.Windows != want {
		t.Errorf("windows link = %q, want %q", manifest.DownloadLinks.Windows, want)
	}
	if strings.Contains(manifest.DownloadLinks.Windows, placeholderVersion) {
		t.Errorf("windows link still has %s", placeholderVersion)
	}
}
