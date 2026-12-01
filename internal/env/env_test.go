package env

import "testing"

func TestIsReleaseVersion(t *testing.T) {
	for version, want := range map[string]bool{
		"v2.18.0.alpha":                       true,
		"v2.18.0.alpha-mcp.1":                 true,
		"v2.18.0.alpha-mcp.12":                true,
		"v2.18.0.alpha-2-gfc0f5f4c":           false,
		"v2.18.0.alpha-mcp.1-1-gf4730118":     false,
		"v2.18.0.alpha-mcp.1-14-gf4730118abc": false,
		"f4730118":                            false,
		Undefined:                             false,
	} {
		if got := IsReleaseVersion(version); got != want {
			t.Errorf("IsReleaseVersion(%q) = %v, want %v", version, got, want)
		}
	}
}
