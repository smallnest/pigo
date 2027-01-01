package verification

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// Project commands supply test results only. Snapshot IDs, timestamps,
// provenance and the process exit code always come from the executor.
func classifyReport(ev *Evidence, c Criterion, stdout []byte) {
	ev.Executor = c.Report
	ev.ToolchainVersion = ""
	if ev.Status == StatusInfrastructureError || ev.Status == StatusCancelled {
		return
	}
	if ev.ExitCode == 126 || ev.ExitCode == 127 {
		ev.Status = StatusInfrastructureError
		ev.Summary = "tool unavailable"
		return
	}
	l := &TestLedger{}
	ev.Ledger = l
	seen := map[string]bool{}
	var invalid bool
	record := func(name, status string) {
		name = strings.TrimSpace(name)
		if name == "" || seen[name] || strings.ContainsAny(name, "\r\n\x00") {
			invalid = true
			return
		}
		seen[name] = true
		key := c.ID + "/" + name
		l.ExecutedTests = append(l.ExecutedTests, key)
		switch status {
		case "ok":
			l.PassedTests = append(l.PassedTests, key)
		case "ERROR":
			l.ErroredTests = append(l.ErroredTests, key)
			fallthrough
		case "FAIL":
			l.FailedTests = append(l.FailedTests, key)
		case "skip":
			l.SkippedTests = append(l.SkippedTests, key)
		default:
			invalid = true
		}
	}
	var err error
	switch c.Report {
	case "tap":
		err = parseTAP(string(stdout), record)
	case "json":
		var report struct {
			Tests []struct {
				Name, Status string
				Observations []string `json:"observations,omitempty"`
			}
		}
		err = json.Unmarshal(stdout, &report)
		if err == nil {
			for _, tc := range report.Tests {
				record(tc.Name, map[string]string{"passed": "ok", "failed": "FAIL", "skipped": "skip"}[tc.Status])
				if len(tc.Observations) > 0 && !invalid {
					if l.Observations == nil {
						l.Observations = map[string][]string{}
					}
					l.Observations[c.ID+"/"+strings.TrimSpace(tc.Name)] = tc.Observations
				}
			}
		}
	case "junit":
		if bytes.HasPrefix(bytes.TrimSpace(stdout), []byte("<")) {
			err = parseJUnit(stdout, record)
		} else {
			readJUnit(ev, record)
		}
	default:
		err = fmt.Errorf("unsupported format")
	}
	if err != nil || invalid {
		l.ErroredTests = append([]string(nil), l.FailedTests...)
	}
	ev.Summary = fmt.Sprintf("%d passed, %d failed, %d skipped (exit %d)", len(l.PassedTests), len(l.FailedTests), len(l.SkippedTests), ev.ExitCode)
	switch {
	case len(l.FailedTests) > 0 || ev.ExitCode != 0:
		ev.Status = StatusFailed
	case err != nil || invalid:
		ev.Status = StatusInconclusive
		ev.Summary = "invalid or incomplete " + c.Report + " report"
	case len(l.ExecutedTests) == 0:
		ev.Status = StatusInconclusive
		ev.Summary = "zero tests executed"
	case len(l.SkippedTests) > 0:
		ev.Status = StatusInconclusive
	}
}

var tapPoint = regexp.MustCompile(`^(not ok|ok)(?: +([0-9]+))?(?: +-? *(.+))?$`)
var tapPlan = regexp.MustCompile(`^1\.\.([0-9]+)(?: +#.*)?$`)

// Accept flat TAP. A plan is optional, but if present must match the stream.
func parseTAP(output string, record func(string, string)) error {
	count, plan := 0, -1
	for line := range strings.SplitSeq(output, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "TAP version ") {
			continue
		}
		if m := tapPlan.FindStringSubmatch(line); m != nil {
			n, err := strconv.Atoi(m[1])
			if plan != -1 || err != nil {
				return fmt.Errorf("invalid TAP plan")
			}
			plan = n
			continue
		}
		m := tapPoint.FindStringSubmatch(line)
		if m == nil {
			return fmt.Errorf("unexpected TAP line")
		}
		count++
		if m[2] != "" && m[2] != strconv.Itoa(count) {
			return fmt.Errorf("unexpected TAP number")
		}
		name, annotation, _ := strings.Cut(m[3], "#")
		if strings.TrimSpace(name) == "" {
			if m[2] == "" {
				return fmt.Errorf("unnamed, unnumbered TAP case")
			}
			name = strconv.Itoa(count)
		}
		status := "ok"
		if m[1] == "not ok" {
			status = "FAIL"
		}
		directive := strings.ToUpper(strings.TrimSpace(annotation))
		if strings.HasPrefix(directive, "SKIP") || strings.HasPrefix(directive, "TODO") {
			status = "skip"
		}
		record(name, status)
	}
	if plan >= 0 && count != plan {
		return fmt.Errorf("incomplete TAP plan")
	}
	return nil
}

type junitSuite struct {
	XMLName xml.Name
	Suites  []junitSuite `xml:"testsuite"`
	Cases   []struct {
		Name    string    `xml:"name,attr"`
		Class   string    `xml:"classname,attr"`
		Failure *struct{} `xml:"failure"`
		Error   *struct{} `xml:"error"`
		Skipped *struct{} `xml:"skipped"`
	} `xml:"testcase"`
}

func parseJUnit(data []byte, record func(string, string)) error {
	var suite junitSuite
	if err := xml.Unmarshal(data, &suite); err != nil {
		return err
	}
	if suite.XMLName.Local != "testsuite" && suite.XMLName.Local != "testsuites" {
		return fmt.Errorf("invalid JUnit root")
	}
	suite.emit(record)
	return nil
}

func (s junitSuite) emit(record func(string, string)) {
	for _, tc := range s.Cases {
		status := "ok"
		if tc.Error != nil {
			status = "ERROR"
		} else if tc.Failure != nil {
			status = "FAIL"
		} else if tc.Skipped != nil {
			status = "skip"
		}
		name := tc.Name
		if tc.Class != "" && name != "" {
			name = tc.Class + "." + name
		}
		record(name, status)
	}
	for _, child := range s.Suites {
		child.emit(record)
	}
}
