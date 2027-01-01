package verification

import "os"

// CheckEnvironment deliberately excludes provider tokens, Go command overrides
// and shell startup variables. It is not a sandbox for untrusted source code.
func CheckEnvironment() []string {
	env := []string{"TZ=UTC", "CI=true", "NO_COLOR=1", "npm_config_offline=true", "COREPACK_ENABLE_NETWORK=0", "PYTHONDONTWRITEBYTECODE=1", "LC_ALL=C", "GOENV=off", "GOTOOLCHAIN=local", "GOWORK=off", "GOFLAGS=-mod=readonly"}
	for _, k := range []string{"PATH", "HOME", "USERPROFILE", "SYSTEMROOT", "JAVA_HOME", "CARGO_HOME", "RUSTUP_HOME", "GRADLE_USER_HOME", "TMPDIR", "TEMP", "TMP", "GOPATH", "GOMODCACHE", "GOCACHE", "GOROOT", "CGO_ENABLED", "GOOS", "GOARCH"} {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	return env
}
