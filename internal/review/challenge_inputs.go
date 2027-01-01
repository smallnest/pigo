package review

import (
	"context"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/smallnest/pigo/internal/workspace"
)

// ChallengeOptions limits the experiment to a deterministic scalar function.
type ChallengeOptions struct {
	Target    string `json:"target,omitempty"`
	Property  string `json:"property,omitempty"`
	MaxInputs int    `json:"max_inputs"`
}

func (o *ChallengeOptions) validate() error {
	if o.MaxInputs == 0 {
		o.MaxInputs = 48
	}
	if o.MaxInputs < 4 || o.MaxInputs > 256 {
		return fmt.Errorf("--max-inputs must be 4–256")
	}
	if o.Property != "" && (!slices.Contains([]string{"abs", "identity", "clamp-zero"}, o.Property) || o.Target == "") {
		return fmt.Errorf("--property requires --target FILE:FUNCTION and abs, identity or clamp-zero")
	}
	if o.Target != "" {
		path, fn, ok := strings.Cut(o.Target, ":")
		if !ok || !token.IsIdentifier(fn) || !(&competitionJudge{}).allowed(path) {
			return fmt.Errorf("expected --target FILE:FUNCTION")
		}
	}
	return nil
}

type challengeFunction struct {
	probeTarget
	types  []string
	source string
}

// Restrict inferred signatures to the same simple targets as V3. Dynamic
// languages use contract argument types first, then scalar annotations.
func signature(t probeTarget, src []byte, seeds []BehaviorCase) ([]string, bool) {
	if sourceKind(t.path) == "go" {
		file, err := parser.ParseFile(token.NewFileSet(), t.path, src, parser.SkipObjectResolution)
		if err != nil {
			return nil, false
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv != nil || fn.Name.Name != t.function {
				continue
			}
			var types []string
			for _, p := range fn.Type.Params.List {
				id, ok := p.Type.(*ast.Ident)
				if !ok {
					return nil, false
				}
				for range max(1, len(p.Names)) {
					types = append(types, id.Name)
				}
			}
			return types, len(types) <= 5
		}
		return nil, false
	}
	for _, s := range seeds {
		if s.Path == t.path && s.Function == t.function {
			var types []string
			for _, arg := range s.Args {
				switch arg.(type) {
				case string:
					types = append(types, "string")
				case bool:
					types = append(types, "bool")
				default:
					types = append(types, "int")
				}
			}
			return types, true
		}
	}
	name := regexp.QuoteMeta(t.function)
	pattern := `(?m)^def +` + name + `\s*\(([^)]*)\)`
	if sourceKind(t.path) == "node" {
		pattern = `(?m)^(?:export\s+(?:const\s+|(?:async\s+)?function\s+)|(?:module\.)?exports\.)` + name + `\s*(?:=\s*(?:async\s+)?(?:function\s*)?)?(?:\(([^)]*)\)|([\w]+)\s*=>)`
	}
	m := regexp.MustCompile(pattern).FindSubmatch(src)
	if m == nil {
		return nil, false
	}
	if len(m) == 3 && len(m[2]) > 0 {
		return []string{"int"}, true
	}
	if len(m[1]) == 0 {
		return []string{}, true
	}
	var types []string
	for part := range strings.SplitSeq(string(m[1]), ",") {
		arg, typ, _ := strings.Cut(part, ":")
		if !token.IsIdentifier(strings.TrimSpace(arg)) {
			return nil, false
		}
		switch strings.TrimSpace(typ) {
		case "string", "str":
			typ = "string"
		case "bool", "boolean":
			typ = "bool"
		case "int", "number", "":
			typ = "int"
		default:
			return nil, false
		}
		types = append(types, typ)
	}
	return types, len(types) <= 5
}

// Prefer a declaration that actually differs over unchanged helpers in the
// same file. This heuristic only orders experiments, never establishes proof.
func targetBlock(t probeTarget, src []byte) string {
	pattern := pythonFunction
	if sourceKind(t.path) == "node" {
		pattern = nodeFunction
	}
	if sourceKind(t.path) == "go" {
		fs := token.NewFileSet()
		file, err := parser.ParseFile(fs, t.path, src, parser.SkipObjectResolution)
		if err != nil {
			return ""
		}
		for _, d := range file.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Name.Name == t.function {
				return string(src[fs.PositionFor(fn.Pos(), false).Offset:fs.PositionFor(fn.End(), false).Offset])
			}
		}
		return ""
	}
	start := -1
	for _, match := range pattern.FindAllSubmatchIndex(src, 40) {
		if start >= 0 {
			return string(src[start:match[0]])
		}
		if string(src[match[2]:match[3]]) == t.function {
			start = match[0]
		}
	}
	if start >= 0 {
		return string(src[start:])
	}
	return ""
}

func selectChallenge(ctx context.Context, scope string, paths []string, snaps []*workspace.Baseline, seeds []BehaviorCase, o ChallengeOptions) (challengeFunction, error) {
	var fallback challengeFunction
	selected, fn, _ := strings.Cut(o.Target, ":")
	if selected != "" {
		paths = []string{filepath.ToSlash(filepath.Join(scope, selected))}
	}
	for _, full := range paths[:min(64, len(paths))] {
		rel, err := filepath.Rel(scope, filepath.FromSlash(full))
		path := filepath.ToSlash(rel)
		if err != nil || !(&competitionJudge{}).allowed(path) {
			continue
		}
		var data [][]byte
		for _, snap := range snaps {
			b, e := workspace.SnapshotSource(ctx, snap, full)
			if e != nil {
				break
			}
			data = append(data, b)
		}
		if len(data) != len(snaps) {
			continue
		}
		targets := probeTargets(path, data[0])
		for _, t := range targets[:min(32, len(targets))] {
			if fn != "" && fn != t.function {
				continue
			}
			types, ok := signature(t, data[0], seeds)
			if !ok {
				continue
			}
			for _, other := range data[1:] {
				if !slices.Contains(probeTargets(path, other), t) {
					ok = false
					break
				}
			}
			if !ok {
				continue
			}
			var all strings.Builder
			for _, b := range data {
				all.Write(b)
				all.WriteByte('\n')
			}
			found := challengeFunction{t, types, all.String()}
			if selected != "" {
				return found, nil
			}
			before := targetBlock(t, data[0])
			if slices.ContainsFunc(data[1:], func(b []byte) bool { return targetBlock(t, b) != before }) {
				return found, nil
			}
			if fallback.path == "" {
				fallback = found
			}
		}
	}
	if fallback.path != "" {
		return fallback, nil
	}
	return challengeFunction{}, fmt.Errorf("no shared supported scalar function, specify --target FILE:FUNCTION")
}

var integerConstant = regexp.MustCompile(`\b[0-9]{1,12}\b`)

func (f challengeFunction) inputs(seeds []BehaviorCase, limit int) [][]any {
	var inputs [][]any
	seen := map[string]bool{}
	add := func(args []any) {
		b, _ := json.Marshal(args)
		if len(inputs) < limit && !seen[string(b)] {
			inputs = append(inputs, slices.Clone(args))
			seen[string(b)] = true
		}
	}
	for _, s := range seeds {
		if s.Path == f.path && s.Function == f.function && len(s.Args) == len(f.types) {
			add(s.Args)
		}
	}
	constants := []int64{0, 1, -1, 2, -2, 10, -10, 127, 128, 255, 256, 32767, 32768, 2147483647, -2147483648, 9007199254740991, 9007199254740992, 9007199254740993, -9007199254740993}
	for _, v := range integerConstant.FindAllString(f.source, 32) {
		n, _ := strconv.ParseInt(v, 10, 64)
		constants = append(constants, n-1, n, n+1)
	}
	pools := make([][]any, len(f.types))
	args := make([]any, len(f.types))
	for i, typ := range f.types {
		switch typ {
		case "string":
			pools[i] = []any{"", "a", " ", "0", "-1", "A", "折", "😀", "aa", " a ", strings.Repeat("x", 32)}
		case "bool":
			pools[i] = []any{false, true}
		default:
			unsigned := strings.HasPrefix(typ, "uint") || typ == "byte"
			bits := 64
			if typ == "rune" {
				bits = 32
			} else if typ == "byte" {
				bits = 8
			} else if typ == "int" || typ == "uint" {
				bits = strconv.IntSize
			} else if n, err := strconv.Atoi(strings.TrimLeft(typ, "uint")); err == nil {
				bits = n
			}
			for _, n := range constants {
				num := strconv.FormatInt(n, 10)
				var err error
				if unsigned {
					_, err = strconv.ParseUint(num, 10, bits)
				} else {
					_, err = strconv.ParseInt(num, 10, bits)
				}
				if err != nil {
					continue
				}
				v := json.Number(num)
				if _, ok := literal(v, sourceKind(f.path)); ok && !slices.Contains(pools[i], any(v)) {
					pools[i] = append(pools[i], v)
				}
			}
		}
		args[i] = pools[i][0]
	}
	add(args)
	// Interleave single-axis boundaries and combinations so short budgets
	// explore multiple parameters. Deterministic order makes witnesses replayable.
	for k := 1; k <= limit && len(inputs) < limit; k++ {
		for i, pool := range pools {
			if k < len(pool) {
				a := slices.Clone(args)
				a[i] = pool[k]
				add(a)
			}
		}
		a := slices.Clone(args)
		for i, pool := range pools {
			a[i] = pool[k%len(pool)]
		}
		add(a)
		for i, pool := range pools {
			a[i] = pool[(k*(i+1)+i)%len(pool)]
		}
		add(a)
	}
	return inputs
}
