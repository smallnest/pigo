package config

import (
	"fmt"
	"net/url"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/BurntSushi/toml"
)

// DecodeFileConfig decodes raw TOML into FileConfig and reports keys that the
// schema does not recognize. Unknown keys are sorted for deterministic output.
func DecodeFileConfig(data []byte) (FileConfig, []string, error) {
	var cfg FileConfig
	metadata, err := toml.Decode(string(data), &cfg)
	if err != nil {
		return FileConfig{}, nil, err
	}
	unknown := make([]string, 0, len(metadata.Undecoded()))
	for _, key := range metadata.Undecoded() {
		unknown = append(unknown, key.String())
	}
	sort.Strings(unknown)
	return cfg, unknown, nil
}

// QuoteTOMLString formats s as a TOML basic string.
func QuoteTOMLString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for len(s) > 0 {
		r, size := utf8.DecodeRuneInString(s)
		if r == utf8.RuneError && size == 1 {
			b.WriteString(`\ufffd`)
			s = s[1:]
			continue
		}
		s = s[size:]
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		case '\b':
			b.WriteString(`\b`)
		case '\t':
			b.WriteString(`\t`)
		case '\n':
			b.WriteString(`\n`)
		case '\f':
			b.WriteString(`\f`)
		case '\r':
			b.WriteString(`\r`)
		default:
			if r < 0x20 || r == 0x7f {
				fmt.Fprintf(&b, `\u%04x`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

// ValidateBaseURL verifies that an explicit endpoint is an absolute HTTP(S) URL
// with a host.
func ValidateBaseURL(raw string) error {
	value := strings.TrimSpace(raw)
	if value == "" {
		return fmt.Errorf("base_url must not be empty")
	}
	u, err := url.Parse(value)
	if err != nil {
		return fmt.Errorf("invalid base_url %q: %w", raw, err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("invalid base_url %q: scheme must be http or https", raw)
	}
	if u.Host == "" {
		return fmt.Errorf("invalid base_url %q: host is required", raw)
	}
	return nil
}

// ValidateConnectionName verifies that name can be used as a bare TOML table
// key in [connections.<name>].
func ValidateConnectionName(name string) error {
	if name == "" {
		return fmt.Errorf("connection name must not be empty")
	}
	for _, r := range name {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			continue
		}
		return fmt.Errorf("invalid connection name %q: use letters, digits, '_' or '-'", name)
	}
	return nil
}

// ValidateEnvVarName verifies a portable environment-variable identifier.
func ValidateEnvVarName(name string) error {
	if name == "" {
		return fmt.Errorf("environment variable name must not be empty")
	}
	for i, r := range name {
		identifier := r == '_' || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')
		if i > 0 {
			identifier = identifier || (r >= '0' && r <= '9')
		}
		if !identifier {
			return fmt.Errorf("invalid environment variable name %q", name)
		}
	}
	return nil
}
