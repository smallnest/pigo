// This file carries the User-Agent pigo sends to every provider it talks to.
//
// It matters at the far end: a gateway in front of the provider (magpie, a
// LiteLLM proxy, a coding plan that serves only the agents it names, an
// organisation's own relay) tells its callers apart by it, and magpie names the
// agent in its usage numbers by it. Go's own value (`Go-http-client/1.1`) says
// nothing, so nothing can be attributed.
package provider

import "strings"

// defaultVersion is what the User-Agent reports before main records the build
// version: a `go build`/`go run` from source, or a test.
const defaultVersion = "dev"

// userAgent is the header value sent on every provider request. main records
// the build version once, at start-up, with SetVersion.
var userAgent = "pigo/" + defaultVersion

// SetVersion records the build version in the User-Agent pigo sends
// ("pigo/<version>"). An empty version falls back to "dev" rather than
// producing a bare "pigo/".
func SetVersion(version string) {
	v := strings.TrimSpace(version)
	if v == "" {
		v = defaultVersion
	}
	userAgent = "pigo/" + v
}

// UserAgent returns the User-Agent header value pigo sends to providers.
func UserAgent() string { return userAgent }
