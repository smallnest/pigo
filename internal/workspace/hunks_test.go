package workspace

import (
	"strings"
	"testing"
)

func TestBehaviorHunks(t *testing.T) {
	patch := `diff --git a/sample b/sample
--- a/sample
+++ b/sample
@@ -1,2 +1 @@ function name
--- a/fake
+` + strings.Repeat("x", 100000) + `
@@ -8,0 +8,3 @@
diff --git a/removed b/removed
--- "a/with\tspace"
+++ /dev/null
@@ -1 +0,0 @@
`
	hunks, more, err := parseHunks(strings.NewReader(patch), 3)
	if err != nil || more || len(hunks) != 3 || hunks[0].NewLines != 1 || hunks[1].Path != "sample" || hunks[1].OldLines != 0 || hunks[2].Path != "with\tspace" || hunks[2].NewLines != 0 {
		t.Fatal(hunks, more, err)
	}
	hunks, more, err = parseHunks(strings.NewReader(patch), 1)
	if err != nil || !more || len(hunks) != 1 {
		t.Fatal(hunks, more, err)
	}
}
