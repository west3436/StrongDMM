package env

import "regexp"

const Undefined = "undefined"

var (
	Title    = "StrongDMM"
	Version  = Undefined
	Revision = Undefined
	GitHub   = "https://github.com/SpaiR/StrongDMM"
	// Manifest is read from this fork, not upstream's spair.github.io copy, so the
	// self-updater installs fork releases instead of swapping in an upstream build
	// that has no MCP server. It is served from the main branch, so a release's
	// manifest bump takes effect as soon as it is pushed.
	Manifest = "https://raw.githubusercontent.com/west3436/StrongDMM/main/docs/fork-manifest.json"
	Support  = "https://ko-fi.com/spair"
)

// devVersion matches what `git describe --tags --always` prints for an untagged
// commit: "<tag>-<commits since tag>-g<hash>", or a bare hash when no tag exists.
var devVersion = regexp.MustCompile(`^(?:[0-9a-f]+|.+-\d+-g[0-9a-f]+)$`)

// IsReleaseVersion reports whether version names a tagged release, as opposed to
// an unversioned `go run` or a local build of an untagged commit.
func IsReleaseVersion(version string) bool {
	return version != Undefined && !devVersion.MatchString(version)
}
