package companion

import (
	"os/exec"
	"testing"
)

// The page script has its own tests. They run it in a stand-in browser under
// Node, with no network: see testdata/page.test.mjs.
func TestCompanionPage(t *testing.T) {
	node, e := exec.LookPath("node")
	if e != nil {
		t.Skip("node unavailable")
	}
	out, e := exec.Command(node, "--test", "testdata/page.test.mjs").CombinedOutput()
	if e != nil {
		t.Fatalf("page tests failed: %v\n%s", e, out)
	}
}
