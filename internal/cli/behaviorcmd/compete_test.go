package behaviorcmd

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/smallnest/pigo/internal/review"
)

func TestCompeteCLIIsolatedModels(t *testing.T) {
	for _, tool := range []string{"git", "python3"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(err)
		}
	}
	root, config := t.TempDir(), t.TempDir()
	t.Setenv("PIGO_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", config)
	write := func(path, src string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(src), 0644); err != nil {
			t.Fatal(err)
		}
	}
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatal(string(out), err)
		}
	}
	write(filepath.Join(root, "sub", "price.py"), "def price(n): return n\n")
	write(filepath.Join(root, "sub", "test_price.py"), "import unittest, price\nclass Hidden(unittest.TestCase):\n    def test_secret(self): self.assertEqual(price.price(2),2)\n")
	write(filepath.Join(root, "sub", "private.py"), "password='sensitive'\n")
	git("init", "-q")
	git("add", ".")
	git("-c", "user.name=Test", "-c", "user.email=test@example.org", "commit", "-qm", "base")
	write(filepath.Join(root, "sub", "cases.json"), `{"version":1,"cases":[{"path":"price.py","function":"price","args":[-17],"expected":0}]}`)
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var req struct {
			Model    string
			Messages []struct{ Content string }
			Tools    []any
			Limit    int `json:"max_tokens"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Messages) != 2 || len(req.Tools) != 0 {
			t.Errorf("request: %+v %v", req, err)
			http.Error(w, "bad request", 400)
			return
		}
		msg := req.Messages[1].Content
		if !strings.Contains(msg, "def price(n)") || !strings.Contains(msg, "clamp negatives") || strings.Contains(msg, "-17") || strings.Contains(msg, "Hidden") || strings.Contains(msg, "sensitive") || req.Limit != 1024 {
			t.Errorf("unexpected model input or budget: %+v", req)
		}
		replacement := "return abs(n)"
		if req.Model == "second" {
			replacement = "return max(0,n)"
		}
		answer := fmt.Sprintf(`{"edits":[{"file":0,"old":"return n","new":%q}]}`, replacement)
		if strings.Contains(msg, "turns_left") && strings.Contains(msg, "test_status") {
			answer = `{"action":"finish"}`
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: {\"id\":\"local\",\"model\":%q,\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":%q}}]}\n\n", req.Model, answer)
		fmt.Fprint(w, "data: {\"id\":\"local\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer server.Close()
	var conf string
	for _, name := range []string{"first", "second"} {
		conf += fmt.Sprintf("[connections.%s]\nmodel=%q\nprotocol=\"openai\"\nbase_url=%q\napi_key=\"test\"\n", name, name, server.URL+"/v1")
	}
	write(filepath.Join(config, "pigo", "config.toml"), conf)
	call := func(want int, flags ...string) review.CompetitionReport {
		t.Helper()
		var out, diag bytes.Buffer
		args := []string{"compete", "HEAD", "-C", filepath.Join(root, "sub"), "--approve", "--json", "--model", "first", "--model", "second", "--max-tokens", "2048", "--task", "clamp negatives", "--file", "price.py"}
		code := Run(append(args, flags...), nil, &out, &diag)
		var report review.CompetitionReport
		if err := json.Unmarshal(out.Bytes(), &report); err != nil || code != want {
			t.Fatalf("got %d want %d: %s %s", code, want, &diag, &out)
		}
		return report
	}
	call(2)
	call(2, "--allow-generated", "--file", "private.py")
	call(2, "--allow-generated", "--file", "test_price.py")
	if calls.Load() != 0 {
		t.Fatal("sent inputs without approval or after validation error")
	}
	r := call(0, "--allow-generated", "--contract", "cases.json", "--out", "winner.patch")
	if r.Winner != "c2" || calls.Load() != 2 || r.Candidates[0].Strategy == r.Candidates[1].Strategy {
		t.Fatal(r.Text())
	}
	git("apply", "--check", "sub/winner.patch")
	patch, err := os.ReadFile(filepath.Join(root, "sub", "winner.patch"))
	if err != nil || !bytes.Contains(patch, []byte("max(0,n)")) {
		t.Fatal(string(patch), err)
	}
	r = call(1, "--allow-generated", "--patch-dir", "candidates")
	if r.Verdict != "tie" {
		t.Fatal(r.Text())
	}
	for _, id := range []string{"c1", "c2"} {
		git("apply", "--check", "sub/candidates/"+id+".patch")
	}
	var advanced, diagnostics bytes.Buffer
	code := Run([]string{"compete", "HEAD", "-C", filepath.Join(root, "sub"), "--json", "--agent", "first", "--agent", "second", "--turns", "2", "--max-tokens", "4096", "--file", "price.py", "--task", "clamp negatives", "--approve", "--allow-generated", "--adaptive", "--challenge", "--target", "price.py:price", "--property", "clamp-zero", "--draft", "counterexample.json", "--prefer", "latency", "--samples", "2"}, nil, &advanced, &diagnostics)
	var report review.CompetitionReport
	if code != 0 || json.Unmarshal(advanced.Bytes(), &report) != nil || report.Winner != "c2" || report.Schedule == nil || len(report.Candidates[0].Steps) != 2 || report.Candidates[1].Metrics.P99 <= 0 || calls.Load() != 8 {
		t.Fatal(code, &advanced, &diagnostics)
	}
	if _, err := loadContract(filepath.Join(root, "sub", "counterexample.json")); err != nil {
		t.Fatal(err)
	}
	if err := writeNewFile(filepath.Join(root, "sub", "winner.patch"), nil); !os.IsExist(err) {
		t.Fatal("overwrote patch", err)
	}
}

func TestDistinguishCLIAndLimits(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip(err)
	}
	for _, bad := range []string{"0", "-1", "1bc", "9999999999999GB"} {
		if _, err := memoryBytes(bad); err == nil {
			t.Fatal(bad)
		}
	}
	for text, want := range map[string]int64{"64MB": 64000000, "64MiB": 67108864, "17": 17} {
		if v, e := memoryBytes(text); v != want || e != nil {
			t.Fatal(text, v, e)
		}
	}
	root := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatal(string(b), err)
		}
	}
	git("init", "-q")
	for _, expr := range []string{"n", "max(0,n)"} {
		if err := os.WriteFile(filepath.Join(root, "value.py"), []byte("def value(n): return "+expr+"\n"), 0644); err != nil {
			t.Fatal(err)
		}
		git("add", "value.py")
		git("-c", "user.name=Demo", "-c", "user.email=t@example.org", "commit", "-qm", "change")
	}
	var out, diag bytes.Buffer
	args := []string{"distinguish", "HEAD^", "HEAD", "-C", root, "--approve", "--expect-from", "right", "--out", "draft.json", "--json"}
	if code := Run(args, nil, &out, &diag); code != 1 {
		t.Fatal(code, &out, &diag)
	}
	draft, err := loadContract(filepath.Join(root, "draft.json"))
	if err != nil || len(draft.Cases) != 1 || draft.Cases[0].Expected != json.Number("0") {
		t.Fatal(draft, err)
	}
	if code := Run(args, nil, &out, &diag); code != 2 {
		t.Fatal("overwrote draft")
	}
}
