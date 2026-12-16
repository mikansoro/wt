package repo

import "testing"

type cherryAllUpstreamTest struct {
	Name   string
	Output string
	Want   bool
}

var cherryAllUpstreamTests = []cherryAllUpstreamTest{
	{
		Name:   "empty output",
		Output: "",
		Want:   false,
	},
	{
		Name:   "single equivalent commit",
		Output: "- abc123\n",
		Want:   true,
	},
	{
		Name:   "single missing commit",
		Output: "+ abc123\n",
		Want:   false,
	},
	{
		Name:   "mixed",
		Output: "- abc123\n+ def456\n",
		Want:   false,
	},
}

func TestCherryAllUpstream(t *testing.T) {
	for _, test := range cherryAllUpstreamTests {
		t.Run(test.Name, func(t *testing.T) {
			got := cherryAllUpstream(test.Output)
			if got != test.Want {
				t.Fatalf("cherryAllUpstream(%q) = %v, want %v", test.Output, got, test.Want)
			}
		})
	}
}
