// Package subagentscmd implements the `pigo subagents` subcommand: it reads the
// sub-agent status snapshots written by running pigo processes and prints them
// for humans or as JSON. External tools (such as a Hyla plugin) can consume the
// same snapshots either through this command or directly from
// $PIGO_HOME/subagents.
package subagentscmd

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/smallnest/pigo/internal/subagentstatus"
)

// Run executes `pigo subagents [--json] [--pane <pane>] [--session <id>]
// [--all]`, writing results to out and errors to errOut.
func Run(args []string, out, errOut io.Writer) int {
	var (
		asJSON    bool
		showAll   bool
		pane      string
		sessionID string
	)
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--json", "-j":
			asJSON = true
		case "--all", "-a":
			showAll = true
		case "--pane":
			if i+1 >= len(args) {
				fmt.Fprintln(errOut, "pigo subagents: --pane needs a value")
				return 2
			}
			i++
			pane = args[i]
		case "--session":
			if i+1 >= len(args) {
				fmt.Fprintln(errOut, "pigo subagents: --session needs a value")
				return 2
			}
			i++
			sessionID = args[i]
		case "--help", "-h":
			printUsage(out)
			return 0
		default:
			fmt.Fprintf(errOut, "pigo subagents: unknown argument %q\n", args[i])
			printUsage(errOut)
			return 2
		}
	}
	if !showAll && pane == "" && sessionID == "" {
		pane = strings.TrimSpace(os.Getenv("HYLA_PANE"))
	}

	snaps, err := subagentstatus.LoadDir()
	if err != nil {
		fmt.Fprintf(errOut, "pigo subagents: %v\n", err)
		return 1
	}
	filtered := make([]subagentstatus.Snapshot, 0, len(snaps))
	for _, snap := range snaps {
		if pane != "" && snap.Pane != pane {
			continue
		}
		if sessionID != "" && snap.Session != sessionID {
			continue
		}
		filtered = append(filtered, snap)
	}

	if asJSON {
		payload := struct {
			Read      int64                     `json:"read"`
			Snapshots []subagentstatus.Snapshot `json:"snapshots"`
		}{
			Read:      time.Now().UnixMilli(),
			Snapshots: filtered,
		}
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		if err := enc.Encode(payload); err != nil {
			fmt.Fprintf(errOut, "pigo subagents: %v\n", err)
			return 1
		}
		return 0
	}
	printSnapshots(out, filtered)
	return 0
}

func printUsage(w io.Writer) {
	fmt.Fprintln(w, "usage: pigo subagents [--json] [--pane <pane>] [--session <id>] [--all]")
}

func printSnapshots(out io.Writer, snaps []subagentstatus.Snapshot) {
	total := 0
	for _, snap := range snaps {
		total += len(snap.Subagents)
	}
	if total == 0 {
		fmt.Fprintln(out, "no subagents")
		return
	}
	for _, snap := range snaps {
		if len(snap.Subagents) == 0 {
			continue
		}
		header := fmt.Sprintf("pid %d", snap.PID)
		if snap.Pane != "" {
			header = "pane " + snap.Pane + " · " + header
		}
		if snap.Session != "" {
			header += " · session " + snap.Session
		}
		if snap.Dir != "" {
			header += " · " + snap.Dir
		}
		fmt.Fprintln(out, header)
		for _, s := range snap.Subagents {
			detail := s.Tool
			if detail == "" {
				detail = s.State
			}
			model := ""
			if s.Model != "" {
				model = " [" + s.Model + "]"
			}
			fmt.Fprintf(out, "  %-8s %-10s %s%s  [%s]  (%s)\n",
				s.State, s.Type, s.Task, model, detail, subagentDuration(s))
		}
	}
}

func subagentDuration(s subagentstatus.Subagent) string {
	if s.Start == 0 {
		return "?"
	}
	end := s.End
	if end == 0 {
		end = time.Now().UnixMilli()
	}
	d := time.Duration(end-s.Start) * time.Millisecond
	if d < 0 {
		d = 0
	}
	if d < time.Second {
		return d.Round(time.Millisecond).String()
	}
	return d.Round(time.Second).String()
}
