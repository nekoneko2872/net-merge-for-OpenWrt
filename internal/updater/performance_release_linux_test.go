package updater

import (
	"strings"
	"testing"
)

func TestPerformanceReleaseIsUpdateFromPublishedVersion(t *testing.T) {
	r := stableRelease()
	r.Tag = "v0.1.4"
	for i := range r.Assets {
		r.Assets[i].Name = strings.ReplaceAll(r.Assets[i].Name, "0.10.0-r10", "0.1.4-r1")
	}
	c, err := parsed(r)
	if err != nil || c.Version != "0.1.4-r1" {
		t.Fatalf("published asset layout: candidate %+v, error %v", c, err)
	}
	for _, tc := range []struct {
		installed string
		want      int
	}{{"0.1.3-r1", -1}, {"0.1.4-r1", 0}, {"0.1.5-r1", 1}} {
		got, err := compare(tc.installed, c.Version)
		if err != nil || got != tc.want {
			t.Fatalf("compare(%q, %q) = %d, %v; want %d", tc.installed, c.Version, got, err, tc.want)
		}
	}
}
