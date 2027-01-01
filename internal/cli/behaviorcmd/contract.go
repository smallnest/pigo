package behaviorcmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/pflag"

	"github.com/smallnest/pigo/internal/review"
)

const contractUsage = `Usage: pigo behavior contract list FILE [--json]
       pigo behavior contract diff OLD NEW [--json]
       pigo behavior contract evolve FILE DRAFT --reason TEXT [--out NEW]
       pigo behavior contract deprecate FILE RULE --reason TEXT [--replacement RULE] [--out NEW]
       pigo behavior contract retire FILE RULE --reason TEXT [--out NEW]

Works on local JSON documents without executing project code. Edits print a new
revision on stdout unless --out is specified. Existing files are never replaced.
Diff exits 1 for a breaking change and 0 for a compatible change.`

func loadContract(path string) (*review.BehaviorContract, error) {
	st, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() || st.Size() > 1<<20 {
		return nil, fmt.Errorf("contract must be a regular JSON file up to 1 MiB")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return review.ReadBehaviorContract(f)
}

func contractCommand(args []string, out, diag io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(diag, contractUsage)
		return 2
	}
	action := args[0]
	fs := pflag.NewFlagSet("pigo behavior contract "+action, pflag.ContinueOnError)
	fs.SetOutput(diag)
	fs.Usage = func() { fmt.Fprintln(diag, contractUsage); fs.PrintDefaults() }
	var reason, replacement, output string
	var asJSON bool
	n := 2
	switch action {
	case "-h", "--help", "help":
		fmt.Fprintln(out, contractUsage)
		return 0
	case "list", "diff":
		if action == "list" {
			n = 1
		}
		fs.BoolVar(&asJSON, "json", false, "write a JSON report")
	case "evolve", "deprecate", "retire":
		fs.StringVar(&reason, "reason", "", "reason recorded in revision history")
		fs.StringVar(&output, "out", "", "create a new JSON file")
		if action == "deprecate" {
			fs.StringVar(&replacement, "replacement", "", "active successor rule ID")
		}
	default:
		fs.Usage()
		return 2
	}
	fail := func(err error) int { fmt.Fprintln(diag, err); return 2 }
	if err := fs.Parse(args[1:]); errors.Is(err, pflag.ErrHelp) {
		return 0
	} else if err != nil {
		return fail(err)
	}
	if fs.NArg() != n || fs.Changed("out") && output == "" {
		fs.Usage()
		return 2
	}
	current, err := loadContract(fs.Arg(0))
	if err != nil {
		return fail(err)
	}
	var other *review.BehaviorContract
	if action == "diff" || action == "evolve" {
		other, err = loadContract(fs.Arg(1))
		if err != nil {
			return fail(err)
		}
	}
	enc := json.NewEncoder(out)
	code := 0
	switch action {
	case "list":
		inv := current.Inventory()
		if asJSON {
			err = enc.Encode(inv)
			break
		}
		var text strings.Builder
		fmt.Fprintf(&text, "Revision %d\n", inv.Revision)
		for _, e := range inv.Entries {
			value, _ := json.Marshal(e.Expected)
			fmt.Fprintf(&text, "%s [%s] %s == %s", e.ID, e.Status, e.Scenario, value)
			if e.Replacement != "" {
				fmt.Fprintf(&text, " → %s", e.Replacement)
			}
			text.WriteByte('\n')
		}
		for _, h := range inv.History {
			fmt.Fprintf(&text, "r%d %s %s %s\n", h.Revision, h.Action, h.ID, h.Reason)
		}
		_, err = io.WriteString(out, text.String())
	case "diff":
		result := review.CompareBehaviorContracts(current, other)
		if !result.Compatible {
			code = 1
		}
		if asJSON {
			err = enc.Encode(result)
			break
		}
		var text strings.Builder
		fmt.Fprintf(&text, "r%d → r%d · compatible=%t\n", result.FromRevision, result.ToRevision, result.Compatible)
		for _, change := range result.Changes {
			fmt.Fprintf(&text, "[%s] %s", change.Kind, change.ID)
			if change.Before != nil && change.After != nil && change.Kind == "expectation_changed" {
				old, _ := json.Marshal(change.Before.Expected)
				next, _ := json.Marshal(change.After.Expected)
				fmt.Fprintf(&text, " %s → %s", old, next)
			}
			text.WriteByte('\n')
		}
		_, err = io.WriteString(out, text.String())
	default:
		if strings.TrimSpace(reason) == "" {
			return fail(fmt.Errorf("--reason is required"))
		}
		next, editErr := review.EditBehaviorContract(current, other, action, fs.Arg(1), reason, replacement)
		if editErr != nil {
			return fail(editErr)
		}
		if output != "" {
			err = writeNewContract(output, next)
		} else {
			enc.SetIndent("", "  ")
			err = enc.Encode(next)
		}
	}
	if err != nil {
		return fail(err)
	}
	return code
}
