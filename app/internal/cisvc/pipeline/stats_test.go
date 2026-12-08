package pipeline

import (
	"strings"
	"testing"
)

func TestHistogramSQL(t *testing.T) {
	t.Parallel()
	got := histogramSQL("x::float8", "y IS NOT NULL", []float64{0.5, 5, 3600})
	want := "SELECT count(*), COALESCE(sum(d), 0)::float8, count(*) FILTER (WHERE d <= 0.5), " +
		"count(*) FILTER (WHERE d <= 5), count(*) FILTER (WHERE d <= 3600) " +
		"FROM (SELECT x::float8 AS d FROM ci_svc.jobs WHERE y IS NOT NULL) t"
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	for _, b := range [][]float64{JobDurationBounds, QueueWaitBounds} {
		for i := 1; i < len(b); i++ {
			if b[i] <= b[i-1] {
				t.Errorf("bounds %v are not increasing", b)
			}
		}
	}
	if strings.Contains(jobDurationSQL, "e+") {
		t.Errorf("a bound is in exponent form: %s", jobDurationSQL)
	}
}
