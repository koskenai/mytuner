package checks

import "testing"

func TestSuggestBufferPool(t *testing.T) {
	const g, m = float64(1 << 30), float64(1 << 20)
	cases := []struct {
		name               string
		budget, data, unit float64
		shared             bool
		want               float64
	}{
		{"1.25 × data, rounded up to the chunk", 64 * g, 2 * g, 128 * m, false, 2560 * m},
		{"75% of the budget limits it", 8 * g, 10 * g, 128 * m, false, 6 * g},
		{"50% on a shared host", 8 * g, 10 * g, 128 * m, true, 4 * g},
		{"minimum 128 MiB", 8 * g, 10 * m, 128 * m, false, 128 * m},
		{"unknown budget: no limit", 0, 10 * g, 128 * m, false, 12800 * m},
		{"chunk × instances", 64 * g, 2 * g, 1 * g, false, 3 * g},
	}
	for _, c := range cases {
		if got := SuggestBufferPool(c.budget, c.shared, c.data, c.unit); got != c.want {
			t.Errorf("%s: got %.0f MiB, want %.0f MiB", c.name, got/m, c.want/m)
		}
	}
}
