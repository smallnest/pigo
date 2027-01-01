package behaviorcmd

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestSessionBoundaries(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, tc := range []struct {
		line, want    string
		allowed, plan bool
	}{
		{"/auto run fix --approve", "Trusted project", false, false},
		{"/auto run fix --approve", "Read-only", true, true},
		{"/auto history --clear=true", "Read-only", true, true},
		{"/behavior compete base a b", "Read-only", true, true},
		{"/cause minimize --out foo", "Read-only", true, true},
		{"/bench --count 1", "Read-only", true, true},
		{"/auto history -C /tmp", "unknown shorthand", true, false},
		{"/auto run fix --cwd=/tmp", "unknown flag", true, false},
		{"/auto run fix --out ../patch", "project-relative", true, false},
		{"/behavior diff a b --contract /tmp/x", "project-relative", true, false},
		{"/auto", "/auto plan", false, false},
	} {
		fields := strings.Fields(tc.line)
		var out bytes.Buffer
		Session(t.Context(), dir, fields[0], fields[1:], tc.allowed, tc.plan, &out)
		if !strings.Contains(out.String(), tc.want) {
			t.Errorf("%s: %s", tc.line, &out)
		}
	}
	var out bytes.Buffer
	Session(ctx, dir, "/auto", []string{"run", "fix"}, true, false, &out)
	if !strings.Contains(out.String(), "canceled") {
		t.Fatal(out.String())
	}
}

func TestSessionShop(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip(err)
	}
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	dir := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if data, err := cmd.CombinedOutput(); err != nil {
			t.Fatal(err, string(data))
		}
	}
	write := func(file, src string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, file), []byte(src), 0600); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q")
	write("test_shop.py", "import unittest,shop\nclass Test(unittest.TestCase):\n    def test_negative(self): self.assertEqual(shop.price(-2),0)\n")
	for _, pair := range [][2]string{{"base", "n"}, {"fix", "max(n,0)"}, {"free", "0"}} {
		write("shop.py", "def price(n): return "+pair[1]+"\n")
		git("add", ".")
		git("-c", "user.name=test", "-c", "user.email=test@example.com", "commit", "-qm", pair[0])
		git("tag", pair[0])
	}
	write("cases.json", "{\"version\":1,\"cases\":[{\"path\":\"shop.py\",\"function\":\"price\",\"args\":[1],\"expected\":1}]}")
	call := func(want, line string) {
		t.Helper()
		fields := strings.Fields(line)
		var out bytes.Buffer
		Session(t.Context(), dir, fields[0], fields[1:], true, fields[1] == "plan", &out)
		if !strings.Contains(out.String(), want) {
			t.Fatalf("%s: %s", line, &out)
		}
	}
	call("Auto [planned]", "/auto plan 修复负数价格 --base base --candidate fix --candidate free")
	call("0 project outcomes", "/auto history")
	call("regression", "/behavior diff base free --contract cases.json")
	call("Competition [winner]", "/behavior compete base fix free --contract cases.json")
	call("Cause [minimal]", "/cause minimize base fix --contract cases.json")
	call("Auto [satisfied]", "/auto run 修复负数价格 --base base --candidate fix --candidate free --contract cases.json --out repair.patch")
	call("1 project outcomes", "/auto history")
	for file, want := range map[string]string{"repair.patch": "max(n,0)", "shop.py": "return 0"} {
		b, err := os.ReadFile(filepath.Join(dir, file))
		if err != nil || !bytes.Contains(b, []byte(want)) {
			t.Fatal(file, err, string(b))
		}
	}
}
