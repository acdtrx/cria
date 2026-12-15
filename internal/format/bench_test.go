package format

import "testing"

// A task kind's decode cell is its median, with the range once more than one
// sample is behind it, and nothing at all when none is.
func TestBenchTaskRate(t *testing.T) {
	for _, test := range []struct {
		rated int
		want  string
	}{
		{rated: 0, want: BenchMissing},
		{rated: 1, want: "84.1"},
		{rated: 4, want: "84.1 (80.2–87.0)"},
	} {
		if got := BenchTaskRate(84.1, 80.2, 87.0, test.rated); got != test.want {
			t.Errorf("BenchTaskRate with %d rated samples = %q, want %q", test.rated, got, test.want)
		}
	}
	if got := BenchTaskTokens(525, 4); got != "525" {
		t.Errorf("BenchTaskTokens = %q, want the mean", got)
	}
	if got := BenchTaskTokens(0, 0); got != BenchMissing {
		t.Errorf("BenchTaskTokens with no samples = %q, want %q", got, BenchMissing)
	}
}
