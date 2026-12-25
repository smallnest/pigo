// This file holds the hook-resolution seam shared by every driver: it turns the
// layered config sources into ONE effective HookSet, and it also retains the
// per-source breakdown so /hooks can show the user where each hook came from.
//
// Sources, in ascending precedence (hooks append-merge rather than override, so
// ordering only decides display order and which hook fires first):
//
//	global config.json   ($PIGO_HOME/config.json)
//	global config.toml   ($XDG_CONFIG_HOME/pigo/config.toml) — user-owned, never gated
//	project config.json  (./.pigo/config.json) — only when the directory is trusted
//	environment layer    (no hook source today; kept for parity with the other resolvers)
//
// Project-layer hooks are trust-gated (FR-14): a checked-out repo must not be
// able to run commands until the user trusts it. Global config.toml is the
// user's own file outside the project, so it is always honored.
package run

import (
	"path/filepath"

	"github.com/smallnest/pigo/internal/cli/config"
	"github.com/smallnest/pigo/internal/hooks"
	"github.com/smallnest/pigo/internal/runtime"
)

// HookLayer is one resolved contributor to the effective hook set together with
// a human-readable source label ("global config.toml", "./.pigo/config.json",
// ...). It exists for /hooks, which lists the effective hooks per source.
type HookLayer struct {
	Source string
	Hooks  hooks.HookSet
}

// ResolveHookLayers returns the effective hook contributions in firing order,
// dropping empty layers so callers only see sources that actually define hooks.
// A malformed global config.json/project config.json is a hard error (matching
// ResolveHookSet); a malformed config.toml is reported too, since the caller has
// no other place to warn for this resolution. Missing files are simply absent.
func ResolveHookLayers(cwd string, trusted bool) ([]HookLayer, error) {
	var layers []HookLayer

	appendLayer := func(source string, set hooks.HookSet) {
		if len(set) > 0 {
			layers = append(layers, HookLayer{Source: source, Hooks: set})
		}
	}

	if dir := ConfigDir(); dir != "" {
		global, err := runtime.LoadConfigLayer(filepath.Join(dir, "config.json"))
		if err != nil {
			return nil, err
		}
		if global != nil {
			appendLayer("global config.json", global.Hooks)
		}
	}

	if path := config.FileConfigPath(); path != "" {
		fileCfg, err := config.LoadFileConfig(path)
		if err != nil {
			return nil, err
		}
		appendLayer("global config.toml", fileCfg.Hooks)
	}

	if trusted {
		project, err := runtime.LoadConfigLayer(filepath.Join(cwd, ".pigo", "config.json"))
		if err != nil {
			return nil, err
		}
		if project != nil {
			appendLayer("project config.json", project.Hooks)
		}
	}

	return layers, nil
}

// MergeHookLayers flattens the per-source layers into one HookSet using the
// same append-merge ResolveConfig applies: matchers concatenate per event type
// in layer order, so a later layer's hook never displaces an earlier one.
func MergeHookLayers(layers []HookLayer) hooks.HookSet {
	var set hooks.HookSet
	for _, layer := range layers {
		for eventType, matchers := range layer.Hooks {
			if len(matchers) == 0 {
				continue
			}
			if set == nil {
				set = make(hooks.HookSet)
			}
			set[eventType] = append(set[eventType], matchers...)
		}
	}
	return set
}
